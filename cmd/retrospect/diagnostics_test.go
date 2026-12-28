package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/adapter"
)

func TestCollectionDiagnostics(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	invoke(t, "", "enable", "claude")
	input := `{"type":"user","sessionId":"s","uuid":"u","timestamp":"2026-01-01T00:00:00Z","message":{"content":"hello"}}
{"type":"user","sessionId":"s","uuid":"t","message":{"content":[{"type":"tool_result","content":"private"}]}}
{"type":"assistant","sessionId":"s","uuid":"a","message":{"body":"private"}}
{"type":"new_message","body":"private"}`
	for i := range 2 {
		raw := invoke(t, input, "import", "--source", "claude", "--project", "app", "--diagnostics", "json")
		var result struct {
			adapter.Diagnostics
			Imported, Duplicate int
		}
		if err := json.Unmarshal([]byte(raw), &result); err != nil || result.Records != 4 || result.Unknown != 2 || result.Ignored != 1 || result.Imported != 1-i || result.Duplicate != i || len(result.Warnings) == 0 || strings.Contains(raw, "private") {
			t.Fatal(raw, err)
		}
	}
	if got := invoke(t, input, "import", "--source", "claude", "--project", "app"); !strings.Contains(got, "Unrecognized") {
		t.Fatal(got)
	}
}

func TestProjectMapping(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	dir := t.TempDir()
	invoke(t, "no\n", "project", "register", "app", dir)
	if got := strings.TrimSpace(invoke(t, "", "project", "list")); got != "[]" {
		t.Fatal(got)
	}
	invoke(t, "yes\n", "project", "register", "app", dir)
	invoke(t, "yes\n", "project", "alias", "app", "/mnt/c/workspace/example")
	invoke(t, "", "enable", "custom")
	e := action.Event{Version: 1, Source: "custom", Session: "s", Turn: "t", ID: "u", Type: action.User, Content: "test", Workspace: "/mnt/c/workspace/example", Project: "original", Time: time.Unix(100, 0).UTC()}
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	invoke(t, "", "exclude", "app")
	if got := invoke(t, string(data), "import", "--source", "custom"); !strings.Contains(got, "skipped=1") {
		t.Fatal(got)
	}
	invoke(t, "", "include", "app")
	invoke(t, string(data), "import", "--source", "custom")
	invoke(t, string(data), "import", "--source", "custom", "--project", "override")
	for _, project := range []string{"app", "override"} {
		if got := invoke(t, "", "show", "--project", project, "--source", "custom", "--session", "s"); !strings.Contains(got, "test") {
			t.Fatal(got)
		}
	}
}
