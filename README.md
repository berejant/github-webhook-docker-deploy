# github-webhook-docker-deploy

A Go deployment controller for a NAS running Docker Compose projects. It
exposes one webhook endpoint for multiple GitHub repositories: when a
repository publishes a container image to GitHub Container Registry, the
controller matches the package to a container on the host by image
repository, discovers its Compose project from Docker labels, detects the
image version environment variable from the Compose YAML, and updates only
the matching service.

Full specification: [AGENTS.md](AGENTS.md).

## How a deployment happens

1. GitHub sends a `package`/`registry_package` webhook to `POST /webhook`.
2. The signature is verified (`X-Hub-Signature-256`) against every
   configured secret; owner, registry, package type, action, and tag are
   validated against allowlists.
3. The delivery is deduplicated (`X-GitHub-Delivery`), queued, and the
   request returns `202` immediately. Older queued deliveries for the same
   target are superseded by newer ones.
4. A single worker lists all containers, matches the webhook repository
   against normalized container image repositories, reads the Compose
   labels, locates and parses the Compose YAML, detects the version
   variable from the `image:` tag expression, then runs:

   ```
   docker compose -p <project> -f <file> pull <service>
   docker compose -p <project> -f <file> up -d --no-deps <service>
   ```

   with `<detected-variable>=<published-tag>` in the environment.

Anything that prevents a deployment (stopped container, missing Compose
mount, no version variable, ambiguity, …) is logged as an explicit
INFO-level skip with a canonical `reason` and an operator `hint` — never
silently.

## Configuration

Configuration is read from environment variables (parsed with
[caarlos0/env](https://github.com/caarlos0/env)); a `.env` file in the
working directory is loaded first via
[joho/godotenv](https://github.com/joho/godotenv), with real environment
variables taking precedence.

| Variable | Default | Description |
| --- | --- | --- |
| `HTTP_ADDR` | `:8080` | Listen address. |
| `GITHUB_WEBHOOK_SECRETS` | required | Comma-separated webhook secrets; a signature valid under any one is accepted. One shared secret is fine. |
| `ALLOWED_GITHUB_OWNERS` | required | Comma-separated GitHub owner allowlist. |
| `ALLOWED_REGISTRIES` | `ghcr.io` | Comma-separated registry allowlist. |
| `ALLOWED_PROJECT_ROOT` | required | Absolute root all Compose paths must live under. |
| `PATH_MAPPINGS` | empty | Comma-separated `host_prefix=controller_prefix` pairs when mounts differ from host paths. |
| `DEPLOY_TIMEOUT` | `10m` | Timeout for one deployment. |
| `ALLOW_LATEST_TAG` | `false` | Allow deploying the `latest` tag. |
| `QUEUE_SIZE` | `64` | Bounded deployment queue capacity. |

No `TARGET_CONTAINER_NAME` and no global version-variable name are needed:
targets are matched by image repository and the variable is detected per
service from expressions like
`image: ghcr.io/example-org/cartgaroo:${CARTGAROO_VERSION:?...}`.

## Running

See [compose.example.yaml](compose.example.yaml). Mount the Docker socket
and every managed project directory (at its host path, or configure
`PATH_MAPPINGS`), put the endpoint behind HTTPS, and point each
repository's webhook (package events) at `/webhook`.

On startup the controller verifies Docker access before it starts serving:
it pings the Engine API, lists containers, and runs `docker compose version`.
If any check fails it logs the error and exits with status 1 instead of
accepting webhooks it could never deploy.

Health endpoints: `GET /healthz`, `GET /readyz` (checks Docker socket and
project root), `GET /version`.

## Development

```bash
go build ./...
go test ./...
```
