# AgentRetrospect

**Zero-DB multi-agent conversation evidence, 1-file-per-rule Git judgment vault, and post-delivery recurrence tracking in a single pure-Go binary.**

Git history shows what shipped; the reasons an approach was rejected, an external fallback was kept, or a pass-through wrapper was cut stay scattered across local coding-agent transcripts. `retrospect` links local conversation evidence to falsifiable engineering rules without any embedded database engine, LLM SDK, background daemon, or API key (`CGO_ENABLED=0`, sole external dependency: `github.com/modelcontextprotocol/go-sdk`).

## Architecture

1. **Zero-DB Local Evidence Store (`<RETROSPECT_HOME>/`)**:
   - Normalizes and secret-redacts transcripts from **Codex, Claude Code, Cursor, Antigravity CLI (`agy`), Oh My Pi (`omp`), OpenCode, and canonical JSONL** into append-only per-project streams (`projects/<hash>.jsonl`) paired with an atomically replaced `state.json`.
   - Readers (`query`, `mcp`) do not block writers. Writers hold an OS lock on `state.lock`; the file remains after the lock is released. An interrupted final JSONL record is discarded on the next append. Corrupt complete records cause an error.
   - Synthetic review dumps, IDE context blocks, and system reminders are classified once at ingestion (`origin: "system"`) so they never pollute human steering counts or rule evaluations.
2. **1-Rule = 1-JSON Git Vault (`<vault>/<owner>/{global,traits,projects}/<topic>/<id>.json`)**:
   - Unapproved rule candidates live exclusively in local `state.json` (`candidates`)—never creating untracked `.staging/` files in Git.
   - Once accepted (`retrospect rule accept`), each rule is stored as a conflict-free, deterministic JSON file carrying an immutable SHA-256 `Revision`, observable `verify` probe, supporting `citations`, and false-positive `counterexamples`.
   - Host instructions (`AGENTS.md`, `CLAUDE.md`, `~/.agents/rules/`, `~/.gemini/config/rules/`) and context-isolated verifier prompts are rendered **one-way** into Markdown while recording exact host delivery intervals (`[start_at, end_at)`).

Package DAG (enforced by [`layer_dag_test.go`](layer_dag_test.go)):
- `core` (L0, pure Go stdlib): domain types, secret/path redactor, canonical project/monorepo IDs, Unicode word/prefix matcher, crash-safe atomic file I/O.
- `ingest`, `local`, `vault` (L1 siblings, zero lateral imports): log decoders & Git/worktree detector, lock-free local JSONL/state engine, and Git JSON vault + one-way Markdown/skill renderer.
- `cmd/retrospect` (L2): CLI, 5-tool stdio MCP server, isolated Zone-X evaluator (`codex` / `gh`), and optional 5-minute OS scheduler.

---

## Quick Start

```sh
go install github.com/gosuda/AgentRetrospect/cmd/retrospect@latest
```

Bind a checkout, enable your coding agents, and ingest local logs:

```sh
retrospect bind . --user gosunuts --source codex,claude,agy --trait go
retrospect sync --workspace . --offline
```

Use `bind` to change collection exclusions and persistent checkout traits. `sync --workspace` uses the binding without replacing it; `--trait` on `sync` applies to that run only. `bind --auto off` revokes only sources enabled by automation.

`sync --dry-run` previews host and checkout changes without importing logs or publishing. It cannot be combined with `--file`, `--stdin`, `--skills-dir`, or `--auto-tick`.

Search causal turn neighborhoods (`prior_request`, `previous_reply`, `request`, `last_reply`, `next_request`) across languages using unordered Unicode words and `stem*` prefixes:

```sh
retrospect query --project github.com/gosuda/portal-tunnel --context --words "wrapper* 없애*"
retrospect query --project github.com/gosuda/portal-tunnel --stats
```

---

## CLI Reference (6 Domain Commands + `mcp`)

