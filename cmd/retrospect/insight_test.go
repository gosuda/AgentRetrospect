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
	ruleFile := filepath.Join(t.TempDir(), "rules", "gosunuts-taste.md")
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
		`{"items":[{"scope":"taste","topic":"architecture","id":"bad-1","title":"T","rule":"R","rejected":"X","trigger":"W","evidence":[{"source":"agy","session_id":"s1","turn_id":"t2","event_id":"a1"}]}]}`,
		`{"items":[{"scope":"taste","topic":"architecture","id":"bad-2","title":"T","rule":"R","rejected":"X","trigger":"W","evidence":[{"source":"agy","session_id":"s1","turn_id":"t3","event_id":"u_bot"}]}]}`,
	} {
		if err := run(context.Background(), []string{"insight", "upsert", "--project", "mpc-node", "--stage"}, strings.NewReader(bad), &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted non-human or synthetic review evidence: %s", bad)
		}
	}

	// Upsert active rule at 02:00:00Z with watch probes and sync to host rule file.
	const goodBatch = `{"items":[{"scope":"taste","topic":"architecture","id":"no-wrappers","title":"Delete pass-through wrappers","rule":"Migrate callers directly and delete pass-through wrappers.","rejected":"Introducing forwarding wrappers that own no state.","trigger":"Refactoring internal interfaces or helpers.","applied_at":"2027-01-01T02:00:00Z","watch":["래퍼* 없애*","wrapper* delete*"],"evidence":[{"source":"agy","session_id":"s1","turn_id":"t2","event_id":"u1"}]}]}`
	invoke(t, goodBatch, "insight", "upsert", "--project", "mpc-node")
	invoke(t, "", "insight", "sync")
	synced, err := os.ReadFile(ruleFile)
	if err != nil || !strings.Contains(string(synced), "[taste:architecture#no-wrappers]") {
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

	// Post-rule recurrence -> recurring (verified via both CLI and MCP check_insights).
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
	ss, err := server(db, "mpc-node", mcpOptions{
		Insights: true,
		User:     "gosunuts",
		Vault:    v,
	}).Connect(ctx, tA, nil)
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
	if err != nil || mcpChk.IsError || !strings.Contains(mcpChk.Content[0].(*mcp.TextContent).Text, `"verdict":"recurring"`) {
		t.Fatalf("expected MCP check_insights recurring verdict: %v %+v", err, mcpChk)
	}

	// Mechanize into an executable check -> retired from synced prompt file.
	invoke(t, "", "insight", "mechanize", "--ref", "taste:architecture#no-wrappers", "--by", "mpc-node/layer_dag_test.go")
	invoke(t, "", "insight", "sync")
	if _, err := os.Stat(ruleFile); !os.IsNotExist(err) {
		t.Fatal("expected synced prompt file removal once sole rule was mechanized")
	}
}
