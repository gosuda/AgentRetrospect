package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
	"github.com/gosuda/AgentRetrospect/local"
	"github.com/gosuda/AgentRetrospect/vault"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func runCLI(t *testing.T, home, stdin string, args ...string) string {
	t.Helper()
	t.Setenv("RETROSPECT_HOME", home)
	var out, diag bytes.Buffer
	if err := run(t.Context(), args, strings.NewReader(stdin), &out, &diag); err != nil {
		t.Fatalf("retrospect %v failed: %v (diag: %s)", args, err, diag.String())
	}
	return out.String()
}

func gitExec(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestClosedLoopCLIMCPDeliveryAndRecurrence(t *testing.T) {
	home := t.TempDir()
	vaultDir := t.TempDir()
	t.Setenv("RETROSPECT_HOME", home)

	runCLI(t, home, "", "bind", "--user", "alice", "--vault", vaultDir, "--source", "agy,codex")

	// Import pre-rule history and post-rule history via canonical JSONL stdin.
	const stream = `{"project_id":"github.com/gosuda/app","source":"agy","session_id":"s-pre1","turn_id":"t1","event_id":"u1","timestamp":"2027-01-01T01:00:00Z","origin":"human","content":"Delete this redundant wrapper"}
{"project_id":"github.com/gosuda/app","source":"agy","session_id":"s-pre2","turn_id":"t1","event_id":"u1","timestamp":"2027-01-01T02:00:00Z","origin":"human","content":"Another wrapper appeared; remove wrapper"}
{"project_id":"github.com/gosuda/app","source":"agy","session_id":"s-post1","turn_id":"t1","event_id":"a0","timestamp":"2027-01-02T02:00:00Z","origin":"agent","model":"gemini-3","content":"Implemented direct call without wrapper."}
{"project_id":"github.com/gosuda/app","source":"agy","session_id":"s-post1","turn_id":"t2","event_id":"u2","timestamp":"2027-01-02T02:05:00Z","origin":"human","content":"Looks clean, remove old wrapper test fixture too"}`
	runCLI(t, home, stream, "sync", "--stdin", "--source", "agy", "--format", "jsonl")

	store, err := local.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	env := Env{Store: store, Cache: local.NewCache(store)}
	_, v, _, err := env.OpenVault("alice", vaultDir)
	if err != nil {
		t.Fatal(err)
	}

	// Connect in-memory MCP client and verify exact 5-tool surface.
	srv := buildMCPServer(env, "github.com/gosuda/app", "alice", v)
	ct, st := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = srv.Run(ctx, st) }()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	toolsRes, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var toolNames []string
	for _, tool := range toolsRes.Tools {
		toolNames = append(toolNames, tool.Name)
	}
	slices.Sort(toolNames)
	wantTools := []string{"get_rules", "observe_rule", "query_history", "read_turns", "stage_rule"}
	if !slices.Equal(toolNames, wantTools) {
		t.Fatalf("MCP tools = %v, want %v", toolNames, wantTools)
	}

	callTool := func(name string, args map[string]any) string {
		t.Helper()
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("MCP %s(%v) transport error: %v", name, args, err)
		}
		text := ""
		if len(res.Content) > 0 {
			if tc, ok := res.Content[0].(*mcp.TextContent); ok {
				text = tc.Text
			}
		}
		if res.IsError {
			t.Fatalf("MCP %s(%v) tool error: %s", name, args, text)
		}
		return text
	}

	// 1. Stage rule via MCP -> verify Git vault directory still has zero rule files!
	callTool("stage_rule", map[string]any{
		"scope":    "project",
		"id":       "no-wrappers",
		"title":    "Avoid stateless wrappers",
		"impact":   "maintainability",
		"rule":     "Call owning packages directly.",
		"rejected": "Single-caller pass-through wrappers.",
		"trigger":  "Adding helper functions.",
		"verify":   "Delete wrapper and check if any invariant changes.",
		"watch":    []string{"wrapper*"},
		"citations": []map[string]any{
			{"source": "agy", "session_id": "s-pre1", "turn_id": "t1", "event_id": "u1"},
		},
	})
	entries, _ := os.ReadDir(vaultDir)
	if len(entries) != 0 {
		t.Fatalf("staged candidate touched Git vault before approval: %v", entries)
	}

	// 2. Accept candidate via CLI -> writes JSON rule into vault.
	runCLI(t, home, "", "rule", "accept", "--user", "alice", "--vault", vaultDir, "--all")
	// Pin AppliedAt before s-post1 so post-rule recurrence window covers s-post1.
	ruleFile := filepath.Join(vaultDir, "alice", "projects", "app", "no-wrappers.json")
	rawRule, err := os.ReadFile(ruleFile)
	if err != nil {
		t.Fatal(err)
	}
	var saved core.Rule
	if err := json.Unmarshal(rawRule, &saved); err != nil {
		t.Fatal(err)
	}
	saved.AppliedAt = "2027-01-02T00:00:00Z"
	rewritten, _ := json.MarshalIndent(saved, "", "  ")
	if err := os.WriteFile(ruleFile, append(rewritten, '\n'), 0644); err != nil {
		t.Fatal(err)
	}

	// Record delivery before s-post1 (at 01:00Z on Jan 2).
	if err := store.ReplaceDeliveries(core.SurfaceMCP, "mcp", "github.com/gosuda/app", "agy", []string{saved.Revision()}, time.Date(2027, 1, 2, 1, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}

	// 3. Before explicit observation, Watch match is ONLY a candidate (verdict = insufficient_data).
	healthJSON := callTool("observe_rule", map[string]any{"mode": "health"})
	var healthResp struct {
		Items []core.RuleHealth `json:"items"`
	}
	if err := json.Unmarshal([]byte(healthJSON), &healthResp); err != nil || len(healthResp.Items) != 1 {
		t.Fatalf("unexpected health response: %s (%v)", healthJSON, err)
	}
	if h := healthResp.Items[0]; h.WatchCandidates != 1 || h.Verdict != "insufficient_data" {
		t.Fatalf("watch match treated as confirmed violation: %+v", h)
	}

	// 4. Estimate via mock Codex -> populates Estimated only; verdict stays insufficient_data.
	estN, err := env.EstimateOutcomes(ctx, v, "alice", []string{"github.com/gosuda/app"}, []string{"agy"}, nil, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), func(_ context.Context, prompt string) (string, error) {
		if strings.Contains(prompt, "s-post1") || strings.Contains(prompt, "github.com/gosuda/app") {
			t.Fatalf("leaked raw identifiers into estimate prompt: %s", prompt)
		}
		return `[[1,"violation"]]`, nil
	})
	if err != nil || estN != 1 {
		t.Fatalf("estimate failed: %d, %v", estN, err)
	}
	_ = json.Unmarshal([]byte(callTool("observe_rule", map[string]any{"mode": "health"})), &healthResp)
	if h := healthResp.Items[0]; h.Estimated.Violations != 1 || h.Verdict != "insufficient_data" {
		t.Fatalf("estimate altered confirmed verdict: %+v", h)
	}

	// 5. Explicit confirmation supersedes estimate and produces "holding" verdict.
	callTool("observe_rule", map[string]any{
		"mode":       "record",
		"ref":        "project:app#no-wrappers",
		"source":     "agy",
		"session_id": "s-post1",
		"turn_id":    "t2",
		"event_id":   "u2",
		"outcome":    "ok",
	})
	_ = json.Unmarshal([]byte(callTool("observe_rule", map[string]any{"mode": "health"})), &healthResp)
	if h := healthResp.Items[0]; h.Confirmed.OK != 1 || h.Verdict != "holding" {
		t.Fatalf("expected holding after explicit ok observation: %+v", h)
	}
}

