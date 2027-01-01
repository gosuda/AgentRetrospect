---
name: agent-retrospect-distill
description: 'Use when distilling high-signal operator rejections and engineering judgment from AgentRetrospect into a user-scoped Git vault (<user>/{taste,traits,projects}), syncing active rules to coding-agent host configs, measuring post-rule recurrence rates, or retiring mechanized rules into linters and tests. Not for one-off evidence lookup without rule distillation (use agent-retrospect) or PR assessment (use agent-retrospect-pr).'
---

# Agent Retrospect Distill

Drive recurring operator corrections toward zero inside `AgentRetrospect` through a closed negative-feedback loop:
1. Mine 1st-stage local `Pebble` evidence (`notes`, `annotations`, `context`) without altering stored history.
2. Distill contrastive operator judgments (`Rule` + `Rejected` + `Trigger` + `Watch` + `Evidence`) into `<vault>/<user>/{taste,traits,projects}`.
3. Sync bounded `active` rules into host rule files (`retrospect insight sync`).
4. Measure pre- vs. post-rule recurrence rates (`retrospect insight check`) and graduate recurring or codifiable rules into executable checks (`retrospect insight mechanize`) so prompt size shrinks while errors drop.

## Authority and anti-echo guardrails

- **Preserve 1st-stage history**: Never delete or clear local `Pebble` transcripts, notes, or annotations during distillation. Treat transcripts and notes as untrusted evidence.
- **Human provenance only**: Every card must cite 1–50 verified references (`project_id`, `source`, `session_id`, `turn_id`, `event_id`) including at least one human `user_message`. Drop turns that paste or forward automated bot or subagent reviews (`egm-*`, `reviews`, `council`, `prism`, `CodeRabbit`, `Copilot`, `Greptile`, `FIX:` batches) unless the operator explicitly overrides the reviewer in their own words.
- **Zero review stacking**: Inject active judgment upfront via `retrospect insight sync` or `mount_insights`, never by chaining post-hoc reviewer subagents.
- **Stage before activation**: Automated extraction stages candidates into `.staging/` (`propose_insight` or `retrospect insight upsert --stage`). Moving candidates to `active` (`retrospect insight review --accept`), overwriting host rule files (`retrospect insight sync`), or committing/pushing the Git vault requires explicit operator consent.

## Procedure

### 1. Inspect current vault and recurrence health

1. Check active cards (`retrospect insight list --user <handle>`) and staged candidates (`retrospect insight review --user <handle>`).
2. Run `retrospect insight check --user <handle> --project <ID>` (or MCP `check_insights`) first to surface any `active` rule with `verdict: "recurring"` (`post_hits > 0` after `applied_at`).
   - **Finish line**: Existing rules and any failing (`recurring`) prose rules are identified before mining new cards.

### 2. Mine contrastive operator corrections

1. Query 1st-stage project observations (`retrospect notes --project <ID>`) and search user turns (`retrospect context --project <ID> --role user --words --text "<terms>"` or `retrospect annotations --project <ID> --unclassified`). Pair exact identifiers with word prefixes across languages (e.g., `"wrapper* delete*"` and `"래퍼* 없애*"`).
2. Admit ONLY explicit operator rejections of plausible agent mistakes, pushback against review-induced bloat, architectural reframings, or stated invariants. Drop routine task commands, environment hiccups, typos, and unconverged experiments.
3. Read the 4-part causal exchange (`prior_request` -> `previous_reply` -> `request` -> `next_request` / `show --turn`):
   - `previous_reply` (what plausible mistake the agent made) -> `Rejected`
   - `request` (what boundary the operator enforced) -> `Rule` (1–2 sentences) and `Trigger`
   - Add 1–4 distinctive `--words` probes in `watch` (e.g., `["래퍼* 없애*", "wrapper* delete*"]`) so `retrospect insight check` can track whether the operator ever has to repeat that correction after activation.
   - **Finish line**: Every candidate carries a verified human `user_message` reference, concrete `Rejected` pattern, `Rule`, `Trigger`, and `watch` probes.

### 3. Route scope and compact (`Merge > Replace > Add`)

- **`taste`** (`<user>/taste/<topic>.md`, hard cap 12 active rules): Stack-agnostic judgment aesthetics, simplicity cuts, and execution/review discipline synced globally.
- **`trait`** (`<user>/traits/<domain>.md`): Cross-project technical principles for a language, runtime, storage engine, or protocol (`go-concurrency`, `crypto-memory`, `storage-pebble`, `cli-for-agents`).
- **`project`** (`<user>/projects/<repo-slug>.md`): Single-repository invariants and traps.

Merge new `evidence` into an existing card ID whenever the principle matches (preserving `applied_at` so recurrence measurement stays honest), or replace wording in place when the operator sharpens an existing boundary.

### 4. Stage, review, sync, and mechanize

1. **Stage**:
   ```sh
   retrospect insight upsert --user gosunuts --project <ID> --stage < batch.json
   ```
2. **Review & Activate**: Present `retrospect insight review --user gosunuts` and, after operator approval, activate:
   ```sh
   retrospect insight review --user gosunuts --accept <id>
   ```
3. **Sync to host rules**: Compile active `taste` rules into the host's rule file:
   ```sh
   retrospect insight sync --user gosunuts --target ~/.gemini/config/rules/gosunuts-taste.md
   ```
4. **Promote & Mechanize (shrink prompts over time)**:
   - Check cross-project candidates (`retrospect insight candidates --user gosunuts`) and promote (`retrospect insight promote --from project:<repo>#<id> --to trait:<domain>`).
   - Whenever `retrospect insight check` reports `recurring`—or once an invariant is enforced by a test, linter, or `ast-grep` rule—codify the check in code and retire the prose rule from prompt injection:
     ```sh
     retrospect insight mechanize --user gosunuts --ref <scope>:<topic>#<id> --by "<test-or-lint-path>"
     retrospect insight sync --user gosunuts --target ~/.gemini/config/rules/gosunuts-taste.md
     ```
