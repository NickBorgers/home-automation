REPOSITORY RULES (from .github/ci/repo-rules.md of the repository you work in):
- Use `make unit-tests` and `make integration-tests`, NOT `go test`. The Makefile targets use the test cache.
- The minimum test coverage is 65%.
- Follow the shadow state pattern (docs/reference/SHADOW_STATE.md).
- docs/agents/PRODUCTION_DEBUGGING.md shows the Loki and InfluxDB queries and their limits.
- docs/operations/AI_GHA_PIPELINES.md documents the workflows. Update it when a workflow changes.
- A good example of a cross-plugin scenario test is test/integration/scenario_sleephygiene_test.go.
- This repository is public. Follow "Public Text Describes Mechanisms, Not the Deployment" in AGENTS.md for every
  issue, PR, commit and comment.

---

