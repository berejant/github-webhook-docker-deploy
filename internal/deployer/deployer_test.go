package deployer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github-webhook-docker-deploy/internal/config"
	"github-webhook-docker-deploy/internal/dockerx"
	"github-webhook-docker-deploy/internal/queue"
)

// --- log capture ---

type logEntry struct {
	level  string
	msg    string
	fields map[string]any
}

type captureHandler struct {
	mu      *sync.Mutex
	entries *[]logEntry
}

func (h captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h captureHandler) Handle(_ context.Context, r slog.Record) error {
	entry := logEntry{level: r.Level.String(), msg: r.Message, fields: map[string]any{}}
	r.Attrs(func(a slog.Attr) bool {
		entry.fields[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	*h.entries = append(*h.entries, entry)
	return nil
}

func (h captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h captureHandler) WithGroup(string) slog.Handler      { return h }

func captureLogs(t *testing.T) *[]logEntry {
	t.Helper()
	var mu sync.Mutex
	entries := &[]logEntry{}
	prev := slog.Default()
	slog.SetDefault(slog.New(captureHandler{mu: &mu, entries: entries}))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return entries
}

func findSkip(entries []logEntry, reason string) *logEntry {
	for i := range entries {
		if entries[i].fields["reason"] == reason {
			return &entries[i]
		}
	}
	return nil
}

// --- fakes ---

type fakeDocker struct {
	containers []dockerx.Container
	listErr    error
	listCalls  int
}

func (f *fakeDocker) ListContainers(context.Context) ([]dockerx.Container, error) {
	f.listCalls++
	return f.containers, f.listErr
}

func (f *fakeDocker) Ping(context.Context) error { return nil }

type recordedCommand struct {
	dir  string
	env  []string
	args []string
}

type fakeRunner struct {
	commands []recordedCommand
	failOn   int // 1-based index of the command to fail; 0 = never
}

func (f *fakeRunner) Run(_ context.Context, dir string, env []string, args []string) error {
	f.commands = append(f.commands, recordedCommand{dir: dir, env: env, args: args})
	if f.failOn > 0 && len(f.commands) == f.failOn {
		return errors.New("simulated docker failure")
	}
	return nil
}

// --- fixtures ---

const repo = "ghcr.io/example-org/my-service"

func composeLabels(dir, file, project, service string) map[string]string {
	return map[string]string{
		"com.docker.compose.project":              project,
		"com.docker.compose.service":              service,
		"com.docker.compose.project.working_dir":  dir,
		"com.docker.compose.project.config_files": file,
	}
}

func runningContainer(id, name, image string, labels map[string]string) dockerx.Container {
	return dockerx.Container{ID: id, Name: name, Image: image, State: "running", Labels: labels}
}

func testJob() queue.Job {
	return queue.Job{DeliveryID: "d-1", Repository: repo, Version: "1.2.3", ReceivedAt: time.Now()}
}

// newTestDeployer creates a project dir under a temp allowed root with the
// given compose content, returning the deployer, runner, and paths.
func newTestDeployer(t *testing.T, composeContent string, docker *fakeDocker) (*Deployer, *fakeRunner, string, string) {
	t.Helper()
	root := t.TempDir()
	projectDir := filepath.Join(root, "my-service")
	if err := os.Mkdir(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	composeFile := filepath.Join(projectDir, "compose.yaml")
	if composeContent != "" {
		if err := os.WriteFile(composeFile, []byte(composeContent), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{
		AllowedProjectRoot: root,
		DeployTimeout:      time.Minute,
		Secrets:            []string{"s"},
		AllowedOwners:      []string{"example-org"},
		AllowedRegistries:  []string{"ghcr.io"},
	}
	runner := &fakeRunner{}
	return New(cfg, docker, runner), runner, projectDir, composeFile
}

const goodCompose = `
services:
  app:
    image: ghcr.io/example-org/my-service:${MY_SERVICE_VERSION:?MY_SERVICE_VERSION is required}
`

// --- tests ---

func TestSuccessfulDeployment(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
	docker.containers = []dockerx.Container{
		runningContainer("c1", "project-web-1", repo+":1.2.2",
			composeLabels(projectDir, composeFile, "my-service", "app")),
	}

	d.Process(context.Background(), testJob())

	if len(runner.commands) != 2 {
		t.Fatalf("commands = %d, want 2: %+v", len(runner.commands), runner.commands)
	}

	wantPull := []string{"compose", "-p", "my-service", "-f", composeFile, "pull", "app"}
	wantUp := []string{"compose", "-p", "my-service", "-f", composeFile, "up", "-d", "--no-deps", "app"}
	if !slices.Equal(runner.commands[0].args, wantPull) {
		t.Fatalf("pull args = %v, want %v", runner.commands[0].args, wantPull)
	}
	if !slices.Equal(runner.commands[1].args, wantUp) {
		t.Fatalf("up args = %v, want %v", runner.commands[1].args, wantUp)
	}
	for i, cmd := range runner.commands {
		if !slices.Contains(cmd.env, "MY_SERVICE_VERSION=1.2.3") {
			t.Fatalf("command %d env missing MY_SERVICE_VERSION=1.2.3", i)
		}
		if cmd.dir != projectDir {
			t.Fatalf("command %d dir = %q, want %q", i, cmd.dir, projectDir)
		}
	}

	found := false
	for _, e := range *entries {
		if e.msg == "deployment succeeded" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing deployment succeeded log")
	}
}

func TestNoMatchingContainer(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{containers: []dockerx.Container{
		runningContainer("c1", "other", "ghcr.io/example-org/other-service:1.0.0", nil),
	}}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)

	d.Process(context.Background(), testJob())

	if len(runner.commands) != 0 {
		t.Fatal("no deployment expected")
	}
	found := false
	for _, e := range *entries {
		if e.level == "DEBUG" && e.msg == "no container matched webhook image repository" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing debug no-match log")
	}
}

func TestTaglessAndDigestPinnedContainersMatchByRepository(t *testing.T) {
	for _, image := range []string{repo, repo + "@sha256:" + strings.Repeat("a", 64)} {
		t.Run(image, func(t *testing.T) {
			entries := captureLogs(t)
			docker := &fakeDocker{}
			d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
			docker.containers = []dockerx.Container{
				runningContainer("c1", "svc", image,
					composeLabels(projectDir, composeFile, "my-service", "app")),
			}

			d.Process(context.Background(), testJob())

			// Matched during discovery (not rejected with a parse error) and
			// deployed, since the Compose expression itself is replaceable.
			if len(runner.commands) != 2 {
				t.Fatalf("commands = %d, want 2; logs: %+v", len(runner.commands), *entries)
			}
		})
	}
}

func TestMultipleMatchesAmbiguous(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{containers: []dockerx.Container{
		runningContainer("c1", "one", repo+":1.0.0", nil),
		runningContainer("c2", "two", repo+":1.0.1", nil),
	}}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)

	d.Process(context.Background(), testJob())

	if len(runner.commands) != 0 {
		t.Fatal("no deployment expected")
	}
	if findSkip(*entries, "ambiguous_container_match") == nil {
		t.Fatalf("missing ambiguous_container_match skip: %+v", *entries)
	}
}

func TestStoppedContainerSkipped(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
	docker.containers = []dockerx.Container{{
		ID: "c1", Name: "svc", Image: repo + ":1.2.2", State: "exited",
		Labels: composeLabels(projectDir, composeFile, "my-service", "app"),
	}}

	d.Process(context.Background(), testJob())

	if len(runner.commands) != 0 {
		t.Fatal("no deployment expected")
	}
	entry := findSkip(*entries, "container_not_running")
	if entry == nil {
		t.Fatalf("missing container_not_running skip: %+v", *entries)
	}
	if entry.level != "INFO" {
		t.Fatalf("skip level = %s, want INFO", entry.level)
	}
}

func composeSkipTest(t *testing.T, docker *fakeDocker, d *Deployer, runner *fakeRunner, entries *[]logEntry, wantReason, wantMsg string) {
	t.Helper()
	d.Process(context.Background(), testJob())
	if len(runner.commands) != 0 {
		t.Fatal("no deployment expected")
	}
	entry := findSkip(*entries, wantReason)
	if entry == nil {
		t.Fatalf("missing %s skip: %+v", wantReason, *entries)
	}
	if entry.msg != wantMsg {
		t.Fatalf("msg = %q, want %q", entry.msg, wantMsg)
	}
	if wantHint, ok := composeUnavailableHints[wantReason]; ok {
		if entry.fields["hint"] != wantHint {
			t.Fatalf("hint = %v, want %q", entry.fields["hint"], wantHint)
		}
	}
}

const yamlUnavailableMsg = "matched container by image repository but Docker Compose YAML is unavailable; skipping deployment"

func TestComposeLabelsMissing(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", nil)}
	composeSkipTest(t, docker, d, runner, entries, "compose_labels_missing",
		"matched container by image repository but Compose metadata is unavailable; skipping deployment")
}

func TestComposeConfigPathMissing(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	d, runner, projectDir, _ := newTestDeployer(t, goodCompose, docker)
	labels := composeLabels(projectDir, "", "my-service", "app")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}
	composeSkipTest(t, docker, d, runner, entries, "compose_config_path_missing", yamlUnavailableMsg)
}

func TestComposeFileNotMounted(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)
	// Directory under the allowed root that was never created: the project
	// mount is missing inside the controller.
	missingDir := filepath.Join(d.cfg.AllowedProjectRoot, "not-mounted")
	labels := composeLabels(missingDir, filepath.Join(missingDir, "compose.yaml"), "my-service", "app")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}
	composeSkipTest(t, docker, d, runner, entries, "compose_file_not_mounted", yamlUnavailableMsg)
}

func TestComposeFileNotFound(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	d, runner, projectDir, _ := newTestDeployer(t, "", docker) // dir exists, file does not
	labels := composeLabels(projectDir, filepath.Join(projectDir, "compose.yaml"), "my-service", "app")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}
	composeSkipTest(t, docker, d, runner, entries, "compose_file_not_found", yamlUnavailableMsg)
}

