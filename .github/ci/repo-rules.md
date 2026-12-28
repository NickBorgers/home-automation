REPOSITORY RULES (from .github/ci/repo-rules.md of the repository you work in):
- Use `make unit-tests` and `make integration-tests`, NOT `go test`. The Makefile targets use the test cache.
- The minimum test coverage is 65%.
- Follow the shadow state pattern (docs/reference/SHADOW_STATE.md).
- docs/agents/PRODUCTION_DEBUGGING.md shows the Loki and InfluxDB queries and their limits.
- docs/operations/AI_GHA_PIPELINES.md documents the workflows. Update it when a workflow changes.
- A good example of a cross-plugin scenario test is test/integration/scenario_sleephygiene_test.go.
- This repository is public. Follow "Public Text Describes Mechanisms, Not the Deployment" in AGENTS.md for every
  issue, PR, commit and comment.
- Deployment config lives in a private downstream repository, so a PR here cannot supply it. Missing downstream
  config is a merge note, not a blocker and not an alignment or scope FAIL, when ALL of these hold: (1) the
  feature is opt-in and inert without it: with the keys absent, loading succeeds and behavior is unchanged
  (check this in the code); (2) the keys are documented and a test loads them through YAML from a small fixture
  with made-up values; (3) the PR body has a `Downstream config:` section that names each key and what it
  controls, and never a deployment value, room name or entity ID. If one condition fails, that condition is the
  finding, such as "feature is not inert without config", judged by the normal BLOCKING BAR.

RISK PROFILE (what this repository tolerates; the BLOCKING BAR of the review agents reads it):
- This is home automation. It is not safety critical. A feature must work in daily use. An accepted,
  non-blocking edge case needs no extra mechanism, stored state or scenario test. This does not waive a
  required scenario test or first-event regression replay for the behavior a PR adds or fixes.
- Critical paths: safety, security and leak alerts. Here an edge case can be a blocker.
- Severe: heating or cooling left off or on, or EV charging left off, until someone finds it. An alert
  that does not fire.
- Not severe: a light or music in a wrong state. Someone sees or hears it and corrects it in one step.
  One case costs something in ordinary use, and only there: a bright light or music that comes on, or
  stays on, beside people who sleep. In an edge case it is not severe.
- Proportion: a fix is smaller than the feature it protects. A fix for one feature does not change code
  that other features share, such as the Home Assistant client, the state manager or `pkg/`, and it adds
  no new helper or other stored state. A blocker that needs more than that goes to the owner.
- Accepted: a restart, a reconnect or an outage may drop or misapply feature state such as a hold, a timer
  or a mode, until the next ordinary event corrects it. A failed write may leave a helper stale until the
  next write.

---

