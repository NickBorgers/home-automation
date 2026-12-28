# Home Automation CI agent image.
#
# This image is used EXCLUSIVELY by CI agent workflows (ai-assistant,
# ai-diagnose-workflow-failure, ha-deprecation-check, ...). It is NOT the
# same image as `.devcontainer/Dockerfile` — that one is for human IDE
# workflows with lifecycle hooks, bind mounts, and oh-my-zsh niceties.
#
# Design goals:
#   * No @devcontainers/cli, no initializeCommand, no postCreateCommand.
#   * No bind mounts of host personal config. Credentials come in via env vars.
#   * Pre-install everything the Codex / Claude Code agent workflows need.
#   * Root-free: run as UID 1000 `ci` user so Claude Code's "no root" guard
#     doesn't bite any agent invocation that uses `--dangerously-skip-permissions`.
#
# Built and pushed by `.github/workflows/ci-image.yml` to
# `ghcr.io/nickborgers/home-automation-ci:latest`.

FROM golang:1.24-bookworm

# Version pins come in via --build-arg from .github/ci/versions.env
ARG CLAUDE_CODE_VERSION
ARG CODEX_CLI_VERSION
ARG CRUSH_CLI_VERSION
ARG NODE_MAJOR=20
ARG STATICCHECK_VERSION
ARG GOIMPORTS_VERSION

