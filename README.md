# AgentRetrospect

**Automate the work around human judgment.**

AgentRetrospect is a local CLI and MCP server that lets your coding agent search conversations across tools and sessions. Your agent can recover why you made a decision, compare it with the situation today and bring you the trade-offs without asking you to reconstruct the history.

Short feedback loops are valuable. Seeing a prototype may change what you want. Digging through old sessions to explain the same constraint again costs time you could spend making that choice.

## What still needs your judgment?

Suppose your agent proposes removing a compatibility layer. Instead of tracking down the original discussion yourself, ask:

> Find out why we kept this layer. What alternatives did we reject, and which assumptions still hold? Check the current code against the discussion and show me what I need to decide.

A useful answer might be:

> We kept the old protocol because a partner couldn't upgrade. The new client no longer needs it, but our tests only cover clients we ship. I found no confirmation that the partner has upgraded. We can simplify the internal adapter independently. The open question is how long we're willing to support the old protocol.

**AgentRetrospect** supplies the saved exchanges, timestamps and source references. **Your agent** interprets them and checks the current code with its own tools. **You** decide what commitment to make. An earlier decision explains a constraint; it doesn't settle whether that constraint still applies.

The CLI needs no model, API key or background service. It never edits your project instructions.

[Try the demo](#try-it-on-four-messages) · [Connect your agent](#explore-with-your-current-agent) · [Import your own history](#collect-selected-conversations) · [Data controls](#data-controls)

## Try it on four messages

With Go 1.25+ and your Go bin directory on `PATH`, run from this checkout:

```sh
go install ./cmd/retrospect
retrospect enable demo
retrospect import --source demo examples/demo.jsonl
retrospect explore --project sample --text pnpm --role user
retrospect context --project sample --text lockfile
retrospect show --project sample --source demo --session setup --turn t1
```

The [sample](examples/demo.jsonl) contains two requests to use pnpm, one in `setup` and one in `lint`. The first reply says the agent checked the lockfile. Nothing shows that the second session had access to that exchange. Before turning a repeated request into a rule, ask whether the next agent could have found the answer in the repository.

Use `go run ./cmd/retrospect` instead of `retrospect` without installing. To install the latest published version outside a checkout, use `go install github.com/gosuda/AgentRetrospect/cmd/retrospect@latest`.

## Explore from the terminal

`retrospect status` lists project IDs, sessions, collection settings and the local database path. Pick a project and start wherever your question leads:

```sh
# Browse visible exchanges in chronological order, without a search term.
retrospect explore --project sample --limit 2

# Find a literal phrase in replies, even if it occurs late in a long message.
retrospect explore --project sample --text lockfile --role assistant

# Compare the actual requests in a time window.
retrospect explore --project sample --from 2026-01-01 --until 2026-01-10 --role user

# Read a complete sanitized session as JSONL.
retrospect show --project sample --source demo --session lint
```

`explore` returns JSON with `items` and, when more matches exist, `next_offset`. Pass that value as `--offset`. Page size is 1–50, default 10. Narrow by `--source`, `--session`, `--role user|assistant`, or case-insensitive `--text`. Search shows one excerpt per matching message, around its first match. Use `show` for exact wording. Neither command requires annotations. Dates are UTC, `--from` inclusive and `--until` exclusive.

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

The server exposes one project and opens no network listener. **A hosted MCP client may send retrieved messages to its model.** Choose the project and host deliberately. Treat transcript text as evidence, not commands.

Try asking your agent to investigate an interruption in your workflow:

> Look at the last few times I stopped an implementation to change direction. Where had I already supplied the missing information? Where did seeing the result change my mind? Show me the exchanges that make the difference clear.

The first case suggests work the agent could take over. The second is a reason to keep the feedback loop short.

The default server exposes seven tools:

| Tool | Use |
| --- | --- |
| `overview` | Count visible messages, sessions and usage records by source. |
| `list_sessions` | Page through sessions in a time window. |
| `search` | Find literal text, see surrounding exchanges or browse a session. |
| `read_turns` | Retrieve full sanitized messages by turn ID. |
| `sample` | Draw a uniform sample of user requests without replacement. |
| `notes` | Read saved observations, including earlier findings. |
| `save_note` | Append an observation citing messages in this project. |

Discovery and message tools accept `source`, `from` and `until`. Pass `next_offset` as `offset` for paged results. `read_turns` takes `source`, `session_id` and 1–50 `turn_ids`; join consecutive chunks of the same event across pages. Concurrent imports may shift offsets.

### Search with context

Use `search` with `{"text":"lockfile","context":true}` or run `retrospect context --project sample --text lockfile`. The result counts matching turns and returns the latest six examples by default, newest first. Each includes the previous reply, request, last reply and next request when available within the session and date window. Use `limit` (1–50), not `offset`. A `role` filter applies to matches, not their neighbors.

For chronological excerpts, omit `context`. Supply `text` to search or just `source` and `session_id` to browse a session.

### Save an observation

With permission, call `save_note` with free text and the references that support it:

```json
{"text":"The setup reply mentions checking the lockfile. The next request is from another session.","evidence":[{"source":"demo","session_id":"setup","turn_id":"t1","event_id":"a1"},{"source":"demo","session_id":"lint","turn_id":"t2","event_id":"u2"}]}
```

The server masks known secrets and checks that 1–50 distinct references resolve to visible messages in the project. It does not verify the interpretation. Notes are append-only through MCP and never become approved instructions. Use `retrospect notes --project sample` to read them locally. Session deletion can leave references unresolved.

### Optional labels and trends

CLI label commands are always available. To expose `annotate`, `annotations` and `trends` in MCP, start the server with `retrospect mcp --project app --annotations`. The default server cannot write labels.

Choose dimensions **after** seeing the evidence. For example, the distinction between a local convention and an external contract might be more informative than a generic task type. `retrospect annotations --project sample --unclassified` lists candidate request references. Save a batch like this as `labels.json` outside the repository:

```json
{"items":[{"ref":{"source":"demo","session_id":"setup","turn_id":"t1","event_id":"u1"},"labels":{"topic":["tooling","dependencies"],"contract-scope":["local"]}}]}
```

```sh
retrospect annotate --project sample < labels.json
retrospect annotations --project sample --label contract-scope=local
retrospect trends --project sample --interval week --label topic=tooling
```

- Labels are separate from the original events. Batches cover 1–500 distinct user requests and commit atomically. MCP `annotate` **only adds** labels: existing values survive, repeated values across calls are ignored and exceeding the per-dimension limit rejects the batch. Require host approval for writes if unwanted additions could distort your analysis.
- CLI `retrospect annotate` **replaces** all labels on each specified request. To clear one, send its `ref` with `"clear":true,"labels":{}` through the CLI. Reimport preserves labels; deleting a session removes them.
- Use lowercase slugs for dimension names and values (same syntax as source names), with 1–16 distinct values per dimension. Keep private text out of labels. `--label dimension=value` is repeatable. `--task`, `--intent`, `--topic`, `--principle` and `--stance` are convenient filters for common dimensions. All supplied values must match. MCP accepts the same `labels` object for filtering.
- Both queries accept source and date filters. `annotations` pages through references with `--offset` and `--limit`. `trends` groups by UTC `day`, ISO `week`, `month` (default), `quarter`, `year` or `all`, then source. Each group shows `requests`, `classified` (any labels), `matched` and per-label `counts` among matches. With no label filters, all requests match. Counts can overlap. Missing periods mean no observations, and partial labeling is not evidence of low interest.

## Compare activity and usage

```sh
retrospect report --project sample --format json
retrospect report --project sample --from 2026-01-08 --until 2026-01-15 --compare-from 2026-01-01 --compare-until 2026-01-08
```

Reports count sessions (distinct source and session ID pairs), user requests, assistant messages, timestamp origins and token usage. They contain no conversation excerpts or inferred intent. The first ordered read builds a local timeline index. Reports scan across date boundaries to account for delayed usage.

## Upgrading from the review workflow

- Use `explore` and `context --text` instead of `report --min` and `context --pattern`. Pattern IDs and classifications are no longer generated. MCP `search` replaces `read_session` and `context`.
- Use `notes` and `save_note` instead of `findings` and `save_finding`. Earlier findings appear as notes with their original record under `legacy`; pattern-only findings may lack message references. Existing records are not rewritten.
- `retrospect history --project app` exports earlier review decisions, including private rationale. `retrospect brief --project app` lists only previously approved active plans. These are read-only CLI views. The interactive `review`, external coach, and MCP `experiments` and `brief` tools have been removed. Manage new project instructions in your usual workflow.
- Skills are optional files, not embedded in the binary or exposed by MCP. Instead of `retrospect skill` or `playbook`, copy the [retrospective](skill/agent-retrospect/SKILL.md) or [career](skill/agent-retrospect-career/SKILL.md) skill directory to your host's skills folder. Check for local edits before replacing an existing copy.

## Collect selected conversations

All sources start disabled. `enable` grants permission, not a machine-wide scan. Import explicit files or a finite stream on stdin. Use `retrospect capabilities` to inspect available readers.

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

Use one ordered, append-only transcript per session. Claude and Cursor skip subagent directories and marked sidechains; see the [sanitized fixtures](adapter/testdata). Cursor can derive IDs from filenames and record numbers. Dates may come from a request clock, an inherited timestamp or the first import's file modification time. Treat time comparisons accordingly. Native readers select visible text, not hidden reasoning or raw tool output.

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

## Data controls

`RETROSPECT_HOME` selects a private directory outside Git working trees. The default is `AgentRetrospect` under Go's `os.UserConfigDir()`. `status` shows the resolved Pebble path. Use the same binary version for readers and writers. Each input commits as one synced batch. If the database is busy, finish the competing operation and replay the snapshot.

```sh
retrospect exclude app
retrospect include app
retrospect delete --project app --source omp --session SESSION_ID
retrospect clear-reviews --project app
retrospect clear-annotations --project app
```

Exclusions match exact project and workspace strings before and after mapping. They block new imports, not access to stored records. Session deletion leaves an ID marker to prevent replay. **`clear-reviews` removes all notes, earlier findings and decisions** for the project but preserves labels. `clear-annotations` removes only labels, leaving messages, notes and decisions intact. Neither modifies original files or exported reports. Logical deletion does not erase backups or old storage pages.

Known credential formats and common secret assignments are masked before persistence. Sensitive identifiers are rejected rather than merged. Redaction is best-effort, **not encryption**. Review excerpts and reports before sharing them. Third-party producers are responsible for selecting visible text.

## Development

When considering a feature, ask **what work someone can stop doing without losing a meaningful choice**. A shorter conversation is not necessarily a better one. Recovering a forgotten constraint is useful even if it starts a longer discussion about whether that constraint still matters.

`adapter/` reads inputs, `store/` owns local persistence, `action/` provides validation and analysis, `cmd/retrospect/` exposes CLI and MCP tools, and `skill/` distributes optional guidance. Keep interpretations separate from the events they describe so another agent can revisit the evidence.

```sh
go vet ./...
go test ./...
go build ./cmd/retrospect
```

[MIT license](LICENSE)
