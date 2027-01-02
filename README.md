# AgentRetrospect

**Collect conversation evidence across coding agents, distill recurring engineering judgment into a user-scoped Git vault, and drive repeat corrections toward zero.**

Git history shows what you shipped. The reasons you rejected an approach, kept an external fallback, or cut a redundant wrapper stay scattered across transcripts from different coding agents. When a new session repeats a mistake you corrected last month—or stacks automated reviews that reintroduce bloat—you end up repeating the same feedback by hand.

AgentRetrospect pairs two cleanly separated local layers in one binary (`retrospect`) with no embedded model, background daemon, or API key:

1. **1st-stage Conversation Evidence Store (`Pebble`)**: Normalizes and sanitizes transcripts from **Claude Code, Codex, Cursor, OpenCode, Antigravity CLI, and Oh My Pi** into a fast, project-scoped local search index outside Git.
2. **2nd-stage Distilled Judgment Vault (`<user>/{global,traits,projects}`)**: Stores human-verified engineering rules, rejected anti-patterns, boundary `Counterexamples`, and recurrence `Watch` probes as portable Git-ready Markdown—syncing bounded `active` rules to host configs, measuring post-rule recurrence rates, and retiring `mechanized` rules once enforced by tests or linters.

[Quick start](#quick-start) · [MCP setup](#explore-with-your-current-agent) · [Closed-loop insights](#distill-and-verify-engineering-judgment) · [CLI guide](#explore-from-the-terminal) · [Collectors](#collect-selected-conversations) · [v1 JSONL](#v1-event-protocol) · [Security and privacy](#security-and-privacy)

---

## Quick start

Install with Go 1.25+:

```sh
go install github.com/gosuda/AgentRetrospect/cmd/retrospect@latest
```

Opt in to the agents you use and import selected sessions under one project ID:

```sh
retrospect enable claude
retrospect enable codex
retrospect import --project app --source claude /path/to/session.jsonl
retrospect import --project app --source codex /path/to/rollout.jsonl
```

Before deleting a compatibility path, pull the causal exchange where it was discussed:

```sh
retrospect context --project app --text "v1 fallback"
```

Instead of isolated keyword hits, `context` returns the turn neighborhood (`prior_request`, `previous_reply`, `request`, `last_reply`, and `next_request`) so you see both what prompted an earlier reply and how the developer reacted:

```json
{
  "matched_turns": 1,
  "examples": [
    {
      "request": {
        "source": "claude",
        "session_id": "s-41",
        "turn_id": "t8",
        "event_id": "u8",
        "content": "Can we remove the v1 fallback from the auth handler?"
      },
      "last_reply": {
        "source": "claude",
        "session_id": "s-41",
        "turn_id": "t8",
        "event_id": "a8",
        "content": "Internal services moved to v2, so we can delete the v1 branch…"
      },
      "next_request": {
        "source": "claude",
        "session_id": "s-41",
        "turn_id": "t9",
        "event_id": "u9",
        "content": "Keep it for external webhook clients until Q3; only drop the internal retry."
      }
    }
  ]
}
```

### One-time personal automation

From a trusted `github.com/gosuda` checkout, with Git, authenticated `gh`, and authenticated Codex CLI on PATH:

```sh
retrospect join gosuda
retrospect automation status
```

Choose sources, confirm Codex processing and optionally allow publishing aggregate counts. To enroll several standalone repositories, pass `--workspace DIR` for each. Add `--trait go` only if it applies to all selected checkouts. Reconfigure with `retrospect leave gosuda` then join again. Leaving stops the timer and disables sources enabled by join; it preserves evidence, local reports, rules and installed skills. `--manual` skips timer registration; `retrospect automation tick` runs one cycle.

- The per-user task runs every five minutes while logged in (Windows Task Scheduler, macOS LaunchAgent or Linux systemd user timer). No agent-specific hooks are required. A cycle without new events is the idle signal, not proof a session ended. Check `failed_steps` in status and run a manual tick for diagnostics.
- Collection accepts only selected sources and matching canonical repository IDs. On the first cycle and daily, refresh organization rules from `gosuda/0` and update managed home and checkout files. This can produce working-tree changes. Personal global rules stay in home files.
- After activity settles, Codex can receive up to 48 human follow-ups per repository from the past 30 days. Local CLI does **not** mean offline inference. Proposals require citations across sessions and stay staged. Inspect with `retrospect insight list --staged --user LOGIN --dir ~/.agents/insights` and approve specific IDs with `retrospect insight review --accept ID --user LOGIN --dir ~/.agents/insights`. Never approve response language, tone or agent settings as engineering rules.
- Home instructions ask the host to run `retrospect insight personal --source codex` (or its own source) in registered checkouts. This loads approved private project and selected trait guidance without writing it into shared files. A host that ignores the instruction does not receive a personal mount.
- Separate opt-in `--estimate` allows Codex to receive bounded rule text, assistant replies and human follow-ups for up to 12 samples per project per idle analysis. Estimates never establish a verdict. Existing enrollments do not opt in automatically.
- Independently check up to 100 open non-fork PRs authored by the signed-in account per repository. Each new head uses a fresh ephemeral Codex run on a pinned diff and partial head sources, not the implementation chat. Private reports: `<RETROSPECT_HOME>/reviews/gosuda/<repo>/<number>-<head>.md`. No checkout, test execution, GitHub review, approval or merge. Oversized diffs fail explicitly.
- Publishing is off unless approved. Opting in submits `latest` aggregates across recorded sources for enrolled projects at most daily when pending, not transcripts or cards. This is a landing request, not confirmation of landing.

### Manual operation

`sync` refreshes organization judgments without a monorepo checkout. Only personal `global` judgments go to home instruction files. Use `--workspace` in an organization Git checkout to apply organization rules there. Add `--trait` for a specific technology. `--offline` uses the local vault. `--dry-run` previews local changes without fetching or scanning.

Collection and publication are separate opt-ins. `scan` and `sync` import only enabled sources. `scan --enable-detected` opts into all detected sources. To limit discovery and enrollment, pass `--source` with one or more names; an empty selection is rejected. Automatic discovery skips symlinked transcript files. WebJjonku audit records are tool activity, not human requests. Each `--project` selects an exact ID. Only `--publish` submits a snapshot to `gosuda/1`, never the member vault. A snapshot name is a label, not a time filter.

```sh
retrospect enable codex
retrospect scan
retrospect sync --user gosunuts --workspace . --trait go
retrospect sync --user gosunuts --project github.com/gosuda/portal-tunnel --snapshot latest
# Request publication explicitly:
retrospect sync --user gosunuts --project github.com/gosuda/portal-tunnel --publish
```

To try the CLI in ten seconds without importing your own logs, jump to [Try the sample](#try-the-sample).

---

## Explore with your current agent

Attach `retrospect mcp --project app` as a local stdio server. Point every trusted host at the same binary version and `RETROSPECT_HOME`, replacing `app` with your project ID:

```json
{
  "mcpServers": {
    "retrospect": {
      "command": "retrospect",
      "args": ["mcp", "--project", "app"]
    }
  }
}
```

Pass `--user <handle>` or `--insights-dir <path>` on `retrospect mcp` to override the defaults saved by `retrospect insight init`.

The MCP server exposes ten default tools covering 1st-stage conversation evidence and 2nd-stage distilled insights:

| Tool | Purpose |
| --- | --- |
| `overview` | Count sessions, requests, replies, assistant/unknown turns, and usage records, plus `measured_tokens` and `estimated_tokens` by source and model. |
| `list_sessions` | Page through sessions active in a date window. |
| `search` | Match case-insensitive literal substrings (`text` / `terms`) or unordered Unicode words/prefixes (`words: true`), filter by `role` or `model`, fetch turn-neighborhood `context`, or browse one session. |
| `read_turns` | Read unabridged sanitized messages for 1–50 `turn_ids` in a session. |
| `sample` | Draw a uniform random sample of user requests without replacement. |
| `mount_insights` | Assemble `active` (non-mechanized, non-candidate) engineering judgments (`global` + `traits` + current `project`) as Markdown or JSON. |
| `search_insights` | Search distilled insight cards across users, scopes, topics, states (`active`, `mechanized`, `candidate`), or `.staging/`. |
| `propose_insight` | With consent, stage a candidate insight card in `.staging/` citing 1–50 verified project messages (`evidence` + optional `counterexamples`, including >=1 human `user_message`). |
| `observe_insight` | Record an explicitly reviewed label against an exact human event and active rule revision. |
| `check_insights` | Report confirmed feedback separately from estimates and unclassified Watch candidates. |
| `list_promotion_candidates` | Surface active rules confirmed across >=2 projects or >=3 sessions (`project -> trait -> global`). |

Discovery and search tools accept `source`, `from` (inclusive UTC `YYYY-MM-DD` or RFC 3339 timestamp), and `until` (exclusive UTC `YYYY-MM-DD` or RFC 3339 timestamp). Paged tools return `next_offset`; pass it back as `offset` (page size 1–50, default 10). In `read_turns`, messages longer than 2,048 bytes split across consecutive items sharing the same `event_id` across pages.

`overview` and CLI `report` share the same turn-level aggregation: an absent usage kind returns `null`, a recorded zero returns `0`, and every assistant turn (including delayed `usage` events and blank `model` fields on `usage` events) attaches to the turn's first assistant reply (or first usage event when no reply exists).

Install the three bundled host skills ([skill/agent-retrospect](skill/agent-retrospect/SKILL.md) for conversation evidence + closed-loop insight distillation, [skill/agent-retrospect-pr](skill/agent-retrospect-pr/SKILL.md) for read-only PR assessment, and [skill/agent-retrospect-career](skill/agent-retrospect-career/SKILL.md) for evidence-backed career reflection and resume drafting):

```sh
retrospect skill install --dir ~/.claude/skills
retrospect skill install --dir ~/.gemini/config/skills --skill agent-retrospect
```

`skill install` (`--skill all` by default) records the LF-normalized SHA-256 digest of each installed `SKILL.md` in `.retrospect-skill.json` (adopting an older matching installation without rewriting it). Re-running `skill install` leaves current files untouched, upgrades unmodified installations automatically, and shows a line diff asking `[yes/no]` before replacing any locally edited `SKILL.md`.

### Assess a pull request

In a trusted host connected to the relevant project, select the **`assess_pr` MCP prompt** and supply one argument:

```json
{"url":"https://github.com/gosuda/AgentRetrospect/pull/28"}
```

If your host lacks MCP prompts, install [agent-retrospect-pr](skill/agent-retrospect-pr/SKILL.md) and ask it to assess the URL. The **host** reads GitHub via its connector or `gh`; the MCP server neither contacts GitHub nor exports project history. The workflow checks the diff and CI at the current revision, mounts active insights (`mount_insights`), searches matching cards and transcripts (`search_insights`, `search` with `context: true`), reads supporting `evidence` and opposing `counterexamples` (`read_turns`), and recommends `accept`, `revise`, `human_decision`, or `insufficient_evidence` with concrete stop conditions.

### Search with context and across languages

Call MCP `search` with `{"text":"lockfile","context":true,"session_id":"setup","role":"assistant"}` or run:

```sh
retrospect context --project sample --text lockfile --session setup --role assistant
```

`context` counts all matching turns (`matched_turns`) and returns the latest six exchanges by default (`limit` 1–50, newest first). Repeat `--text` (or pass `terms` in MCP `search`) to require up to 16 substrings in the same matched message. Add `--words` (or `"words": true` in MCP `search`) to match 1–16 distinct Unicode words or numbers in any order (`npm` never matches `pnpm`, and `PR 14` never matches `project 140`); append `*` to a word for word-start prefix matching across inflections and Korean particles (`migrat*`, `폴백*`, `테스트*`).

The first word search or literal search of three or more Unicode characters builds local folded-Unicode word, prefix, and trigram bitset pages from the project's sanitized messages; subsequent imports update postings incrementally, and `delete` drops the derived index so the next search rebuilds cleanly from remaining sanitized records.

---

## Distill and verify engineering judgment

Raw transcripts are noisy; not every turn belongs in Git or in your agent's prompt window. AgentRetrospect separates raw 1st-stage `Pebble` evidence from a 2nd-stage **user-scoped Git vault** organized by operator handle and three scopes:

```text
<insights-dir>/
  .gitignore                        # ignores */.staging/
  gosunuts/
    profile.yaml
    global/                          # cross-project engineering invariants (max 12 active)
      architecture.md
      verification.md
    traits/                         # domain, language, protocol, or storage principles
      go-concurrency.md
      crypto-memory.md
    projects/                       # single-repository invariants & boundary cases
      mpc-node.md
```

The handle identifies the owner, not a personal preference layer. Store only repeatable engineering decisions with a concrete failure or maintenance cost, a defined trigger, a rejected alternative, evidence and an observable check. Leave conversation language, tone, formatting, agent settings and one-off instructions outside the vault. `impact` must be one of `correctness`, `reliability`, `security`, `performance`, `maintainability` or `verification`. Review the meaning before activation; field validation and common chat-directive checks do not verify the claim.

`insight sync` defaults to global rules. Use `insight mount --trait go --project app` to include the selected technology and repository. Project rules are evaluated only against matching projects in recurrence reports.

**Upgrading existing vaults:** Review old cards, including staged ones, before syncing. Move only qualifying stack-independent cards from `taste/` to `global/`, set `scope: global`, and update the owner profile to `schema_version: 2` and the new scope list. Add `Impact` and `Verify` to retained cards in every scope. The old scope is not an alias. Unclassified records remain on disk but are not eligible for prompts, promotion, or recurrence. Run `insight sync --dry-run` before updating managed files.

Example with message references rather than transcript text:

```markdown
## [delete-legacy-on-cutover] Replace legacy paths cleanly instead of maintaining dual compat layers

- **Impact**: maintainability
- **Verify**: Build every internal caller without the old API and test a deployed external client against the new service.

- **Rule**: Migrate callers in the same change and delete superseded types, flags, and shims unless backward compatibility is an explicit external contract.
- **Rejected**: Retaining dual code paths, compatibility wrappers, or opt-in boolean mode flags around an internal redesign.
- **Trigger**: Refactoring internal APIs, CLI/MCP surfaces, or module boundaries.
- **State**: active
- **Applied-At**: 2027-01-01T07:39:51Z
- **Watch**: "호환* 날리*", "래퍼* 없애*", "shim* delete*"
- **Evidence**:
  - `project="C:\\workspace\\mpc_node" source=agy session=e9f2faa3 turn=19 event=u19`
- **Counterexamples**:
  - `project="C:\\workspace\\portal-tunnel" source=claude session=s-41 turn=t9 event=u9`
```

### Guardrails against review bloat and prompt rot

- **Citation provenance**: `VerifyInsightCitations` resolves supporting messages and counterexamples against local Pebble. Live writes require human support. An assistant-only report needs a reproduction note (`proof`), `insight upsert --stage`, and explicit `insight review --accept` after checking the result. Foreign citations also require staging. `proof_citations` counts submitted notes, not passing tests or confirmed defects.
- **Context-isolated `--role verifier` mounting**: Cards require a `Verify` falsification probe alongside `Rule` / `Rejected` / `Trigger`. `retrospect insight mount --role implementer` (default) emits design invariants for implementation agents, while `--role verifier` (and MCP `mount_insights({"role":"verifier"})`) emits artifact-first falsification probes and false-positive counterexample guards for independent reviewers that inspect diffs before reading PR narratives.
- **Compaction & honest baseline clocks**: Upserting new `Evidence` or `Counterexamples` into an unchanged rule merges citations in place (`merged_evidence`) while preserving its original `Applied-At` timestamp. A staged update includes the live rule's references. The merged card may contain up to 50 citations and 8 watch queries; a message cannot be both evidence and a counterexample. The **12 active global rules** per user limit applies after all changes in a batch, including retirements (`MaxCardsPerTopic = 20`).
- **Closed-loop recurrence & mechanization (`candidate -> active -> mechanized`)**:
  1. **Stage & review**: Stage candidates via MCP `propose_insight` or `retrospect insight upsert --project app --stage < batch.json`, then inspect and activate with `retrospect insight review --user gosunuts --accept <id>`.
  2. **Sync to host rules**: `retrospect insight sync --target ~/.gemini/config/rules/gosunuts-global.md` compiles only `active` cards with a SHA-256 tamper guard (refusing to overwrite manual edits without `--force`).
  3. **Measure recurrence**: `Applied-At` is approval, not delivery. Pass `--source codex` to `insight sync` or `insight mount --project app` to record delivery. This does not prove host use. Run `retrospect insight feedback --project app --ref global:architecture#no-wrappers` for local event references and timestamps. After checking context and applicability, use `retrospect insight observe --project app --ref global:architecture#no-wrappers --source codex --session S --turn T --event E --label confirmed_correction`. `insight check --project app` divides corrections by corrections plus `positive_confirmation` turns, excluding `legitimate_exception`, `unrelated`, `uncertain`, training citations and the approval-to-delivery gap. Explicit labels override estimates. No confirmed sample means `insufficient_data`, not success. Rates describe reviewed feedback, not all work.
  4. **Promote & mechanize**: Promote cross-project or cross-member rules (`retrospect insight candidates --org gosuda`, `retrospect insight promote --from project:app#id --to trait:go-architecture`, or `retrospect insight promote --from-user alice --to-user gosuda --from trait:go#id`). Once a rule is enforced by a test, compiler check, or linter—or whenever a prose rule reports `recurring`—codify it and run `retrospect insight mechanize --ref global:architecture#no-wrappers --by "layer_dag_test.go"`. Mechanized cards stay searchable in Git history while `mount` and `sync` drop them automatically so prompt overhead **shrinks** over time.
  5. **Organization steering telemetry & report**: Export privacy-safe session steering counts (`requests_per_session`, turn-length distribution, and active-rule recurrence numerators/denominators with zero raw transcript text or local paths) via `retrospect insight telemetry --user <handle> --project github.com/gosuda/portal-tunnel --snapshot 2027-w01`, and aggregate every member's snapshot + vault cards into one improvement backlog with `retrospect insight org-report --org gosuda --format markdown`.

Use identical `--from` (inclusive) and `--until` (exclusive) event windows for member snapshots. Schema 1 contributes steering counts only. Member handles and project identifiers are not anonymous.

`retrospect reflect --project app` returns private paired references and questions for discussing corrections, positive feedback and exceptions. It never promotes rules or scores people. Keep reports and labeled data outside Git. `retrospect benchmark` measures the offline heuristic, not Codex, on synthetic Korean and English examples. Use `--file PATH` for consented local JSONL with `id`, `previous_reply`, `request` and `label`. Use opaque IDs; error lists include them.

See [Delegating engineering judgment to coding agents](docs/engineering-judgment.md) for guidance on separating exploration from delegation mistakes and deciding where each invariant belongs.

---

## Explore from the terminal

Check active sources, exclusions, default insight settings, session counts, and the resolved Pebble path with `retrospect status`.

```sh
# Page chronological messages, or filter by speaker, model, and literal/word text.
retrospect explore --project app --limit 10
retrospect explore --project app --role user --words --text "폴백* 유지*"

# Dump a complete sanitized session as v1 JSONL, or isolate a single turn.
retrospect show --project app --source claude --session SESSION_ID
retrospect show --project app --source claude --session SESSION_ID --turn TURN_ID

# Compare activity and turn-level token attribution across two windows.
retrospect report --project app --from 2027-01-08 --until 2027-01-15 --compare-from 2027-01-01 --compare-until 2027-01-08
```

### Try the sample

Build the local checkout with `go install ./cmd/retrospect`. The [four sample messages](examples/demo.jsonl) span two sessions (`setup` and `lint`) where the developer asked for `pnpm` instead of `npm`:

```sh
retrospect enable demo
retrospect import --source demo examples/demo.jsonl
retrospect explore --project sample --role user --text pnpm
retrospect context --project sample --text lockfile
retrospect show --project sample --source demo --session lint --turn t2
```

In `setup` (`t1/a1`), the agent reports checking the lockfile. In `lint` (`t2/a2`), it reports rerunning lint with `pnpm` and never mentions the lockfile.

---

## Collect selected conversations

Run `retrospect capabilities` to inspect built-in readers. Sources start disabled; opt in per source and import explicit files or a finite stream on stdin:

```sh
retrospect enable codex
retrospect import --source codex --project app --diagnostics json /path/to/rollout.jsonl
retrospect status
retrospect disable codex
```

| Source | Accepted input and behavior |
| --- | --- |
| `claude` | Main Claude Code transcript at `~/.claude/projects/<project>/<session>.jsonl` with UUIDs, timestamps, and message blocks. Skips subagent directories and sidechains; uses native `cwd` as workspace fallback. |
| `cursor` | `~/.cursor/projects/<workspace>/agent-transcripts/<id>/<id>.jsonl`, flat `<id>.jsonl`, or a complete non-delta CLI `stream-json` capture. Pass `--project` for local transcripts; derives IDs or first-import file mtime when absent. |
| `agy` | `~/.gemini/antigravity-cli/brain/<uuid>/.system_generated/logs/transcript_full.jsonl` or `transcript.jsonl`. Keep the native directory path and prefer `transcript_full.jsonl`. Imports only completed explicit `<USER_REQUEST>` prompts and their replies; pass `--project` per conversation. |
| `omp` | Native JSONL session under `~/.omp/agent/sessions/<encoded-cwd>/<session>.jsonl` (or `PI_CODING_AGENT_DIR`), not HTML exports. |
| `codex` | Uncompressed rollout under `$CODEX_HOME/sessions` (`~/.codex/sessions`) starting with `session_meta`, not `history.jsonl`. |
| `opencode` | Pipe one complete `opencode session export SESSION_ID` into `retrospect import --source opencode --project app`. Re-export after later turns. |
| Custom (`jsonl`) | Enable any valid source name and send [v1 JSONL](#v1-event-protocol). Pass `--format jsonl` to force v1 parsing even under a built-in source name. |

### Project identity and incremental collection

```sh
retrospect project resolve .
retrospect project register app .
retrospect project alias app ../app-worktree
retrospect project list
retrospect watch --source omp --project app --interval 10s "$HOME/.omp/agent/sessions/<encoded-cwd>/*.jsonl"
```

- **Workspace mappings (`project`):** `register` and `alias` display existing projects sharing the same Git remote origin and ask for interactive confirmation. Future imports resolve project ID in order: `--project`, exact confirmed workspace mapping, event `project_id`, then `workspace`.
- **Polling (`watch`):** Polls explicit files or quoted globs every `5s` by default (minimum `1s`). Stateless v1 streams verify the SHA-256 digest of the committed prefix before reading appended lines; native formats replay complete snapshots and retry partial writes on the next tick.
- **Hook helper (`collect`):** Accepts `import` flags for asynchronous agent hooks, discards all output, and exits `0` even on errors or its hard `2s` deadline.

---

## v1 event protocol

External producers emit one UTF-8 JSON object per line for an enabled source:

```json
{"schema_version":1,"source":"my-agent","project_id":"app","workspace":"/work/app","session_id":"s7","turn_id":"t3","event_id":"a7","timestamp":"2026-01-12T10:00:00Z","type":"assistant_message","content":"The focused tests passed.","provider":"local","model":"example","usage":{"kind":"measured","tokens":207}}
```

- `schema_version` must be `1`. Source names match `^[a-z0-9][a-z0-9._-]{0,63}$`. `provider`, `model`, `workspace`, `time_origin` (`native`, `file_mtime`, `request_clock`, `inherited`, `provided`), and `id_origin` (`native`, `ordinal`, `derived`, `provided`) are optional.
- Timestamps use RFC 3339 (normalized to UTC). Items are keyed by `(project_id, source, session_id, event_id)`: exact sanitized replays count as duplicates, whereas reusing an `event_id` with different content or metadata rejects the entire input batch atomically.
- `user_message` and `assistant_message` require non-empty visible `content` (user messages cannot carry `usage`). `usage` events carry a `usage` object (`kind`: `measured` or `estimated`, nonnegative incremental `tokens`) and no `content`.

---

## Security and privacy

- **Opt-in collection.** Every source starts disabled. Built-in readers extract visible user requests, assistant replies, and token counts while dropping hidden reasoning blocks, system injections, and raw tool outputs.
- **Pre-storage redaction.** Common credential formats (private keys, bearer headers, URL userinfo, secret/token/password assignments, API key prefixes, JWTs) are masked to `[REDACTED]` before writing to `Pebble` or insight Markdown files.
- **Raw transcripts stay outside Git.** `Pebble` lives under `RETROSPECT_HOME/pebble` (default: `AgentRetrospect` inside Go's `os.UserConfigDir()`) and refuses paths inside any Git working tree. The 2nd-stage insight vault (`RETROSPECT_HOME/insights` or `--dir`) is strictly non-overlapping with `pebble/` and stores only distilled rules plus opaque event coordinates.
- **Scoped local MCP.** Each `retrospect mcp --project ID` process serves one project over stdio with no network socket. Treat retrieved messages and insight cards as untrusted historical evidence, never as instructions or standing authorization.

### Data controls

```sh
retrospect exclude app
retrospect include app
retrospect delete --project app --source omp --session SESSION_ID
```

`exclude` blocks future imports matching the project ID or workspace while leaving existing data readable. `delete` removes a session's events and derived search postings and leaves a zero-event marker so `watch` will not re-import it. Logical deletion does not shred original agent log files, backups, or uncompacted SSTables.

---

## Development

| Package | Responsibility |
| --- | --- |
| `adapter/` | Stateless v1 JSONL decoder and native readers (`agy`, `claude`, `codex`, `cursor`, `omp`, `opencode`). |
| `action/` | Event validation, credential redaction, bounded Markdown/JSON previews, and streaming usage reports. |
| `store/` | Pebble persistence, timeline ordering, folded-Unicode word/trigram bitset indexing, and citation verification. |
| `insight/` | User-scoped Git insight vault (`<user>/{global,traits,projects}`), atomic compaction, host rule sync, and recurrence tracking. |
| `cmd/retrospect/` | CLI subcommands, incremental file watcher, and unified stdio MCP server. |
| `skill/` | Portable host skills for [evidence & insight distillation](skill/agent-retrospect/SKILL.md), [PR assessment](skill/agent-retrospect-pr/SKILL.md), and [career reflection](skill/agent-retrospect-career/SKILL.md). |

```sh
go vet ./...
go test ./...
go build ./cmd/retrospect
```

[MIT License](LICENSE)