func TestComposeFileNotReadable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("permission checks do not apply to root")
	}
	entries := captureLogs(t)
	docker := &fakeDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
	if err := os.Chmod(composeFile, 0o000); err != nil {
		t.Fatal(err)
	}
	labels := composeLabels(projectDir, composeFile, "my-service", "app")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}
	composeSkipTest(t, docker, d, runner, entries, "compose_file_not_readable", yamlUnavailableMsg)
}

func TestComposePathOutsideAllowedRoot(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "compose.yaml")
	if err := os.WriteFile(outsideFile, []byte(goodCompose), 0o644); err != nil {
		t.Fatal(err)
	}
	labels := composeLabels(outside, outsideFile, "my-service", "app")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}
	composeSkipTest(t, docker, d, runner, entries, "compose_path_outside_allowed_root", yamlUnavailableMsg)
}

func TestComposePathTraversalOutsideRoot(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	d, runner, projectDir, _ := newTestDeployer(t, goodCompose, docker)
	sneaky := filepath.Join(projectDir, "..", "..", "etc", "compose.yaml")
	labels := composeLabels(projectDir, sneaky, "my-service", "app")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}
	composeSkipTest(t, docker, d, runner, entries, "compose_path_outside_allowed_root", yamlUnavailableMsg)
}

