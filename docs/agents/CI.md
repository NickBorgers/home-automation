# CI Runner and Common CI Failures

Read this when you debug CI, the self-hosted runner, or a failing check.

## CI Runner (Self-Hosted GitHub Actions)

Self-hosted GitHub Actions runner on `dockergeneric` for home-automation CI. Two containers share a network namespace: Tailscale sidecar (`ci-runner-ts`) and the runner itself (`ci-runner`).

- **Network isolation:** `tag:ci-runner` ACL grants Internet-only access — no access to any internal Tailscale services
- **Docker:** Runner mounts the host Docker socket (`/var/run/docker.sock`) and bind-mounts `/tmp/runner-work` so CI workflow bind mounts resolve correctly
- **Image:** `myoung34/github-runner:2.332.0-ubuntu-jammy`
- **Config:** `/etc/container-configs/ci-runner/.env` on `dockergeneric` (contains GitHub PAT)
- **Deployment:** `make deploy-dockergeneric`
- **Details:** See `services/dockergeneric/ci-runner/README.md`

**Query CI runner logs in Loki:**
```bash
scripts/loki-query.sh '{service="ci-runner"}' 1h
```


## Common CI Failures

| Error | Cause | Fix |
|-------|-------|-----|
| "not enough arguments in call" | Signature changed, call sites not updated | `grep -r "FunctionName" .` and update all |
| "undefined: X" | Missing dependency | `go mod tidy && go mod download` |
| Test timeout/deadlock | Missing mutex | Review with `-race` flag |
| Tests pass locally, fail CI | Race condition or env diff | `make unit-tests && make integration-tests` locally |
| Test timeout after 5m/10m | CI under heavy load, or infinite loop | Set `TEST_WAIT_TIMEOUT=5s`, check for deadlocks with `go test -race -v` |

