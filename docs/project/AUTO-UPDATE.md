# Auto-Update

## How It Is Enabled

Auto-update is controlled via the Docker label `image-watch.auto-update` on the container.

To enable, add the label to your container or service:

```yaml
services:
  my-service:
    labels:
      - "image-watch.auto-update=true"
```

The label is **declarative**: it survives every recreate (manual or automatic) because `recreateContainer()` copies existing labels from the old container to the new one during `inspect -> rename old -> stop -> create -> start -> remove old`.

The web UI displays the current auto-update state (read from the label) but does not allow toggling — the label must be set in the container definition (e.g., `docker-compose.yml`).

The `POST /api/images/{id}/auto-update` endpoint still returns the current state, but does not modify it.

## Why Labels Instead of a File

| Approach | Survives recreate? | Declarative? |
|---|---|---|
| `auto-update.json` (previous) | No — new container ID = lost state | No |
| Docker label `image-watch.auto-update` (current) | Yes — labels are copied on recreate | Yes |

This makes auto-update a true lifecycle feature rather than a one-shot toggle.

## Check Interval

Background refresh loop in `main.go`:

- runs one initial `checkAll()` on startup
- then runs periodically, default 10 minutes
- configurable via `CHECK_INTERVAL` env var

## Cooldown

Automatic updates use per-container cooldown:

- default cooldown window: 5 minutes
- configurable via `AUTO_COOLDOWN` env var
- stored in `App.cooldowns`
- checked by the auto-update worker (`startAutoUpdates()`, started from `checkAll()`) before triggering auto-update

This avoids repeated rapid recreate cycles when a container stays reported as outdated.

## Trigger Conditions

Auto-update only triggers when all conditions are true:

- container appears in current running container list
- container has label `image-watch.auto-update=true`
- computed status is `outdated`
- no active cooldown (default 5 min, configurable via `AUTO_COOLDOWN`) blocks that container
- the previous auto-update batch has finished (otherwise the batch is skipped, logged as `auto-update: previous batch still running, skipping`, and picked up by the next check)

Auto-updates are only started by the scheduled check (`CHECK_INTERVAL`). Manual updates, group updates and prune refresh the status list but never start auto-updates themselves.

## Concurrency and State Safety

- `sync.RWMutex` protects `images` and `cooldowns`
- `sync.Map` stores pull progress snapshots
- route-triggered manual updates run in goroutines
- cooldown tracking reduces risk of concurrent repeated auto-updates for same container
- status scans (`refresh()`) are serialized; auto-updates run one at a time in a background worker, and only scheduled checks start them

## Manual Update Behavior

Manual updates via `POST /api/images/{id}/update`:

- do not check cooldown before starting
- immediately launch `updateContainer()` in goroutine
- expose progress through `/api/images/{id}/progress`
- refresh the status list when finished, but do **not** start auto-updates of other outdated containers; those run at the next scheduled check (up to `CHECK_INTERVAL` later)

> **Behaviour change:** earlier versions ran a full check after every update, which immediately auto-updated any other outdated containers with the label, recursively. Now only the scheduled check starts auto-updates.

## Failure Handling and Rollback

The container is recreated as: rename old to `<name>-image-watch-old` -> stop old -> create new -> start new -> remove old.

| Step that fails | Result |
|---|---|
| rename | nothing changed; error shown on the container |
| stop | old container gets its original name back |
| create | old container gets its original name back and is started again |
| start | new container is removed; old container gets its original name back and is started again |
| remove old (after success) | update succeeded; a **stopped** `<name>-image-watch-old` container is left behind and logged |

A leftover `<name>-image-watch-old` container is safe to remove once the new container is healthy:

```bash
docker rm <name>-image-watch-old
```

If the rollback itself fails, the error shown in the UI and logs includes both the original error and the rollback error; check `docker ps -a` for the `-image-watch-old` container and rename or start it manually.

## Update Sequence

```text
auto or manual trigger
-> updateContainer()
-> pullImageStream()
-> recreateContainer()
-> refresh()   // rescan; does not start further auto-updates
```