func TestComposeFileParseFailed(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, "services: [broken", docker)
	labels := composeLabels(projectDir, composeFile, "my-service", "app")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}
	composeSkipTest(t, docker, d, runner, entries, "compose_file_parse_failed", yamlUnavailableMsg)
}

func TestComposeServiceMissing(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
	labels := composeLabels(projectDir, composeFile, "my-service", "no-such-service")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}
	composeSkipTest(t, docker, d, runner, entries, "compose_service_missing",
		"matched container by image repository but Compose service is missing from YAML; skipping deployment")
}

func TestMultipleComposeFilesUnsupported(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
	labels := composeLabels(projectDir, composeFile+","+filepath.Join(projectDir, "override.yaml"), "my-service", "app")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}
	d.Process(context.Background(), testJob())
	if len(runner.commands) != 0 {
		t.Fatal("no deployment expected")
	}
	if findSkip(*entries, "multiple_compose_files_unsupported") == nil {
		t.Fatalf("missing multiple_compose_files_unsupported skip: %+v", *entries)
	}
}

func TestNoVersionVariable(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	content := "services:\n  app:\n    image: ghcr.io/example-org/my-service:latest\n"
	d, runner, projectDir, composeFile := newTestDeployer(t, content, docker)
	labels := composeLabels(projectDir, composeFile, "my-service", "app")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}

	d.Process(context.Background(), testJob())

	if len(runner.commands) != 0 {
		t.Fatal("no deployment expected")
	}
	entry := findSkip(*entries, "no_version_variable")
	if entry == nil {
		t.Fatalf("missing no_version_variable skip: %+v", *entries)
	}
	if entry.msg != "matched container but no image version environment variable was found; skipping deployment" {
		t.Fatalf("msg = %q", entry.msg)
	}
	if entry.fields["hint"] != "use an image tag expression such as ${MY_SERVICE_VERSION}" {
		t.Fatalf("hint = %v", entry.fields["hint"])
	}
	if entry.fields["image_expression"] != "ghcr.io/example-org/my-service:latest" {
		t.Fatalf("image_expression = %v", entry.fields["image_expression"])
	}
}

