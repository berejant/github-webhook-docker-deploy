# AGENTS.md

## Project Name

The project name is:

```text
github-webhook-docker-deploy
```

Do not use `CartDeploy`, `Cartgaroo`, or any application-specific name as the controller project name. `Cartgaroo` may appear only as an example application and as the existing example version variable `CARTGAROO_VERSION`.

## Purpose

`github-webhook-docker-deploy` is a Go-based deployment controller for a NAS that runs Docker Compose projects.

The controller exposes one webhook endpoint for multiple GitHub repositories. When a GitHub project publishes a Docker image to GitHub Container Registry, the controller receives the webhook, finds the matching Docker container on the NAS by image repository, discovers its Docker Compose project, detects the image version environment variable from the Compose YAML, and updates only the matching service.

The system is designed for several independently deployed GitHub projects stored in different Docker Compose folders on one NAS.

```text
Many GitHub repositories
        |
        | GitHub package webhook
        v
One HTTPS endpoint on the NAS
        |
        v
github-webhook-docker-deploy
        |
        +--> list Docker containers
        +--> match webhook image repository
        +--> discover Compose metadata
        +--> locate Compose YAML
        +--> detect version variable
        +--> pull the published image
        +--> recreate only the matching Compose service
```

## Main Requirements

The controller must:

- Provide one webhook endpoint for all supported GitHub projects.
- Handle GitHub `ping` events.
- Handle GitHub package publication events for container images.
- Verify `X-Hub-Signature-256` before trusting payloads, against any of the configured webhook secrets (one secret per source repository is supported).
- Match webhook packages to containers by normalized image repository.
- List running and stopped Docker containers.
- Support multiple Docker Compose projects and directories.
- Discover Compose metadata from Docker labels.
- Read the Compose YAML rather than requiring a global project configuration.
- Automatically detect the environment variable used for the image version.
- Set that detected variable to the version from the webhook.
- Pull and update only the matching Compose service.
- Skip safely when required information is missing.
- Emit clear informational logs for every skip reason.
- Explicitly report when a matching container is found but its Compose YAML is unavailable, such as when the project directory is not mounted into the controller container.
- Serialize deployments and deduplicate GitHub deliveries.
- Avoid requiring a global `TARGET_CONTAINER_NAME`.

## Container Matching

The controller should not identify targets by a manually configured container name. It should compare the GitHub package identity to the Docker container image repository.

Example:

```text
GitHub package:  ghcr.io/example-org/my-service
Container image: ghcr.io/example-org/my-service:1.2.3
```

The normalized repository is:

```text
ghcr.io/example-org/my-service
```

The comparison should include the registry and owner whenever available. A package name alone is not sufficient because multiple GitHub owners may publish packages with the same name.

A matching container may have any Docker name:

```text
my-service
production-api
project-web-1
```

The container name is not the primary identity. The image repository is.

Stopped-container policy: a matched container that is not running is logged and skipped with `reason=container_not_running`. Deploying to stopped containers is not supported. Listing includes stopped containers only so that this case is observable rather than silent.

## Docker Container Discovery

List all containers, including stopped containers:

```bash
docker ps -a
```

Using the Go Docker SDK:

```go
containers, err := cli.ContainerList(ctx, container.ListOptions{
    All: true,
})
```

For each container:

1. Read the configured image.
2. Normalize the image to a repository identity.
3. Compare it to the webhook package identity.
4. Inspect matching containers for Compose labels.

Docker inspection exposes low-level container configuration, including `.Config.Image`. Docker can inspect objects by name or ID.

Example:

```bash
docker inspect --format '{{.Name}} {{.Config.Image}}' <container-id>
```

Go example:

```go
type ContainerMatch struct {
    ID              string
    Name            string
    Image           string
    Repository      string
    ComposeProject  string
    ComposeService  string
    ComposeDir      string
    ComposeFiles    []string
}
```

## Image Repository Parsing

For this image:

```text
ghcr.io/example-org/my-service:1.2.3
```

The repository is:

```text
ghcr.io/example-org/my-service
```

Two different operations are needed and must not be conflated:

1. `NormalizeRepository` — used during discovery and matching. It must accept tagged images, tagless images (implicit `latest`), and digest-pinned images, because containers on the host may use any of these forms.
2. Tag-replaceability — checked later, at the version-detection and deployment stage only.

```go
// NormalizeRepository returns the repository identity used for matching.
// It accepts tagged, tagless (implicit "latest"), and digest-pinned images.
func NormalizeRepository(image string) (string, error) {
    image = strings.TrimSpace(image)
    if image == "" {
        return "", fmt.Errorf("image is empty")
    }

    // Strip a digest suffix.
    if at := strings.Index(image, "@"); at != -1 {
        image = image[:at]
    }

    // Strip a tag: a colon that appears after the last slash.
    lastColon := strings.LastIndex(image, ":")
    lastSlash := strings.LastIndex(image, "/")
    if lastColon > lastSlash {
        image = image[:lastColon]
    }

    if image == "" {
        return "", fmt.Errorf("image repository is empty")
    }

    return image, nil
}
```

Digest-pinned and tagless container images must still match by repository. They are skipped later, at the version-detection stage, with an explicit reason (`no_version_variable` or `image_not_tag_replaceable`) — never with a parse error during discovery.

Validate all identities from the webhook before matching:

- Registry.
- GitHub owner.
- Repository/package.
- Package type.
- Package action.
- Allowed tag format.

If multiple containers match the same repository, do not silently select one. Log an ambiguity and skip unless an explicit environment or project policy resolves the match.

## Compose Metadata Discovery

Docker Compose containers provide labels such as:

```text
com.docker.compose.project
com.docker.compose.service
com.docker.compose.project.working_dir
com.docker.compose.project.config_files
```

Use these labels to discover the Compose project and its location. Current Compose implementations expose project working-directory and configuration-file metadata through Compose labels.

Example:

```go
labels := info.Config.Labels

projectName := labels["com.docker.compose.project"]
serviceName := labels["com.docker.compose.service"]
workingDir := labels["com.docker.compose.project.working_dir"]
configFiles := labels["com.docker.compose.project.config_files"]
```

The controller must validate all discovered paths:

- The path must be under an allowlisted root, such as `/projects`.
- The Compose file must exist and be readable.
- The path must not escape the allowed root.
- The service must exist in the Compose configuration.
- The controller must not blindly execute paths from untrusted payload data.

Docker Compose supports selecting a project name and Compose files explicitly. The project directory also affects relative path resolution, so the controller must preserve the discovered project directory when invoking Compose.

## Compose YAML Availability

A critical observable case is:

```text
A matching container was found by image repository,
but the controller cannot access its Docker Compose YAML.
```

Possible causes:

- The Compose project directory is not mounted into the controller container.
- The file was deleted or moved.
- The Compose labels are missing.
- The host path differs from the controller-visible path.
- The file is unreadable.
- The path is outside the allowed root.
- The container was not created by Compose.

This must not be reported only as a generic deployment failure. It must produce a clear informational message and skip that target.

Required message pattern:

```text
INFO matched container by image repository but Docker Compose YAML is unavailable; skipping deployment
```

Recommended structured fields:

```text
container_id
container_name
matched_image
matched_repository
webhook_repository
compose_project
compose_service
compose_working_dir
compose_config_files
expected_compose_file
reason
hint
```

Example:

```json
{
  "level": "INFO",
  "msg": "matched container by image repository but Docker Compose YAML is unavailable; skipping deployment",
  "container_name": "my-service",
  "matched_image": "ghcr.io/example-org/my-service:1.2.2",
  "matched_repository": "ghcr.io/example-org/my-service",
  "webhook_repository": "ghcr.io/example-org/my-service",
  "compose_project": "my-service",
  "compose_service": "app",
  "compose_working_dir": "/opt/my-service",
  "compose_config_files": "/opt/my-service/compose.yaml",
  "expected_compose_file": "/opt/my-service/compose.yaml",
  "reason": "compose_file_not_mounted",
  "hint": "mount the Compose project directory into github-webhook-docker-deploy"
}
```

Go helper. The hint must correspond to the reason — do not hardcode one hint for every case:

```go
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

func composeUnavailable(
    match ContainerMatch,
    reason string,
    err error,
) error {
    fields := []any{
        "container_id", match.ID,
        "container_name", match.Name,
        "matched_image", match.Image,
        "matched_repository", match.Repository,
        "compose_project", match.ComposeProject,
        "compose_service", match.ComposeService,
        "compose_dir", match.ComposeDir,
        "compose_files", match.ComposeFiles,
        "reason", reason,
        "hint", composeUnavailableHints[reason],
    }

    if err != nil {
        fields = append(fields, "error", err)
    }

    slog.Info(
        "matched container by image repository but Docker Compose YAML is unavailable; skipping deployment",
        fields...,
    )

    return nil
}
```

Use distinct reasons:

```text
compose_labels_missing
compose_config_path_missing
compose_file_not_mounted
compose_file_not_found
compose_file_not_readable
compose_path_outside_allowed_root
compose_service_missing
compose_file_parse_failed
```

## Controller Mounts

The controller container must mount the Compose projects it may manage:

The Compose labels contain host paths. The simplest and recommended arrangement is to mount each project at the same absolute path inside the controller, so label paths are valid as-is:

```yaml
services:
  github-webhook-docker-deploy:
    image: ghcr.io/example-org/github-webhook-docker-deploy:1.0.0
    restart: unless-stopped
    environment:
      HTTP_ADDR: ":8080"
      GITHUB_WEBHOOK_SECRETS: ${GITHUB_WEBHOOK_SECRETS:?GITHUB_WEBHOOK_SECRETS is required}
      ALLOWED_PROJECT_ROOT: /opt
      DEPLOY_TIMEOUT: 10m
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - /opt/my-service:/opt/my-service
      - /opt/another-service:/opt/another-service
    ports:
      - "127.0.0.1:8080:8080"
```

```text
Host:       /opt/my-service
Controller: /opt/my-service
ALLOWED_PROJECT_ROOT=/opt
```

If paths are intentionally mapped differently, configure explicit path mappings via the `PATH_MAPPINGS` environment variable (comma-separated `host_prefix=controller_prefix` pairs). Never guess them:

```text
PATH_MAPPINGS=/opt=/projects
```

With that mapping, the mounts become `- /opt/my-service:/projects/my-service` and `ALLOWED_PROJECT_ROOT=/projects`. The allowed-root check is applied to the path after mapping.

If a safe path cannot be resolved, log the explicit Compose YAML unavailable message and skip.

## Automatic Version Variable Detection

The controller must detect the image version environment variable from the raw Compose `image:` expression.

Example:

```yaml
services:
  app:
    image: ghcr.io/example-org/my-service:${MY_SERVICE_VERSION:?MY_SERVICE_VERSION is required}
```

The detected variable is:

```text
MY_SERVICE_VERSION
```

The controller must not require a global version-variable name.

Supported forms:

```text
${MY_SERVICE_VERSION}
$MY_SERVICE_VERSION
${MY_SERVICE_VERSION:?required}
${MY_SERVICE_VERSION:-latest}
```

Compose supports Bash-like interpolation in Compose files.

Variable detector. The repository/tag split must be brace-aware: `strings.LastIndex(image, ":")` alone is wrong, because `${VAR:?required}` and `${VAR:-latest}` contain colons inside the interpolation expression. The detector must also detect multiple variables in the tag and report ambiguity instead of silently picking the first one:

