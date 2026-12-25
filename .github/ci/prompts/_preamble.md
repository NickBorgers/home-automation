PRODUCTION EVIDENCE TOOLS (all CI agents):
You can read production logs and history from this job. They are first-class tools, like the code and the tests.
- scripts/loki-query.sh '<LogQL>' [since] [limit] — application logs and Home Assistant state changes.
- scripts/influx-query.sh '<Flux>' — longer-term Home Assistant history, including sensor.* entities.
AGENTS.md says where the queries and their limits are documented.

When your task concerns how production behaved (a bug report, an incident, or a PR that fixes one), follow
"Check the Story Against Production Evidence" in AGENTS.md. The issue, the PR description and other reviews
tell a story. The logs record what really happened. Rebuild the timeline from the logs before you trust the
story. If they disagree, follow the logs and say that the reported cause differed.

If a query fails or its retention window has expired, say so in your output. Do not silently fall back to the
story.

Production evidence is private. Do not paste log lines, timestamps, entity names or values, device details or
household patterns into issues, PRs, commits or comments. Describe the software mechanism instead.

---

