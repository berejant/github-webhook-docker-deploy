package deployer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github-webhook-docker-deploy/internal/config"
	"github-webhook-docker-deploy/internal/dockerx"
	"github-webhook-docker-deploy/internal/queue"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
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

func findLog(entries []logEntry, level, msg string) *logEntry {
	for i := range entries {
		if entries[i].level == level && entries[i].msg == msg {
			return &entries[i]
		}
	}
	return nil
}

// --- mocks ---

type mockDocker struct {
	mock.Mock
}

func (m *mockDocker) ListContainers(ctx context.Context) ([]dockerx.Container, error) {
	args := m.Called(ctx)
	var containers []dockerx.Container
	if v := args.Get(0); v != nil {
		containers = v.([]dockerx.Container)
	}
	return containers, args.Error(1)
}

func (m *mockDocker) Ping(ctx context.Context) error {
	return m.Called(ctx).Error(0)
}

type mockRunner struct {
	mock.Mock
}

func (m *mockRunner) Run(ctx context.Context, dir string, env []string, args []string) error {
	return m.Called(ctx, dir, env, args).Error(0)
}

// runCall returns the dir, env, and args of the i-th recorded Run call.
func (m *mockRunner) runCall(i int) (string, []string, []string) {
	call := m.Calls[i]
	return call.Arguments.String(1), call.Arguments.Get(2).([]string), call.Arguments.Get(3).([]string)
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
func newTestDeployer(t *testing.T, composeContent string, docker *mockDocker) (*Deployer, *mockRunner, string, string) {
	t.Helper()
	root := t.TempDir()
	projectDir := filepath.Join(root, "my-service")
	require.NoError(t, os.Mkdir(projectDir, 0o755))
	composeFile := filepath.Join(projectDir, "compose.yaml")
	if composeContent != "" {
		require.NoError(t, os.WriteFile(composeFile, []byte(composeContent), 0o644))
	}
	cfg := config.Config{
		AllowedProjectRoot: root,
		DeployTimeout:      time.Minute,
		Secrets:            []string{"s"},
		AllowedOwners:      []string{"example-org"},
		AllowedRegistries:  []string{"ghcr.io"},
	}
	docker.Test(t)
	runner := &mockRunner{}
	runner.Test(t)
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
	docker := &mockDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "project-web-1", repo+":1.2.2",
			composeLabels(projectDir, composeFile, "my-service", "app")),
	}, nil)
	runner.On("Run", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Twice()

	d.Process(context.Background(), testJob())

	runner.AssertExpectations(t)
	require.Len(t, runner.Calls, 2)

	wantPull := []string{"compose", "-p", "my-service", "-f", composeFile, "pull", "app"}
	wantUp := []string{"compose", "-p", "my-service", "-f", composeFile, "up", "-d", "--no-deps", "app"}
	_, _, pullArgs := runner.runCall(0)
	_, _, upArgs := runner.runCall(1)
	assert.Equal(t, wantPull, pullArgs)
	assert.Equal(t, wantUp, upArgs)
	for i := range runner.Calls {
		dir, env, _ := runner.runCall(i)
		assert.Contains(t, env, "MY_SERVICE_VERSION=1.2.3", "command %d", i)
		assert.Equal(t, projectDir, dir, "command %d", i)
	}

	assert.NotNil(t, findLog(*entries, "INFO", "deployment succeeded"), "missing deployment succeeded log")
}

func TestNoMatchingContainer(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "other", "ghcr.io/example-org/other-service:1.0.0", nil),
	}, nil)

	d.Process(context.Background(), testJob())

	require.Empty(t, runner.Calls, "no deployment expected")
	assert.NotNil(t, findLog(*entries, "DEBUG", "no container matched webhook image repository"), "missing debug no-match log")
}

func TestTaglessAndDigestPinnedContainersMatchByRepository(t *testing.T) {
	for _, image := range []string{repo, repo + "@sha256:" + strings.Repeat("a", 64)} {
		t.Run(image, func(t *testing.T) {
			entries := captureLogs(t)
			docker := &mockDocker{}
			d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
			docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
				runningContainer("c1", "svc", image,
					composeLabels(projectDir, composeFile, "my-service", "app")),
			}, nil)
			runner.On("Run", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Twice()

			d.Process(context.Background(), testJob())

			// Matched during discovery (not rejected with a parse error) and
			// deployed, since the Compose expression itself is replaceable.
			runner.AssertExpectations(t)
			require.Len(t, runner.Calls, 2, "logs: %+v", *entries)
		})
	}
}

