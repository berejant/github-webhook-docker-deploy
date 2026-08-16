// Package deployer matches webhook publications to Docker Compose services
// and performs the pull/up deployment for the matching service.
package deployer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github-webhook-docker-deploy/internal/compose"
	"github-webhook-docker-deploy/internal/config"
	"github-webhook-docker-deploy/internal/dockerx"
	"github-webhook-docker-deploy/internal/imageref"
	"github-webhook-docker-deploy/internal/queue"
	"github-webhook-docker-deploy/internal/webhook"
)

const (
	labelComposeProject     = "com.docker.compose.project"
	labelComposeService     = "com.docker.compose.service"
	labelComposeWorkingDir  = "com.docker.compose.project.working_dir"
	labelComposeConfigFiles = "com.docker.compose.project.config_files"
)

type ContainerMatch struct {
	ID             string
	Name           string
	Image          string
	Repository     string
	ComposeProject string
	ComposeService string
	ComposeDir     string
	ComposeFiles   []string
}

// Target is a fully resolved deployment: the Compose invocation plus the
// detected version variable.
type Target struct {
	ContainerName   string
	ComposeProject  string
	ComposeService  string
	ComposeDir      string
	ComposeFile     string
	VersionVariable string
}

// CommandRunner executes the docker CLI. Tests substitute a recorder.
type CommandRunner interface {
	Run(ctx context.Context, dir string, env []string, args []string) error
}

type Deployer struct {
	cfg    config.Config
	docker dockerx.Client
	runner CommandRunner

	// deploymentMu serializes Compose operations for a single controller
	// process.
	deploymentMu sync.Mutex
}

func New(cfg config.Config, docker dockerx.Client, runner CommandRunner) *Deployer {
	if runner == nil {
		runner = execRunner{}
	}
	return &Deployer{cfg: cfg, docker: docker, runner: runner}
}

// Preflight verifies at startup that the controller can actually reach Docker,
// so a misconfigured socket mount or missing CLI fails immediately instead of
// silently swallowing the first webhook delivery. It only reads state: no
// image is pulled and no service is touched.
func (d *Deployer) Preflight(ctx context.Context) error {
	if err := d.docker.Ping(ctx); err != nil {
		return fmt.Errorf("ping Docker Engine API: %w", err)
	}

	containers, err := d.docker.ListContainers(ctx)
	if err != nil {
		return fmt.Errorf("list Docker containers: %w", err)
	}

	// Deployments shell out to the docker CLI, which is a separate dependency
	// from the Engine API client; verify the compose plugin is present too.
	if err := d.runner.Run(ctx, "", os.Environ(), []string{"compose", "version"}); err != nil {
		return fmt.Errorf("run docker compose: %w", err)
	}

	slog.Info("Docker access verified",
		"container_count", len(containers),
	)
	return nil
}

var composeUnavailableHints = map[string]string{
	"compose_labels_missing":            "container must be created by Docker Compose or expose supported Compose metadata",
	"compose_config_path_missing":       "Compose labels do not contain a config file path",
	"compose_file_not_mounted":          "mount the Compose project directory into github-webhook-docker-deploy",
	"compose_file_not_found":            "verify the Compose file path on the host and inside the controller container",
	"compose_file_not_readable":         "fix file permissions so the controller user can read the Compose file",
	"compose_path_outside_allowed_root": "move the project under ALLOWED_PROJECT_ROOT or configure an explicit path mapping",
	"compose_service_missing":           "check that the Compose service name in the labels matches the YAML",
	"compose_file_parse_failed":         "fix the Compose YAML syntax",
}

