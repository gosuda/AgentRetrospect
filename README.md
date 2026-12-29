# AgentRetrospect

**Give coding agents the context behind your engineering decisions.**

A coding agent can list the options and still leave you with most of the work: ruling out approaches you’ve already tried, spotting a missing constraint, and figuring out which trade-offs still matter.

The repository shows what you shipped. The reasons you rejected an alternative or changed a design often live only in conversations with your agents.

AgentRetrospect is a local CLI and MCP server that retrieves those exchanges across tools, down to the exact turn. Your agent can then check a proposal against the evidence and show you what’s left to decide.

Supports **Claude Code, Codex, Cursor, OpenCode, Antigravity CLI and Oh My Pi**. Retrieval runs locally without a separate model or API key.

[Quick start](#quick-start) · [Import guide](#collect-selected-conversations) · [MCP setup](#explore-with-your-current-agent) · [Security & Privacy](#security--privacy)

## Quick start

Install with Go 1.25+:

```sh
go install github.com/gosuda/AgentRetrospect/cmd/retrospect@latest
```

Import sessions from different tools under the same project ID. Each source needs a one-time opt-in.

```sh
retrospect enable claude
retrospect enable codex
retrospect import --project app --source claude /path/to/session.jsonl
retrospect import --project app --source codex /path/to/rollout.jsonl
```

Before removing a fallback, find out which clients it was meant to support:

```sh
retrospect context --project app --text "v1 fallback"
```

Each match includes the request, the surrounding replies and the next request when available. That last message can be the difference between *“We can remove the fallback”* and *“Only for internal clients.”*

See [where each tool stores its sessions](#collect-selected-conversations), or try the [sample below](#try-the-sample) without importing your own data.

## Explore with your current agent

Run `retrospect mcp --project app` as a local stdio server. Configure the same executable and `RETROSPECT_HOME` in each trusted host. Replace `app` with the exact project ID:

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

The default server exposes seven tools:

| Tool | Use |
| --- | --- |
| `overview` | Count messages, sessions and usage records, and total measured and estimated tokens by source. |
| `list_sessions` | Page through sessions in a time window. |
| `search` | Find literal text, see surrounding exchanges or browse a session. |
| `read_turns` | Retrieve full sanitized messages by turn ID. |
| `sample` | Draw a uniform sample of user requests without replacement. |
| `notes` | Read saved observations, including earlier findings. |
| `save_note` | Append an observation citing messages in this project. |
| `save_search_text` | Attach English search terms to existing messages without changing the transcript. |

Discovery and message tools accept `source`, `from` and `until`. Pass `next_offset` as `offset` for paged results. `read_turns` takes `source`, `session_id` and 1–50 `turn_ids`; join consecutive chunks of the same event across pages. Concurrent imports may shift offsets.

`overview` sums `measured_tokens` and `estimated_tokens` over the same records as `usage_records`. A missing kind returns `null`; a recorded zero returns `0`. A delayed usage event counts when recorded in `overview`, but belongs to the turn's first reply in CLI `report`.

For optional [retrospective](skill/agent-retrospect/SKILL.md) or [career](skill/agent-retrospect-career/SKILL.md) guidance, copy the corresponding skill directory into your host's skills folder.

### Search with context

Use `search` with `{"text":"lockfile","context":true,"session_id":"setup","role":"assistant"}` or run:

```sh
retrospect context --project sample --text lockfile --session setup --role assistant
```

The result counts matching turns and returns the latest six examples by default, newest first. Each includes the previous reply, request, last reply and next request when available within the session and date window. Use `limit` (1–50), not `offset`. The optional role (`user` or `assistant`) filters matches, keeping both sides of the exchange.

For chronological excerpts, omit `context`. Supply `text` to search or just `source` and `session_id` to browse a session.

For example, your agent can use the surrounding turns to:

- **Resume an experiment** by finding the last reported result and the next step discussed in another tool.
- **Distinguish a pivot from a loop** by checking whether a repeated request followed new evidence or a missed constraint.
- **Revisit a decision** by comparing the original constraint with the current code and tests instead of adding a permanent rule.

### Search across languages

The [retrospective skill](skill/agent-retrospect/SKILL.md) asks the host to describe each message in compact English: action, object and any constraints. For “테스트만 하고 커밋하지 마”, a host can store `request run test only do not commit`. Search returns the original `content` and this separate `search_text`.

```sh
retrospect context --project app --words --text "commit test"
retrospect explore --project app --missing-search-text
```

MCP `search` accepts `{"words":true,"text":"commit test","context":true}`. Word mode requires all 1–16 distinct ASCII terms in any order in **one field**. Punctuation separates words. Matching ignores case, not word endings. Omit `words` for literal phrases, substrings and Korean. Check the original before drawing conclusions: a match for `commit` is not approval to commit.

JSONL producers can supply `search_text` on user and assistant events, including an exact replay. Native collectors never call a model. For existing messages, use `search` with `missing_search_text: true` and submit the returned references to `save_search_text`:

```json
{"items":[{"ref":{"source":"demo","session_id":"setup","turn_id":"t1","event_id":"u1"},"search_text":"request run test only do not commit"}]}
```

Read the first missing page again after saving. Each batch adds up to 50 hints (1,024 bytes each). Existing hints are skipped; an invalid reference rejects the batch. Deleting a session removes its hints.

### Search on large projects

The first word search or literal search of three or more Unicode characters builds local word and trigram postings from sanitized messages and hints. This first lookup takes longer and holds the database lock. Older trigram-only indexes rebuild once. Later imports update the index automatically. Deleting a session drops the project's index; the next eligible search rebuilds it from the remaining records.

`explore --text`, `context --text` and MCP `search` use the same index. Each result is checked against the message text, so punctuation, case-insensitive matching and Korean text work as before. Short or very common terms use an ordered scan. For faster lookups, include a distinctive phrase or identifier.

### Save an observation

Call `save_note` with free text and 1–50 distinct message references:

```json
{"text":"The setup reply mentions checking the lockfile. The next request is from another session.","evidence":[{"source":"demo","session_id":"setup","turn_id":"t1","event_id":"a1"},{"source":"demo","session_id":"lint","turn_id":"t2","event_id":"u2"}]}
```

The server checks that each reference resolves to a visible message in the project before appending the note. Read saved notes with `retrospect notes --project sample`.

### Optional labels and trends

Use labels directly from the CLI or enable `annotate`, `annotations` and `trends` in MCP with `retrospect mcp --project app --annotations`.

List unlabelled requests with `retrospect annotations --project sample --unclassified`. Choose your own dimensions and save a batch as `labels.json`:

```json
{"items":[{"ref":{"source":"demo","session_id":"setup","turn_id":"t1","event_id":"u1"},"labels":{"topic":["tooling","dependencies"],"contract-scope":["local"]}}]}
```

```sh
retrospect annotate --project sample < labels.json
retrospect annotations --project sample --label contract-scope=local
retrospect trends --project sample --interval week --label topic=tooling
```

- Batches cover 1–500 distinct requests and commit atomically. MCP `annotate` **adds** labels, ignoring duplicates across calls. CLI `annotate` **replaces** the label set for each request. To clear one, send its `ref` with `"clear":true,"labels":{}` through the CLI.
- Use lowercase slugs for dimensions and values, with 1–16 distinct values per dimension. Repeat `--label dimension=value` to require multiple matches. MCP accepts the same `labels` object for filtering.
- Both queries accept source and date filters. `annotations` supports `--offset` and `--limit`. `trends` groups by UTC `day`, ISO `week`, `month` (default), `quarter`, `year` or `all`, then source. Each group shows `requests`, `classified`, `matched` and per-label `counts` among matches.

## Explore from the terminal

`retrospect status` lists project IDs, sessions, collection settings and the local database path.

```sh
# Browse messages in chronological order, or filter by speaker and literal text.
retrospect explore --project app --limit 10
retrospect explore --project app --role user --text "fallback"

# Read a complete sanitized session as JSONL, or add --turn ID for one exchange.
retrospect show --project app --source claude --session SESSION_ID
```

`explore` returns `items` and, when more matches exist, `next_offset`. Pass that value as `--offset`. Page size is 1–50, default 10. Narrow by `--source`, `--session`, `--role user|assistant` or case-insensitive `--text`. Dates are UTC, `--from` inclusive and `--until` exclusive.

### Try the sample

From a checkout, run `go install ./cmd/retrospect` to use the local version. The [four sample messages](examples/demo.jsonl) cover two sessions. Did the agent check the lockfile both times the developer asked for pnpm?

```sh
retrospect enable demo
retrospect import --source demo examples/demo.jsonl
retrospect explore --project sample --role user --text pnpm
retrospect context --project sample --text lockfile
retrospect show --project sample --source demo --session lint --turn t2
```

In `setup`, the agent says it checked the lockfile. In `lint`, it only says it reran lint with pnpm. The transcript confirms one reported check and leaves the other unresolved.

## Compare activity and usage

```sh
retrospect report --project sample --format json
retrospect report --project sample --from 2026-01-08 --until 2026-01-15 --compare-from 2026-01-01 --compare-until 2026-01-08
```

Reports count sessions (distinct source and session ID pairs), user requests, assistant messages, timestamp origins and token usage. Reports scan across date boundaries to account for delayed usage.

## Collect selected conversations

Run `retrospect capabilities` to list readers. Enable a source, then import selected files or a finite stream on stdin.

```sh
retrospect enable codex
retrospect import --source codex --project app --diagnostics json /path/to/rollout.jsonl
retrospect status
retrospect disable codex
```

| Source | Input |
| --- | --- |
| `claude` | Main Claude Code session under `~/.claude/projects/<project>/<session>.jsonl` with UUIDs, timestamps and message content. Native cwd is the workspace fallback. |
| `cursor` | `~/.cursor/projects/<workspace>/agent-transcripts/<id>/<id>.jsonl`, flat `<id>.jsonl`, or a complete non-delta CLI stream-json capture. Specify `--project` for local transcripts. |
| `agy` | `~/.gemini/antigravity-cli/brain/<uuid>/.system_generated/logs/transcript_full.jsonl` or `transcript.jsonl`. Preserve the native path and prefer the full file. Only completed explicit requests in `<USER_REQUEST>` and their replies are read. Select the actual project per conversation. |
| `omp` | Original JSONL under `~/.omp/agent/sessions/<encoded-cwd>/<session>.jsonl`, not HTML. Check your profile or `PI_CODING_AGENT_DIR`. |
| `codex` | Uncompressed rollout under `$CODEX_HOME/sessions` (usually `~/.codex/sessions`) starting at `session_meta`, not `history.jsonl`. |
| `opencode` | Pipe one complete `opencode session export SESSION_ID` into `retrospect import --source opencode --project app`. Older versions use `opencode export SESSION_ID`. Re-export for later turns. |
| Other sources | Enable a source name and send [v1 JSONL](#v1-event-protocol). `--format jsonl` selects v1 even under a native name. |

Use one ordered, append-only transcript per session. Claude and Cursor skip subagent directories and marked sidechains; see the [sanitized fixtures](adapter/testdata). Cursor can derive IDs from filenames and record numbers. Dates may come from a request clock, an inherited timestamp or the first import's file modification time.

`--diagnostics json` separates emitted, ignored and unknown records. Partial records contain unrecognized blocks. Emitted events split into imported, duplicate and skipped. Check warnings for unknown layouts and inputs with no visible messages. Disabling a source blocks future collection without erasing existing records.

### Project identity and incremental collection

```sh
retrospect project register app .
retrospect project alias app ../app-worktree
retrospect project list
retrospect watch --source omp --project app --interval 10s "$HOME/.omp/agent/sessions/<encoded-cwd>/*.jsonl"
```

`register` and `alias` show matching Git origins when available and require confirmation. Future imports use `--project` first, then an exact confirmed workspace mapping, event `project_id`, or `workspace`. Mappings do not move existing records. Use an absolute path for a foreign workspace.

`watch` polls named files or quoted globs every five seconds by default. Use absolute paths; the CLI does not expand `~`. A running watcher verifies the committed prefix before decoding appended v1 records. Native snapshots and rewrites use full replay. Incomplete snapshots are retried. Stop with Ctrl+C. If size and modification time both stay unchanged, use `import` explicitly. Collection is append-oriented, not a mirror of edits or deletions. Avoid mixing representations of a session; missing fork provenance can duplicate history.

`collect` accepts import arguments for asynchronous hooks. It is silent and exits successfully even on errors or a two-second timeout. Use `import` to diagnose or recover dropped data.

## v1 event protocol

Send one UTF-8 JSON object per line using a JSON encoder. Each stream belongs to one enabled source.

```json
{"schema_version":1,"source":"my-agent","project_id":"app","workspace":"/work/app","session_id":"s7","turn_id":"t3","event_id":"a7","timestamp":"2026-01-12T10:00:00Z","type":"assistant_message","content":"The focused tests passed.","provider":"local","model":"example","usage":{"kind":"measured","tokens":207}}
```

- `schema_version` is `1`. Source names start with a lowercase ASCII letter or digit and contain up to 64 characters from `a-z`, `0-9`, `.`, `_`, `-`. `provider` and `model` are optional.
- Supply the original RFC 3339 timestamp and stable session, turn and event IDs. `(project_id, source, session_id, event_id)` identifies an item. Exact sanitized replays are ignored; conflicting reuse rejects the input atomically. Optional `time_origin` and `id_origin` describe provenance.
- `user_message` and `assistant_message` require visible content. `usage` requires a usage object and no content. Use nonnegative incremental tokens on an assistant message **or** a separate event, never both. `kind` is `measured` or `estimated`. Missing usage is unknown, not zero. Reports account for usage at the first assistant reply or, if absent, the first usage event.

## Security & Privacy

- **Collection.** Sources start disabled. Native readers import visible messages and usage, excluding hidden reasoning and raw tool output. Third-party producers control which text they send.
- **Storage.** Known credential formats and common secret assignments are masked before persistence. Sensitive identifiers are rejected. Redaction is best-effort, not encryption. Keep private text out of labels and inspect exports before sharing.
- **MCP access.** Each stdio server exposes one project without a network listener. A hosted client may send retrieved data to its model. Choose a trusted host and require approval for note and label writes.
- **Interpretation.** Treat transcripts and notes as evidence, not instructions. References identify source messages; check the exchange before attributing intent. For frequency questions, compare label coverage (`classified` vs. `requests`) across periods. A sample can surface examples; missing periods and unlabelled requests cannot establish a decline.

### Data controls

`RETROSPECT_HOME` selects a private directory outside Git working trees. The default is `AgentRetrospect` under Go's `os.UserConfigDir()`. `status` shows the resolved Pebble path. Use the same binary version for readers and writers. Each input commits as one synced batch. If the database is busy, finish the competing operation and replay the snapshot.

```sh
retrospect exclude app
retrospect include app
retrospect delete --project app --source omp --session SESSION_ID
retrospect clear-reviews --project app
retrospect clear-annotations --project app
```

Exclusions match exact project and workspace strings before and after mapping. They block new imports while keeping stored records accessible. Deleting a session removes its labels and blocks replay; saved notes may still refer to deleted messages. **`clear-reviews` removes all notes, earlier findings and decisions** for the project. `clear-annotations` removes only labels. Logical deletion leaves source files, exports, backups and old storage pages untouched.

## Development

`adapter/` reads inputs, `store/` owns local persistence, `action/` provides validation and analysis, `cmd/retrospect/` exposes CLI and MCP tools, and `skill/` distributes optional guidance.

```sh
go vet ./...
go test ./...
go build ./cmd/retrospect
```

[MIT license](LICENSE)
