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

### Private registries

`docker compose pull` resolves credentials in the CLI, not the daemon: the
CLI reads `$DOCKER_CONFIG/config.json` (default `$HOME/.docker/config.json`)
and passes the auth to the Engine. The controller shells out to `docker`
inside its own container, so a `docker login` on the host does nothing for
it — the credentials have to be visible in the controller. Public packages
need none of this.

Rather than mounting the host's `~/.docker`, create a config directory used
only by the controller. On the host:

```bash
mkdir -p /volume1/docker/ghwd/docker-config
DOCKER_CONFIG=/volume1/docker/ghwd/docker-config \
  docker login ghcr.io -u <github-user> --password-stdin <<< '<token>'
chmod 600 /volume1/docker/ghwd/docker-config/config.json
```

Use a token scoped to `read:packages` only, then mount the directory into
the controller and point `DOCKER_CONFIG` at it:

```yaml
    environment:
      DOCKER_CONFIG: /docker-config
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - /volume1/docker/ghwd/docker-config:/docker-config:ro
```

A dedicated directory avoids three failure modes of reusing the host
config: a `credsStore`/`credHelpers` entry naming a helper binary that does
not exist in the controller image (auth then fails), a `currentContext` key
that sends the CLI somewhere other than the mounted socket, and the stale
inode a single-file bind mount keeps serving after the next host-side
`docker login` rewrites the file. Mount the directory read-only — `pull`
and `up` never write to it.

Every managed project is pulled through this one config, so it must hold
credentials for each private registry the controller deploys from; add
further registries with another `docker login` against the same
`DOCKER_CONFIG` and list them in `ALLOWED_REGISTRIES`.

## Development

```bash
go build ./...
go test ./...
```
