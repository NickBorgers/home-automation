# Derived layer for the author audition rig. Base: the local CI image the reviewer rig uses
# (built 2026-12-18, before the lint tools were baked in and before the Crush pin moved to 1.1.0).
# Adds what the CI image of pipeline commit 45b8da1d has (see pipeline-45b8da1d/versions.env and
# Dockerfile): pinned staticcheck and goimports in /usr/local/bin, and Crush at the pinned version.
# Without the lint tools the historical Makefiles run `go install staticcheck@latest`, which now
# needs Go 1.26, so every `git commit` would fail in the pre-commit hook.
# Codex stays at the base image's version (0.177.4; the pin is 0.179.0) to match the reviewer runs.
ARG BASE=example-ci-image:latest
FROM ${BASE}
ARG STATICCHECK_VERSION=v0.6.1
ARG GOIMPORTS_VERSION=v0.33.0
ARG CRUSH_CLI_VERSION=1.1.0
USER root
RUN set -eux; \
    GOTOOLCHAIN=local GOBIN=/usr/local/bin GOPATH=/tmp/gopath GOCACHE=/tmp/gocache \
        go install "honnef.co/go/tools/cmd/staticcheck@${STATICCHECK_VERSION}"; \
    GOTOOLCHAIN=local GOBIN=/usr/local/bin GOPATH=/tmp/gopath GOCACHE=/tmp/gocache \
        go install "golang.org/x/tools/cmd/goimports@${GOIMPORTS_VERSION}"; \
    chmod -R u+w /tmp/gopath; rm -rf /tmp/gopath /tmp/gocache
RUN set -eux; \
    archive="crush_${CRUSH_CLI_VERSION}_Linux_x86_64.tar.gz"; tmp="$(mktemp -d)"; \
    curl -fsSL --retry 5 --retry-delay 2 -o "${tmp}/${archive}" \
        "https://github.com/charmbracelet/crush/releases/download/v${CRUSH_CLI_VERSION}/${archive}"; \
    echo "240c0f0635f2817432b57e9decdbb3b55e14fd0716ae51c25b7165993a4233b9  ${tmp}/${archive}" | sha256sum -c -; \
    tar -xzf "${tmp}/${archive}" -C "${tmp}"; \
    install -m 0755 "${tmp}/crush_${CRUSH_CLI_VERSION}_Linux_x86_64/crush" /usr/local/bin/crush; rm -rf "${tmp}"; \
    echo "5a6698c27299a58f1fc6e47563a2cc1bca7712823667e578752fd117369437cf  /usr/local/bin/crush" | sha256sum -c -; \
    crush --version
USER ci
