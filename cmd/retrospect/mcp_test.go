package main

import (
	"encoding/json"
	"github.com/gosuda/AgentRetrospect/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"os"
	"strings"
	"testing"
)

func TestMCPHandoff(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RETROSPECT_HOME", dir)
	invoke(t, "", "enable", "demo")
	invoke(t, "", "import", "--source", "demo", "../../examples/demo.jsonl")
	db, err := store.Open(os.Getenv("RETROSPECT_HOME"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	connect := func(project string) *mcp.ClientSession {
		a, b := mcp.NewInMemoryTransports()
		ss, err := server(db, project).Connect(ctx, a, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ss.Close() })
		c, err := mcp.NewClient(&mcp.Implementation{Name: "tester", Version: "1"}, nil).Connect(ctx, b, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	call := func(c *mcp.ClientSession, name string, args map[string]any) string {
		t.Helper()
		r, err := c.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || r.IsError {
			t.Fatal(name, err, r)
		}
		return r.Content[0].(*mcp.TextContent).Text
	}
	a := connect("sample")
	var patterns struct {
		Patterns []struct {
			ID string `json:"id"`
		} `json:"patterns"`
	}
	if err := json.Unmarshal([]byte(call(a, "patterns", nil)), &patterns); err != nil {
		t.Fatal(err)
	}
	id := patterns.Patterns[0].ID
	if got := call(a, "context", map[string]any{"pattern_id": id, "from": "2026-01-08"}); !strings.Contains(got, "lint") || strings.Contains(got, "setup") {
		t.Fatal(got)
	}
	call(a, "save_finding", map[string]any{"pattern_id": id, "analyst": "one", "observation": "password=privateSample", "experiment": "Check lockfile"})
	b := connect("sample")
	got := call(b, "findings", nil)
	if strings.Contains(got, "privateSample") || !strings.Contains(got, "Check lockfile") || call(b, "brief", nil) != "[]" || call(connect("other"), "findings", nil) != "[]" {
		t.Fatal(got)
	}
	invoke(t, "", "clear-reviews", "--project", "sample")
	if call(b, "findings", nil) != "[]" {
		t.Fatal("retained notes")
	}
}