# System packages: CLIs + libraries the agents' toolchain needs.
# Intentionally missing from the devcontainer list: zsh, fonts-noto-color-emoji,
# oh-my-zsh — all IDE/interactive affordances we don't need headless.
RUN apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates curl git bash gnupg sudo \
        libglib2.0-0 libnss3 libnspr4 libdbus-1-3 libatk1.0-0 \
        libatk-bridge2.0-0 libcups2 libdrm2 libxkbcommon0 libatspi2.0-0 \
        libxcomposite1 libxdamage1 libxfixes3 libxrandr2 libgbm1 libasound2 \
        fonts-liberation \
        libcairo2 libpango-1.0-0 \
    && rm -rf /var/lib/apt/lists/*

# Command-line utilities for agents and scripts. The devcontainer image
# installs the same list, so add a tool in agent-tools.txt and not here.
COPY .devcontainer/agent-tools.txt .devcontainer/install-agent-tools.sh /opt/agent-tools/
RUN bash /opt/agent-tools/install-agent-tools.sh install

# GitHub CLI — pull from GitHub's own apt repo (latest stable).
RUN curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg \
        | dd of=/usr/share/keyrings/githubcli-archive-keyring.gpg \
    && chmod go+r /usr/share/keyrings/githubcli-archive-keyring.gpg \
    && echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" \
        > /etc/apt/sources.list.d/github-cli.list \
    && apt-get update \
    && apt-get install -y --no-install-recommends gh \
    && rm -rf /var/lib/apt/lists/*

# Node.js LTS — required for the Claude Code plugin runtime and for
# Playwright. We pin via NODE_MAJOR and take whatever minor NodeSource
# publishes for that line.
RUN curl -fsSL "https://deb.nodesource.com/setup_${NODE_MAJOR}.x" | bash - \
    && apt-get install -y --no-install-recommends nodejs \
    && rm -rf /var/lib/apt/lists/*

# Crush CLI — download and install the release tarball. Matches the runtime
# install path the devcontainer's post-create.sh uses, but baked at build
# time so CI runs don't pay the download cost on every invocation.
RUN set -eux; \
    case "$(dpkg --print-architecture)" in \
        amd64) arch=x86_64 ;; \
        arm64) arch=arm64 ;; \
        *) echo "unsupported arch: $(dpkg --print-architecture)" >&2; exit 1 ;; \
    esac; \
    archive="crush_${CRUSH_CLI_VERSION}_Linux_${arch}.tar.gz"; \
    tmp="$(mktemp -d)"; \
    curl -fsSL --retry 5 --retry-delay 2 --retry-connrefused \
        -o "${tmp}/${archive}" \
        "https://github.com/charmbracelet/crush/releases/download/v${CRUSH_CLI_VERSION}/${archive}"; \
    tar -xzf "${tmp}/${archive}" -C "${tmp}"; \
    install -m 0755 "${tmp}/crush_${CRUSH_CLI_VERSION}_Linux_${arch}/crush" /usr/local/bin/crush; \
    rm -rf "${tmp}"

# Non-root user for the CI workload. The image is built as `ci` (UID
# 1000), but callers run it with `--user <runner-uid>:<runner-gid>` so
# writes to the bind-mounted workspace stay owned by the runner. The
# self-hosted runners use UID 1001, not 1000. Sudo exists only for the
# build (playwright installs browser deps with it); it is removed at the
# end of this file.
RUN groupadd --gid 1000 ci \
    && useradd --uid 1000 --gid ci --shell /bin/bash --create-home ci \
    && echo 'ci ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/ci \
    && chmod 0440 /etc/sudoers.d/ci

# Go lint tools used by `make pre-commit` / `make lint-go`, pinned in
# .github/ci/versions.env (the Makefile reads the same file). Installed to
# /usr/local/bin, which is on PATH for any runtime uid. The module and build
# caches are removed so they do not bloat the image.
RUN set -eux; \
    GOTOOLCHAIN=local GOBIN=/usr/local/bin GOPATH=/tmp/gopath GOCACHE=/tmp/gocache \
        go install "honnef.co/go/tools/cmd/staticcheck@${STATICCHECK_VERSION}"; \
    GOTOOLCHAIN=local GOBIN=/usr/local/bin GOPATH=/tmp/gopath GOCACHE=/tmp/gocache \
        go install "golang.org/x/tools/cmd/goimports@${GOIMPORTS_VERSION}"; \
    chmod -R u+w /tmp/gopath; rm -rf /tmp/gopath /tmp/gocache

# Login shells re-source /etc/profile, which on Debian-based images resets
# PATH to the minimal set and drops /go/bin:/usr/local/go/bin (inherited
# from the golang base image) + /home/ci/.local/bin. Re-add them via a
# profile.d drop-in so both login and non-login invocations see the full
# toolchain.
RUN printf '%s\n' \
        'export PATH="/home/ci/.local/bin:/usr/local/go/bin:/go/bin:$PATH"' \
        'export TMPDIR="/home/ci/.claude/tmp"' \
        > /etc/profile.d/ci-path.sh \
    && chmod 0644 /etc/profile.d/ci-path.sh

USER ci
WORKDIR /home/ci

# Claude Code's native installer drops the binary in ~/.local/bin.
ENV PATH=/home/ci/.local/bin:/usr/local/go/bin:/go/bin:$PATH
# Avoid EXDEV errors when Claude Code's plugin installer does cross-fs rename.
ENV TMPDIR=/home/ci/.claude/tmp

RUN mkdir -p /home/ci/.claude/tmp \
             /home/ci/.claude/plugins/cache \
             /home/ci/.claude/plugins/marketplaces \
             /home/ci/.cache/ms-playwright

# Pre-configure Claude Code for headless use: baked-in onboarding flag so
# the CLI doesn't try to run the interactive first-run wizard.
RUN printf '{"hasCompletedOnboarding": true}\n' > /home/ci/.claude.json

# Install Claude Code (pinned).
RUN curl -fsSL --retry 5 --retry-delay 2 --retry-connrefused https://claude.ai/install.sh \
        | bash -s -- "${CLAUDE_CODE_VERSION}"

# Install playwright-skill plugin + browsers used by AI reviewers.
RUN claude plugin marketplace add lackeyjb/playwright-skill \
    && claude plugin install playwright-skill@playwright-skill
RUN cd ~/.claude/plugins/cache/playwright-skill/playwright-skill/*/skills/playwright-skill \
    && npm install \
    && npx playwright install chromium chrome

# Install Codex CLI (pinned).
RUN curl -fsSL --retry 5 --retry-delay 2 --retry-connrefused \
        "https://github.com/openai/codex/releases/download/rust-v${CODEX_CLI_VERSION}/install.sh" \
    | sh -s -- --release "${CODEX_CLI_VERSION}"

# Open /home/ci to any uid. Callers run the container as the runner's
# uid, which is not 1000, so HOME (Claude/Codex config, plugin cache,
# TMPDIR) must be writable by whoever that turns out to be. a+rwX keeps
# execute bits on binaries.
#
# Also drop passwordless sudo. With it, an agent that hit "Permission
# denied" chowned the workspace and broke every later host step.
USER root
RUN rm -f /etc/sudoers.d/ci \
    && chmod -R a+rwX /home/ci
USER ci

# Fail the build if a tool in agent-tools.txt is missing for the agent user.
RUN bash /opt/agent-tools/install-agent-tools.sh check

# Default entrypoint is bash — callers pass `-c '…'` (or `-lc '…'` if they
# want a login shell; either works because /etc/profile.d/ci-path.sh
# reinstates the PATH).
ENTRYPOINT ["/bin/bash"]

