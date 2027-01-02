package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/insight"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=tester",
		"GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=tester",
		"GIT_COMMITTER_EMAIL=tester@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestCloneFreeSudaSyncAndMultiAgentLocalAutomation(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	t.Setenv("CODEX_HOME", "")

	// 1. Build simulated gosuda/0 (with parentless refs/suda/main) and gosuda/1 bare repositories.
	trunkBare := filepath.Join(t.TempDir(), "gosuda-0.git")
	userBare := filepath.Join(t.TempDir(), "gosuda-1.git")
	runGit(t, t.TempDir(), "init", "--bare", "--quiet", trunkBare)
	runGit(t, t.TempDir(), "init", "--bare", "--quiet", userBare)

	seedWork := t.TempDir()
	runGit(t, seedWork, "init", "--quiet")
	mustWrite := func(base, rel, body string) {
		t.Helper()
		p := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(seedWork, "net/portal-tunnel/main.go", "package main\nfunc main() {}\n")
	mustWrite(seedWork, "corp/retrospect-insights/gosuda/profile.yaml", "user: gosuda\nschema_version: 2\nscopes:\n  - global\n  - trait\n  - project\n")
	mustWrite(seedWork, "corp/retrospect-insights/gosuda/global/architecture.md", `---
user: gosuda
scope: global
topic: architecture
---

## [no-wrappers] Delete stateless pass-through wrappers

- **Impact**: maintainability
- **Rule**: Keep behavior on the state owner and delete pass-through wrappers.
- **Rejected**: Mechanical forwarding helpers with no state.
- **Trigger**: Splitting or refactoring Go packages.
- **Verify**: Trace option precedence and call sites from raw diff without reading PR narrative.
- **State**: active
- **Applied-At**: 2027-01-01T00:00:00Z
- **Watch**: "래퍼* 없애*"
- **Evidence**:
  - `+"`project=github.com/gosuda/portal-tunnel source=codex session=s0 turn=t0 event=u0`"+`
`)
	runGit(t, seedWork, "add", "-A")
	treeSHA := runGit(t, seedWork, "write-tree")
	// Create parentless snapshot commit matching gosuda/0's refs/suda/main contract.
	sudaMainCommit := runGit(t, seedWork, "commit-tree", treeSHA, "-m", "trunk snapshot")
	runGit(t, seedWork, "push", "--quiet", trunkBare, sudaMainCommit+":refs/suda/main")

	// 2. Simulate member laptop (alice) with NO gosuda/0 clone, existing personal Codex/Claude rules,
	// and local Codex + Antigravity + WebJjonku logs.
	aliceHome := t.TempDir()
	mustWrite(aliceHome, ".codex/AGENTS.md", "# Alice personal Codex instructions\nKeep concise.\n")
	mustWrite(aliceHome, ".claude/CLAUDE.md", "# Alice personal Claude instructions\nPrefer Go stdlib.\n")
	if err := os.MkdirAll(filepath.Join(aliceHome, ".gemini"), 0755); err != nil {
		t.Fatal(err)
	}

	mustWrite(aliceHome, ".codex/sessions/2027/01/rollout-1.jsonl", `{"type":"session_meta","payload":{"id":"cx-alice-1","cwd":"/Users/alice/gosuda-0/net/portal-tunnel"}}
{"type":"event_msg","timestamp":"2027-01-02T01:00:00Z","payload":{"type":"user_message","message":"불필요한 래퍼 없애"}}`)

	const agyUUID = "3571a0bf-379c-48ad-8e80-05439f717ded"
	mustWrite(aliceHome, ".gemini/antigravity-cli/brain/"+agyUUID+"/.system_generated/logs/transcript_full.jsonl",
		`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2027-01-02T02:00:00Z","content":"<user_information>\nCommand Working Directory: /Users/alice/0/ipc/hqq/HQQ\n</user_information>"}
{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2027-01-02T02:00:01Z","content":"<USER_REQUEST>Validate slot header</USER_REQUEST>"}
{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2027-01-02T02:00:05Z","content":"Validated slot header."}`)

	mustWrite(aliceHome, ".config/webjjonku/audit.jsonl",
		`{"timestamp":"2027-01-02T03:00:00Z","callId":"w1","chatId":"c_123456abcdef","tool":"get_agent_brief","status":"ok","workspace":"/Users/alice/0/net/portal-tunnel","summary":"brief"}
{"timestamp":"2027-01-02T03:00:10Z","callId":"w2","chatId":"c_123456abcdef","tool":"exec_command","status":"ok","workspace":"/Users/alice/0/net/portal-tunnel","summary":"go test ./..."}`)

	work := t.TempDir()
	runGit(t, work, "init", "--quiet")
	runGit(t, work, "remote", "add", "origin", "https://github.com/gosuda/portal-tunnel.git")
	mustWrite(work, "AGENTS.md", "Project rules\n")
	mustWrite(aliceHome, ".agents/insights/alice/private.txt", "must not leave this device")
	mustWrite(aliceHome, ".codex/sessions/private.jsonl", `{"type":"session_meta","payload":{"id":"private","cwd":"/Users/alice/personal/portal-tunnel"}}
{"type":"event_msg","timestamp":"2027-01-02T01:00:00Z","payload":{"type":"user_message","message":"래퍼 없애"}}`)
	for _, src := range []string{"codex", "agy", "webjjonku"} {
		invoke(t, "", "enable", src)
	}
	// 3. Run 'retrospect sync' against isolated local repositories.
	rawOut := invoke(t, "", "sync",
		"--user", "alice",
		"--org", "gosuda",
		"--home", aliceHome,
		"--trunk-url", trunkBare,
		"--user-url", userBare,
		"--snapshot", "2027-w01", "--project", "//net/portal-tunnel", "--publish",
		"--workspace", work,
	)
	var res OrgSyncResult
	if err := json.Unmarshal([]byte(rawOut), &res); err != nil {
		t.Fatalf("unmarshal sync result: %v\n%s", err, rawOut)
	}
	if !res.RemotePulled || res.ActiveRules != 1 || res.PushStatus != "land_requested" || res.Scan.TotalAdded == 0 {
		t.Fatalf("unexpected sync result: %+v", res)
	}

	// 4. Verify non-destructive multi-agent rule deployment & verifier probes.
	codexRules, err := os.ReadFile(filepath.Join(aliceHome, ".codex", "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(codexRules), "# Alice personal Codex instructions") ||
		strings.Contains(string(codexRules), "no-wrappers") {
		t.Fatalf("codex AGENTS.md lost personal rules or missed synced judgment:\n%s", string(codexRules))
	}
	claudeRules, err := os.ReadFile(filepath.Join(aliceHome, ".claude", "CLAUDE.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(claudeRules), "# Alice personal Claude instructions") ||
		strings.Contains(string(claudeRules), "no-wrappers") {
		t.Fatalf("claude CLAUDE.md lost personal rules or missed synced judgment:\n%s", string(claudeRules))
	}
	for _, name := range []string{"AGENTS.md", "CLAUDE.md", ".agents/rules/gosuda-judgment.md"} {
		raw, err := os.ReadFile(filepath.Join(work, name))
		if err != nil || !strings.Contains(string(raw), "[global:architecture#no-wrappers]") ||
			(name == "AGENTS.md" && !strings.Contains(string(raw), "Project rules")) {
			t.Fatalf("incorrect scoped file %s: %s %v", name, raw, err)
		}
	}
	verifier := invoke(t, "", "insight", "mount", "--user", "gosuda", "--project", "portal-tunnel", "--role", "verifier")
	if !strings.Contains(verifier, "Trace option precedence and call sites from raw diff") {
		t.Fatalf("missing workspace verifier probe: %s", verifier)
	}
	if _, err := os.Stat(filepath.Join(aliceHome, ".codex", "skills", "agent-retrospect-pr", "SKILL.md")); err != nil {
		t.Fatalf("expected skill installed in ~/.codex/skills: %v", err)
	}

	// 5. Verify suda-lander invariants on gosuda/1 refs/heads/land/retrospect-sync-alice:
	// - single root commit equal to sudaMainCommit
	// - net/portal-tunnel/main.go untouched
	// - ONLY corp/retrospect-insights/alice/** changed!
	roots := runGit(t, userBare, "rev-list", "--max-parents=0", "refs/heads/land/retrospect-sync-alice")
	if roots != sudaMainCommit {
		t.Fatalf("lander single-root invariant broken: got roots=%q, want %q", roots, sudaMainCommit)
	}
	changedPaths := runGit(t, userBare, "diff-tree", "-r", "--name-only", sudaMainCommit, "refs/heads/land/retrospect-sync-alice")
	const snapshot = "corp/retrospect-insights/alice/telemetry/2027-w01.json"
	if changedPaths != snapshot {
		t.Fatalf("publication must update only one snapshot: %s", changedPaths)
	}
	var snap insight.TelemetrySnapshot
	data := runGit(t, userBare, "show", "refs/heads/land/retrospect-sync-alice:"+snapshot)
	if err := json.Unmarshal([]byte(data), &snap); err != nil || snap.Totals.Requests != 1 || snap.Totals.Sessions != 1 ||
		strings.Contains(data, "래퍼") || strings.Contains(data, "stateless pass-through") ||
		len(snap.Projects) != 1 || snap.Projects[0].Project != "//net/portal-tunnel" || len(snap.Recurrence) != 1 ||
		snap.Recurrence[0].Candidates != 1 || snap.Recurrence[0].Confirmed.Relevant != 0 || len(snap.Recurrence[0].Projects) != 1 {
		t.Fatalf("tool activity or unrelated project in publication: %s (%v)", data, err)
	}
	portalBlob := runGit(t, userBare, "show", "refs/heads/land/retrospect-sync-alice:net/portal-tunnel/main.go")
	if !strings.Contains(portalBlob, "package main") {
		t.Fatalf("unrelated monorepo file lost in candidate tree: %q", portalBlob)
	}

	// 6. Second 'retrospect scan' skips unchanged files via scan_state.json.
	var scan2 ScanResult
	if err := json.Unmarshal([]byte(invoke(t, "", "scan", "--home", aliceHome)), &scan2); err != nil {
		t.Fatal(err)
	}
	if scan2.TotalAdded != 0 || len(scan2.Sources) != 3 {
		t.Fatalf("unexpected second scan: %+v", scan2)
	}
	for _, src := range scan2.Sources {
		if src.Files != 0 || src.Unchanged == 0 {
			t.Fatalf("unchanged source was replayed: %+v", src)
		}
	}
	mustWrite(aliceHome, ".config/webjjonku/audit.jsonl", `{"timestamp":"2027-01-02T04:00:00Z","callId":"w3","chatId":"c_123456abcdef","tool":"update_plan","workspace":"/Users/alice/0/net/portal-tunnel"}`)
	if err := json.Unmarshal([]byte(invoke(t, "", "scan", "--home", aliceHome)), &scan2); err != nil || scan2.TotalAdded != 1 {
		t.Fatalf("updated audit should add a single non-human event: %+v %v", scan2, err)
	}
}

func TestSyncRequiresExplicitBoundaries(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	home := t.TempDir()
	foreign := t.TempDir()
	runGit(t, foreign, "init", "--quiet")
	runGit(t, foreign, "remote", "add", "origin", "https://github.com/other/app.git")
	for _, args := range [][]string{
		{"--publish"}, {"--publish", "--project", "github.com/other/app"},
		{"--offline", "--workspace", foreign}, {"--offline", "--publish", "--project", "//net/app"},
	} {
		cmd := append([]string{"sync", "--home", home, "--user", "alice", "--dry-run"}, args...)
		if err := run(t.Context(), cmd, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted invalid sync boundary %v", args)
		}
	}
	invoke(t, "", "sync", "--home", home, "--user", "alice", "--dry-run")
	if files, err := os.ReadDir(home); err != nil || len(files) != 0 {
		t.Fatalf("dry run changed home: %v %v", files, err)
	}
	var local OrgSyncResult
	if err := json.Unmarshal([]byte(invoke(t, "", "sync", "--home", home, "--user", "alice", "--offline")), &local); err != nil ||
		local.PushStatus != "skipped" || local.SnapshotPath != "" || len(local.Scan.EnabledSources) != 0 {
		t.Fatalf("unexpected automatic collection or publication: %+v %v", local, err)
	}
}
