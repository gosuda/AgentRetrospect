package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestContextIncludesStandaloneRepliesBetweenRequests(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	invoke(t, "", "enable", "demo")
	const rows = `{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"t1","event_id":"u1","timestamp":"2026-01-01T00:00:00Z","type":"user_message","content":"check status"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"t1","event_id":"a1","timestamp":"2026-01-01T00:00:01Z","type":"assistant_message","content":"status pending"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"t2","event_id":"a2","timestamp":"2026-01-01T00:00:02Z","type":"assistant_message","content":"status changed"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"t2","event_id":"a3","timestamp":"2026-01-01T00:00:03Z","type":"assistant_message","content":"status ready"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"t3","event_id":"u2","timestamp":"2026-01-01T00:00:04Z","type":"user_message","content":"confirm status"}`
	invoke(t, rows, "import", "--source", "demo")
	// Both literals select the same messages. The short one must use the
	// timeline, the longer one exercises overlapping indexed neighborhoods.
	baseline := invoke(t, "", "context", "--project", "app", "--text", "st")
	got := invoke(t, "", "context", "--project", "app", "--text", "status")
	if got != baseline {
		t.Fatalf("indexed: %s\nscan: %s", got, baseline)
	}
	var result struct {
		Count    int        `json:"matched_turns"`
		Examples []exchange `json:"examples"`
	}
	if err := json.Unmarshal([]byte(got), &result); err != nil || result.Count != 3 || len(result.Examples) != 3 {
		t.Fatal(got)
	}
	last, solo, first := result.Examples[0], result.Examples[1], result.Examples[2]
	if solo.Request != nil || solo.Previous == nil || solo.Previous.ID != "a1" ||
		solo.Match == nil || solo.Match.ID != "a2" || solo.Reply == nil || solo.Reply.ID != "a3" ||
		solo.Next == nil || solo.Next.ID != "u2" || first.Next == nil || first.Next.ID != "u2" ||
		last.Previous == nil || last.Previous.ID != "a3" {
		t.Fatal(got)
	}
}

func TestSparseSearchMatchesTimeline(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	invoke(t, "", "enable", "demo")
	const rows = `{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"one","event_id":"a","timestamp":"2026-01-01T12:00:00Z","type":"assistant_message","content":"before"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"two","event_id":"b","timestamp":"2026-01-02T00:00:00Z","type":"user_message","content":"request"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"two","event_id":"c","timestamp":"2026-01-02T01:00:00Z","type":"assistant_message","content":"검색어.v2"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"other","turn_id":"two","event_id":"c","timestamp":"2026-01-02T01:00:00Z","type":"assistant_message","content":"검색어.V2"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"two","event_id":"d","timestamp":"2026-01-02T02:00:00Z","type":"assistant_message","content":"final"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"three","event_id":"e","timestamp":"2026-01-02T03:00:00Z","type":"assistant_message","content":"standalone"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"four","event_id":"f","timestamp":"2026-01-03T00:00:00Z","type":"user_message","content":"next"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"five","event_id":"g","timestamp":"2026-01-03T01:00:00Z","type":"user_message","content":"검색어.v2"}`
	invoke(t, rows, "import", "--source", "demo")
	for _, args := range [][]string{
		{"context", "--role", "assistant", "--session", "s"},
		{"context", "--from", "2026-01-02", "--until", "2026-01-03"},
		{"context", "--limit", "2"},
		{"explore", "--offset", "1", "--limit", "1"},
	} {
		args = append(args, "--project", "app", "--text")
		want := invoke(t, "", append(args, "검색")...)
		got := invoke(t, "", append(args, "검색어.V2")...)
		if got != want {
			t.Fatalf("%v indexed: %s\nscan: %s", args, got, want)
		}
	}
}