```go
var variablePattern = regexp.MustCompile(
    `(?:\$\{([A-Za-z_][A-Za-z0-9_]*)(?::?[-+?][^}]*)?\}|\$([A-Za-z_][A-Za-z0-9_]*))`,
)

// tagSplitIndex returns the index of the colon separating repository and
// tag, ignoring colons inside ${...} interpolation expressions.
// It returns -1 when the expression has no tag.
func tagSplitIndex(imageExpression string) int {
    depth := 0
    split := -1

    for i := 0; i < len(imageExpression); i++ {
        switch {
        case imageExpression[i] == '$' &&
            i+1 < len(imageExpression) &&
            imageExpression[i+1] == '{':
            depth++
            i++
        case imageExpression[i] == '}' && depth > 0:
            depth--
        case imageExpression[i] == ':' && depth == 0:
            split = i
        case imageExpression[i] == '/' && depth == 0:
            // A later slash means the earlier colon was a registry port.
            split = -1
        }
    }

    return split
}

var (
    ErrNoTag             = errors.New("image expression has no tag")
    ErrNoVersionVariable = errors.New("no version variable in tag")
    ErrAmbiguousVariable = errors.New("multiple variables in tag are ambiguous")
)

func DetectVersionVariable(imageExpression string) (string, error) {
    split := tagSplitIndex(imageExpression)
    if split == -1 {
        return "", ErrNoTag
    }

    tagExpression := imageExpression[split+1:]
    matches := variablePattern.FindAllStringSubmatch(tagExpression, -1)

    switch len(matches) {
    case 0:
        return "", ErrNoVersionVariable
    case 1:
        if matches[0][1] != "" {
            return matches[0][1], nil
        }
        return matches[0][2], nil
    default:
        return "", ErrAmbiguousVariable
    }
}
```

Detect variables only from the tag portion. Do not accidentally select a variable used in the registry or repository path. `ErrNoTag` and `ErrNoVersionVariable` map to `reason=no_version_variable`; `ErrAmbiguousVariable` maps to `reason=ambiguous_version_variable`. Both are logged and skipped.

If no usable variable is found, log and skip:

```text
INFO matched container but no image version environment variable was found; skipping deployment
```

Include:

```text
container_name
matched_image
compose_project
compose_service
compose_file
image_expression
reason=no_version_variable
hint=use an image tag expression such as ${MY_SERVICE_VERSION}
```

Examples:

```text
image: ghcr.io/example-org/my-service:${MY_SERVICE_VERSION}
=> deploy using MY_SERVICE_VERSION

image: ghcr.io/example-org/my-service:$VERSION
=> deploy using VERSION

image: ghcr.io/example-org/my-service:latest
=> log and skip

image: ghcr.io/example-org/my-service:${MAJOR}.${MINOR}
=> log ambiguity and skip unless explicitly supported
```

## Compose YAML Parsing

Use a YAML parser:

```bash
go get gopkg.in/yaml.v3
```

Minimal model:

```go
type ComposeFile struct {
    Services map[string]ComposeService `yaml:"services"`
}

type ComposeService struct {
    Image string `yaml:"image"`
}
```

Parser:

```go
func LoadComposeFile(path string) (ComposeFile, error) {
    data, err := os.ReadFile(path)
    if err != nil {
        return ComposeFile{}, fmt.Errorf("read Compose YAML %q: %w", path, err)
    }

    var file ComposeFile
    if err := yaml.Unmarshal(data, &file); err != nil {
        return ComposeFile{}, fmt.Errorf("parse Compose YAML %q: %w", path, err)
    }

    return file, nil
}
```

If multiple Compose files are configured, preserve their order from `com.docker.compose.project.config_files`. The implementation must either merge them correctly or log and skip:

```text
INFO matched container but Compose configuration requires multiple files not currently supported; skipping deployment
reason=multiple_compose_files_unsupported
```

## Deployment Commands

After finding a matching container, reading the Compose YAML, finding the service, and detecting the version variable, invoke:

```text
docker compose -p <project> -f <compose-file> pull <service>
docker compose -p <project> -f <compose-file> up -d --no-deps <service>
```

The version is passed using the automatically detected variable:

```text
<detected-variable>=<validated-webhook-version>
```

Example:

```text
MY_SERVICE_VERSION=1.2.3
```

Go deployment example:

```go
func Deploy(
    ctx context.Context,
    target Target,
    version string,
) error {
    if err := ValidateVersion(version); err != nil {
        return err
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

    if err := RunDocker(ctx, target.ComposeDir, env, pullArgs); err != nil {
        return fmt.Errorf("pull Compose service: %w", err)
    }

    upArgs := []string{
        "compose",
        "-p", target.ComposeProject,
        "-f", target.ComposeFile,
        "up", "-d", "--no-deps",
        target.ComposeService,
    }

    if err := RunDocker(ctx, target.ComposeDir, env, upArgs); err != nil {
        return fmt.Errorf("update Compose service: %w", err)
    }

    return nil
}
```