// Process handles one queued publication end to end. Skips are normal,
// observable results: they are logged and never returned as errors.
func (d *Deployer) Process(ctx context.Context, job queue.Job) {
	ctx, cancel := context.WithTimeout(ctx, d.cfg.DeployTimeout)
	defer cancel()

	slog.Info("processing deployment delivery",
		"delivery_id", job.DeliveryID,
		"webhook_repository", job.Repository,
		"version", job.Version,
	)

	containers, err := d.docker.ListContainers(ctx)
	if err != nil {
		slog.Error("failed to list Docker containers",
			"delivery_id", job.DeliveryID,
			"webhook_repository", job.Repository,
			"error", err,
		)
		return
	}

	var matches []ContainerMatch
	for _, c := range containers {
		repo, err := imageref.NormalizeRepository(c.Image)
		if err != nil {
			slog.Debug("skipping container with unparseable image",
				"container_name", c.Name, "image", c.Image, "error", err)
			continue
		}
		if repo != job.Repository {
			continue
		}
		matches = append(matches, ContainerMatch{
			ID:             c.ID,
			Name:           c.Name,
			Image:          c.Image,
			Repository:     repo,
			ComposeProject: c.Labels[labelComposeProject],
			ComposeService: c.Labels[labelComposeService],
			ComposeDir:     c.Labels[labelComposeWorkingDir],
			ComposeFiles:   splitConfigFiles(c.Labels[labelComposeConfigFiles]),
		})
	}

	switch {
	case len(matches) == 0:
		slog.Debug("no container matched webhook image repository",
			"delivery_id", job.DeliveryID,
			"webhook_repository", job.Repository,
		)
		return
	case len(matches) > 1:
		names := make([]string, len(matches))
		for i, m := range matches {
			names[i] = m.Name
		}
		slog.Info("multiple containers matched webhook image repository; skipping deployment",
			"reason", "ambiguous_container_match",
			"delivery_id", job.DeliveryID,
			"webhook_repository", job.Repository,
			"container_names", names,
			"hint", "ensure only one container runs this image repository or remove obsolete duplicates",
		)
		return
	}

	match := matches[0]
	running := false
	for _, c := range containers {
		if c.ID == match.ID {
			running = c.Running()
		}
	}
	if !running {
		slog.Info("matched container by image repository but container is not running; skipping deployment",
			"reason", "container_not_running",
			"delivery_id", job.DeliveryID,
			"container_id", match.ID,
			"container_name", match.Name,
			"matched_image", match.Image,
			"matched_repository", match.Repository,
			"webhook_repository", job.Repository,
			"hint", "start the container or remove it if it is obsolete",
		)
		return
	}

	target, ok := d.resolveTarget(job, match)
	if !ok {
		return
	}

	d.deploymentMu.Lock()
	defer d.deploymentMu.Unlock()

	slog.Info("starting deployment",
		"delivery_id", job.DeliveryID,
		"container_name", match.Name,
		"compose_project", target.ComposeProject,
		"compose_service", target.ComposeService,
		"compose_file", target.ComposeFile,
		"version_variable", target.VersionVariable,
		"version", job.Version,
	)

	if err := d.Deploy(ctx, target, job.Version); err != nil {
		slog.Error("deployment failed",
			"delivery_id", job.DeliveryID,
			"container_name", match.Name,
			"compose_project", target.ComposeProject,
			"compose_service", target.ComposeService,
			"version", job.Version,
			"error", err,
		)
		return
	}

	slog.Info("deployment succeeded",
		"delivery_id", job.DeliveryID,
		"container_name", match.Name,
		"compose_project", target.ComposeProject,
		"compose_service", target.ComposeService,
		"version", job.Version,
	)
}