func TestMultipleMatchesAmbiguous(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "one", repo+":1.0.0", nil),
		runningContainer("c2", "two", repo+":1.0.1", nil),
	}, nil)

	d.Process(context.Background(), testJob())

	require.Empty(t, runner.Calls, "no deployment expected")
	require.NotNil(t, findSkip(*entries, "ambiguous_container_match"), "missing ambiguous_container_match skip: %+v", *entries)
}

func TestStoppedContainerSkipped(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{{
		ID: "c1", Name: "svc", Image: repo + ":1.2.2", State: "exited",
		Labels: composeLabels(projectDir, composeFile, "my-service", "app"),
	}}, nil)

	d.Process(context.Background(), testJob())

	require.Empty(t, runner.Calls, "no deployment expected")
	entry := findSkip(*entries, "container_not_running")
	require.NotNil(t, entry, "missing container_not_running skip: %+v", *entries)
	assert.Equal(t, "INFO", entry.level)
}

func composeSkipTest(t *testing.T, d *Deployer, runner *mockRunner, entries *[]logEntry, wantReason, wantMsg string) {
	t.Helper()
	d.Process(context.Background(), testJob())
	require.Empty(t, runner.Calls, "no deployment expected")
	entry := findSkip(*entries, wantReason)
	require.NotNil(t, entry, "missing %s skip: %+v", wantReason, *entries)
	assert.Equal(t, wantMsg, entry.msg)
	if wantHint, ok := composeUnavailableHints[wantReason]; ok {
		assert.Equal(t, wantHint, entry.fields["hint"])
	}
}

const yamlUnavailableMsg = "matched container by image repository but Docker Compose YAML is unavailable; skipping deployment"

func TestComposeLabelsMissing(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", nil),
	}, nil)
	composeSkipTest(t, d, runner, entries, "compose_labels_missing",
		"matched container by image repository but Compose metadata is unavailable; skipping deployment")
}

func TestComposeConfigPathMissing(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, projectDir, _ := newTestDeployer(t, goodCompose, docker)
	labels := composeLabels(projectDir, "", "my-service", "app")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)
	composeSkipTest(t, d, runner, entries, "compose_config_path_missing", yamlUnavailableMsg)
}

func TestComposeFileNotMounted(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)
	// Directory under the allowed root that was never created: the project
	// mount is missing inside the controller.
	missingDir := filepath.Join(d.cfg.AllowedProjectRoot, "not-mounted")
	labels := composeLabels(missingDir, filepath.Join(missingDir, "compose.yaml"), "my-service", "app")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)
	composeSkipTest(t, d, runner, entries, "compose_file_not_mounted", yamlUnavailableMsg)
}

func TestComposeFileNotFound(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, projectDir, _ := newTestDeployer(t, "", docker) // dir exists, file does not
	labels := composeLabels(projectDir, filepath.Join(projectDir, "compose.yaml"), "my-service", "app")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)
	composeSkipTest(t, d, runner, entries, "compose_file_not_found", yamlUnavailableMsg)
}

func TestComposeFileNotReadable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("permission checks do not apply to root")
	}
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
	require.NoError(t, os.Chmod(composeFile, 0o000))
	labels := composeLabels(projectDir, composeFile, "my-service", "app")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)
	composeSkipTest(t, d, runner, entries, "compose_file_not_readable", yamlUnavailableMsg)
}

func TestComposePathOutsideAllowedRoot(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "compose.yaml")
	require.NoError(t, os.WriteFile(outsideFile, []byte(goodCompose), 0o644))
	labels := composeLabels(outside, outsideFile, "my-service", "app")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)
	composeSkipTest(t, d, runner, entries, "compose_path_outside_allowed_root", yamlUnavailableMsg)
}

