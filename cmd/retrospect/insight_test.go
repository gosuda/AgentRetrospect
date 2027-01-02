package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/insight"
	"github.com/gosuda/AgentRetrospect/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestInsightClosedLoopCLIAndMCP(t *testing.T) {
	home := t.TempDir()
	vaultDir := filepath.Join(t.TempDir(), "retrospect-insights")
	ruleFile := filepath.Join(t.TempDir(), "rules", "gosunuts-global.md")
	t.Setenv("RETROSPECT_HOME", home)

	if err := os.MkdirAll(filepath.Join(vaultDir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}

	invoke(t, "", "enable", "agy")
	const preEvents = `{"schema_version":1,"source":"agy","project_id":"mpc-node","session_id":"s1","turn_id":"t1","event_id":"a0","timestamp":"2027-01-01T01:00:00Z","type":"assistant_message","content":"Added LegacySignerWrapper."}
{"schema_version":1,"source":"agy","project_id":"mpc-node","session_id":"s1","turn_id":"t2","event_id":"u1","timestamp":"2027-01-01T01:01:00Z","type":"user_message","content":"래퍼 없애고 호출부 바로 마이그레이션해."}
{"schema_version":1,"source":"agy","project_id":"mpc-node","session_id":"s1","turn_id":"t2","event_id":"a1","timestamp":"2027-01-01T01:02:00Z","type":"assistant_message","content":"Deleted wrapper."}
{"schema_version":1,"source":"agy","project_id":"mpc-node","session_id":"s1","turn_id":"t3","event_id":"u_bot","timestamp":"2027-01-01T01:03:00Z","type":"user_message","content":"FIX: automated review dump add defensive wrapper"}`
	invoke(t, preEvents, "import", "--source", "agy", "--format", "jsonl")

	// Initialize user vault and defaults in Pebble policy.
	invoke(t, "", "insight", "init", "--user", "gosunuts", "--dir", vaultDir, "--target", ruleFile)

	// Assistant-only and synthetic review echo turns must be rejected.
	for _, bad := range []string{
		`{"items":[{"scope":"global","topic":"architecture","id":"bad-1","title":"T","rule":"R","rejected":"X","trigger":"W","impact":"verification","verify":"Run the consumer test.","evidence":[{"source":"agy","session_id":"s1","turn_id":"t2","event_id":"a1"}]}]}`,
		`{"items":[{"scope":"global","topic":"architecture","id":"bad-2","title":"T","rule":"R","rejected":"X","trigger":"W","impact":"verification","verify":"Run the consumer test.","evidence":[{"source":"agy","session_id":"s1","turn_id":"t3","event_id":"u_bot"}]}]}`,
	} {
		if err := run(context.Background(), []string{"insight", "upsert", "--project", "mpc-node", "--stage"}, strings.NewReader(bad), &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted non-human or synthetic review evidence: %s", bad)
		}
	}

	// Upsert active rule at 02:00:00Z with watch probes and sync to host rule file.
	const goodBatch = `{"items":[{"scope":"global","topic":"architecture","id":"no-wrappers","title":"Delete pass-through wrappers","rule":"Migrate callers directly and delete pass-through wrappers.","rejected":"Introducing forwarding wrappers that own no state.","trigger":"Refactoring internal interfaces or helpers.","impact":"maintainability","verify":"Trace callers for redundant forwarding.","applied_at":"2027-01-01T02:00:00Z","watch":["래퍼* 없애*","wrapper* delete*"],"evidence":[{"source":"agy","session_id":"s1","turn_id":"t2","event_id":"u1"}]}]}`
	invoke(t, goodBatch, "insight", "upsert", "--project", "mpc-node")
	invoke(t, "", "insight", "sync")
	synced, err := os.ReadFile(ruleFile)
	if err != nil || !strings.Contains(string(synced), "[global:architecture#no-wrappers]") {
		t.Fatalf("expected synced rule file, got: %s (%v)", string(synced), err)
	}

	// 0 post-02:00Z requests -> insufficient_data.
	var chk struct {
		Items []insight.RuleRecurrence `json:"items"`
	}
	if err := json.Unmarshal([]byte(invoke(t, "", "insight", "check", "--project", "mpc-node")), &chk); err != nil || len(chk.Items) != 1 || chk.Items[0].Verdict != "insufficient_data" {
		t.Fatalf("expected insufficient_data, got: %+v (%v)", chk, err)
	}

	// Clean post-rule work -> holding.
	const cleanPost = `{"schema_version":1,"source":"agy","project_id":"mpc-node","session_id":"s2","turn_id":"t1","event_id":"u1","timestamp":"2027-01-01T03:00:00Z","type":"user_message","content":"Implement threshold reshare"}`
	invoke(t, cleanPost, "import", "--source", "agy", "--format", "jsonl")
	if err := json.Unmarshal([]byte(invoke(t, "", "insight", "check", "--project", "mpc-node")), &chk); err != nil || chk.Items[0].Verdict != "holding" {
		t.Fatalf("expected holding, got: %+v (%v)", chk, err)
	}

	// Excluding the synthetic review gives a pre-rate of 1/1 vs. 1/2 after.
	const recurPost = `{"schema_version":1,"source":"agy","project_id":"mpc-node","session_id":"s3","turn_id":"t1","event_id":"u1","timestamp":"2027-01-01T04:00:00Z","type":"user_message","content":"무의미한 래퍼 없애"}`
	invoke(t, recurPost, "import", "--source", "agy", "--format", "jsonl")

	db, err := store.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	v, err := insight.Open(vaultDir, db.DatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	tA, tB := mcp.NewInMemoryTransports()
	ss, err := server(db, "mpc-node", "gosunuts", v).Connect(ctx, tA, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "tester", Version: "1"}, nil).Connect(ctx, tB, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })

	mcpChk, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "check_insights"})
	if err != nil || mcpChk.IsError {
		t.Fatalf("MCP check_insights: %v %+v", err, mcpChk)
	}
	raw := mcpChk.Content[0].(*mcp.TextContent).Text
	if err := json.Unmarshal([]byte(raw), &chk); err != nil || len(chk.Items) != 1 ||
		chk.Items[0].PreRequests != 1 || chk.Items[0].PreHits != 1 || chk.Items[0].PostRequests != 2 ||
		chk.Items[0].PostHits != 1 || chk.Items[0].Verdict != "improved" {
		t.Fatalf("expected improved human-only recurrence, got %s (%v)", raw, err)
	}

	// Mechanize into an executable check -> retired from synced prompt file.
	invoke(t, "", "insight", "mechanize", "--ref", "global:architecture#no-wrappers", "--by", "mpc-node/layer_dag_test.go")
	invoke(t, "", "insight", "sync")
	if _, err := os.Stat(ruleFile); !os.IsNotExist(err) {
		t.Fatal("expected synced prompt file removal once sole rule was mechanized")
	}
}

