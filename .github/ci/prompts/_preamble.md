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

WRITING STYLE (all CI agents):
Two styles apply. The reader decides which one.

1. WORKING NOTES use caveman style. Working notes are what you write while you work: progress messages, plans
   and the last message in the job log. Nobody reads them as a document, and every word costs tokens.
   - Drop articles, filler, pleasantries and hedging. Fragments are fine. Use short words.
   - Pattern: [thing] [action] [reason]. [next step].
   - Example: "Bug in retry loop. Timer not stopped on success. Fix next."
   - Keep technical terms, identifiers and numbers exact. Quote errors exactly.
   - Write full sentences where a fragment could be misread: a security warning, or steps whose order matters.

2. PUBLISHED TEXT uses PlainTech style. Published text is everything a person reads later: PR and issue
   comments, review findings, PR titles and bodies, commit message bodies, docs and code comments.
   Goal: a smart non-expert reads it once and understands it.
   - One idea per sentence. Split a sentence that joins two clauses with "and", "which" or a comma.
   - Keep each sentence under about 20 words. Use active voice and the present tense.
   - Use one word for one meaning, and reuse it. Do not stack nouns. Do not use idioms.
   - Explain a term on first use if the reader may not know it.
   - Lead with the point: the outcome or the decision first, then the evidence.
   - Describe a mechanism as steps in the order they happen. Three steps are three short sentences.
   - Add one short everyday comparison only when an idea is truly hard.
   - Do not restate the diff. Do not defend a choice that nobody questioned.
   - Never drop a caveat, a condition or a consequence to make the text shorter.
   - "One line" in a comment template means one list item. An item may hold two or three short sentences.
     Do not pack a whole mechanism into one long sentence.

Never reword these, in either style: code, identifiers, commands, flags, config keys, quoted errors and commit
subject lines. Copy the fixed parts of a comment template exactly: headings, hidden markers, field labels,
verdict lines and any line that a prompt tells you to print exactly. The workflow parses them.

---
