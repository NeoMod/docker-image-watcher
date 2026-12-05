# Troubleshooting

| Symptom | Likely cause | Solution |
|---|---|---|
| All images show `unknown` status | Docker socket not mounted, wrong socket path, or insufficient permissions | Check `/var/run/docker.sock` mount and `DOCKER_SOCK` value |
| Some images show `unknown` | Registry unreachable, registry auth required, or digest lookup failed | Check network connectivity and verify host can pull image |
| Pull fails / `pull error` | Docker Hub rate limit, private registry auth issue, or Docker daemon error | Run `docker pull` on host first to verify auth and wait for rate-limit reset if needed |
| Update button disabled | Container is already `uptodate` or status is `unknown` | Only `outdated` containers can be updated from UI |
| Auto-update not triggering | Cooldown active, container not outdated, label missing, or a previous auto-update batch still running | Wait for the cooldown and the next scheduled check, confirm status is `outdated`, verify the `image-watch.auto-update=true` label |
| Other containers not auto-updated right after a manual update | Expected: only the scheduled check starts auto-updates | Wait for the next check (`CHECK_INTERVAL`, default 10 minutes) |
| Log shows `auto-update: previous batch still running, skipping` | Previous auto-updates (large pulls) still in progress | No action needed; remaining containers are updated by a later check |
| Update failed, container still running the old image | Create or start of the new container failed; original container was restored | Read the error on the container (includes the Docker daemon message) and fix the cause, e.g. port conflict or invalid config |
| `dockerd` reports `too many open files`, or fd count of `dockerd` grows every check | Older Image Watch versions leaked one Docker socket connection per API call | Upgrade Image Watch; the fd count should stay flat between checks (see below) |
| Image always shows `outdated` and auto-update repeats every cooldown | Older versions treated a registry response without `Docker-Content-Digest` as an empty digest | Upgrade Image Watch; the digest is now computed from the manifest |
| Progress bar stuck at `0%` | Large image still downloading or daemon not yet reporting layer totals | Wait longer and inspect Docker daemon activity |
| Container not recreated after pull | Create/start failed due to port conflict, bad config, or incompatible new image | The original container is renamed back and restarted automatically; the error shown on the container includes the daemon message. Check application logs and Docker daemon errors |
| Container named `<name>-image-watch-old` left behind | Update succeeded but removing the old container failed, or rollback failed | Check Image Watch logs; once the new container is healthy, remove the `-image-watch-old` container manually |

## Quick Checks

### Verify health endpoint

```bash
curl -i http://localhost:8099/health
```

### Verify API list

```bash
curl http://localhost:8099/api/images
```

### Inspect container logs

```bash
docker logs image-watch
```

### Verify Docker socket mount

```bash
docker inspect image-watch --format '{{json .Mounts}}'
```

### Check for file descriptor growth

Run on the Docker host; both numbers should stay roughly flat across several checks:

```bash
ls /proc/$(pidof dockerd)/fd | wc -l
ls /proc/$(docker inspect -f '{{.State.Pid}}' image-watch)/fd | wc -l
```

### Find leftover containers from failed cleanups

```bash
docker ps -a --filter name=image-watch-old
```

### Verify host can pull target image

```bash
docker pull nginx:latest
```

## Common Causes of `unknown`

`unknown` status happens when local digest or remote digest cannot be resolved. Common reasons:

- image started from raw `sha256:` reference
- registry blocks anonymous manifest requests
- registry auth challenge/token exchange fails
- Docker image metadata has no `RepoDigests`