func TestComposePathTraversalOutsideRoot(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, projectDir, _ := newTestDeployer(t, goodCompose, docker)
	sneaky := filepath.Join(projectDir, "..", "..", "etc", "compose.yaml")
	labels := composeLabels(projectDir, sneaky, "my-service", "app")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)
	composeSkipTest(t, d, runner, entries, "compose_path_outside_allowed_root", yamlUnavailableMsg)
}

func TestComposeFileParseFailed(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, "services: [broken", docker)
	labels := composeLabels(projectDir, composeFile, "my-service", "app")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)
	composeSkipTest(t, d, runner, entries, "compose_file_parse_failed", yamlUnavailableMsg)
}

func TestComposeServiceMissing(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
	labels := composeLabels(projectDir, composeFile, "my-service", "no-such-service")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)
	composeSkipTest(t, d, runner, entries, "compose_service_missing",
		"matched container by image repository but Compose service is missing from YAML; skipping deployment")
}

func TestMultipleComposeFilesUnsupported(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
	labels := composeLabels(projectDir, composeFile+","+filepath.Join(projectDir, "override.yaml"), "my-service", "app")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)

	d.Process(context.Background(), testJob())

	require.Empty(t, runner.Calls, "no deployment expected")
	require.NotNil(t, findSkip(*entries, "multiple_compose_files_unsupported"),
		"missing multiple_compose_files_unsupported skip: %+v", *entries)
}

func TestNoVersionVariable(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	content := "services:\n  app:\n    image: ghcr.io/example-org/my-service:latest\n"
	d, runner, projectDir, composeFile := newTestDeployer(t, content, docker)
	labels := composeLabels(projectDir, composeFile, "my-service", "app")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)

	d.Process(context.Background(), testJob())

	require.Empty(t, runner.Calls, "no deployment expected")
	entry := findSkip(*entries, "no_version_variable")
	require.NotNil(t, entry, "missing no_version_variable skip: %+v", *entries)
	assert.Equal(t, "matched container but no image version environment variable was found; skipping deployment", entry.msg)
	assert.Equal(t, "use an image tag expression such as ${MY_SERVICE_VERSION}", entry.fields["hint"])
	assert.Equal(t, "ghcr.io/example-org/my-service:latest", entry.fields["image_expression"])
}

func TestAmbiguousVersionVariable(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	content := "services:\n  app:\n    image: ghcr.io/example-org/my-service:${MAJOR}.${MINOR}\n"
	d, runner, projectDir, composeFile := newTestDeployer(t, content, docker)
	labels := composeLabels(projectDir, composeFile, "my-service", "app")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)

	d.Process(context.Background(), testJob())

	require.Empty(t, runner.Calls, "no deployment expected")
	require.NotNil(t, findSkip(*entries, "ambiguous_version_variable"),
		"missing ambiguous_version_variable skip: %+v", *entries)
}

func TestDigestPinnedComposeImageNotReplaceable(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	content := "services:\n  app:\n    image: ghcr.io/example-org/my-service@sha256:" + strings.Repeat("a", 64) + "\n"
	d, runner, projectDir, composeFile := newTestDeployer(t, content, docker)
	labels := composeLabels(projectDir, composeFile, "my-service", "app")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)

	d.Process(context.Background(), testJob())

	require.Empty(t, runner.Calls, "no deployment expected")
	require.NotNil(t, findSkip(*entries, "image_not_tag_replaceable"),
		"missing image_not_tag_replaceable skip: %+v", *entries)
}

func TestPathMappingApplied(t *testing.T) {
	captureLogs(t)
	docker := &mockDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)

	// Labels carry host paths under /opt; the controller sees them under the
	// temp allowed root via an explicit mapping.
	d.cfg.PathMappings = []config.PathMapping{{
		HostPrefix:       "/opt",
		ControllerPrefix: d.cfg.AllowedProjectRoot,
	}}
	labels := composeLabels("/opt/my-service", "/opt/my-service/compose.yaml", "my-service", "app")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)
	runner.On("Run", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Twice()

	d.Process(context.Background(), testJob())

	runner.AssertExpectations(t)
	require.Len(t, runner.Calls, 2)
	dir, _, pullArgs := runner.runCall(0)
	assert.Equal(t, projectDir, dir)
	assert.Contains(t, pullArgs, composeFile, "pull args missing mapped compose file")
}