func TestSearchTextAtImport(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	invoke(t, "", "enable", "demo")
	const rows = `{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"one","event_id":"a","timestamp":"2026-01-01T00:00:00Z","type":"user_message","content":"이 변경을 적용","search_text":"request apply API.v2 change password=privateSample"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"one","event_id":"b","timestamp":"2026-01-01T00:01:00Z","type":"assistant_message","content":"적용했습니다"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"two","event_id":"c","timestamp":"2026-01-01T00:02:00Z","type":"user_message","content":"API","search_text":"question change history"}`
	invoke(t, rows, "import", "--source", "demo")
	search := func(query string) string {
		return invoke(t, "", "explore", "--project", "app", "--words", "--text", query)
	}
	if got := search("change API api"); !strings.Contains(got, "이 변경") || strings.Contains(got, "privateSample") || strings.Contains(got, `"event_id":"c"`) {
		t.Fatal(got)
	}
	if got := search("appl"); !strings.Contains(got, `"items":[]`) {
		t.Fatal(got)
	}
	if got := invoke(t, "", "context", "--project", "app", "--words", "--text", "v2 apply"); !strings.Contains(got, "적용했습니다") || !strings.Contains(got, `"matched_turns":1`) {
		t.Fatal(got)
	}
	pending := func() string { return invoke(t, "", "explore", "--project", "app", "--missing-search-text") }
	if got := pending(); !strings.Contains(got, `"event_id":"b"`) || strings.Contains(got, `"event_id":"a"`) {
		t.Fatal(got)
	}
	replay := strings.Replace(rows, `"content":"적용했습니다"`, `"content":"적용했습니다","search_text":"report apply complete"`, 1)
	invoke(t, strings.Replace(replay, "apply API.v2", "overwrite", 1), "import", "--source", "demo")
	if !strings.Contains(pending(), `"items":[]`) || !strings.Contains(search("complete report"), "적용했습니다") || !strings.Contains(search("API apply"), "이 변경") {
		t.Fatal("replay lost or overwrote a hint")
	}
	if raw := invoke(t, "", "show", "--project", "app", "--source", "demo", "--session", "s"); strings.Contains(raw, "search_text") {
		t.Fatal(raw)
	}
}