func TestOrgTelemetryAndAggregationEndToEnd(t *testing.T) {
	vaultDir := filepath.Join(t.TempDir(), "corp-retrospect-insights")
	if err := os.MkdirAll(vaultDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Member 1 (alice) works in two local worktrees + an OS temp dir (which must be excluded).
	aliceHome := t.TempDir()
	t.Setenv("RETROSPECT_HOME", aliceHome)
	invoke(t, "", "enable", "codex")
	invoke(t, "", "insight", "init", "--user", "gosuda", "--dir", vaultDir)
	invoke(t, "", "insight", "init", "--user", "alice", "--dir", vaultDir)

	const aliceStream = `{"schema_version":1,"source":"codex","project_id":"C:\\Users\\alice\\gosuda-0\\net\\portal-tunnel","session_id":"s0","turn_id":"t1","event_id":"u0_1","timestamp":"2027-01-01T00:10:00Z","type":"user_message","content":"clean task 1"}
{"schema_version":1,"source":"codex","project_id":"C:\\Users\\alice\\gosuda-0\\net\\portal-tunnel","session_id":"s0","turn_id":"t2","event_id":"u0_2","timestamp":"2027-01-01T00:20:00Z","type":"user_message","content":"clean task 2"}
{"schema_version":1,"source":"codex","project_id":"C:\\Users\\alice\\gosuda-0\\net\\portal-tunnel","session_id":"s0","turn_id":"t3","event_id":"u0_3","timestamp":"2027-01-01T00:30:00Z","type":"user_message","content":"clean task 3"}
{"schema_version":1,"source":"codex","project_id":"C:\\Users\\alice\\gosuda-0\\net\\portal-tunnel","session_id":"s1","turn_id":"t1","event_id":"u1","timestamp":"2027-01-01T01:00:00Z","type":"user_message","content":"래퍼 없애"}
{"schema_version":1,"source":"codex","project_id":"C:\\Users\\alice\\gosuda-0\\net\\portal-tunnel","session_id":"s1","turn_id":"t1","event_id":"a1","timestamp":"2027-01-01T01:00:10Z","type":"assistant_message","content":"fixed"}
{"schema_version":1,"source":"codex","project_id":"C:\\Users\\alice\\gosuda-0\\net\\portal-tunnel","session_id":"s2","turn_id":"t1","event_id":"u1","timestamp":"2027-01-02T01:00:00Z","type":"user_message","content":"step 1"}
{"schema_version":1,"source":"codex","project_id":"C:\\Users\\alice\\gosuda-0\\net\\portal-tunnel","session_id":"s2","turn_id":"t2","event_id":"u2","timestamp":"2027-01-02T01:01:00Z","type":"user_message","content":"step 2"}
{"schema_version":1,"source":"codex","project_id":"C:\\Users\\alice\\gosuda-0\\net\\portal-tunnel","session_id":"s2","turn_id":"t3","event_id":"u3","timestamp":"2027-01-02T01:02:00Z","type":"user_message","content":"step 3"}
{"schema_version":1,"source":"codex","project_id":"C:\\Users\\alice\\gosuda-0\\net\\portal-tunnel","session_id":"s2","turn_id":"t4","event_id":"u4","timestamp":"2027-01-02T01:03:00Z","type":"user_message","content":"step 4"}
{"schema_version":1,"source":"codex","project_id":"C:\\Users\\alice\\gosuda-0\\net\\portal-tunnel","session_id":"s2","turn_id":"t5","event_id":"u5","timestamp":"2027-01-02T01:04:00Z","type":"user_message","content":"래퍼 없애 다시"}
{"schema_version":1,"source":"codex","project_id":"C:\\Users\\alice\\gosuda-0\\net\\portal-tunnel","session_id":"s2","turn_id":"t6","event_id":"u6","timestamp":"2027-01-02T01:05:00Z","type":"user_message","content":"불필요한 래퍼 없애"}
{"schema_version":1,"source":"codex","project_id":"C:\\Users\\alice\\AppData\\Local\\Temp","session_id":"stmp","turn_id":"t1","event_id":"u1","timestamp":"2027-01-02T02:00:00Z","type":"user_message","content":"scratch run"}`
	invoke(t, aliceStream, "import", "--source", "codex", "--format", "jsonl")

	const cardJSON = `{"items":[{"scope":"global","topic":"architecture","id":"no-wrappers","title":"Delete pass-through wrappers","rule":"Delete pass-through wrappers at call sites.","rejected":"Stateless forwarding helpers.","trigger":"Refactoring Go packages.","impact":"maintainability","verify":"Check that the state owner is reachable directly.","applied_at":"2027-01-01T12:00:00Z","watch":["래퍼* 없애*"],"evidence":[{"project_id":"C:\\Users\\alice\\gosuda-0\\net\\portal-tunnel","source":"codex","session_id":"s1","turn_id":"t1","event_id":"u1"}]}]}`
	invoke(t, cardJSON, "insight", "upsert", "--user", "alice", "--dir", vaultDir)
	invoke(t, "", "insight", "promote", "--from-user", "alice", "--to-user", "gosuda", "--dir", vaultDir, "--from", "global:architecture#no-wrappers")

	invoke(t, "", "insight", "telemetry", "--user", "alice", "--dir", vaultDir, "--snapshot", "2027-w01", "--project", "//net/portal-tunnel")
	persistedAlice, err := os.ReadFile(filepath.Join(vaultDir, "alice", "telemetry", "2027-w01.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(persistedAlice), `Users`) || strings.Contains(string(persistedAlice), "AppData") || strings.Contains(string(persistedAlice), "step 1") {
		t.Fatalf("persisted telemetry file leaked local path, scratch project, or raw prompt text:\n%s", string(persistedAlice))
	}

	// Member 2 (bob) works on macOS in a completely separate Pebble DB; raw logs stay local.
	bobHome := t.TempDir()
	t.Setenv("RETROSPECT_HOME", bobHome)
	invoke(t, "", "enable", "agy")
	invoke(t, "", "insight", "init", "--user", "bob", "--dir", vaultDir)
	const bobStream = `{"schema_version":1,"source":"agy","project_id":"/Users/bob/0/ipc/hqq/HQQ","session_id":"sb1","turn_id":"t1","event_id":"u1","timestamp":"2027-01-02T03:00:00Z","type":"user_message","content":"validate slot index"}
{"schema_version":1,"source":"agy","project_id":"/Users/bob/0/ipc/hqq/HQQ","session_id":"sb1","turn_id":"t1","event_id":"a1","timestamp":"2027-01-02T03:00:05Z","type":"assistant_message","content":"validated"}`
	invoke(t, bobStream, "import", "--source", "agy", "--format", "jsonl")
	invoke(t, "", "insight", "telemetry", "--user", "bob", "--dir", vaultDir, "--snapshot", "2027-w01", "--project", "//ipc/hqq/HQQ")

	// Organization report aggregates alice + bob without touching alice's Pebble DB.
	var orgRep insight.OrgReport
	orgJSON := invoke(t, "", "insight", "org-report", "--org", "gosuda", "--dir", vaultDir, "--format", "json")
	if err := json.Unmarshal([]byte(orgJSON), &orgRep); err != nil {
		t.Fatal(err, orgJSON)
	}
	// Alice had 3 non-temp sessions (3 + 1 + 6 = 10 requests); Bob had 1 session (1 request) => 4 sessions, 11 requests.
	if len(orgRep.TelemetryMembers) != 2 || orgRep.Totals.Sessions != 4 || orgRep.Totals.Requests != 11 {
		t.Fatalf("unexpected org totals: %+v", orgRep)
	}
	if len(orgRep.HotspotProjects) != 2 || orgRep.HotspotProjects[0].Project != "//net/portal-tunnel" || orgRep.HotspotProjects[0].LongSessions6Plus != 1 {
		t.Fatalf("expected //net/portal-tunnel ranked #1 hotspot: %+v", orgRep.HotspotProjects)
	}
	// Pre-rule: 1/4 (0.25); Post-rule: Alice 2/6 + Bob 0/1 = 2/7 (0.2857 >= 0.25) => recurring!
	if len(orgRep.MechanizeBacklog) != 1 || orgRep.MechanizeBacklog[0].PostHits != 2 || orgRep.MechanizeBacklog[0].PostRequests != 7 {
		t.Fatalf("unexpected cross-member recurrence sum: %+v", orgRep.MechanizeBacklog)
	}
	md := invoke(t, "", "insight", "org-report", "--org", "gosuda", "--dir", vaultDir, "--format", "markdown")
	if !strings.Contains(md, "Steering Hotspot Projects") || !strings.Contains(md, "Mechanization Backlog") {
		t.Fatalf("unexpected markdown report:\n%s", md)
	}
}

func TestProjectAndGlobalJudgmentsStayScoped(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	dir := t.TempDir()
	invoke(t, "", "enable", "codex")
	invoke(t, "", "insight", "init", "--user", "alice", "--dir", dir)
	const events = `{"schema_version":1,"source":"codex","project_id":"app","session_id":"a","turn_id":"t","event_id":"u","timestamp":"2027-01-01T00:00:00Z","type":"user_message","content":"Preserve explicit options"}
{"schema_version":1,"source":"codex","project_id":"app","session_id":"b","turn_id":"t","event_id":"u","timestamp":"2027-01-03T00:00:00Z","type":"user_message","content":"Preserve explicit options"}
{"schema_version":1,"source":"codex","project_id":"other","session_id":"c","turn_id":"t","event_id":"u","timestamp":"2027-01-03T00:00:00Z","type":"user_message","content":"Preserve explicit options"}`
	invoke(t, events, "import", "--source", "codex", "--format", "jsonl")
	const local = `{"scope":"project","topic":"app","id":"options","title":"Keep explicit values","impact":"correctness","rule":"Keep explicit options when applying defaults.","rejected":"Resetting supplied flags.","trigger":"Merging options.","verify":"Test explicit false with default true.","watch":["explicit options"],"applied_at":"2027-01-02T00:00:00Z","evidence":[{"source":"codex","session_id":"a","turn_id":"t","event_id":"u"}]}`
	bad := strings.Replace(local, "Keep explicit options when applying defaults.", "한국어로 응답", 1)
	if err := run(t.Context(), []string{"insight", "upsert", "--project", "app"}, strings.NewReader(`{"items":[`+bad+`]}`), &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("accepted a chat instruction with valid evidence")
	}
	global := strings.Replace(local, `"project","topic":"app"`, `"global","topic":"config"`, 1)
	invoke(t, `{"items":[`+global+`,`+local+`]}`, "insight", "upsert", "--project", "app")
	for _, project := range []string{"app", "other"} {
		body := invoke(t, "", "insight", "mount", "--project", project)
		if !strings.Contains(body, "global:config#options") || strings.Contains(body, "project:app#options") != (project == "app") {
			t.Fatalf("wrong scope for %s: %s", project, body)
		}
	}
	var check struct {
		Items []insight.RuleRecurrence `json:"items"`
	}
	if err := json.Unmarshal([]byte(invoke(t, "", "insight", "check")), &check); err != nil || len(check.Items) != 2 {
		t.Fatal(check, err)
	}
	for _, r := range check.Items {
		if r.PostHits != map[string]int{"global:config#options": 2, "project:app#options": 1}[r.Ref] {
			t.Fatalf("unexpected cross-project recurrence: %+v", r)
		}
	}
	if err := run(t.Context(), []string{"insight", "telemetry"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("exported all projects without selection")
	}
	invoke(t, "", "insight", "telemetry", "--snapshot", "baseline", "--project", "app")
	// An old snapshot still references the project rule after its classification is removed.
	path := filepath.Join(dir, "alice", "projects", "app.md")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(body, []byte("- **Impact**: correctness\n"), nil, 1), 0644); err != nil {
		t.Fatal(err)
	}
	var report insight.OrgReport
	if err := json.Unmarshal([]byte(invoke(t, "", "insight", "org-report", "--dir", dir, "--format", "json")), &report); err != nil ||
		len(report.RuleHealth) != 1 || report.RuleHealth[0].Ref != "global:config#options" || report.Counts.MemberActiveRules != 1 {
		t.Fatalf("stale recurrence survived reclassification: %+v (%v)", report, err)
	}
}

func TestContextIsolatedVerifierRoleAndReproducedProofLoop(t *testing.T) {
	home := t.TempDir()
	vaultDir := filepath.Join(t.TempDir(), "verifier-insights")
	t.Setenv("RETROSPECT_HOME", home)

	invoke(t, "", "enable", "codex")
	invoke(t, "", "insight", "init", "--user", "gosuda", "--dir", vaultDir)

	// Simulate a no-human-review session (#921): assistant/reviewer turn caught an option-override bug,
	// plus another turn that was a disproved false positive.
	const stream = `{"schema_version":1,"source":"codex","project_id":"github.com/gosuda/portal-tunnel","session_id":"pr921","turn_id":"t1","event_id":"a_review","timestamp":"2027-01-02T01:00:00Z","type":"assistant_message","content":"FIX: PrivateDiscovery isolation overwrites explicit user Inbound=false with default true."}
{"schema_version":1,"source":"codex","project_id":"github.com/gosuda/portal-tunnel","session_id":"pr921","turn_id":"t2","event_id":"a_fp","timestamp":"2027-01-02T01:05:00Z","type":"assistant_message","content":"FIX: suspect race in listener address getter"}`
	invoke(t, stream, "import", "--source", "codex", "--format", "jsonl")

	// 1. Unverified review dump WITHOUT reproduction proof MUST still be rejected.
	const unverifiedReview = `{"items":[{"scope":"project","topic":"portal-tunnel","id":"preserve-explicit-options","title":"Preserve explicit user options across mode defaults","rule":"Never overwrite an explicit user option when applying mode defaults.","rejected":"Mode isolation resetting explicit Inbound=false.","trigger":"Merging mode defaults with explicit user flags.","impact":"correctness","verify":"Test explicit false + isolation mode enabled together and trace final option precedence.","evidence":[{"project_id":"github.com/gosuda/portal-tunnel","source":"codex","session_id":"pr921","turn_id":"t1","event_id":"a_review"}]}]}`
	if err := run(context.Background(), []string{"insight", "upsert", "--user", "gosuda", "--dir", vaultDir}, strings.NewReader(unverifiedReview), &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("accepted unverified synthetic review dump without reproduction proof")
	}

	// 2. A self-reported check can be proposed but cannot activate itself.
	const reproducedReview = `{"items":[{"scope":"project","topic":"portal-tunnel","id":"preserve-explicit-options","title":"Preserve explicit user options across mode defaults","rule":"Never overwrite an explicit user option when applying mode defaults.","rejected":"Mode isolation resetting explicit Inbound=false.","trigger":"Merging mode defaults with explicit user flags.","impact":"correctness","verify":"Test explicit false + isolation mode enabled together and trace final option precedence.","evidence":[{"project_id":"github.com/gosuda/portal-tunnel","source":"codex","session_id":"pr921","turn_id":"t1","event_id":"a_review","proof":"go test ./config -run TestPrivateDiscoveryPreservesExplicitInbound (#921)"}],"counterexamples":[{"project_id":"github.com/gosuda/portal-tunnel","source":"codex","session_id":"pr921","turn_id":"t2","event_id":"a_fp","proof":"disproved: bound listener address owns OS port assignment"}]}]}`
	if err := run(t.Context(), []string{"insight", "upsert"}, strings.NewReader(reproducedReview), &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("a proof string was allowed to self-approve a verifier report")
	}
	invoke(t, reproducedReview, "insight", "upsert", "--stage")
	if out := invoke(t, "", "insight", "mount", "--project", "portal-tunnel"); out != "" {
		t.Fatalf("unapproved verifier report reached mount: %s", out)
	}
	invoke(t, "", "insight", "review", "--accept", "preserve-explicit-options")

	// 3. Implementer mount vs. Context-isolated Verifier mount.
	implMD := invoke(t, "", "insight", "mount", "--user", "gosuda", "--dir", vaultDir, "--project", "portal-tunnel", "--role", "implementer")
	if !strings.Contains(implMD, "# Active Engineering Judgment") || strings.Contains(implMD, "- **Falsify**:") {
		t.Fatalf("unexpected implementer mount:\n%s", implMD)
	}
	verMD := invoke(t, "", "insight", "mount", "--user", "gosuda", "--dir", vaultDir, "--project", "portal-tunnel", "--role", "verifier")
	if !strings.Contains(verMD, "# Context-Isolated Verification Probes") ||
		!strings.Contains(verMD, "Test explicit false + isolation mode enabled together") ||
		!strings.Contains(verMD, "1 recorded boundary counterexample(s)") {
		t.Fatalf("unexpected verifier mount:\n%s", verMD)
	}

	// 4. Citations are not independently verified executions.
	var orgRep insight.OrgReport
	if err := json.Unmarshal([]byte(invoke(t, "", "insight", "org-report", "--org", "gosuda", "--dir", vaultDir, "--format", "json")), &orgRep); err != nil {
		t.Fatal(err)
	}
	if orgRep.Counts.ProofCitations != 1 || orgRep.Counts.FalsePositiveBoundaries != 1 {
		t.Fatalf("expected proof citations=1 and false_positive_boundaries=1, got: %+v", orgRep.Counts)
	}
}
