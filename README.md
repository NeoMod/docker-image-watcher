# 🐳 Docker Image Watcher

Minimal Docker image update monitor with web UI. Checks running containers against their registry, shows outdated images, and can auto-update.

## Quick Start

```bash
docker run -d \
  --name image-watch \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -p 8099:8080 \
  ghcr.io/redenfire/docker-image-watcher:latest
```

Open [http://localhost:8099](http://localhost:8099).

Or use Docker Compose:

```yaml

services:
  image-watch:
    image: ghcr.io/redenfire/docker-image-watcher:latest
    container_name: image-watch
    restart: unless-stopped
    ports:
      - "8099:8080"
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
    environment:
      - PORT=8080
      - DOCKER_SOCK=/var/run/docker.sock
      # - CHECK_INTERVAL=10m      # default: 10m
      # - CHECK_CONCURRENCY=5     # default: 5
      # - AUTO_COOLDOWN=5m        # default: 5m
      # - AUTH_USER=admin         # uncomment to enable auth
      # - AUTH_PASS=changeme
```

## Features

- Lists running containers grouped by image, with per-container status
- Supports OCI-compatible registries including Docker Hub, GHCR, Quay, and self-hosted registries
- One-click update per container or "Update all" per image group, with live progress bars
- Per-container auto-update via Docker label `image-watch.auto-update`
- Background check every 10 minutes with 5-minute auto-update cooldown
- Safe recreate: the old container is kept (renamed) until the new one starts, and is restored automatically if the update fails
- i18n with EN/IT language toggle
- Optional auth via AUTH_USER/AUTH_PASS with login page and HMAC-signed session cookies
- Supports authenticated Docker pulls via `DOCKER_REGISTRY_AUTH`, using either `username:password` for Docker Hub or a JSON registry map for multiple registries
- Persists last container pull error in UI until a later successful pull clears it
- Excludes own container from listing and blocks self-update
- Single-arch CI build; multi-arch builds supported locally with Docker Buildx

## How It Works

Three Go modules work together:

| Module | Responsibility |
|---|---|
| `main.go` | HTTP server, routes, periodic checks, auto-update state |
| `docker.go` | Docker Engine API client, image pulls, container recreation |
| `registry.go` | Registry manifest lookup and token-based auth |

Check cycle:

```text
main.go:checkAll()
-> main.go:refresh()              // one scan at a time
   -> docker.go:listContainers()
   -> for each image group:
      -> registry.go:getRemoteDigest()
      -> for each container:
         -> docker.go:localRepoDigests(imageID)  // fallback: by tag; one inspect per container
         -> compare digests
   -> refresh ImageGroup list
-> main.go:startAutoUpdates()     // background worker, one container at a time
```

Update cycle:

```text
main.go:updateContainer()
-> docker.go:pullImageStream()
-> docker.go:recreateContainer()   // rename old -> stop -> create -> start -> remove old
-> main.go:refresh()               // rescan only; does not start other auto-updates
```

## API

| Endpoint | Purpose |
|---|---|
| `GET /api/images` | List tracked running containers grouped by image |
| `POST /api/images/{id}/update` | Trigger async pull + recreate for one container |
| `POST /api/images/{id}/auto-update` | Toggle per-container auto-update |
| `GET /api/images/{id}/progress` | Read pull/update progress |
| `POST /api/groups/update` | Trigger async pull + recreate for all containers of an image |
| `POST /api/prune` | Remove dangling images, then rescan |
| `POST /api/login` | Authenticate and receive session cookie |
| `POST /api/logout` | Invalidate session cookie |
| `GET /api/auth/status` | Return whether auth is enabled |
| `GET /health` | Health check |
| `GET /api/ratelimit` | Check if Docker pull rate limit has been detected (returns `{"rate_limited": true/false}`) |

Full reference: [`docs/project/API.md`](docs/project/API.md)

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `PORT` | `8080` | HTTP listen port |
| `DOCKER_SOCK` | `/var/run/docker.sock` | Docker Unix socket path |
| `AUTH_USER` | — | Enable HTTP auth (required together with AUTH_PASS) |
| `AUTH_PASS` | — | Password for HTTP auth |
| `CHECK_INTERVAL` | `10m` | Background check interval |
| `CHECK_CONCURRENCY` | `5` | Max concurrent registry requests during check |
| `AUTO_COOLDOWN` | `5m` | Cooldown between auto-updates for same container |
| `DOCKER_REGISTRY_AUTH` | — | Docker registry auth. Supports `username:password` for Docker Hub only, or a JSON map like `{"ghcr.io":"user:token","https://index.docker.io/v1/":"user:token"}` for multi-registry pulls. |

Details: [`docs/project/CONFIGURATION.md`](docs/project/CONFIGURATION.md)

## Auto-Update

If auto-update is enabled for a container, Image Watch checks every 10 minutes and automatically pulls plus recreates the container when a newer image digest is available. A 5-minute cooldown prevents repeated rapid updates.

Auto-updates are started only by the scheduled check and run one container at a time in the background. Finishing a manual update refreshes the status list but does not start auto-updates of other containers; those happen at the next scheduled check.

If an update fails while creating or starting the new container, the original container is renamed back and restarted. If an update succeeds but the old container cannot be removed, a stopped container named `<name>-image-watch-old` is left behind and can be removed manually.

Details: [`docs/project/AUTO-UPDATE.md`](docs/project/AUTO-UPDATE.md)

## Build

```bash
# Local Go build (requires Go 1.26+)
go build -o image-watch .

# Multi-arch Docker build
docker buildx build \
  --platform linux/amd64,linux/arm64,linux/arm/v7 \
  -t ghcr.io/redenfire/docker-image-watcher:latest \
  --push .
```

Details: [`docs/project/BUILD.md`](docs/project/BUILD.md)

## Security

> [!WARNING]
> This container requires access to `/var/run/docker.sock`. That is effectively root-equivalent access to Docker host.

When exposing Image Watch on a network, set `AUTH_USER` and `AUTH_PASS` to enable authenticated access with a login page and HMAC-signed session cookies. Login brute-force is rate-limited (5 failures/min → 30s block).

Mitigations and deployment guidance: [`docs/project/SECURITY.md`](docs/project/SECURITY.md)

## Health Checks

The application exposes a `GET /health` endpoint that returns HTTP 200. Since the image is based on `scratch` for minimal size, Docker `HEALTHCHECK` is not built into the image.

**Portainer stacks:** Configure an external HTTP health check pointing to `http://<container-name>:8080/health` in the Portainer UI, or use Portainer's HTTP ping capability to monitor the container from outside.

**Other orchestrators:** Any standard HTTP health probe targeting `http://<container-ip>:8080/health` works.

## Troubleshooting

- Images showing `unknown` status: check Docker socket access and registry connectivity
- Pull failures, persistent container error text, or UI rate-limit banner: check Docker Hub rate limits, configure `DOCKER_REGISTRY_AUTH` with Docker Hub shorthand or JSON multi-registry credentials, or wait for rate-limit window to reset
- Auto-update not triggering: confirm container is `outdated` and not inside cooldown window; auto-updates also wait for the next scheduled check after a manual update
- Stopped `<name>-image-watch-old` container: left over from an update whose final cleanup failed; remove it once the new container is healthy

More: [`docs/project/TROUBLESHOOTING.md`](docs/project/TROUBLESHOOTING.md)

## Contributing

1. Fork upstream repository or clone from Forgejo instance.
2. Create feature branch: `git checkout -b feature/my-change`
3. Make change.
4. Open pull request against upstream repository when appropriate.

## License

MIT — see [`LICENSE`](LICENSE).