func TestMCPProjectEvidence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RETROSPECT_HOME", dir)
	invoke(t, "", "enable", "demo")
	invoke(t, "", "import", "--source", "demo", "../../examples/demo.jsonl")
	db, err := store.Open(os.Getenv("RETROSPECT_HOME"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	connect := func(project string, annotations bool) *mcp.ClientSession {
		a, b := mcp.NewInMemoryTransports()
		ss, err := server(db, project, annotations).Connect(ctx, a, nil)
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
	a := connect("sample", true)
	reject := func(tool string, args map[string]any) {
		t.Helper()
		r, err := a.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || !r.IsError {
			t.Fatal(tool, err, r)
		}
	}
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
	if got := call(a, "overview", map[string]any{"until": "2026-01-10"}); !strings.Contains(got, `"requests":1`) || !strings.Contains(got, `"measured_tokens":203`) || !strings.Contains(got, `"estimated_tokens":null`) {
		t.Fatal(got)
	}
	if got := call(a, "list_sessions", map[string]any{"limit": 1}); !strings.Contains(got, "next_offset") || strings.Contains(got, "lint") {
		t.Fatal(got)
	}
	if got := call(a, "search", map[string]any{"text": "LOCKFILE"}); !strings.Contains(got, "a1") || strings.Contains(got, "a2") {
		t.Fatal(got)
	}
	if got := call(a, "search", map[string]any{"source": "demo", "session_id": "setup", "offset": 1}); !strings.Contains(got, "a1") || strings.Contains(got, "u1") {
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
	reader := connect("long", false)
	reject("search", map[string]any{"words": true, "text": "한글"})
	reject("search", map[string]any{"words": true, "text": "---"})
	reject("search", map[string]any{"words": true, "text": "a b c d e f g h i j k l m n o p q"})
	reject("search", map[string]any{"missing_search_text": true, "text": "apply"})
	hint := map[string]any{"items": []store.SearchText{{Ref: store.EventRef{Source: "demo", Session: "s", Turn: "t", ID: "reply"}, Text: "Apply API.V2 migration password=privateSample"}}}
	reject("save_search_text", hint)
	if got := call(reader, "save_search_text", hint); !strings.Contains(got, `"added":1`) {
		t.Fatal(got)
	}
	if got := call(reader, "search", map[string]any{"text": "migration", "context": true}); !strings.Contains(got, `"matched_turns":1`) || !strings.Contains(got, `"search_text":"Apply`) || !strings.Contains(got, "한한") || strings.Contains(got, "privateSample") {
		t.Fatal(got)
	}
	if got := invoke(t, "", "explore", "--project", "long", "--text", "migration"); !strings.Contains(got, `"event_id":"reply"`) {
		t.Fatal(got)
	}
	if got := call(reader, "save_search_text", hint); !strings.Contains(got, `"skipped":1`) {
		t.Fatal(got)
	}
	if got := call(reader, "search", map[string]any{"missing_search_text": true}); strings.Contains(got, `"event_id":"reply"`) || !strings.Contains(got, `"event_id":"follow"`) {
		t.Fatal(got)
	}
	if got := call(reader, "search", map[string]any{"words": true, "text": "migration apply", "context": true}); !strings.Contains(got, `"matched_turns":1`) || !strings.Contains(got, `"event_id":"follow"`) {
		t.Fatal(got)
	}
	invoke(t, `{"schema_version":1,"source":"demo","project_id":"long","session_id":"s","turn_id":"t","event_id":"estimate","timestamp":"2026-02-02T01:00:00Z","type":"usage","usage":{"kind":"estimated","tokens":7}}
{"schema_version":1,"source":"demo","project_id":"long","session_id":"s","turn_id":"t","event_id":"more","timestamp":"2026-02-02T02:00:00Z","type":"usage","usage":{"kind":"estimated","tokens":8}}
{"schema_version":1,"source":"demo","project_id":"long","session_id":"s","turn_id":"t","event_id":"zero","timestamp":"2026-02-02T03:00:00Z","type":"usage","usage":{"kind":"measured","tokens":0}}`, "import", "--source", "demo")
	if got := call(reader, "overview", map[string]any{"from": "2026-02-02"}); !strings.Contains(got, `"measured_tokens":0`) || !strings.Contains(got, `"estimated_tokens":15`) || !strings.Contains(got, `"usage_records":3`) {
		t.Fatal(got)
	}
	for _, tc := range []struct{ role, session, want string }{
		{"assistant", "setup", "1"}, {"user", "setup", "0"}, {"assistant", "lint", "0"},
	} {
		got := invoke(t, "", "context", "--project", "sample", "--text", "lockfile", "--session", tc.session, "--role", tc.role)
		if !strings.Contains(got, `"matched_turns":`+tc.want) || tc.want == "1" && !strings.Contains(got, `"u1"`) {
			t.Fatal(got)
		}
	}
	reject("search", map[string]any{"context": true, "text": "pnpm", "offset": 1})
	if got := call(reader, "search", map[string]any{"text": "API.V2", "context": true, "role": "user"}); !strings.Contains(got, `"matched_turns":0`) {
		t.Fatal(got)
	}
	packet := call(reader, "search", map[string]any{"text": "API.V2", "context": true, "role": "assistant"})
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
	b := connect("sample", false)
	tools, err := b.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "annotate" || tool.Name == "annotations" || tool.Name == "trends" {
			t.Fatalf("label tools exposed without opt-in: %s", tool.Name)
		}
	}
	reject("save_note", map[string]any{"text": "no support", "evidence": []store.EventRef{}})
	reject("save_note", map[string]any{"text": "duplicated", "evidence": []store.EventRef{ref, ref}})
	note := map[string]any{"text": "Checked lockfile password=privateSample", "evidence": []store.EventRef{ref}}
	if r, err := reader.CallTool(ctx, &mcp.CallToolParams{Name: "save_note", Arguments: note}); err != nil || !r.IsError {
		t.Fatal("accepted evidence from another project", err, r)
	}
	var saved store.Note
	result := call(b, "save_note", note)
	if json.Unmarshal([]byte(result), &saved) != nil || saved.ID == "" || strings.Contains(result, "privateSample") || len(saved.Evidence) != 1 || saved.Evidence[0] != ref {
		t.Fatal(result)
	}
	got := call(a, "notes", nil)
	if strings.Contains(got, "privateSample") || !strings.Contains(got, "Checked lockfile") || call(reader, "notes", nil) != "[]" ||
		strings.TrimSpace(invoke(t, "", "notes", "--project", "sample")) != got || strings.TrimSpace(invoke(t, "", "brief", "--project", "sample")) != "[]" {
		t.Fatal(got)
	}
	invoke(t, "", "clear-annotations", "--project", "other")
	if !strings.Contains(call(a, "annotations", nil), `"build"`) {
		t.Fatal("cross-project label loss")
	}
	invoke(t, "", "clear-annotations", "--project", "sample")
	if got := call(a, "annotations", nil); strings.Contains(got, `"build"`) || !strings.Contains(got, `"u1"`) || call(a, "notes", nil) == "[]" {
		t.Fatal(got)
	}
	call(a, "annotate", batch)
	invoke(t, "", "clear-reviews", "--project", "sample")
	if !strings.Contains(call(a, "annotations", nil), `"tooling"`) {
		t.Fatal("clearing reviews removed labels")
	}
	if call(b, "notes", nil) != "[]" {
		t.Fatal("retained notes")
	}
}
