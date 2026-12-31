#!/bin/bash
# Build the derived image. The tag names the pipeline commit whose pins it follows.
set -euo pipefail
cd "$(dirname "$0")"
docker build --no-cache --build-arg BASE="${CI_IMAGE:?set CI_IMAGE to your CI image}" -t authors-rig-ci:45b8da1d .
docker image inspect "${CI_IMAGE:?set CI_IMAGE to your CI image}" --format 'base {{.Id}} {{.Created}}' > BASE_IMAGE
docker run --rm authors-rig-ci:45b8da1d -lc 'crush --version; codex --version; staticcheck -version; which goimports' | tee VERSIONS
