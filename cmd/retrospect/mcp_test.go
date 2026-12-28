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
	reject := func(tool string, args map[string]any) {
		t.Helper()
		r, err := a.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || !r.IsError {
			t.Fatal(tool, err, r)
		}
	}
	var core, career string
	if json.Unmarshal([]byte(call(a, "playbook", nil)), &core) != nil ||
		json.Unmarshal([]byte(call(a, "playbook", map[string]any{"name": "career"})), &career) != nil ||
		core != invoke(t, "", "skill") || career != invoke(t, "", "skill", "career") {
		t.Fatal("wrong playbook")
	}
	reject("playbook", map[string]any{"name": "unknown"})
	labels := map[string][]string{"task": {"setup"}, "topic": {"dependencies", "tooling"}, "intent": {"correction"}}
	first := store.EventRef{Source: "demo", Session: "setup", Turn: "t1", ID: "u1"}
	batch := map[string]any{"items": []store.Annotation{{Ref: first, Labels: labels}}}
	call(a, "annotate", batch)
	add := map[string]any{"items": []store.Annotation{{Ref: first, Labels: store.Labels{"topic": {"tooling", "build"}}}}}
	call(a, "annotate", add)
	call(a, "annotate", add)
	reject("annotate", map[string]any{"items": []store.Annotation{{Ref: first, Clear: true, Labels: store.Labels{}}}})
	reject("annotate", map[string]any{"items": []store.Annotation{
		{Ref: store.EventRef{Source: "demo", Session: "lint", Turn: "t2", ID: "u2"}, Labels: labels},
		{Ref: first, Labels: store.Labels{"topic": strings.Fields("a b c d e f g h i j k l m n")}},
	}})
	if got := call(a, "annotations", nil); !strings.Contains(got, `"correction"`) || !strings.Contains(got, `"dependencies"`) || strings.Count(got, `"build"`) != 1 || strings.Count(got, `"tooling"`) != 1 {
		t.Fatal(got)
	}
	if got := call(a, "trends", map[string]any{"labels": map[string][]string{"topic": {"tooling"}}, "interval": "week"}); !strings.Contains(got, `"2026-W01":{"demo":{"requests":1,"classified":1,"matched":1`) || !strings.Contains(got, `"2026-W02":{"demo":{"requests":1,"classified":0,"matched":0`) {
		t.Fatal(got)
	}
	if got := call(a, "annotations", map[string]any{"unclassified": true}); !strings.Contains(got, `"u2"`) || strings.Contains(got, `"u1"`) {
		t.Fatal(got)
	}
	if got := call(a, "overview", map[string]any{"until": "2026-01-10"}); !strings.Contains(got, `"requests":1`) {
		t.Fatal(got)
	}
	if got := call(a, "list_sessions", map[string]any{"limit": 1}); !strings.Contains(got, "next_offset") || strings.Contains(got, "lint") {
		t.Fatal(got)
	}
	if got := call(a, "search", map[string]any{"text": "LOCKFILE"}); !strings.Contains(got, "a1") || strings.Contains(got, "a2") {
		t.Fatal(got)
	}
	if got := call(a, "read_session", map[string]any{"source": "demo", "session_id": "setup", "offset": 1}); !strings.Contains(got, "a1") || strings.Contains(got, "u1") {
		t.Fatal(got)
	}
	if got := call(a, "read_turns", map[string]any{"source": "demo", "session_id": "lint", "turn_ids": []string{"t2"}}); !strings.Contains(got, "u2") || strings.Contains(got, "u1") {
		t.Fatal(got)
	}
	if got := call(a, "sample", map[string]any{"from": "2026-01-10"}); !strings.Contains(got, "u2") || strings.Contains(got, "a2") {
		t.Fatal(got)
	}
	long := strings.Repeat("한", 900)
	invoke(t, `{"schema_version":1,"source":"demo","project_id":"long","session_id":"s","turn_id":"t","event_id":"e","timestamp":"2026-02-01T00:00:00Z","type":"user_message","content":"`+long+`"}`, "import", "--source", "demo")
	invoke(t, `{"schema_version":1,"source":"demo","project_id":"long","session_id":"s","turn_id":"t","event_id":"reply","timestamp":"2026-02-01T00:01:00Z","type":"assistant_message","content":"`+long+` api.v2 적용"}`, "import", "--source", "demo")
	invoke(t, `{"schema_version":1,"source":"demo","project_id":"long","session_id":"s","turn_id":"next","event_id":"follow","timestamp":"2026-02-02T00:00:00Z","type":"user_message","content":"Keep the public API"}`, "import", "--source", "demo")
	reader := connect("long")
	packet := call(reader, "context", map[string]any{"text": "API.V2"})
	if !strings.Contains(packet, "api.v2 적용") || !strings.Contains(packet, "Keep the public API") || !strings.Contains(packet, `"matched_turns":1`) {
		t.Fatal(packet)
	}
	window := invoke(t, "", "context", "--project", "long", "--text", "한", "--until", "2026-02-02")
	if !strings.Contains(window, `"matched_turns":1`) || strings.Contains(window, "follow") {
		t.Fatal(window)
	}
	latest := invoke(t, "", "context", "--project", "sample", "--text", "pnpm", "--limit", "1")
	if !strings.Contains(latest, `"matched_turns":2`) || !strings.Contains(latest, "lint") || strings.Contains(latest, "setup") {
		t.Fatal(latest)
	}
	// A match beyond the opening preview must remain readable in both clients.
	filtered := invoke(t, "", "explore", "--project", "long", "--role", "assistant", "--text", "API.V2")
	if !strings.Contains(filtered, "api.v2 적용") || filtered != call(reader, "search", map[string]any{"text": "API.V2", "role": "assistant"})+"\n" {
		t.Fatal(filtered)
	}
	if got := invoke(t, "", "explore", "--project", "long", "--role", "user", "--text", "api.v2"); !strings.Contains(got, `"items":[]`) {
		t.Fatal(got)
	}
	joined := map[string]string{}
	for offset := 0; ; offset++ {
		var chunk results
		data := call(reader, "read_turns", map[string]any{"source": "demo", "session_id": "s", "turn_ids": []string{"t"}, "offset": offset, "limit": 1})
		if json.Unmarshal([]byte(data), &chunk) != nil || len(chunk.Items) != 1 {
			t.Fatal(data)
		}
		joined[chunk.Items[0].ID] += chunk.Items[0].Content
		if chunk.Next == nil {
			break
		}
		if *chunk.Next != offset+1 {
			t.Fatal(data)
		}
	}
	if joined["e"] != long || joined["reply"] != long+" api.v2 적용" {
		t.Fatal("chunk boundary changed message")
	}
	ref := store.EventRef{Source: "demo", Session: "setup", Turn: "t1", ID: "a1"}
	observation := call(a, "save_finding", map[string]any{"analyst": "reader", "observation": "The reply mentions the lockfile.", "evidence": []store.EventRef{ref}})
	var standalone store.Finding
	if json.Unmarshal([]byte(observation), &standalone) != nil || standalone.ID == "" || call(a, "brief", nil) != "[]" {
		t.Fatal(observation)
	}
	if text := invoke(t, "/skip\n", "review", "--project", "sample", "--finding", standalone.ID); !strings.Contains(text, standalone.Observation) || strings.Contains(text, "Proposed experiment:") {
		t.Fatal(text)
	}
	note := map[string]any{"analyst": "observer", "observation": "checked lockfile", "experiment": "try earlier", "evidence": []store.EventRef{ref}, "hypothesis": "password=hiddenValue"}
	invalid := func(c *mcp.ClientSession) {
		r, err := c.CallTool(ctx, &mcp.CallToolParams{Name: "save_finding", Arguments: note})
		if err != nil || !r.IsError {
			t.Fatal("accepted invalid evidence", err, r)
		}
	}
	invalid(connect("other"))
	note["counter_evidence"] = []store.EventRef{ref}
	invalid(a)
	ref.ID = "missing"
	note["counter_evidence"] = []store.EventRef{ref}
	invalid(a)
	delete(note, "counter_evidence")
	var f store.Finding
	result := call(a, "save_finding", note)
	if json.Unmarshal([]byte(result), &f) != nil || f.ID == "" || strings.Contains(result, "hiddenValue") || call(a, "brief", nil) != "[]" {
		t.Fatal(result)
	}
	review := []string{"review", "--project", "sample", "--finding", f.ID}
	gotReview := invoke(t, "reason\ntry\nCheck lockfile first\nyes\n", review...)
	if strings.Contains(gotReview, "0 occurrences") || !strings.Contains(call(a, "experiments", nil), f.ID) {
		t.Fatal(gotReview)
	}
	invoke(t, "stop\nyes\n", review...)
	if call(a, "experiments", nil) != "[]" {
		t.Fatal("withdrawal failed")
	}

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
	invoke(t, "", "clear-annotations", "--project", "other")
	if !strings.Contains(call(a, "annotations", nil), `"build"`) {
		t.Fatal("cross-project label loss")
	}
	invoke(t, "", "clear-annotations", "--project", "sample")
	if got := call(a, "annotations", nil); strings.Contains(got, `"build"`) || !strings.Contains(got, `"u1"`) || call(a, "findings", nil) == "[]" {
		t.Fatal(got)
	}
	call(a, "annotate", batch)
	invoke(t, "", "clear-reviews", "--project", "sample")
	if !strings.Contains(call(b, "annotations", nil), `"tooling"`) {
		t.Fatal("clearing reviews removed labels")
	}
	if call(b, "findings", nil) != "[]" {
		t.Fatal("retained notes")
	}
}
