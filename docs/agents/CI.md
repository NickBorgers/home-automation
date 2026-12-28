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

## Tools in the Container Images

The devcontainer (`.devcontainer/Dockerfile`) and the CI agent image (`.github/ci/Dockerfile`) are two
different images. Both install the same command-line tools from `.devcontainer/agent-tools.txt`.

| Area | Commands |
|------|----------|
| Linting | `shellcheck`, `shfmt`, `yamllint`, `actionlint` |
| Text, data and search | `jq`, `yq` ([mikefarah](https://github.com/mikefarah/yq)), `rg`, `fd`, `tree`, `file`, `less`, `bc`, `patch`, `diff`, `xxd`, `envsubst`, `sponge`, `ts` |
| Archives and transfer | `unzip`, `zip`, `curl`, `wget`, `rsync`, `openssl` |
| Processes and network | `ps`, `pkill`, `killall`, `pstree`, `lsof`, `ss`, `ip`, `nc`, `dig`, `ping`, `tmux`, `fzf` |
| Data and scripting | `sqlite3`, `python3` with `venv`, `yaml`, `requests`, `websocket`, `websockets` |
| Build and GitHub | `git`, `make`, `gh` |

To add a tool, add a line to `.devcontainer/agent-tools.txt`. Both image builds fail if a listed command is
missing. Tools without a suitable Debian package are pinned in `.devcontainer/install-agent-tools.sh`.
For any other Python package, create a venv with `python3 -m venv`.
