# Project Architecture

## Overview

Image Watch is a Go 1.26+ single-binary web service. It uses Go standard library packages for HTTP serving, JSON handling, embedded static assets, registry requests, and Docker Engine communication over Unix socket.

Runtime dependencies:

- Docker Engine socket
- Reachable OCI-compatible registries

## Component Diagram

```text
+-------------------+       +-------------------+       +------------------+
|   Web Browser     |       |    Image Watch    |       |  Docker Engine   |
|   (index.html)    | HTTP  |    (Go binary)    | Unix  |    (daemon)      |
|                   +------>+                   +------>+                  |
| - Container list  |       | - main.go         | sock  | - list/inspect   |
| - Update button   |       | - docker.go       |       | - pull stream    |
| - Progress bar    |       | - registry.go     |       | - create/start   |
| - Auto toggle     |       |                   |       | - stop/remove    |
+-------------------+       +--------+----------+       +------------------+
                                      |
                                      | HTTPS
                                      v
                               +------------------+
                               |   OCI Registry   |
                               | Docker Hub/GHCR  |
                               | Quay/self-hosted |
                               +------------------+
```

## Data Structures

| Structure | Defined in | Purpose |
|---|---|---|
| `ImageGroup` | `main.go` | API/UI state for one image with its containers |
| `ContainerItem` | `main.go` | API/UI state for one running container |
| `dockerContainer` | `docker.go` | Container list entry from Docker Engine |
| `dockerInspect` | `docker.go` | Partial inspect payload used for recreation |
| `PullProgress` | `docker.go` | Aggregated pull progress reported to UI |

## Main Components

### `main.go`

- Embeds `web/index.html` into binary via `//go:embed`
- Creates HTTP routes
- Starts periodic `checkAll()` loop every 10 minutes
- Maintains shared state for images, auto-update settings, cooldowns, and progress
- Performs manual and automatic update orchestration

### `docker.go`

- Builds Docker API client over Unix socket
- Lists running containers
- Reads local image digests from Docker image metadata
- Streams pull progress and aggregates layer totals
- Recreates containers by inspect -> rename old -> stop -> create -> start -> remove old; if create or start fails, the new container is removed and the old one is renamed back and restarted
- Honors `DOCKER_SOCK` environment variable at process startup

### `registry.go`

- Parses image references into registry/repository/tag
- Fetches remote image manifests
- Handles bearer-token auth challenge flow
- Returns `Docker-Content-Digest` for comparison with local digest; if a registry omits the header, the digest is computed as the sha256 of the manifest body

### `web/index.html`

- Polls `/api/images` every 10 seconds
- Shows container table, digest comparison, status badges, progress UI, and auto-update indicators (read from Docker labels)
- Calls API routes (images, groups, auth) directly from browser JavaScript

## Key Call Chains

### Check cycle

```text
main.go:checkAll()
-> main.go:refresh()              // serialized by refreshMu
   -> docker.go:listContainers()
   -> for each image group:
      -> registry.go:getRemoteDigest()
      -> for each container:
         -> docker.go:localRepoDigests(imageID)  // fallback: by tag; one inspect per container
         -> compare digests
   -> store []ImageGroup
-> main.go:startAutoUpdates()     // background worker, one batch at a time
   -> if auto_update && outdated && cooldown expired:
      -> main.go:updateContainer()  (sequential)
```

### Update cycle

```text
main.go:updateContainer()
-> docker.go:pullImageStream()
-> docker.go:recreateContainer()
   -> docker.go:inspectContainer()
   -> Docker rename (old -> <name>-image-watch-old)
   -> Docker stop
   -> Docker create
   -> Docker start
   -> Docker remove (old)
   (on create/start failure: remove new, rename old back, start old)
-> main.go:refresh()              // rescan only, never triggers further updates
```

### Auto-update detection

```text
main.go:checkAll()
-> docker.go:listContainers()
   (includes Labels in dockerContainer struct)
-> for each container:
   -> read label "image-watch.auto-update"
   -> set item.AutoUpdate = true if label equals "true"
```

## Route-to-Handler Mapping

| Route | Method | Handler | Behavior |
|---|---|---|---|---|
| `/` | `GET` | `http.FileServer(http.FS(sub))` | Serves embedded `web/` assets |
| `/login.html` | `GET` | inline handler | Serves login page, redirects to `/` if auth disabled |
| `/api/auth/status` | `GET` | inline handler | Returns JSON `{"enabled": true/false}` |
| `/api/images` | `GET` | `app.handleImages` | Returns JSON array of `ImageGroup` |
| `/api/images/{id}/update` | `POST` | `app.handleImageAction` | Starts async update goroutine |
| `/api/images/{id}/auto-update` | `POST` | `app.handleImageAction` | Returns current auto-update state from Docker label (read-only) |
| `/api/images/{id}/progress` | `GET` | `app.handleImageAction` | Returns `PullProgress` for in-flight update |
| `/api/groups/{image}/update` | `POST` | `app.handleGroupAction` | Starts async update for all containers of an image |
| `/api/login` | `POST` | `handleLogin` | Authenticates user, returns session cookie |
| `/api/logout` | `POST` | `handleLogout` | Invalidates session cookie |
| `/health` | `GET` | inline handler | Returns HTTP 200 with empty body |

## Concurrency Model

- `sync.RWMutex` protects `images` and `cooldowns`
- `sync.Map` stores per-container progress snapshots
- Manual update runs in goroutine from route handler
- Periodic checks run in background ticker goroutine
- `refreshMu` serializes scans (`refresh()`), so scheduled checks, post-update rescans, and prune never overlap or publish stale results
- Auto-updates run in a single background worker (`autoUpdating` flag); if the previous batch is still pulling, the next batch is skipped and picked up by a later check, so long pulls never block the ticker
- `updateContainer()` and prune call `refresh()`, not `checkAll()`, so an update never recursively starts more updates
- Auto-update cooldown prevents rapid repeated updates for same container
