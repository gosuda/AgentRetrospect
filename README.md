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

| Question | MCP tools |
| --- | --- |
| What's available, and what's missing? | `overview`, `list_sessions`, `sample` |
| Where did we discuss this? | `search` with `text` and optional `role` |
| What happened before and after? | `context` with `text` for surrounding exchanges, `read_session` for excerpts, `read_turns` for full messages |
| Did similar wording recur? | `patterns`, `context` |
| How did a theme change? | `annotations`, `trends`; `annotate` to label selected requests |
| What did we learn? | `findings`, `save_finding` |
| What did the developer actually approve? | `brief`, `experiments` |
| What guidance can the agent use? | `playbook` (default: `retrospect`), or `playbook` with `{"name":"career"}` |

Discovery and message tools accept `source`, `from` and `until`. For paged results, pass `next_offset` as `offset`. `read_turns` takes `source`, `session_id` and 1–50 `turn_ids`; join consecutive chunks of the same event across pages. Concurrent imports may shift offsets. A sample can suggest a question, not establish a frequency.

### Optional skills

The [retrospective skill](skill/agent-retrospect/SKILL.md) helps an agent investigate open questions. The [career skill](skill/agent-retrospect-career/SKILL.md) separates demonstrated skills from preferred work and private reflection from a public resume. For example:

> Which problems do I choose to revisit across projects? Look for a counterexample. Then draft a resume section from work I can substantiate, without assuming I want a job in every technology I've used.

```sh
retrospect skill
retrospect skill career
retrospect skill --install "$HOME/.agents/skills"
retrospect skill career --install "$HOME/.agents/skills"
```

Printing or installing a skill distributes instructions, not transcripts. Each gets its own `SKILL.md` under the selected directory. Existing files are never overwritten. Installation grants no permissions.

## Keep interpretations optional

Sometimes the conversation itself answers the question. Save a finding when it will spare someone another investigation. Use labels when you need counts. Share an approved plan when another agent needs to act on it. These tools work independently.

### Remember an observation

If an insight will matter later, keep the evidence that could change your mind. With consent, an MCP client can call `save_finding` directly without a matching pattern, label or proposed experiment:

```json
{"analyst":"reviewer","observation":"The setup reply mentions checking the lockfile. The next request is from another session.","evidence":[{"source":"demo","session_id":"setup","turn_id":"t1","event_id":"a1"},{"source":"demo","session_id":"lint","turn_id":"t2","event_id":"u2"}]}
```

The server verifies the project and message references, not the interpretation. `analyst` is self-reported. Add `counter_evidence`, `hypothesis`, `experiment` or `evaluation` when useful. A verified `pattern_id` can stand in for supporting references. Supply at most 50 unique references across both lists. Use `retrospect findings --project sample` to read notes. Findings never enter `brief` automatically.

### Compare a theme over time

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

### Investigate repeated requests

For a single decision, `context --text TERM` searches requests and replies directly, without a report. It returns the number of matching turns and the latest six examples by default, newest first. Each includes the preceding reply, request, last reply and next request when available within the session and date window. A follow-up is not necessarily a correction. Use a distinctive literal term, such as a function name. The CLI does not infer intent or monitor your editor.

For recurring language, reports provide counts and evidence rather than generating rules. The former `suggestion` field has been removed from pattern JSON.

```sh
retrospect report --project sample --format json --min 1
retrospect report --project sample --from 2026-01-08 --until 2026-01-15 --compare-from 2026-01-01 --compare-until 2026-01-08
retrospect context --project sample --pattern PATTERN_ID --limit 6
```

Reports detect repeated wording, corrections and retries. They recognize common English and Korean request forms, not arbitrary semantic equivalence. A retry chain stays within a source and session and includes the initial attempt. The default threshold is two occurrences in either window. Markdown links lead to excerpts; JSON includes stable project-scoped IDs. `context` samples adjacent replies. Reports scan across date boundaries for retry context and delayed usage; the first ordered read builds a local timeline index.

### Try a change only when it helps

```sh
retrospect review --project sample
retrospect review --project sample --finding FINDING_ID
retrospect brief --project sample
retrospect history --project sample
```

`review` is an opt-in conversation about a pattern or a saved finding. Mark intentional repetition `normal` or `try` a reversible change. `/skip` defers and `/quit` exits. Only an explicit `yes` saves a decision. `brief` shares active and retained plans without private rationale or excerpts. Revisit with `--pattern ID` or `--finding ID` to `keep`, `revise` or `stop`. Pattern comparisons use the decision time, not proof that the change was applied. Findings require manual reassessment.

Optional `--coach /path/to/trusted-program` enables `/ask QUESTION` during review. Only `/ask` sends the displayed evidence and discussion as JSON on stdin. The executable runs with your privileges, without a shell, and may send data outside your machine. Timeout: 60 seconds; reply limit: 64 KiB. Its advice is not approval.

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

Exclusions match exact project and workspace strings before and after mapping. They block new imports, not access to stored records. Session deletion leaves an ID marker to prevent replay. `clear-reviews` removes findings and decisions but preserves labels. `clear-annotations` removes only the selected project's labels, leaving messages, findings and decisions intact. Neither modifies original files or exported reports. Logical deletion does not erase backups or old storage pages.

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