// resolveTarget validates Compose metadata, locates the Compose YAML, and
// detects the version variable. Every failure is logged as an explicit skip.
func (d *Deployer) resolveTarget(job queue.Job, match ContainerMatch) (Target, bool) {
	if match.ComposeProject == "" || match.ComposeService == "" {
		slog.Info("matched container by image repository but Compose metadata is unavailable; skipping deployment",
			skipFields(job, match, "", "compose_labels_missing")...)
		return Target{}, false
	}

	if len(match.ComposeFiles) == 0 {
		d.composeUnavailable(job, match, "", "compose_config_path_missing", nil)
		return Target{}, false
	}

	if len(match.ComposeFiles) > 1 {
		slog.Info("matched container but Compose configuration requires multiple files not currently supported; skipping deployment",
			skipFields(job, match, "", "multiple_compose_files_unsupported")...)
		return Target{}, false
	}

	composeFile := mapPath(match.ComposeFiles[0], d.cfg.PathMappings)
	composeDir := mapPath(match.ComposeDir, d.cfg.PathMappings)
	if composeDir == "" {
		composeDir = filepath.Dir(composeFile)
	}

	if !underRoot(composeFile, d.cfg.AllowedProjectRoot) || !underRoot(composeDir, d.cfg.AllowedProjectRoot) {
		d.composeUnavailable(job, match, composeFile, "compose_path_outside_allowed_root", nil)
		return Target{}, false
	}

	// compose_file_not_mounted: the project directory itself is absent
	// inside the controller container. compose_file_not_found: the
	// directory is visible but the file is missing.
	if _, err := os.Stat(filepath.Dir(composeFile)); err != nil {
		if os.IsNotExist(err) {
			d.composeUnavailable(job, match, composeFile, "compose_file_not_mounted", err)
		} else {
			d.composeUnavailable(job, match, composeFile, "compose_file_not_readable", err)
		}
		return Target{}, false
	}

	if _, err := os.Stat(composeFile); err != nil {
		if os.IsNotExist(err) {
			d.composeUnavailable(job, match, composeFile, "compose_file_not_found", err)
		} else {
			d.composeUnavailable(job, match, composeFile, "compose_file_not_readable", err)
		}
		return Target{}, false
	}

	file, err := compose.LoadComposeFile(composeFile)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			d.composeUnavailable(job, match, composeFile, "compose_file_not_readable", err)
		} else {
			d.composeUnavailable(job, match, composeFile, "compose_file_parse_failed", err)
		}
		return Target{}, false
	}

	service, ok := file.Services[match.ComposeService]
	if !ok {
		slog.Info("matched container by image repository but Compose service is missing from YAML; skipping deployment",
			skipFields(job, match, composeFile, "compose_service_missing")...)
		return Target{}, false
	}

	imageExpression := strings.TrimSpace(service.Image)

	if strings.Contains(imageExpression, "@") {
		fields := append(
			skipFields(job, match, composeFile, "image_not_tag_replaceable"),
			"image_expression", imageExpression,
			"hint", "replace the digest-pinned image with a tag expression such as ${MY_SERVICE_VERSION}",
		)
		slog.Info("matched container but the Compose image is digest-pinned and not tag-replaceable; skipping deployment", fields...)
		return Target{}, false
	}

	variable, err := compose.DetectVersionVariable(imageExpression)
	if err != nil {
		fields := append(
			skipFields(job, match, composeFile, ""),
			"image_expression", imageExpression,
		)
		if errors.Is(err, compose.ErrAmbiguousVariable) {
			fields = append(fields, "reason", "ambiguous_version_variable",
				"hint", "use exactly one variable in the image tag expression")
			slog.Info("image tag expression contains multiple variables; skipping deployment", fields...)
		} else {
			fields = append(fields, "reason", "no_version_variable",
				"hint", "use an image tag expression such as ${MY_SERVICE_VERSION}")
			slog.Info("matched container but no image version environment variable was found; skipping deployment", fields...)
		}
		return Target{}, false
	}

	return Target{
		ContainerName:   match.Name,
		ComposeProject:  match.ComposeProject,
		ComposeService:  match.ComposeService,
		ComposeDir:      composeDir,
		ComposeFile:     composeFile,
		VersionVariable: variable,
	}, true
}

