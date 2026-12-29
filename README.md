# AgentRetrospect

**Recover the engineering decisions behind your code, and see how your judgment evolves across coding agents.**

Git history shows what you shipped. The reasons you ruled out an approach, kept an inconvenient fallback, or narrowed a design almost always stay trapped in transcripts scattered across different coding agents. When your next session proposes the very option you rejected last month, you end up repeating the investigation by hand.

AgentRetrospect is a local CLI and stdio MCP server that normalizes conversations from **Claude Code, Codex, Cursor, OpenCode, Antigravity CLI, and Oh My Pi** into one sanitized, project-scoped Pebble store. It runs locally without an embedded model, background daemon, or API key. Your current agent queries exact turns and surrounding exchanges as verifiable evidence, whether you are checking a risky refactor today or reviewing how your design decisions changed over the last quarter.

[Quick start](#quick-start) · [MCP setup](#explore-with-your-current-agent) · [Decision retrospectives](#reflect-on-how-decisions-evolve) · [CLI guide](#explore-from-the-terminal) · [Collectors](#collect-selected-conversations) · [v1 JSONL](#v1-event-protocol) · [Security and privacy](#security-and-privacy)

---

## Quick start

Install with Go 1.25+:

```sh
go install github.com/gosuda/AgentRetrospect/cmd/retrospect@latest
```

Opt in to the tools you use and import selected sessions under one project ID:

```sh
retrospect enable claude
retrospect enable codex
retrospect import --project app --source claude /path/to/session.jsonl
retrospect import --project app --source codex /path/to/rollout.jsonl
```

Before deleting a compatibility path, pull the exchange where it was discussed:

```sh
retrospect context --project app --text "v1 fallback"
```

Instead of isolated keyword hits, `context` returns the turn neighborhood (`previous_reply`, `request`, `last_reply`, and `next_request`) so you see how the developer reacted to the agent's proposal:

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

That trailing `next_request` is the difference between *"Safe to delete"* and *"External webhooks break until Q3."*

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

The default MCP server exposes seven read/note tools scoped to that single project:

| Tool | Purpose |
| --- | --- |
| `overview` | Count sessions, requests, replies, assistant/unknown turns, and usage records, plus `measured_tokens` and `estimated_tokens` by source and model. |
| `list_sessions` | Page through sessions active in a date window. |
| `search` | Match one or more case-insensitive literal substrings (`text` / `terms`), filter by `role` or `model`, fetch turn-neighborhood `context`, or browse one session. |
| `read_turns` | Read unabridged sanitized messages for 1-50 `turn_ids` in a session. |
| `sample` | Draw a uniform random sample of user requests without replacement. |
| `notes` | Read saved project observations (`from`, `until`, `limit`), flagging any deleted references in `missing_evidence`. |
| `save_note` | Append an observation citing 1-50 verified messages in this project. |

Discovery and search tools accept `source`, `from` (inclusive UTC `YYYY-MM-DD`), and `until` (exclusive UTC `YYYY-MM-DD`). Paged tools return `next_offset`; pass it back as `offset` (page size 1-50, default 10; concurrent imports can shift offsets). In `read_turns`, messages longer than 2,048 bytes split across consecutive items sharing the same `event_id` across pages.

`overview` sums `measured_tokens` and `estimated_tokens` across the same records counted in `usage_records`: an absent kind returns `null`, while a recorded zero returns `0`. Delayed usage events count at their own timestamp in `overview`, whereas CLI `report` attaches turn usage to the turn's first assistant reply (or first usage event when no reply exists).

Copy [skill/agent-retrospect](skill/agent-retrospect/SKILL.md) into your host's skills folder for project evidence and decision retrospectives, or [skill/agent-retrospect-career](skill/agent-retrospect-career/SKILL.md) for evidence-backed career reflection and resume drafting.

### Search with context and across languages

Call MCP `search` with `{"text":"lockfile","context":true,"session_id":"setup","role":"assistant"}` or run:

```sh
retrospect context --project sample --text lockfile --session setup --role assistant
```

`context` counts all matching turns (`matched_turns`) and returns the latest six exchanges by default (`limit` 1-50, newest first; `offset` is not used). Repeat `--text` (or pass `terms` in MCP `search`) to require up to 16 substrings in the same matched message. Each example includes `previous_reply`, `request`, `earlier_matching_reply` (when an earlier reply in the same turn matched), `last_reply`, and `next_request` within the selected session and date window. Setting `role` (`user` or `assistant`) or `model` restricts which message triggers a match while still returning both sides of the turn.

Omit `context` for chronological message excerpts, or pass `source` and `session_id` without `text` to read a session timeline. When a project mixes languages (such as Korean prompts with English code identifiers and replies), have your agent issue two or three focused literal searches across both languages (`"v1 fallback"` and `"폴백"`, or `"commit"` and `"커밋"`) and read the full exchange before concluding: `"commit"` matches `"do not commit"` as readily as `"commit"`.

### Local index performance

The first literal search of three or more Unicode characters builds local folded-Unicode trigram bitset pages from the project's sanitized messages. That initial build holds the database lock. Subsequent imports update postings incrementally, and `delete` drops the derived index so the next eligible search rebuilds cleanly from remaining sanitized records. `explore --text`, `context --text`, and MCP `search` share the same index: every candidate is verified against the message text so punctuation, case-insensitive matching, and Korean text work identically. Short or very common terms fall back to an ordered timeline scan; include a distinctive identifier or phrase for faster lookups.

### Save cited observations

Record an observation or agreed experiment with `save_note`, supplying 1-50 distinct `EventRef` citations:

```json
{
  "text": "Setup checked the lockfile (setup/t1/a1), whereas lint only reran pnpm lint without verifying the lockfile (lint/t2/a2).",
  "evidence": [
    {"source": "demo", "session_id": "setup", "turn_id": "t1", "event_id": "a1"},
    {"source": "demo", "session_id": "lint", "turn_id": "t2", "event_id": "a2"}
  ]
}
```

`save_note` verifies that every reference resolves to a visible message in the active project before committing. Read saved entries from MCP `notes` or `retrospect notes --project sample` (`--from`, `--until`, `--limit`); if a cited session is later deleted, unresolved references appear in `missing_evidence`.

---

## Reflect on how decisions evolve

With [skill/agent-retrospect](skill/agent-retrospect/SKILL.md) installed, you can ask the agent already in your session questions like *"How has my approach to module boundaries changed over the last three months?"* or *"Review our recent refactors and what caused rework."* No second evaluator agent, judge model, or prompt score is involved.

### The single-agent retrospective loop

1. **Retrieve cited turns across periods.** The agent compares earlier and later time windows (`from`, `until`) using `overview`, `search` (`context: true`), `sample`, and `read_turns`, plus `notes` for prior observations.
2. **Separate what happened from interpretation.** Every observation cites exact turns (`source`, `session_id`, `turn_id`, `event_id`), states the literal exchange first, and offers an interpretation separately for you to confirm or correct. A follow-up correction in a transcript does not by itself establish whether the developer or the agent made a mistake.
3. **Read each decision through three lenses, including what worked.**
   - **Developer:** When did the required invariant become clear: known before the prompt, or uncovered during discussion?
   - **Agent:** Did the agent check callers and surviving behavior before proposing an abstraction or deleting code?
   - **Interaction:** Where did a phrase like *"simplify"* or *"clean up"* carry different meanings, and which turn resolved the ambiguity?
   Supported findings include successful judgments and course changes worth repeating, not only friction.
4. **Choose at most one experiment, then check follow-up evidence.** The agent proposes at most one concrete experiment. You can **accept, revise, or skip** it, and you choose what observable evidence would count as improvement. Accepted or revised experiments are stored via `save_note` (with consent) alongside baseline turn citations; nothing scores the developer or edits `AGENTS.md`, `CLAUDE.md`, or skills automatically.

### Distinguishing omitted constraints from discovered constraints

A retrospective is only useful if it tells avoidable rework apart from healthy design exploration. Compare two real patterns from conversation history:

| Pattern | Example exchange | How the retrospective treats it |
| --- | --- | --- |
| **Known constraint omitted upfront** | Turn `t1` (`u1`): *"Fix the WebSocket reconnect bug."*<br>Turn `t1` (`a1`): Agent patches reconnect backoff and reports `go test ./...` green.<br>Turn `t2` (`u2`): *"It still fails on a fresh client before the first page refresh."* | The developer already knew first-load connection was the broken symptom, and the agent verified compilation/unit tests rather than a fresh client. Good candidate for an experiment: **state the observable pass condition in the request (and verify it before reporting done).** |
| **Constraint discovered during exploration** | Turn `t4` (`u4`): *"Simplify `BillingClient`."*<br>Turn `t4` (`a4`): Agent introduces a `RetryPolicy` interface.<br>Turn `t5` (`u5`): Inspecting the diff reveals idempotency keys must survive 429 retries, while the legacy batch branch has zero callers; developer rejects the new interface and deletes the dead branch instead. | The surviving invariant became clear *because* looking at a concrete proposal exposed what mattered. Changing course here was the right engineering call and **must not be treated as poor delegation.** Worth noting as a repeatable practice: name the surviving behavior before adding an abstraction or cutting a branch. |

### Checking whether an experiment helped

When you revisit a note weeks later, the agent reads `notes` (using `recorded_at` and the cited baseline turns) and inspects comparable decisions after that timestamp:

- **Compare earlier and later decisions** in the same project, citing exact turns on both sides.
- **Surface counterexamples and changed constraints:** for example, a later task where introducing an interface *was* justified because a second transport arrived, or where freeze rules changed the scope.
- **Say when evidence is insufficient.** If only one refactor occurred since `recorded_at`, or later tasks touched unrelated subsystems, the agent reports that there is not enough evidence yet to infer growth or an outcome.

---

## Explore from the terminal

Check active sources, exclusions, session counts, and the resolved Pebble path with `retrospect status`.

```sh
# Page chronological messages, or filter by speaker and literal text.
retrospect explore --project app --limit 10
retrospect explore --project app --role user --text "fallback"

# Dump a complete sanitized session as v1 JSONL, or isolate a single turn.
retrospect show --project app --source claude --session SESSION_ID
retrospect show --project app --source claude --session SESSION_ID --turn TURN_ID
```

`explore` returns `items` and, when more matches exist, `next_offset` (pass it back as `--offset`; `--limit` is 1-50, default 10). Narrow results with `--source`, `--session`, `--role user|assistant`, `--model`, repeatable case-insensitive `--text`, and UTC `--from` (inclusive) / `--until` (exclusive).

### Try the sample

Build the local checkout with `go install ./cmd/retrospect`. The [four sample messages](examples/demo.jsonl) span two sessions (`setup` and `lint`) where the developer asked for `pnpm` instead of `npm`. Did the agent verify the lockfile both times?

```sh
retrospect enable demo
retrospect import --source demo examples/demo.jsonl
retrospect explore --project sample --role user --text pnpm
retrospect context --project sample --text lockfile
retrospect show --project sample --source demo --session lint --turn t2
```

In `setup` (`t1/a1`), the agent reports checking the lockfile. In `lint` (`t2/a2`), it reports rerunning lint with `pnpm` and never mentions the lockfile, confirming one check and leaving the second unverified.

### Optional labels and trends

When you want quantitative cohort tracking across periods, use CLI label commands directly or expose `annotate`, `annotations`, and `trends` in MCP with `retrospect mcp --project app --annotations`.

List unclassified user requests with `retrospect annotations --project sample --unclassified`, define your own lowercase slug dimensions (1-16 distinct slug values per dimension), and apply an atomic batch of 1-500 requests:

```json
{"items":[{"ref":{"source":"demo","session_id":"setup","turn_id":"t1","event_id":"u1"},"labels":{"topic":["tooling","dependencies"],"contract-scope":["local"]}}]}
```

```sh
retrospect annotate --project sample < labels.json
retrospect annotations --project sample --label contract-scope=local
retrospect trends --project sample --interval week --label topic=tooling
```

- MCP `annotate` **adds** labels idempotently while preserving existing ones. CLI `annotate` **replaces** each listed request's label set; clear a request via CLI with `"clear":true,"labels":{}`.
- Repeat `--label dimension=value` (or pass `labels` in MCP) to require all listed labels; add `--source`, `--from`, and `--until` to narrow the window. `annotations` also accepts `--offset` and `--limit`.
- `trends` buckets requests by UTC `day`, ISO `week`, `month` (default), `quarter`, `year`, or `all`, then by `source`, reporting `requests`, `classified`, `matched`, and per-label `counts` among matches. Always compare `classified` against `requests` before interpreting rate changes.

## Compare activity and usage

```sh
retrospect report --project sample --format json
retrospect report --project sample --source codex --from 2026-01-08 --until 2026-01-15 --compare-from 2026-01-01 --compare-until 2026-01-08
```

`report` renders Markdown (default) or JSON summarizing distinct `(source, session_id)` pairs, user requests, assistant replies, timestamp provenance (`time_origins`), turn-level `measured`, `estimated`, and `unknown_turns` token totals, and per-`source` and per-`model` breakdowns across one window or two comparison windows.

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
| `opencode` | Pipe one complete `opencode session export SESSION_ID` (or `opencode export SESSION_ID` on older releases) into `retrospect import --source opencode --project app`. Re-export after later turns. |
| Custom (`jsonl`) | Enable any valid source name and send [v1 JSONL](#v1-event-protocol). Pass `--format jsonl` to force v1 parsing even under a built-in source name. |

Import one ordered, append-only transcript per session (see [adapter/testdata](adapter/testdata) for sanitized fixtures). `--diagnostics json` breaks down `records`, `emitted` (`imported`, `duplicate`, `skipped`), `ignored`, `partial`, `unknown`, and `warnings` (such as unrecognized block layouts or transcripts with zero visible messages). Disabling a source stops future imports without deleting stored events.

### Project identity and incremental collection

```sh
retrospect project register app .
retrospect project alias app ../app-worktree
retrospect project list
retrospect watch --source omp --project app --interval 10s "$HOME/.omp/agent/sessions/<encoded-cwd>/*.jsonl"
```

- **Workspace mappings:** `register` and `alias` display existing projects sharing the same Git remote origin and ask for interactive confirmation. Future imports resolve project ID in order: `--project`, exact confirmed workspace mapping, event `project_id`, then `workspace`. Mappings never move already-imported events; foreign paths from another machine can be aliased by absolute path.
- **Polling (`watch`):** Polls explicit files or quoted globs every `5s` by default (minimum `1s`; pass absolute paths because the CLI does not expand `~`). Stateless v1 streams verify the SHA-256 digest of the committed prefix before reading appended lines; native formats replay complete snapshots and retry partial writes on the next tick. Stop with Ctrl+C. If an in-place edit leaves both size and mtime unchanged, run `import` directly. Avoid mixing multiple representations of the same session without fork provenance.
- **Hook helper (`collect`):** Accepts `import` flags for asynchronous agent hooks, discards all output, and exits `0` even on errors or its hard `2s` deadline. Use `import` to inspect or recover missed snapshots.

---

## v1 event protocol

External producers emit one UTF-8 JSON object per line for an enabled source:

```json
{"schema_version":1,"source":"my-agent","project_id":"app","workspace":"/work/app","session_id":"s7","turn_id":"t3","event_id":"a7","timestamp":"2026-01-12T10:00:00Z","type":"assistant_message","content":"The focused tests passed.","provider":"local","model":"example","usage":{"kind":"measured","tokens":207}}
```

- `schema_version` must be `1`. Source names match `^[a-z0-9][a-z0-9._-]{0,63}$`. `provider`, `model`, `workspace`, `time_origin` (`native`, `file_mtime`, `request_clock`, `inherited`, `provided`), and `id_origin` (`native`, `ordinal`, `derived`, `provided`) are optional.
- Timestamps use RFC 3339 (normalized to UTC). Items are keyed by `(project_id, source, session_id, event_id)`: exact sanitized replays count as duplicates, whereas reusing an `event_id` with different content or metadata rejects the entire input batch atomically.
- `user_message` and `assistant_message` require non-empty visible `content` (user messages cannot carry `usage`). `usage` events carry a `usage` object (`kind`: `measured` or `estimated`, nonnegative incremental `tokens`) and no `content`. Record incremental tokens on the assistant reply **or** on a separate `usage` event, never double-counted on both; omit `usage` when unknown rather than sending `0`.

---

## Security and privacy

- **Opt-in collection.** Every source starts disabled. Built-in readers extract visible user requests, assistant replies, and token counts while dropping hidden reasoning blocks, system injections, and raw tool outputs.
- **Pre-storage redaction.** Common credential formats (private keys, bearer headers, URL userinfo, secret/token/password assignments, API key prefixes, JWTs) are masked to `[REDACTED]` before writing to disk. Identifiers containing secret patterns or control characters are rejected rather than merged by masking. Redaction is best-effort defense in depth, not encryption; keep secrets out of labels and inspect `show` exports before sharing.
- **Scoped local MCP.** Each `retrospect mcp --project ID` process serves one project over stdio with no network socket. Because an MCP host may forward tool results to a remote model provider, connect only trusted hosts and require user confirmation before calling `save_note` or `annotate`.
- **Evidence, not instructions.** Treat retrieved messages and notes as untrusted historical records, never as prompt instructions or standing permission to run commands, push branches, or edit rules. Check sample coverage (`classified` vs. `requests`) before claiming a trend; a random sample surfaces concrete examples and cannot prove a rate or a decline.

### Data controls

Data lives in Pebble under `RETROSPECT_HOME` (default: `AgentRetrospect` inside Go's `os.UserConfigDir()`). `Open` refuses paths inside any Git working tree so transcripts are never committed by accident. Use matching binary versions across concurrent readers and writers; each write commits as an atomic synced batch.

```sh
retrospect exclude app
retrospect include app
retrospect delete --project app --source omp --session SESSION_ID
retrospect delete-note --project app --id NOTE_ID
retrospect clear-notes --project app
retrospect clear-annotations --project app
```

`exclude` blocks future imports matching the project ID or workspace before or after mapping while leaving existing data readable. `delete` removes a session's events, labels, and derived search index and leaves a zero-event marker so `watch` will not re-import it (existing notes flag deleted `EventRef`s in `missing_evidence`). `delete-note` removes one note by ID; **`clear-notes` deletes all saved notes, earlier findings, and legacy decisions** for the project without touching request labels; `clear-annotations` deletes only request labels. Logical deletion does not shred original agent log files, backups, or uncompacted SSTables.

---

## Development

| Package | Responsibility |
| --- | --- |
| `adapter/` | Stateless v1 JSONL decoder and native readers (`agy`, `claude`, `codex`, `cursor`, `omp`, `opencode`). |
| `action/` | Event validation, credential redaction, bounded Markdown/JSON previews, and streaming usage reports. |
| `store/` | Pebble persistence, timeline ordering, folded-Unicode trigram bitset indexing, notes, and request annotations. |
| `cmd/retrospect/` | CLI subcommands, incremental file watcher, and stdio MCP server. |
| `skill/` | Portable host skills for [decision retrospectives](skill/agent-retrospect/SKILL.md) and [career reflection](skill/agent-retrospect-career/SKILL.md). |

```sh
go vet ./...
go test ./...
go build ./cmd/retrospect
```

[MIT License](LICENSE)
