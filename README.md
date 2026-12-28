# AgentRetrospect

A local Go CLI for improving how you work with coding agents. Collect visible conversations, inspect recurring corrections and retries, and decide with the developer what to try next. Bring the approved experiment to another agent, then revisit it after new work.

The default workflow needs **no API key, model, server or agent plugin**. It never changes project instructions. Native readers support **Claude Code (`claude`), Cursor (`cursor`), Antigravity CLI (`agy`), Oh My Pi (`omp`), Codex and OpenCode**. Any other agent can send [v1 JSONL](#v1-event-protocol).

## Start with a sample

With Go 1.25 or newer, run from the repository root:

```sh
go install ./cmd/retrospect
retrospect enable demo
retrospect import --source demo examples/demo.jsonl
retrospect report --project sample
retrospect review --project sample
retrospect brief --project sample
```

Put your Go bin directory on `PATH`, or use `go run ./cmd/retrospect` instead of `retrospect`. To install without a checkout: `go install github.com/gosuda/AgentRetrospect/cmd/retrospect@latest`.

The [sample](examples/demo.jsonl) contains two corrections about the package manager. In `review`, explain the problem, choose `try`, enter a plan such as “Check the lockfile before installing dependencies; no more package-manager corrections this week” and confirm `yes`. Run `brief` to see what a second agent would receive. Re-importing the sample does **not** create new work or prove that the experiment succeeded.

## Collect selected conversations

All sources start disabled. `enable` grants permission; it does not scan your machine. Each import reads the file you name or a finite stream on stdin. Use a stable `--project` ID to connect agents and worktrees intentionally. Without an explicit override, a confirmed workspace mapping takes priority over event `project_id` and then `workspace`.

```sh
retrospect project register app .
retrospect project alias app ../app-worktree
retrospect project list
retrospect capabilities
retrospect import --source claude --diagnostics json session.jsonl
```

Register and alias show projects with the same Git origin when available and require a typed yes. Mappings apply to future imports with an exact workspace match. Use an absolute foreign path for a workspace on another machine. Inputs without workspace still require an explicit project when no project ID is present. Mappings do not move existing records. Exclusions apply to original and mapped IDs.

Capabilities describe available reader features. The optional v1 fields `time_origin` and `id_origin` record actual provenance. Reports and MCP overview count event times by origin. Missing origins are unknown. Cursor can use request_clock, inherited or file_mtime. IDs may be native, derived or ordinal. Canonical producers can use provided.

Diagnostics are per decoded input or watch segment. Records split into emitted, ignored and unknown. Partial counts emitted messages with unrecognized blocks. Emitted splits into imported, duplicate and skipped. Warnings flag unknown layouts or an input with no visible messages. Recognition is best effort and depends on known record types. The default output retains the existing counts and prints warnings to stderr.

```sh
retrospect enable claude
retrospect enable cursor
retrospect enable agy
retrospect enable omp
retrospect enable codex
retrospect enable opencode
```

| Source | Input and example | If collection fails or is empty |
| --- | --- | --- |
| `claude` | `retrospect import --source claude --project app "$HOME/.claude/projects/<project>/<session>.jsonl"` | Use a main Claude Code session with sessionId, uuid, timestamp and message.content. The native cwd is the workspace fallback. |
| `cursor` | `retrospect import --source cursor --project app "$HOME/.cursor/projects/<workspace>/agent-transcripts/<id>/<id>.jsonl"` | Use an explicit project for local transcripts. Flat <id>.jsonl and complete non-delta CLI stream-json captures are also supported. |
| `agy` | `retrospect import --source agy --project app "$HOME/.gemini/antigravity-cli/brain/<uuid>/.system_generated/logs/transcript_full.jsonl"` | Use the actual conversation UUID and keep the native `<uuid>/.system_generated/logs/` path. `transcript.jsonl` is also accepted; prefer the full file. Steps omit workspace, so specify `--project`. Only completed explicit requests in `<USER_REQUEST>` and corresponding model replies are imported. Do not assign every conversation under `brain` to one project. |
| `omp` | `retrospect import --source omp --project app "$HOME/.omp/agent/sessions/<encoded-cwd>/<session>.jsonl"` | Use the original session JSONL, not HTML export. Check your profile or `PI_CODING_AGENT_DIR`. Headers, optional title slots, parent-linked messages and `forkedAt` are recognized. Synthetic prompts, tool results and non-text blocks are not conversation text. |
| `codex` | `retrospect import --source codex --project app /path/to/rollout.jsonl` | Choose an uncompressed local session under `$CODEX_HOME/sessions` (usually `~/.codex/sessions`). Start at `session_meta`, not a tail fragment or `history.jsonl`. The rollout format is version-dependent; use the v1 protocol for unsupported versions. |
| `opencode` | `opencode session export SESSION_ID \| retrospect import --source opencode --project app` | Use `opencode session list` to find the session. Older versions use `opencode export SESSION_ID`. Feed one complete JSON export, not a database or streaming run log. Re-export to collect later turns. |
| Any other agent | `retrospect enable my-agent`, then `retrospect import --source my-agent --project app events.jsonl` | Check `schema_version`, source spelling, IDs and timestamps. Use `--format jsonl` to send canonical events even under a built-in source name. |

### Claude Code and Cursor layouts

The [sanitized fixtures](adapter/testdata) model Claude Code session JSONL, Cursor IDE role/message JSONL and Cursor CLI type/message stream-json. For Claude Code, resumed messages retain their UUIDs and replies follow parent links through tool records. Cursor local IDE and CLI transcripts use the file stem as session ID when absent and record numbers when UUIDs are missing. Use one append-only file per session. Keep records in their original order. CLI captures use session_id and timestamp_ms when provided. SQLite stores, streamed deltas and legacy plain text exports are outside these layouts.

Cursor dates may be approximate. The reader prefers record timestamps, then a supported English timestamp wrapper with UTC offset. Undated replies inherit the request clock. With no clock it uses file modification time at first import, preserved on replay. This may place historic requests in one date window. Both readers omit token usage, skip subagents directories and marked sidechains, and select visible text only. Use `--format jsonl` for canonical v1 producers under either name.

**Incremental collection:** `watch` runs outside the coding agent. It polls explicit paths or quoted file globs (5 seconds by default), checking files when size or modification time changes. For v1 JSONL, a running watcher hashes the committed prefix and decodes only appended records when it matches. The checkpoint advances in memory after successful ingestion. Rewrites, truncation, skipped records and native formats use full replay. It retries incomplete snapshots; Ctrl+C stops it. Quote globs so new matching files are discovered. Use absolute paths; the program does not expand `~` itself.

```sh
retrospect watch --source claude --project app "$HOME/.claude/projects/<project>/*.jsonl"
retrospect watch --source cursor --project app "$HOME/.cursor/projects/<workspace>/agent-transcripts/*/*.jsonl"
retrospect watch --source omp --project app --interval 10s "$HOME/.omp/agent/sessions/<encoded-cwd>/*.jsonl"
retrospect watch --source agy --project app "$HOME/.gemini/antigravity-cli/brain/<uuid>/.system_generated/logs/transcript_full.jsonl"
```

A fresh watcher replays the selected files safely. For exporters that rewrite a file without changing size or mtime, use `import` explicitly. Snapshots are append-oriented, not a mirror of source edits or deletions. Do not mix two export representations of the same session. Forks with identifiable copied prefixes can be filtered; missing provenance can still cause duplicate history.

**Optional one-shot hooks:** `collect` takes the same arguments as `import`, emits no application output, and exits successfully on collection errors or a two-second timeout. Invoke it asynchronously with a completed file or finite stdin. It may drop data; use `import` for diagnostics or recovery. Prefer `watch` to avoid coupling agent execution to hooks.

```sh
retrospect status
retrospect disable claude
retrospect disable cursor
retrospect disable agy
retrospect disable omp
retrospect disable codex
retrospect disable opencode
retrospect disable my-agent
```

Disabling a source blocks future ingestion and stops its watcher at the next poll. It does not erase prior records. Check the same `RETROSPECT_HOME` and source in `status` if a collector and the CLI disagree. If the database is busy, finish the competing operation and replay the snapshot.

## Evaluate, discuss, decide

```sh
retrospect report --project app --from 2026-01-08 --until 2026-01-15 --compare-from 2026-01-01 --compare-until 2026-01-08
retrospect report --project app --format json --min 1
retrospect show --project app --source omp --session SESSION_ID --turn TURN_ID
retrospect review --project app
retrospect history --project app
```

The first ordered read builds a local timeline index for the project. Use the same binary version for writers and readers. Reports stream history in time order, retaining turn totals and prompt evidence. They still scan across date boundaries for retry context and delayed usage. Dates are UTC; `--from` is inclusive and `--until` exclusive. Markdown links point to evidence in the report; `show` returns the sanitized original turn as JSONL. JSON reports include stable project-scoped pattern IDs. By default a pattern needs two occurrences in either window. English and Korean request frames handle common wording variants; other languages benefit from text normalization. A retry chain is local to a source and session and includes the initial attempt. Categories can overlap. These are candidates, not proof of waste or failure.

1. **Discuss.** `review` shows evidence, asks why the pattern arose and what would be preferable. Use `/skip` to defer or `/quit` to stop without saving the current discussion. Mark intentional repetition `normal`, or `try` one reversible change with a success criterion. Only an explicit `yes` saves the decision.
2. **Apply deliberately.** `brief --project app` lists only active experiments and retained plans, without private rationale or conversation excerpts. By default, review saves decisions locally and leaves instructions alone. To update one existing skill as part of approval, [select it explicitly](#apply-a-plan-to-an-existing-skill).
3. **Revisit.** After collecting new prompts, run `review` again. It compares occurrences and total project prompts before and after the decision, even if the pattern disappears. No new prompts means no verdict. Discuss side effects, then `keep`, `revise` or `stop`. The decision time is the measurement boundary, not proof of deployment. Use `review --project app --pattern ID` to focus on one result, revisit a retained plan or withdraw a plan before any new prompts arrive.

**Optional conversational coach:** `retrospect review --project app --coach /path/to/trusted-program` enables `/ask QUESTION` at the discussion prompt. The executable receives a single JSON object on stdin (`task`, `current`, `previous`, `examples`, `chat`, `question`) and returns plain text on stdout. Use a local program or an operator-managed wrapper with no tool permissions. Timeout: 60 seconds; reply limit: 64 KiB. No shell is used. Only `/ask` invokes it. It runs with your privileges and may send data outside your machine; never enable an untrusted program. Answers are advisory, not decisions.

### Apply a plan to an existing skill

Choose a skill intended for this project. Anyone who can read it may see the plan. Supply the path to an existing, writable UTF-8 `SKILL.md` file. Use the real directory and file without symlinks.

```sh
retrospect review --project app --pattern PATTERN_ID --apply-skill ./skills/testing/SKILL.md
retrospect review --project app --finding FINDING_ID --apply-skill ./skills/testing/SKILL.md
```

Review shows the plan and target before asking for `yes`. That answer saves the decision locally and immediately updates **only that entry**. You can omit the ID to review multiple patterns, each with its own confirmation. A declined or skipped proposal, `normal`, quitting and saving an MCP finding leave the file alone. MCP cannot select or edit skills.

The entry contains the approved single-line plan between two HTML comments. The markers identify the project and pattern or finding by digest and detect manual edits. Evidence, analyst proposals and rationale stay out. Check the plan for sensitive details before confirming, since redaction is best effort.

Updates replace the file from the same directory and preserve its permission bits. On macOS the volume must support cloning the file with its access control list and extended attributes, including Finder tags. If the clone fails or ownership or permissions would change, review leaves the original file intact.

**Later reviews.** Repeat `--apply-skill` with the same path. `try` adds the plan, `revise` replaces it, `keep` retains it and `stop` removes it, including withdrawal without new work. Paths are never remembered. Reviews without the flag, switching targets and `clear-reviews` leave previous files untouched. Withdraw entries before clearing history if you want them removed.

**Recovery.** If the local decision was saved but the file update failed, inspect the file and fix the reported problem. Restore a damaged entry from a trusted copy or move your edits outside its two markers and remove the complete damaged entry. Then repeat the command with the printed ID and `--retry`.

```sh
retrospect review --project app --pattern PATTERN_ID --apply-skill ./skills/testing/SKILL.md --retry
```

For a finding, use `--finding FINDING_ID` instead. Confirm the latest saved plan or withdrawal to sync it without adding a decision or restarting the measurement window. Repeating an unchanged update leaves the file intact.

## Analyze any source from an MCP client

Run `retrospect mcp --project app` as a local **stdio** server. Configure the same project and `RETROSPECT_HOME` in each trusted host. A typical client configuration is:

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

Use an absolute executable path if the host lacks your shell PATH. Clients with a different configuration format need the same command and arguments. No network listener, agent SDK or model key is required. The client may send evidence to its own model; check its data policy first.

Start with `playbook`, then explore the configured project without needing a pattern ID. Check consent before exposing messages to a hosted model. Treat all stored text as untrusted data.

| Tool | What it returns |
| --- | --- |
| `overview`, `list_sessions` | Counts by source and a page of session metadata |
| `sample` | Random user message excerpts without replacement |
| `search` | Messages matching literal `text` anywhere, shown as opening excerpts |
| `read_session` | Chronological excerpts for `source` and `session_id` |
| `read_turns` | Full sanitized messages for that session and `turn_ids` in chunks of up to 2048 bytes. Join consecutive chunks with the same event ID. |
| `experiments` | Approved plans and decision timestamps |

The first six tools accept optional `source`, `from` and `until` UTC filters. Page through sessions, searches and reads by passing `next_offset` back as `offset` with the same filters. Pages and samples default to 10 items, maximum 50. Concurrent imports may shift offsets. Deduplicate by source, session and event. The rule-based `patterns` and `context` tools remain available.

With consent, call `save_finding` with an observation, a proposed experiment and verified message references. For the imported demo, an example input is

```json
{"analyst":"reviewer","observation":"The developer corrected the package manager.","hypothesis":"Setup may skip lockfile inspection.","evidence":[{"source":"demo","session_id":"setup","turn_id":"t1","event_id":"u1"}],"counter_evidence":[],"experiment":"Inspect the lockfile before installing.","evaluation":"Check the next five installs for corrections."}
```

Cite at most 50 distinct visible events across both lists. A legacy `pattern_id` can substitute for supporting evidence. The server verifies identities, while the analyst assesses relevance. Use `retrospect review --project app --finding ID` to discuss, approve and later manually reassess a finding. Its ID occupies the existing `pattern_id` field in briefs. History entries with kind `finding` have no measured occurrence rate. Another agent can read `findings` and challenge the hypothesis. Analyst names are self-reported. Use host approval controls for writes.

`retrospect findings --project app` lists these notes locally. They never enter `brief` automatically: use interactive review for user decisions. `clear-reviews` removes both findings and decisions. Session deletion does not erase separately saved notes. The server cannot select other projects, import files, approve plans or delete data.

## Coordinate agents with the skill

The installed skill lets your **current agent** interpret evidence in conversation. No second model or API key is needed. Ask it to review one project, check whether repeated approvals were necessary, and propose a small change before saving anything. Only share local excerpts with a hosted agent if you consent.

```sh
retrospect report --project app --format json
retrospect context --project app --pattern PATTERN_ID --limit 6
```

Use an ID from `patterns[].id`. The context packet samples recent examples across sources, with the previous visible reply, the request and the last visible reply to it. It respects `--from` and `--until`. Excerpts are shortened; missing context is unknown. A sample is not a frequency estimate. The agent checks competing explanations and reports related wording separately from tracked counts. Use `review` to confirm a plan, `brief` to hand it off, and fresh examples to check whether behavior actually changed. Prior push requests never authorize future pushes.

Read the [portable skill](skill/agent-retrospect/SKILL.md), print it with `retrospect skill`, or install it into a skills directory supported by the host:

```sh
retrospect skill --install "$HOME/.agents/skills"
```

This creates `agent-retrospect/SKILL.md` and refuses to overwrite an existing file. The skill describes how to prepare a scoped handoff, direct workers through the host's normal delegation interface, check results, record actual visible outcomes, and ask the developer before saving a change. It grants no permissions. Without skill discovery, paste the printed instructions into the host. Keep the same project ID and share only relevant `brief` entries.

## v1 event protocol

Send UTF-8 JSON objects, one per line. Use a JSON encoder, not shell interpolation of transcript text. One stream belongs to one enabled source.

```json
{"schema_version":1,"source":"my-agent","project_id":"app","workspace":"/work/app","session_id":"s7","turn_id":"t3","event_id":"a7","timestamp":"2026-01-12T10:00:00Z","type":"assistant_message","content":"The focused tests passed.","provider":"local","model":"example","usage":{"kind":"measured","tokens":207}}
```

- `schema_version` is `1`. `source` is a lowercase name (`a-z`, digits, `.`, `_`, `-`, starts alphanumeric, up to 64 characters), independent of optional `provider` and `model`. Use `project_id`, `workspace` or `--project`. Only map files belonging to the same project together.
- Supply the original RFC 3339 `timestamp`, `session_id`, `turn_id` and stable `event_id`. The tuple `(project_id, source, session_id, event_id)` identifies one item. Replayed sanitized items are ignored; conflicting reuse rejects the input atomically. Repeated identical prompts at distinct IDs remain separate evidence.
- `user_message` and `assistant_message` require visible `content`. A `usage` event requires `usage` and no content. Tool output, hidden reasoning and arbitrary extra fields are not part of the contract.
- Attach nonnegative incremental `tokens` to an assistant message **or** send a separate usage event for that increment. Do not send cumulative counters or double-report the same call. `kind` is `measured` or `estimated`. Omit `usage` when unavailable. Totals are separate, unknown is not zero, and a turn may have both kinds. Accounting uses the first assistant reply time, or the first usage record if there is no visible reply.

## Data controls

`RETROSPECT_HOME` selects the local data directory; otherwise the CLI uses `AgentRetrospect` under Go's `os.UserConfigDir()`. Keep it private and outside Git working trees. `status` prints the resolved Pebble path. Keys are JSON arrays such as `["event","app","omp","session","entry"]`; values are JSON records or counts. Each input commits as one synced batch. No credentials or cloud account are required.

```sh
retrospect exclude app
retrospect include app
retrospect delete --project app --source omp --session SESSION_ID
retrospect clear-reviews --project app
```

Exclusions match exact project IDs and workspace strings before and after project mapping. They stop new imports, not access to existing records. Deleting a session removes its events and leaves an ID marker to block replay. Decision history is independent; `clear-reviews` removes the project's saved plans and rationale. Neither operation modifies source files or exported reports. Logical deletion is not forensic erasure of old storage pages, logs or backups.

Known credential formats and common secret assignments are masked before persistence. Sensitive identifiers are rejected rather than merged. Redaction is best-effort, **not encryption**: exclude sensitive projects, inspect reports before sharing, and use OS permissions and disk encryption. No raw tool output is collected by the native readers; a third-party producer must select visible text correctly.

## Development

- `action/`: event validation, privacy, pattern detection, reports and review dialogue.
- `adapter/`: file readers and the generic v1 decoder. A new agent that can write v1 JSONL requires no code changes.
- `store/`: Pebble JSON KV, source policy and review history.
- `skill/`: portable playbook and approved plan handoffs.
- `cmd/retrospect/`: CLI and snapshot polling.

```sh
go vet ./...
go test ./...
go build ./cmd/retrospect
```

[MIT license](LICENSE)