| Command | Responsibility |
| --- | --- |
| `retrospect bind` | Bind a checkout/monorepo path to a canonical `project_id` + `traits`, enable/disable sources, set default `--user` / `--vault`, or toggle 5-minute OS automation (`--auto on\|off\|status`). |
| `retrospect sync` | Incrementally scan local agent logs (or `--file` / `--stdin`), pull org rules bloblessly from `gosuda/0`, render host/checkout rules + bundled skills, and optionally `--propose`, `--estimate`, `--verify-prs`, or `--publish` privacy-safe aggregates to `gosuda/1`. |
| `retrospect query` | Search messages, turn neighborhoods (`--context`), unabridged turns (`--turn`), session pages (`--sessions`), random samples (`--sample`), token/steering metrics (`--stats`), or `--delete-session`. |
| `retrospect rule` | Manage rule lifecycle: `list` (`--staged`, `--role verifier`, `--format markdown`), `stage`, `accept`, `drop`, `candidates`, `promote`, `mechanize`, and `personal` (private checkout mount). |
| `retrospect observe` | Close the feedback loop: `candidates` (post-approval `Watch` hits + delivery timestamps), `record` (`violation \| ok \| exception \| unrelated \| uncertain`), `health`, `reflect` (private excerpt-free collaboration prompts & decision contrasts), `benchmark` (offline heuristic evaluation on synthetic or local JSONL), `telemetry`, and `org-report`. |
| `retrospect verify` | Run an intent-blind, context-isolated check on a GitHub `PR_URL` (pinned `baseRefOid...headRefOid` + raw git blobs) or local `BASE..HEAD` revision range. |
| `retrospect mcp` | Serve the project-scoped stdio MCP server (`retrospect mcp --project ID`). |

---

## MCP Server (5 Tools + `assess_pr` Prompt)

```json
{
  "mcpServers": {
    "retrospect": {
      "command": "retrospect",
      "args": ["mcp", "--project", "github.com/gosuda/portal-tunnel"]
    }
  }
}
```

| Tool | Purpose |
| --- | --- |
| `query_history` | Search messages (`words: true` or literal substrings), turn neighborhoods (`mode: "context"`), sessions (`mode: "sessions"`), random samples (`mode: "sample"`), or token & steering stats (`mode: "stats"`). |
| `read_turns` | Read unabridged sanitized messages for 1–50 `turn_ids` in a session (chunked cleanly at 2,048 UTF-8 bytes). |
| `get_rules` | Mount active rules (`role: "implementer" \| "verifier"`; setting `source` records a delivery receipt), search rules (`mode: "list"`, `staged: true`), or list `candidates`. |
| `stage_rule` | Verify citations against local history and stage a candidate rule locally without touching Git. |
| `observe_rule` | Check post-delivery recurrence (`mode: "health"`), inspect `Watch` `candidates`, `record` an explicitly reviewed human outcome, or run private excerpt-free collaboration reflection (`mode: "reflect"`). |

Install bundled skills (`agent-retrospect`, `agent-retrospect-pr`, `agent-retrospect-career`) with SHA-256 baseline protection for local edits:

```sh
retrospect sync --skills-dir ~/.gemini/config/skills
retrospect sync --skills-dir ~/.claude/skills
```

---

## Trust & Privacy Boundaries

- **Zone L (`RETROSPECT_HOME`, `0700`/`0600`)**: Holds `state.json`, per-project `events.jsonl`, and private PR verification reports (`reviews/`). Refuses initialization inside any Git working tree.
- **Zone V (Portable Git Vault)**: Contains only structured engineering rules (opaque citation IDs, zero raw transcripts) and statically verified aggregate telemetry snapshots (zero workstation paths, zero secrets, zero rule prose). Shared workspace files receive `<org>` rules only; private member project rules load via `retrospect rule personal`.
- **Zone X (Opt-in Isolated Subprocess)**: Runs `codex exec` in a fresh read-only empty temporary directory with MCP servers disabled, scrubbed of paths/UUIDs/session IDs, and pinned to immutable Git commit/blob OIDs.