// Deploy pulls the published image and recreates only the matching Compose
// service, passing the detected version variable in the environment.
func (d *Deployer) Deploy(ctx context.Context, target Target, version string) error {
	if err := webhook.ValidateVersion(version, d.cfg.AllowLatestTag); err != nil {
		return fmt.Errorf("validate version: %w", err)
	}

	// The version-detection stage owns the no_version_variable skip and
	// its log message. Reaching Deploy without a variable is an internal
	// pipeline error, not a skip, and must not produce a duplicate skip log.
	if target.VersionVariable == "" {
		return fmt.Errorf(
			"deploy called without a detected version variable for %s; detection stage must skip first",
			target.ContainerName,
		)
	}

	env := append(
		os.Environ(),
		target.VersionVariable+"="+version,
	)

	pullArgs := []string{
		"compose",
		"-p", target.ComposeProject,
		"-f", target.ComposeFile,
		"pull",
		target.ComposeService,
	}

	if err := d.runner.Run(ctx, target.ComposeDir, env, pullArgs); err != nil {
		return fmt.Errorf("pull Compose service: %w", err)
	}

	upArgs := []string{
		"compose",
		"-p", target.ComposeProject,
		"-f", target.ComposeFile,
		"up", "-d", "--no-deps",
		target.ComposeService,
	}

	if err := d.runner.Run(ctx, target.ComposeDir, env, upArgs); err != nil {
		return fmt.Errorf("update Compose service: %w", err)
	}

	return nil
}

func (d *Deployer) composeUnavailable(
	job queue.Job,
	match ContainerMatch,
	expectedFile string,
	reason string,
	err error,
) {
	fields := skipFields(job, match, expectedFile, reason)
	if err != nil {
		fields = append(fields, "error", err.Error())
	}
	slog.Info(
		"matched container by image repository but Docker Compose YAML is unavailable; skipping deployment",
		fields...,
	)
}

func skipFields(job queue.Job, match ContainerMatch, expectedFile, reason string) []any {
	fields := []any{
		"delivery_id", job.DeliveryID,
		"container_id", match.ID,
		"container_name", match.Name,
		"matched_image", match.Image,
		"matched_repository", match.Repository,
		"webhook_repository", job.Repository,
		"compose_project", match.ComposeProject,
		"compose_service", match.ComposeService,
		"compose_working_dir", match.ComposeDir,
		"compose_config_files", strings.Join(match.ComposeFiles, ","),
	}
	if expectedFile != "" {
		fields = append(fields, "expected_compose_file", expectedFile)
	}
	if reason != "" {
		fields = append(fields, "reason", reason)
		if hint, ok := composeUnavailableHints[reason]; ok {
			fields = append(fields, "hint", hint)
		}
	}
	return fields
}

// mapPath rewrites a host path from Compose labels to the controller-visible
// path using the longest matching configured prefix. Mappings are explicit
// configuration; paths are never guessed.
func mapPath(path string, mappings []config.PathMapping) string {
	if path == "" {
		return ""
	}
	path = filepath.Clean(path)

	best := -1
	bestLen := -1
	for i, m := range mappings {
		if path == m.HostPrefix || strings.HasPrefix(path, m.HostPrefix+string(filepath.Separator)) {
			if len(m.HostPrefix) > bestLen {
				best = i
				bestLen = len(m.HostPrefix)
			}
		}
	}
	if best == -1 {
		return path
	}
	m := mappings[best]
	if path == m.HostPrefix {
		return m.ControllerPrefix
	}
	return filepath.Join(m.ControllerPrefix, strings.TrimPrefix(path, m.HostPrefix+string(filepath.Separator)))
}

func underRoot(path, root string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	path = filepath.Clean(path)
	return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}

func splitConfigFiles(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, dir string, env []string, args []string) error {
	// Argument arrays only; webhook-derived values never pass through a shell.
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Dir = dir
	cmd.Env = env

	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, truncate(output.String(), 4096))
	}
	return nil
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "...(truncated)"
}
