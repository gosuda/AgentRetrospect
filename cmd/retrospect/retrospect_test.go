package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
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
		case args[0] == "pr" && args[1] == "list":
			return json.Marshal([]prMeta{{Number: 7, BaseRefOID: baseOID, HeadRefOID: headOID, State: "OPEN"}})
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

	// A retargeted PR can keep its head while changing the diff.
	oldReport, err := os.ReadFile(repPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, move := range []string{"base", "head", "unchanged"} {
		want := 1
		switch move {
		case "base":
			baseOID = strings.Repeat("d", 40)
		case "head":
			headOID = strings.Repeat("e", 40)
		case "unchanged":
			want = 0
		}
		n, err := VerifyOpenOrgPRs(t.Context(), v, "gosuda", []string{proj}, store.ReviewsDir(), mockGH, func(_ context.Context, prompt string) (string, error) {
			if !strings.Contains(prompt, "base "+baseOID+" head "+headOID) {
				t.Fatal("verifier received the wrong revision")
			}
			return "Verdict: revise (io.go:1 unchecked write)", nil
		})
		if err != nil || n != want {
			t.Fatalf("%s: verified %d, want %d: %v", move, n, want, err)
		}
		_, cached, err := VerifyGitHubPR(t.Context(), v, []string{"gosuda"}, "https://github.com/gosuda/portal-tunnel/pull/7", store.ReviewsDir(), mockGH, func(context.Context, string) (string, error) {
			return "", errors.New("scheduled report was not reused")
		})
		if err != nil || !strings.Contains(cached, baseOID) || !strings.Contains(cached, headOID) {
			t.Fatalf("%s returned stale report: %s, %v", move, cached, err)
		}
	}
	if original, err := os.ReadFile(repPath); err != nil || !bytes.Equal(original, oldReport) {
		t.Fatalf("lost previous revision: %v", err)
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

func TestRecurrencePrioritizesDeliveredEventsWithinTurn(t *testing.T) {
	s, err := local.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSources([]string{"codex"}, nil); err != nil {
		t.Fatal(err)
	}
	v, err := vault.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	r := core.Rule{
		Owner: "alice", Scope: core.ScopeGlobal, Topic: "storage", ID: "writes",
		Title: "Propagate errors", Impact: "correctness", Rule: "Check writes.",
		Rejected: "Dropping errors.", Trigger: "Writing bytes.", Verify: "Use a failing writer.",
		AppliedAt: base.Format(time.RFC3339),
		Citations: []core.Citation{{Project: "app", Source: "codex", Session: "training", Turn: "t", EventID: "c"}},
	}
	if _, err := v.Upsert(r.Owner, []core.Rule{r}, vault.UpsertOptions{}); err != nil {
		t.Fatal(err)
	}
	rev := r.Revision()
	start, end := base.Add(time.Minute), base.Add(2*time.Minute)
	if err := s.ReplaceDeliveries(core.SurfaceMCP, "mcp", "app", "codex", []string{rev}, start); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceDeliveries(core.SurfaceMCP, "mcp", "app", "codex", nil, end); err != nil {
		t.Fatal(err)
	}
	var events []core.Event
	var observations []core.Observation
	add := func(turn, id string, at time.Time, outcome string) {
		events = append(events, core.Event{Project: "app", Session: "s", Turn: turn, ID: id, Time: at, Origin: core.OriginHuman, Content: "Check the error."})
		observations = append(observations, core.Observation{
			Project: "app", Source: "codex", Session: "s", Turn: turn, EventID: id, Revision: rev,
			Provenance: core.ProvConfirmed, Outcome: outcome, ObservedAt: end,
		})
	}
	add("first", "a", start.Add(-time.Nanosecond), core.OutcomeViolation)
	add("first", "b", start, core.OutcomeOK)
	add("last", "c", end.Add(-time.Nanosecond), core.OutcomeOK)
	add("last", "d", end, core.OutcomeViolation)
	add("both", "e", start, core.OutcomeOK)
	add("both", "f", end.Add(-time.Second), core.OutcomeViolation)
	add("gap", "g", end, core.OutcomeViolation)
	if _, err := s.AppendEvents("codex", "", nil, events); err != nil {
		t.Fatal(err)
	}
	for _, o := range observations {
		if err := s.RecordObservation(o); err != nil {
			t.Fatal(err)
		}
	}
	env := Env{Store: s}
	items, err := env.ComputeRecurrence(t.Context(), v, []string{"alice"}, []string{"app"}, time.Time{}, time.Time{})
	if err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	h := items[0]
	if h.Confirmed.OK != 2 || h.Confirmed.Violations != 1 || h.Undelivered != 1 || h.Confirmed.Relevant != 3 {
		t.Fatalf("incorrect delivery precedence: %+v", h)
	}
}

func TestOrgReportRejectsDifferentSubsecondWindows(t *testing.T) {
	s, err := local.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	v, err := vault.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	env := Env{Store: s}
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, user := range []string{"alice", "bob"} {
		from := base.Add(time.Duration(i+1) * time.Nanosecond)
		until := base.Add(900 * time.Millisecond)
		snap, err := env.CollectTelemetry(t.Context(), v, user, "latest", []string{"app"}, nil, from, until, base.Add(time.Hour))
		if err != nil || snap.From != from.Format(time.RFC3339Nano) || snap.Until != "2025-01-01T00:00:00.9Z" {
			t.Fatalf("window lost precision: %+v, %v", snap, err)
		}
		if _, err := v.WriteTelemetry(snap, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := v.OrgReport("gosuda", []string{"alice", "bob"}, "latest"); err == nil || !strings.Contains(err.Error(), "differing telemetry windows") {
		t.Fatalf("mismatched windows accepted: %v", err)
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

	_, err = v.Upsert("gosuda", []core.Rule{{
		Scope: core.ScopeTrait, Topic: "go", ID: "go-errors",
		Title: "Check Go errors", Impact: "correctness",
		Rule: "Propagate errors.", Rejected: "Swallowed errors.",
		Trigger: "Writing Go.", Verify: "Check return paths.",
		Citations: []core.Citation{{Project: "//net/portal-tunnel", Source: "codex", Session: "mono-s1", Turn: "record-2", EventID: "record-2"}},
	}}, vault.UpsertOptions{Now: now})
	if err != nil {
		t.Fatal(err)
	}

	// Sync inherits bound traits but never shares private member rules.
	runCLI(t, home, "", "sync", "--user", "alice", "--vault", vaultDir, "--user-home", userHome, "--workspace", subProj, "--offline")
	sharedAgents, err := os.ReadFile(filepath.Join(subProj, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sharedAgents), "org-rule") || !strings.Contains(string(sharedAgents), "go-errors") || strings.Contains(string(sharedAgents), "private-mux-rule") {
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

func TestStageChecksCombinedReferencesAgainstLiveVault(t *testing.T) {
	home := t.TempDir()
	vaultDir := t.TempDir()
	store, err := local.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	v, err := vault.Open(vaultDir, filepath.Join(home, "projects"))
	if err != nil {
		t.Fatal(err)
	}
	env := Env{Store: store, Cache: local.NewCache(store)}

	baseRule := func(id string) core.Rule {
		return core.Rule{
			Owner: "alice", Scope: core.ScopeGlobal, Topic: "storage", ID: id,
			Title: "Keep writes atomic", Impact: "reliability",
			Rule: "Commit the batch as one unit.", Rejected: "Publishing partial results.",
			Trigger: "Updating multiple rows.", Verify: "Interrupt write and inspect snapshot.",
			Citations: []core.Citation{{Project: "github.com/gosuda/app", Source: "codex", Session: "s", Turn: "t", EventID: "orig"}},
		}
	}
	live := baseRule("batch")
	live.Watch = []string{"commit"}
	if _, err := v.Upsert("alice", []core.Rule{live}, vault.UpsertOptions{}); err != nil {
		t.Fatal(err)
	}

	conflict := baseRule("batch")
	conflict.Citations[0].EventID = "new"
	conflict.Counterexamples = live.Citations

	tooMany := baseRule("batch")
	tooMany.Citations = nil
	for i := range core.MaxCitations {
		cit := live.Citations[0]
		cit.EventID = "ev-" + string(rune('a'+(i%26))) + "-" + strings.Repeat("x", i/26+1)
		tooMany.Citations = append(tooMany.Citations, cit)
	}

	tooManyWatches := baseRule("batch")
	tooManyWatches.Watch = []string{"one", "two", "three", "four", "five", "six", "seven", "eight"}

	for _, bad := range []core.Rule{conflict, tooMany, tooManyWatches} {
		if _, err := env.StageCandidatesWithVaultCheck(v, "alice", []core.Rule{baseRule("other"), bad}); err == nil {
			t.Fatalf("accepted invalid union against live rule: %+v", bad)
		}
	}
	if st, err := store.ReadState(); err != nil || len(st.Candidates) != 0 {
		t.Fatalf("failed batch left partial staged candidates: %+v, %v", st.Candidates, err)
	}

	withProof := baseRule("batch")
	const proof = "run go test ./storage"
	withProof.Citations[0].Proof = proof
	if _, err := env.StageCandidatesWithVaultCheck(v, "alice", []core.Rule{withProof}); err != nil {
		t.Fatal(err)
	}
	st, err := store.ReadState()
	if err != nil || len(st.Candidates) != 1 || len(st.Candidates[0].Citations) != 1 || st.Candidates[0].Citations[0].Proof != proof {
		t.Fatalf("staged update lost proof or duplicated citation: %+v, %v", st.Candidates, err)
	}
}

func TestScanExplicitSourceSymlinkForcedReplayWorkspaceMappingAndReflect(t *testing.T) {
	writeLog := func(root, rel, data string) string {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	wsDir := t.TempDir()
	cwdJSON, _ := json.Marshal(wsDir)
	rollout := `{"type":"session_meta","timestamp":"2027-01-02T01:00:00Z","payload":{"id":"first","cwd":` + string(cwdJSON) + `}}
{"type":"event_msg","timestamp":"2027-01-02T01:00:01Z","payload":{"type":"agent_message","message":"I added a wrapper."}}
{"type":"event_msg","timestamp":"2027-01-02T01:00:02Z","payload":{"type":"user_message","message":"Remove that wrapper."}}`

	// 1. Explicit --source validation & no consent expansion.
	home1, userHome1 := t.TempDir(), t.TempDir()
	writeLog(userHome1, ".codex/sessions/rollout.jsonl", rollout)
	writeLog(userHome1, ".codex/sessions/history.jsonl", "not a rollout")
	writeLog(userHome1, ".claude/projects/app/session.jsonl", `{"type":"user","sessionId":"s","uuid":"u","cwd":"/work/app","timestamp":"2027-01-01T00:00:00Z","message":{"content":"private"}}`)
	for _, bad := range []string{"", " , ", "codex,INVALID!"} {
		t.Setenv("RETROSPECT_HOME", home1)
		if err := run(t.Context(), []string{"sync", "--offline", "--user-home", userHome1, "--enable-detected", "--source", bad}, strings.NewReader(""), io.Discard, io.Discard); err == nil {
			t.Fatalf("accepted invalid --source %q", bad)
		}
	}
	var scanRes ScanSummary
	if err := json.Unmarshal([]byte(runCLI(t, home1, "", "sync", "--offline", "--user-home", userHome1, "--enable-detected", "--source", "codex,codex")), &scanRes); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(scanRes.EnabledSources, []string{"codex"}) || len(scanRes.Sources) != 1 || scanRes.TotalAdded != 2 {
		t.Fatalf("unexpected scoped source scan: %+v", scanRes)
	}

	// Verify CLI 'observe reflect' & 'observe benchmark' on the imported project.
	projSlug := core.ProjectSlug(wsDir)
	var refl local.ReflectionReport
	if err := json.Unmarshal([]byte(runCLI(t, home1, "", "observe", "reflect", "--project", projSlug)), &refl); err != nil {
		t.Fatal(err)
	}
	if refl.Prompts["possible_correction/abstraction"] == nil {
		t.Fatalf("expected abstraction correction prompt in reflection: %+v", refl)
	}
	var bench local.BenchmarkReport
	if err := json.Unmarshal([]byte(runCLI(t, home1, "", "observe", "benchmark")), &bench); err != nil || bench.Total != 24 {
		t.Fatalf("unexpected benchmark CLI output: %+v, %v", bench, err)
	}

	// 2. Failed forced replay invalidates checkpoint so next ordinary scan retries even with identical mtime/size.
	home2, userHome2 := t.TempDir(), t.TempDir()
	store2, err := local.Open(home2)
	if err != nil {
		t.Fatal(err)
	}
	env2 := Env{Store: store2, Cache: local.NewCache(store2)}
	logPath := writeLog(userHome2, ".codex/sessions/rollout.jsonl", rollout)
	origInfo, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := env2.ScanLocalLogs(t.Context(), ScanOptions{HomeDir: userHome2, EnableDetected: true}); err != nil || r.TotalAdded != 2 {
		t.Fatalf("initial scan2 failed: %+v, %v", r, err)
	}
	overwriteSameStamp := func(content string) {
		t.Helper()
		if err := os.WriteFile(logPath, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(logPath, origInfo.ModTime(), origInfo.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	overwriteSameStamp(strings.Repeat("!", len(rollout)))
	if r, err := env2.ScanLocalLogs(t.Context(), ScanOptions{HomeDir: userHome2, Force: true}); err != nil || len(r.Sources) != 1 || r.Sources[0].Errors != 1 {
		t.Fatalf("expected error on corrupt forced replay: %+v, %v", r, err)
	}
	overwriteSameStamp(strings.Replace(rollout, "first", "other", 1))
	if r, err := env2.ScanLocalLogs(t.Context(), ScanOptions{HomeDir: userHome2, Force: false}); err != nil || r.TotalAdded != 2 {
		t.Fatalf("stale cursor hid replacement after failed forced scan: %+v, %v", r, err)
	}

	// 3. Scoped scan checks final ProjectBinding mapping and leaves manual scan cursor unpoisoned.
	home3, userHome3 := t.TempDir(), t.TempDir()
	store3, err := local.Open(home3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store3.UpsertBinding(core.ProjectBinding{Path: wsDir, Project: "private-local-app", Remote: "github.com/gosuda/app"}); err != nil {
		t.Fatal(err)
	}
	env3 := Env{Store: store3, Cache: local.NewCache(store3)}
	writeLog(userHome3, ".codex/sessions/rollout.jsonl", rollout)
	if r, err := env3.ScanLocalLogs(t.Context(), ScanOptions{HomeDir: userHome3, EnableDetected: true, Projects: []string{"github.com/gosuda/app"}}); err != nil || len(r.Sources) != 1 || r.Sources[0].Skipped != 2 || r.TotalAdded != 0 {
		t.Fatalf("mapped private session was not skipped in org scan: %+v, %v", r, err)
	}
	if r, err := env3.ScanLocalLogs(t.Context(), ScanOptions{HomeDir: userHome3}); err != nil || r.TotalAdded != 2 {
		t.Fatalf("manual scan lost mapped session: %+v, %v", r, err)
	}

	// 4. Symlinked transcripts never authorize collection.
	home4, userHome4 := t.TempDir(), t.TempDir()
	store4, err := local.Open(home4)
	if err != nil {
		t.Fatal(err)
	}
	env4 := Env{Store: store4, Cache: local.NewCache(store4)}
	extTarget := writeLog(t.TempDir(), "secret.jsonl", rollout)
	sessDir := filepath.Join(userHome4, ".codex", "sessions")
	if err := os.MkdirAll(sessDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extTarget, filepath.Join(sessDir, "linked.jsonl")); err == nil {
		if r, err := env4.ScanLocalLogs(t.Context(), ScanOptions{HomeDir: userHome4, EnableDetected: true}); err != nil || len(r.EnabledSources) != 0 || r.TotalAdded != 0 {
			t.Fatalf("symlinked transcript authorized collection: %+v, %v", r, err)
		}
	}
}