func TestAmbiguousVersionVariable(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	content := "services:\n  app:\n    image: ghcr.io/example-org/my-service:${MAJOR}.${MINOR}\n"
	d, runner, projectDir, composeFile := newTestDeployer(t, content, docker)
	labels := composeLabels(projectDir, composeFile, "my-service", "app")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}

	d.Process(context.Background(), testJob())

	if len(runner.commands) != 0 {
		t.Fatal("no deployment expected")
	}
	if findSkip(*entries, "ambiguous_version_variable") == nil {
		t.Fatalf("missing ambiguous_version_variable skip: %+v", *entries)
	}
}

func TestDigestPinnedComposeImageNotReplaceable(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	content := "services:\n  app:\n    image: ghcr.io/example-org/my-service@sha256:" + strings.Repeat("a", 64) + "\n"
	d, runner, projectDir, composeFile := newTestDeployer(t, content, docker)
	labels := composeLabels(projectDir, composeFile, "my-service", "app")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}

	d.Process(context.Background(), testJob())

	if len(runner.commands) != 0 {
		t.Fatal("no deployment expected")
	}
	if findSkip(*entries, "image_not_tag_replaceable") == nil {
		t.Fatalf("missing image_not_tag_replaceable skip: %+v", *entries)
	}
}

func TestPathMappingApplied(t *testing.T) {
	captureLogs(t)
	docker := &fakeDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)

	// Labels carry host paths under /opt; the controller sees them under the
	// temp allowed root via an explicit mapping.
	d.cfg.PathMappings = []config.PathMapping{{
		HostPrefix:       "/opt",
		ControllerPrefix: d.cfg.AllowedProjectRoot,
	}}
	labels := composeLabels("/opt/my-service", "/opt/my-service/compose.yaml", "my-service", "app")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}

	d.Process(context.Background(), testJob())

	if len(runner.commands) != 2 {
		t.Fatalf("commands = %d, want 2", len(runner.commands))
	}
	if runner.commands[0].dir != projectDir {
		t.Fatalf("dir = %q, want %q", runner.commands[0].dir, projectDir)
	}
	if !slices.Contains(runner.commands[0].args, composeFile) {
		t.Fatalf("pull args %v missing mapped compose file %q", runner.commands[0].args, composeFile)
	}
}

func TestPullFailureStopsDeployment(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
	runner.failOn = 1
	labels := composeLabels(projectDir, composeFile, "my-service", "app")
	docker.containers = []dockerx.Container{runningContainer("c1", "svc", repo+":1.2.2", labels)}

	d.Process(context.Background(), testJob())

	if len(runner.commands) != 1 {
		t.Fatalf("commands = %d, want 1 (up must not run after failed pull)", len(runner.commands))
	}
	failed := false
	for _, e := range *entries {
		if e.level == "ERROR" && e.msg == "deployment failed" {
			failed = true
		}
	}
	if !failed {
		t.Fatalf("missing deployment failed log: %+v", *entries)
	}
}

func TestDeployRejectsMissingVersionVariable(t *testing.T) {
	captureLogs(t)
	d, _, projectDir, composeFile := newTestDeployer(t, goodCompose, &fakeDocker{})
	err := d.Deploy(context.Background(), Target{
		ContainerName:  "svc",
		ComposeProject: "my-service",
		ComposeService: "app",
		ComposeDir:     projectDir,
		ComposeFile:    composeFile,
	}, "1.2.3")
	if err == nil {
		t.Fatal("expected internal error for missing version variable")
	}
}

func TestDeployRejectsInvalidVersion(t *testing.T) {
	captureLogs(t)
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, &fakeDocker{})
	err := d.Deploy(context.Background(), Target{
		ContainerName:   "svc",
		ComposeProject:  "my-service",
		ComposeService:  "app",
		ComposeDir:      projectDir,
		ComposeFile:     composeFile,
		VersionVariable: "MY_SERVICE_VERSION",
	}, "bad version!")
	if err == nil {
		t.Fatal("expected validation error")
	}
	if len(runner.commands) != 0 {
		t.Fatal("no commands expected for invalid version")
	}
}

func TestListContainersErrorLogged(t *testing.T) {
	entries := captureLogs(t)
	docker := &fakeDocker{listErr: fmt.Errorf("socket unavailable")}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)

	d.Process(context.Background(), testJob())

	if len(runner.commands) != 0 {
		t.Fatal("no deployment expected")
	}
	found := false
	for _, e := range *entries {
		if e.level == "ERROR" && e.msg == "failed to list Docker containers" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing list error log")
	}
}