Use `exec.CommandContext` with an argument array. Never invoke `sh -c` with webhook-derived values.

Do not run `docker compose down` for a normal single-service image update. Do not remove volumes.

## Skip Semantics and Observability

Skipping a target is a normal, observable result and must not fail all processing.

Every skip log should contain:

```text
level=INFO
reason
container name
container image
matched repository
Compose project/service if available
Compose file if available
operator hint
```

Required cases:

### No matching image

```text
DEBUG no container matched webhook image repository
```

### Matching image but no Compose metadata

```text
INFO matched container by image repository but Compose metadata is unavailable; skipping deployment
reason=compose_labels_missing
hint=container must be created by Docker Compose or expose supported Compose metadata
```

### Matching image but Compose YAML unavailable

```text
INFO matched container by image repository but Docker Compose YAML is unavailable; skipping deployment
reason=compose_file_not_mounted
hint=mount the Compose project directory into github-webhook-docker-deploy
```

Use `compose_file_not_mounted` when the project directory is absent inside the controller container, and `compose_file_not_found` when the directory is visible but the file itself is missing.

### Matching image but container not running

```text
INFO matched container by image repository but container is not running; skipping deployment
reason=container_not_running
hint=start the container or remove it if it is obsolete
```

### Matching image but service missing

```text
INFO matched container by image repository but Compose service is missing from YAML; skipping deployment
reason=compose_service_missing
```

### Matching image but no version variable

```text
INFO matched container but no image version environment variable was found; skipping deployment
reason=no_version_variable
hint=use an image tag expression such as ${MY_SERVICE_VERSION}
```

### Multiple matches

```text
INFO multiple containers matched webhook image repository; skipping deployment
reason=ambiguous_container_match
```

### Ambiguous version variable

```text
INFO image tag expression contains multiple variables; skipping deployment
reason=ambiguous_version_variable
```

### Superseded queued version

```text
INFO queued deployment superseded by a newer delivery for the same target; skipping deployment
reason=superseded_by_newer_delivery
```

### Invalid tag

```text
INFO package webhook tag failed validation; skipping deployment
reason=invalid_version
```

Never silently skip a matching container.

## GitHub Webhook Handling

### Headers

Inspect:

- `X-GitHub-Event`.
- `X-GitHub-Delivery`.
- `X-Hub-Signature-256`.
- `Content-Type`.

### Secrets

Each GitHub repository webhook has its own secret. The controller supports multiple secrets via `GITHUB_WEBHOOK_SECRETS` (comma-separated). Verification succeeds when the signature matches under any configured secret.

Rules:

- The secret must never be selected from webhook payload content before verification. Payload fields are untrusted until a signature matches, so the controller tries every configured secret instead of trusting a repository name to pick one.
- Chosen configuration for this deployment: one shared secret across all repository webhooks. Configure a single value in `GITHUB_WEBHOOK_SECRETS` and use the same value in every repository's webhook settings. The list form remains supported for future rotation (old and new secret can be configured simultaneously during a rotation window).
- An organization-level webhook (one webhook covering all repositories in the org) also needs only one secret.
- Empty secrets are ignored. If no non-empty secret is configured, all requests are rejected.

Read the raw body before JSON decoding. Verify HMAC-SHA256 with constant-time comparison:

```go
func VerifySignature(body []byte, signature string, secrets []string) bool {
    const prefix = "sha256="

    if len(signature) <= len(prefix) ||
        signature[:len(prefix)] != prefix {
        return false
    }

    expected, err := hex.DecodeString(signature[len(prefix):])
    if err != nil {
        return false
    }

    for _, secret := range secrets {
        if secret == "" {
            continue
        }

        mac := hmac.New(sha256.New, []byte(secret))
        _, _ = mac.Write(body)

        if hmac.Equal(expected, mac.Sum(nil)) {
            return true
        }
    }

    return false
}
```

### Ping

For `X-GitHub-Event: ping`:

- Verify the signature.
- Log safe metadata such as delivery ID.
- Return HTTP `200 OK` promptly.
- Do not inspect Docker.
- Do not parse package data.
- Do not pull an image.
- Do not run Compose.
- Do not queue deployment work.