func TestProposalScrubbingPRVerificationAndGitSync(t *testing.T) {
	home := t.TempDir()
	vaultDir := t.TempDir()
	store, err := local.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSources([]string{"codex"}, nil); err != nil {
		t.Fatal(err)
	}
	env := Env{Store: store, Cache: local.NewCache(store)}
	v, err := vault.Open(vaultDir, filepath.Join(home, "projects"))
	if err != nil {
		t.Fatal(err)
	}

	base := time.Date(2027, 1, 2, 1, 0, 0, 0, time.UTC)
	const proj = "github.com/gosuda/portal-tunnel"
	evs := []core.Event{
		{Project: proj, Workspace: `C:\Users\secretuser\portal-tunnel`, Session: "sess-alpha", Turn: "t1", ID: "u1", Time: base, Origin: core.OriginHuman, Content: "init"},
		{Project: proj, Workspace: `C:\Users\secretuser\portal-tunnel`, Session: "sess-alpha", Turn: "t2", ID: "u2", Time: base.Add(time.Minute), Origin: core.OriginHuman, Content: "Fix unchecked write error in C:\\Users\\secretuser\\portal-tunnel\\io.go"},
		{Project: proj, Workspace: `C:\Users\secretuser\portal-tunnel`, Session: "sess-beta", Turn: "t1", ID: "u1", Time: base.Add(2 * time.Minute), Origin: core.OriginHuman, Content: "start"},
		{Project: proj, Workspace: `C:\Users\secretuser\portal-tunnel`, Session: "sess-beta", Turn: "t2", ID: "u2", Time: base.Add(3 * time.Minute), Origin: core.OriginHuman, Content: "Propagate unchecked write failures"},
	}
	if _, err := store.AppendEvents("codex", "", nil, evs); err != nil {
		t.Fatal(err)
	}

	n, err := env.ProposeRepeatedRules(t.Context(), "alice", []string{proj}, []string{"codex"}, base.Add(-time.Hour), func(_ context.Context, prompt string) (string, error) {
		for _, secret := range []string{"secretuser", "sess-alpha", "sess-beta", "portal-tunnel"} {
			if strings.Contains(prompt, secret) {
				t.Fatalf("proposal prompt leaked %q: %s", secret, prompt)
			}
		}
		return `[{"id":"check-writes","title":"Propagate write errors","impact":"correctness","rule":"Check and return write errors.","rejected":"Ignoring write errors.","trigger":"I/O writes.","verify":"Fail writer in test.","watch":["unchecked writ*"],"refs":[1,2]}]`, nil
	})
	if err != nil || n != 1 {
		t.Fatalf("propose failed: %d, %v", n, err)
	}

	// Intent-blind PR verification with TOCTOU revision check.
	baseOID := strings.Repeat("a", 40)
	headOID := strings.Repeat("b", 40)
	blobOID := strings.Repeat("c", 40)
	calls := 0
	mockGH := func(_ context.Context, _ int, args ...string) ([]byte, error) {
		switch {
		case args[0] == "pr" && args[1] == "view":
			calls++
			return json.Marshal(prMeta{Number: 7, BaseRefOID: baseOID, HeadRefOID: headOID, State: "OPEN"})
		case strings.Contains(strings.Join(args, " "), "--jq"):
			return []byte(`[{"filename":"io.go","sha":"` + blobOID + `"}]`), nil
		case strings.Contains(strings.Join(args, " "), "/compare/"):
			return []byte("diff --git a/io.go b/io.go\n+_, _ = w.Write(p)\n"), nil
		case strings.Contains(strings.Join(args, " "), "/git/blobs/"):
			return []byte("package io\n"), nil
		default:
			return nil, errors.New("unexpected gh call")
		}
	}
	repPath, repBody, err := VerifyGitHubPR(t.Context(), v, []string{"gosuda", "alice"}, "https://github.com/gosuda/portal-tunnel/pull/7", store.ReviewsDir(), mockGH, func(_ context.Context, prompt string) (string, error) {
		if !strings.Contains(prompt, "+_, _ = w.Write(p)") {
			t.Fatalf("missing diff in verifier prompt: %s", prompt)
		}
		return "Verdict: revise (io.go:1 unchecked write)", nil
	})
	if err != nil || calls != 2 || !strings.Contains(repBody, "Verdict: revise") {
		t.Fatalf("PR verify failed: path=%s calls=%d err=%v", repPath, calls, err)
	}

	// Blobless bare-Git pull & single-blob telemetry publish test.
	trunkWork := t.TempDir()
	trunkBare := filepath.Join(t.TempDir(), "trunk.git")
	userBare := filepath.Join(t.TempDir(), "user.git")
	gitExec(t, trunkWork, "init", "--quiet")
	gitExec(t, filepath.Dir(trunkBare), "init", "--bare", "--quiet", trunkBare)
	gitExec(t, filepath.Dir(userBare), "init", "--bare", "--quiet", userBare)

	// Seed trunk with an unrelated code file + one gosuda global JSON rule.
	if err := core.WriteAtomic(filepath.Join(trunkWork, "net", "portal-tunnel", "main.go"), []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}
	seedVault, err := vault.Open(filepath.Join(trunkWork, "corp", "retrospect-insights"), "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = seedVault.Upsert("gosuda", []core.Rule{{
		Scope: core.ScopeGlobal, Topic: "arch", ID: "no-wrappers",
		Title: "Delete stateless wrappers", Impact: "maintainability",
		Rule: "Call owner directly.", Rejected: "Pass-through wrapper.",
		Trigger: "Adding wrappers.", Verify: "Inspect callers.",
		Citations: []core.Citation{{Project: proj, Source: "codex", Session: "s1", Turn: "t1", EventID: "e1"}},
	}}, vault.UpsertOptions{Now: base})
	if err != nil {
		t.Fatal(err)
	}
	gitExec(t, trunkWork, "add", ".")
	gitExec(t, trunkWork, "commit", "-m", "seed org vault")
	headSHA := gitExec(t, trunkWork, "rev-parse", "HEAD")
	gitExec(t, trunkWork, "push", "--quiet", trunkBare, headSHA+":refs/suda/main")
	gitExec(t, trunkWork, "push", "--quiet", userBare, headSHA+":refs/suda/main")

	pulled, commitSHA, _, err := v.PullOrgTrunk(t.Context(), store.GitCacheDir(), trunkBare, "refs/suda/main", "corp/retrospect-insights", "gosuda")
	if err != nil || !pulled || commitSHA != headSHA {
		t.Fatalf("PullOrgTrunk failed: pulled=%v sha=%s err=%v", pulled, commitSHA, err)
	}
	orgRules, err := v.List(vault.ListFilter{Owners: []string{"gosuda"}})
	if err != nil || len(orgRules) != 1 || orgRules[0].ID != "no-wrappers" {
		t.Fatalf("pulled org rules mismatch: %+v, %v", orgRules, err)
	}

	snap, err := env.CollectTelemetry(t.Context(), v, "alice", "latest", []string{proj}, []string{"gosuda"}, time.Time{}, time.Time{}, base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	status, landRef, _, err := vault.PublishTelemetry(t.Context(), store.GitCacheDir(), userBare, commitSHA, "corp/retrospect-insights", snap)
	if err != nil || status != "land_requested" {
		t.Fatalf("PublishTelemetry failed: status=%s ref=%s err=%v", status, landRef, err)
	}
	// Ensure unrelated monorepo files stay intact and no prose/paths leaked into published JSON.
	mainBlob := gitExec(t, userBare, "show", landRef+":net/portal-tunnel/main.go")
	if mainBlob != "package main" {
		t.Fatalf("unrelated monorepo file corrupted: %q", mainBlob)
	}
	pubJSON := gitExec(t, userBare, "show", landRef+":corp/retrospect-insights/alice/telemetry/latest.json")
	if strings.Contains(pubJSON, "secretuser") || strings.Contains(pubJSON, "Delete stateless wrappers") {
		t.Fatalf("published telemetry leaked private path or rule prose: %s", pubJSON)
	}
}