func TestPullFailureStopsDeployment(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, docker)
	labels := composeLabels(projectDir, composeFile, "my-service", "app")
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{
		runningContainer("c1", "svc", repo+":1.2.2", labels),
	}, nil)
	runner.On("Run", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(errors.New("simulated docker failure")).Once()

	d.Process(context.Background(), testJob())

	require.Len(t, runner.Calls, 1, "up must not run after failed pull")
	require.NotNil(t, findLog(*entries, "ERROR", "deployment failed"),
		"missing deployment failed log: %+v", *entries)
}

func TestDeployRejectsMissingVersionVariable(t *testing.T) {
	captureLogs(t)
	d, _, projectDir, composeFile := newTestDeployer(t, goodCompose, &mockDocker{})
	err := d.Deploy(context.Background(), Target{
		ContainerName:  "svc",
		ComposeProject: "my-service",
		ComposeService: "app",
		ComposeDir:     projectDir,
		ComposeFile:    composeFile,
	}, "1.2.3")
	require.Error(t, err, "expected internal error for missing version variable")
}

func TestDeployRejectsInvalidVersion(t *testing.T) {
	captureLogs(t)
	d, runner, projectDir, composeFile := newTestDeployer(t, goodCompose, &mockDocker{})
	err := d.Deploy(context.Background(), Target{
		ContainerName:   "svc",
		ComposeProject:  "my-service",
		ComposeService:  "app",
		ComposeDir:      projectDir,
		ComposeFile:     composeFile,
		VersionVariable: "MY_SERVICE_VERSION",
	}, "bad version!")
	require.Error(t, err)
	require.Empty(t, runner.Calls, "no commands expected for invalid version")
}

func TestListContainersErrorLogged(t *testing.T) {
	entries := captureLogs(t)
	docker := &mockDocker{}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)
	docker.On("ListContainers", mock.Anything).Return(nil, fmt.Errorf("socket unavailable"))

	d.Process(context.Background(), testJob())

	require.Empty(t, runner.Calls, "no deployment expected")
	require.NotNil(t, findLog(*entries, "ERROR", "failed to list Docker containers"), "missing list error log")
}

func TestPreflightSucceeds(t *testing.T) {
	captureLogs(t)
	docker := &mockDocker{}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)
	docker.On("Ping", mock.Anything).Return(nil)
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{}, nil)
	runner.On("Run", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()

	require.NoError(t, d.Preflight(context.Background()))

	docker.AssertExpectations(t)
	runner.AssertExpectations(t)
	_, _, args := runner.runCall(0)
	assert.Equal(t, []string{"compose", "version"}, args, "unexpected preflight command")
}

func TestPreflightFailsWhenDockerUnreachable(t *testing.T) {
	captureLogs(t)
	docker := &mockDocker{}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)
	docker.On("Ping", mock.Anything).Return(errors.New("socket unavailable"))

	err := d.Preflight(context.Background())

	require.ErrorContains(t, err, "ping Docker Engine API")
	require.Empty(t, runner.Calls, "no docker CLI call expected after a failed ping")
}

func TestPreflightFailsWhenContainerListingDenied(t *testing.T) {
	captureLogs(t)
	docker := &mockDocker{}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)
	docker.On("Ping", mock.Anything).Return(nil)
	docker.On("ListContainers", mock.Anything).Return(nil, errors.New("permission denied"))

	err := d.Preflight(context.Background())

	require.ErrorContains(t, err, "list Docker containers")
	require.Empty(t, runner.Calls, "no docker CLI call expected after a failed listing")
}

func TestPreflightFailsWhenComposeCLIMissing(t *testing.T) {
	captureLogs(t)
	docker := &mockDocker{}
	d, runner, _, _ := newTestDeployer(t, goodCompose, docker)
	docker.On("Ping", mock.Anything).Return(nil)
	docker.On("ListContainers", mock.Anything).Return([]dockerx.Container{}, nil)
	runner.On("Run", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(errors.New("executable file not found")).Once()

	err := d.Preflight(context.Background())

	require.ErrorContains(t, err, "run docker compose")
}