Response:

```json
{
  "ok": true,
  "event": "ping"
}
```

### Package publication

The controller serves multiple GitHub projects and does not require per-project configuration of expected package names. Accept a package publication only when all of the following hold:

```text
event = package
action = published
package_type = container
registry = allowlisted registry (ghcr.io)
owner = allowlisted GitHub owner (ALLOWED_GITHUB_OWNERS)
tag = allowed tag format
```

The deployment target is then discovered by matching the webhook package repository against container image repositories on the host, not against a configured package list.

Select a tag according to a deterministic policy. Prefer immutable semantic-version or commit tags. Do not deploy `latest` unless explicitly allowed.

### Fast response

Do not keep the webhook HTTP request open while pulling images or recreating containers.

Recommended flow:

```text
validate request -> enqueue work -> return HTTP 202
worker -> discover -> detect -> pull -> update
```

## Idempotency and Concurrency

Use `X-GitHub-Delivery` as the idempotency key.

Requirements:

- Deduplicate repeated deliveries.
- Serialize deployments per target.
- Use a bounded queue.
- Coalesce per target: when a newer delivery for the same target is accepted while an older one is still queued, the older one is skipped with `reason=superseded_by_newer_delivery`. Ordering is by receipt time of the delivery, not by comparing version strings.
- Record deployment start, success, skip, and failure.
- Prevent concurrent Compose operations for the same project.

A mutex is acceptable for a single controller process:

```go
var deploymentMu sync.Mutex
```

Multiple controller replicas require a distributed lock or single active instance.

## Environment Variables

Global controller variables:

```text
HTTP_ADDR=:8080
GITHUB_WEBHOOK_SECRETS=<secret-1>,<secret-2>   # one or more; one shared secret is fine
ALLOWED_GITHUB_OWNERS=example-org              # comma-separated allowlist
ALLOWED_PROJECT_ROOT=/opt
PATH_MAPPINGS=                                 # optional, host_prefix=controller_prefix pairs
DEPLOY_TIMEOUT=10m
```

There is no required global:

```text
TARGET_CONTAINER_NAME
```

There is no required global image version-variable name. The controller detects the variable from each service's Compose `image:` expression.

The example application variable may be:

```yaml
image: ghcr.io/example-org/cartgaroo:${CARTGAROO_VERSION:?CARTGAROO_VERSION is required}
```

The controller detects `CARTGAROO_VERSION` automatically. `CARTGAROO_VERSION` is only an example and must not be treated as a project-wide requirement.

## Security

The Docker socket grants highly privileged access to the NAS Docker host. Treat `github-webhook-docker-deploy` as a privileged deployment component.

Required controls:

- Verify webhook HMAC signatures against the configured secrets; never select a secret based on unverified payload content.
- Use HTTPS.
- Keep webhook secrets outside source control.
- Validate GitHub owner, repository, package, action, registry, and tag.
- Restrict Compose paths to an allowlisted root.
- Never use shell interpolation with webhook values.
- Use `exec.CommandContext` argument arrays.
- Limit request body size.
- Set deployment timeouts.
- Avoid logging secrets and full webhook payloads.
- Use a dedicated GHCR read-only credential where needed.
- Consider a Docker socket proxy.
- Put the endpoint behind a reverse proxy or firewall.
- Run with the least privileges compatible with Docker socket access.

## Health Endpoints

Recommended endpoints:

```text
GET /healthz
GET /readyz
GET /version
```

`/healthz` checks process liveness. `/readyz` may check configuration, Docker socket access, and allowed project roots. Health checks must not pull images or deploy services.

## Testing Checklist

### Webhook tests

- Valid ping returns `200`.
- Ping does not inspect Docker.
- Invalid signature returns `401`.
- A signature valid under any one of the configured secrets is accepted.
- A signature valid under none of the configured secrets is rejected.
- Valid package publication from an allowlisted owner is accepted.
- Package from a non-allowlisted owner or registry is ignored.
- Invalid tag is skipped.
- Duplicate delivery is deduplicated.
- An older queued delivery for the same target is superseded by a newer one.