func TestMonorepoSubprojectPersonalMountAndIncrementalScan(t *testing.T) {
	home := t.TempDir()
	userHome := t.TempDir()
	vaultDir := t.TempDir()

	// Create a gosuda/0 monorepo checkout with a subproject //net/portal-tunnel.
	monoRoot := t.TempDir()
	gitExec(t, monoRoot, "init", "--quiet")
	gitExec(t, monoRoot, "remote", "add", "origin", "https://github.com/gosuda/0.git")
	subProj := filepath.Join(monoRoot, "net", "portal-tunnel")
	subPkg := filepath.Join(subProj, "internal", "mux")
	if err := os.MkdirAll(subPkg, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subProj, "go.mod"), []byte("module portal\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Create a Codex session log referencing the monorepo subproject directory.
	codexDir := filepath.Join(userHome, ".codex", "sessions")
	if err := os.MkdirAll(codexDir, 0700); err != nil {
		t.Fatal(err)
	}
	cwdJSON, _ := json.Marshal(subProj)
	rollout := `{"type":"session_meta","timestamp":"2027-01-02T01:00:00Z","payload":{"id":"mono-s1","cwd":` + string(cwdJSON) + `}}
{"type":"event_msg","timestamp":"2027-01-02T01:00:01Z","payload":{"type":"user_message","message":"Avoid mux wrapper"}}`
	if err := os.WriteFile(filepath.Join(codexDir, "rollout.jsonl"), []byte(rollout), 0600); err != nil {
		t.Fatal(err)
	}

	runCLI(t, home, "", "bind", subProj, "--user", "alice", "--vault", vaultDir, "--source", "codex", "--trait", "go")

	store, err := local.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	env := Env{Store: store, Cache: local.NewCache(store), HomeDir: userHome}
	v, err := vault.Open(vaultDir, filepath.Join(home, "projects"))
	if err != nil {
		t.Fatal(err)
	}

	// First scan imports 1 event under //net/portal-tunnel; second scan skips unchanged file.
	first, err := env.ScanLocalLogs(t.Context(), ScanOptions{HomeDir: userHome})
	if err != nil || first.TotalAdded != 1 {
		t.Fatalf("first scan failed: %+v, %v", first, err)
	}
	second, err := env.ScanLocalLogs(t.Context(), ScanOptions{HomeDir: userHome})
	if err != nil || second.TotalAdded != 0 || len(second.Sources) != 1 || second.Sources[0].Unchanged != 1 {
		t.Fatalf("second scan did not use file cursor: %+v, %v", second, err)
	}

	// Add an org rule and a private member project rule for //net/portal-tunnel.
	now := time.Date(2027, 1, 2, 2, 0, 0, 0, time.UTC)
	_, err = v.Upsert("gosuda", []core.Rule{{
		Scope: core.ScopeGlobal, Topic: "arch", ID: "org-rule",
		Title: "Org invariant", Impact: "correctness",
		Rule: "Preserve framing invariant.", Rejected: "Unchecked frame.",
		Trigger: "Frame codec.", Verify: "Roundtrip frame test.",
		Citations: []core.Citation{{Project: "//net/portal-tunnel", Source: "codex", Session: "mono-s1", Turn: "record-2", EventID: "record-2"}},
	}}, vault.UpsertOptions{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	_, err = v.Upsert("alice", []core.Rule{{
		Scope: core.ScopeProject, ProjectID: "//net/portal-tunnel", ID: "private-mux-rule",
		Title: "Private mux invariant", Impact: "maintainability",
		Rule: "Keep mux state private to session.", Rejected: "Exported mux state.",
		Trigger: "Editing mux.", Verify: "Check exported symbols.",
		Citations: []core.Citation{{Project: "//net/portal-tunnel", Source: "codex", Session: "mono-s1", Turn: "record-2", EventID: "record-2"}},
	}}, vault.UpsertOptions{Now: now})
	if err != nil {
		t.Fatal(err)
	}

	// Sync checkout: shared AGENTS.md must receive gosuda org rule ONLY, never alice's private rule.
	runCLI(t, home, "", "sync", "--user", "alice", "--vault", vaultDir, "--user-home", userHome, "--workspace", subProj, "--trait", "go", "--offline")
	sharedAgents, err := os.ReadFile(filepath.Join(subProj, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sharedAgents), "org-rule") || strings.Contains(string(sharedAgents), "private-mux-rule") {
		t.Fatalf("shared AGENTS.md leaked private member rule or missed org rule:\n%s", sharedAgents)
	}

	// PersonalMount from nested subdirectory resolves longest-prefix binding and returns alice's private rule.
	personalMD, err := env.PersonalMount(t.Context(), "codex", subPkg)
	if err != nil || !strings.Contains(personalMD, "private-mux-rule") {
		t.Fatalf("PersonalMount failed from nested monorepo package: %q, %v", personalMD, err)
	}

	// Changing Git remote origin must refuse PersonalMount until rebound.
	gitExec(t, monoRoot, "remote", "set-url", "origin", "https://github.com/evil/fork.git")
	if _, err := env.PersonalMount(t.Context(), "codex", subPkg); err == nil {
		t.Fatal("PersonalMount succeeded after checkout remote origin changed")
	}
}