### Container matching tests

- Matching image repository finds the target.
- Nonmatching image repositories are ignored.
- Tagless container images (implicit `latest`) match by repository.
- Digest-pinned container images match by repository and are skipped at version detection, not rejected during discovery.
- Stopped matching containers are skipped with `container_not_running`.
- Multiple matching containers produce an ambiguity log.
- Container names are not required for normal discovery.

### Compose availability tests

- Mounted project directory works.
- Missing project mount produces the explicit Compose YAML unavailable message with `compose_file_not_mounted`.
- Missing file produces `compose_file_not_found`.
- Unreadable file produces `compose_file_not_readable`.
- Path outside the allowed root produces `compose_path_outside_allowed_root`.
- Missing labels produce `compose_labels_missing`.
- Missing service produces `compose_service_missing`.
- Invalid YAML produces `compose_file_parse_failed`.

### Version detection tests

- `${CARTGAROO_VERSION}` detects correctly.
- `$VERSION` detects correctly.
- Required-variable syntax `${VAR:?msg}` detects correctly despite the colon inside the braces.
- Default-value syntax `${VAR:-latest}` detects correctly despite the colon inside the braces.
- Static `latest` is skipped.
- Multiple tag variables return `ErrAmbiguousVariable` and are skipped with `ambiguous_version_variable`.
- Variables in repository paths are not selected as version variables.
- A registry port (`registry:5000/svc:${VAR}`) does not confuse the tag split.

### Deployment tests

Mock Docker execution and verify:

```text
docker compose -p <project> -f <file> pull <service>
docker compose -p <project> -f <file> up -d --no-deps <service>
```

Verify that the detected variable is passed:

```text
<detected-variable>=<validated-version>
```

Test image-pull failures, Compose failures, timeouts, concurrent events, duplicate events, and rollback.

## Manual Operations

List all containers:

```bash
docker ps -a
```

Inspect an image:

```bash
docker inspect --format '{{.Config.Image}}' <container-name-or-id>
```

Inspect Compose labels:

```bash
docker inspect <container-name-or-id> \
  --format '{{json .Config.Labels}}'
```

Test Compose-file visibility from the controller container:

```bash
test -r /path/to/compose.yaml && echo available || echo unavailable
```

Render a project:

```bash
docker compose \
  -p <project> \
  -f <compose-file> \
  config
```

Update a service manually:

```bash
<DETECTED_VERSION_VARIABLE>=1.2.3 docker compose \
  -p <project> \
  -f <compose-file> \
  pull <service>

<DETECTED_VERSION_VARIABLE>=1.2.3 docker compose \
  -p <project> \
  -f <compose-file> \
  up -d --no-deps <service>
```

Do not run `docker compose down` for a normal single-service image update.

## Implementation Rules

- The official project name is `github-webhook-docker-deploy`.
- Do not use `CartDeploy` as the project name.
- Do not use `Cartgaroo` as the project name.
- `Cartgaroo` and `CARTGAROO_VERSION` may remain only as examples.
- Use one webhook endpoint for all supported GitHub projects.
- Support multiple webhook secrets (`GITHUB_WEBHOOK_SECRETS`); accept a request when its signature is valid under any configured secret.
- Validate webhook owner and registry against allowlists; do not configure expected package names per project.
- Match containers by normalized image repository.
- Do not require `TARGET_CONTAINER_NAME`.
- Discover Compose metadata from Docker labels.
- Read raw Compose YAML to detect the image version variable, using a brace-aware repository/tag split.
- Automatically pass the detected variable to Compose.
- If Compose YAML is not available, log the explicit informational message and skip.
- If no version variable is available, log the explicit informational message and skip.
- Never silently skip a matched container.
- Never guess missing paths, variables, repositories, or project identity.
- Every skip reason string used in code, logs, and tests must come from the canonical reason list in this document.
- Use Docker Compose for service replacement.
- Preserve volumes and project configuration.
- Do not run `docker compose down` during normal deployment.
- Keep deployments serialized and idempotent.
- Update this document when webhook payload assumptions, image matching, Compose discovery, path mappings, or observability behavior change.
