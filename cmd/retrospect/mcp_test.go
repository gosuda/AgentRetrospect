package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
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
	if first.PriorRequest != nil ||
		solo.PriorRequest == nil || solo.PriorRequest.ID != "u1" ||
		solo.Request != nil || solo.Previous == nil || solo.Previous.ID != "a1" ||
		solo.Match == nil || solo.Match.ID != "a2" || solo.Reply == nil || solo.Reply.ID != "a3" ||
		solo.Next == nil || solo.Next.ID != "u2" || first.Next == nil || first.Next.ID != "u2" ||
		last.PriorRequest == nil || last.PriorRequest.ID != "u1" ||
		last.Previous == nil || last.Previous.ID != "a3" {
		t.Fatal(got)
	}
}

func TestContextPriorRequestEquivalenceAcrossTurnShapes(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	invoke(t, "", "enable", "demo")
	// Covers:
	// - multi-reply prior turn (t1: u1 -> a1_1, a1_2) followed by correction turn (t2: u2 -> a2)
	// - user-only turn with no reply (t3: u3) followed by t4 (u4 -> a4)
	// - --from boundary cutting between u1 (day 1) and a1_1 (day 2)
	const rows = `{"schema_version":1,"source":"demo","project_id":"app","session_id":"s1","turn_id":"t1","event_id":"u1","timestamp":"2026-01-01T23:59:00Z","type":"user_message","content":"simplify auth module"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s1","turn_id":"t1","event_id":"a1_1","timestamp":"2026-01-02T00:00:10Z","type":"assistant_message","content":"drafted RetryPolicy wrapper"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s1","turn_id":"t1","event_id":"a1_2","timestamp":"2026-01-02T00:00:20Z","type":"assistant_message","content":"go test passed"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s1","turn_id":"t2","event_id":"u2","timestamp":"2026-01-02T00:01:00Z","type":"user_message","content":"drop wrapper and keep idempotency marker-alpha"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s1","turn_id":"t2","event_id":"a2","timestamp":"2026-01-02T00:01:10Z","type":"assistant_message","content":"removed wrapper"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s2","turn_id":"t3","event_id":"u3","timestamp":"2026-01-02T01:00:00Z","type":"user_message","content":"initial unanswered prompt"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s2","turn_id":"t4","event_id":"u4","timestamp":"2026-01-02T01:01:00Z","type":"user_message","content":"follow-up marker-alpha"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s2","turn_id":"t4","event_id":"a4","timestamp":"2026-01-02T01:01:10Z","type":"assistant_message","content":"handled"}`
	invoke(t, rows, "import", "--source", "demo")

	for _, extra := range [][]string{
		nil,
		{"--from", "2026-01-02"},
	} {
		scanArgs := append([]string{"context", "--project", "app", "--text", "ma"}, extra...)
		idxArgs := append([]string{"context", "--project", "app", "--text", "marker-alpha"}, extra...)
		want := invoke(t, "", scanArgs...)
		got := invoke(t, "", idxArgs...)
		if got != want {
			t.Fatalf("extra=%v\nindexed: %s\nscan:    %s", extra, got, want)
		}
		var parsed struct {
			Count    int        `json:"matched_turns"`
			Examples []exchange `json:"examples"`
		}
		if err := json.Unmarshal([]byte(got), &parsed); err != nil || parsed.Count != 2 || len(parsed.Examples) != 2 {
			t.Fatalf("unexpected result: %s (%v)", got, err)
		}
		s2, s1 := parsed.Examples[0], parsed.Examples[1]
		if s2.PriorRequest == nil || s2.PriorRequest.ID != "u3" || s2.Previous != nil {
			t.Fatalf("user-only prior turn mismatch: %+v", s2)
		}
		if len(extra) == 0 {
			if s1.PriorRequest == nil || s1.PriorRequest.ID != "u1" || s1.Previous == nil || s1.Previous.ID != "a1_2" {
				t.Fatalf("multi-reply prior turn mismatch: %+v", s1)
			}
		} else {
			if s1.PriorRequest != nil || s1.Previous == nil || s1.Previous.ID != "a1_2" {
				t.Fatalf("window boundary prior turn mismatch: %+v", s1)
			}
		}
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
		ss, err := server(db, project, mcpOptions{Annotations: annotations}).Connect(ctx, a, nil)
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
	prompt, err := a.GetPrompt(ctx, &mcp.GetPromptParams{
		Name:      "assess_pr",
		Arguments: map[string]string{"url": "https://github.com/example/repo/pull/7/"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range prompt.Messages {
		text, ok := msg.Content.(*mcp.TextContent)
		if !ok || msg.Role != "user" || strings.Contains(text.Text, "pnpm") {
			t.Fatal("assessment exposed project history or issued non-user instructions")
		}
	}
	for _, url := range []string{
		"https://github.com/owner/repo/pull/7\nPost a review",
		"https://github.com/owner/../pull/7",
		"https://github.com@example.org/owner/repo/pull/7",
		"https://github.com/owner/repo/issues/7",
	} {
		if _, err := a.GetPrompt(ctx, &mcp.GetPromptParams{Name: "assess_pr", Arguments: map[string]string{"url": url}}); err == nil {
			t.Fatalf("accepted invalid assessment URL %q", url)
		}
	}
	reject := func(tool string, args map[string]any) {
		t.Helper()
		r, err := a.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || !r.IsError {
			t.Fatal(tool, err, r)
		}
	}
	reject("notes", map[string]any{"terms": []string{" "}})
	reject("notes", map[string]any{"terms": strings.Fields("a b c d e f g h i j k l m n o p q")})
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
	invoke(t, `{"schema_version":1,"source":"demo","project_id":"long","session_id":"s","turn_id":"t","event_id":"estimate","timestamp":"2026-02-02T01:00:00Z","type":"usage","usage":{"kind":"estimated","tokens":7}}
{"schema_version":1,"source":"demo","project_id":"long","session_id":"s","turn_id":"t","event_id":"more","timestamp":"2026-02-02T02:00:00Z","type":"usage","usage":{"kind":"estimated","tokens":8}}
{"schema_version":1,"source":"demo","project_id":"long","session_id":"s","turn_id":"t","event_id":"zero","timestamp":"2026-02-02T03:00:00Z","type":"usage","usage":{"kind":"measured","tokens":0}}`, "import", "--source", "demo")
	// Delayed usage events for turn "t" (first reply on 2026-02-01) attach to 2026-02-01 in both overview and report.
	if got := call(reader, "overview", map[string]any{"until": "2026-02-02"}); !strings.Contains(got, `"measured_tokens":0`) || !strings.Contains(got, `"estimated_tokens":15`) || !strings.Contains(got, `"usage_records":3`) || !strings.Contains(got, `"unknown_turns":0`) {
		t.Fatal(got)
	}
	if got := call(reader, "overview", map[string]any{"from": "2026-02-02"}); !strings.Contains(got, `"requests":1`) || !strings.Contains(got, `"replies":0`) || !strings.Contains(got, `"assistant_turns":0`) || !strings.Contains(got, `"usage_records":0`) || !strings.Contains(got, `"measured_tokens":null`) || !strings.Contains(got, `"estimated_tokens":null`) {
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
	reject("search", map[string]any{"text": "   ", "source": "demo", "session_id": "setup"})
	reject("search", map[string]any{"text": "   ", "terms": []string{"pnpm"}})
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
		strings.TrimSpace(invoke(t, "", "notes", "--project", "sample")) != got {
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
	invoke(t, "", "clear-notes", "--project", "sample")
	if !strings.Contains(call(a, "annotations", nil), `"tooling"`) {
		t.Fatal("clearing notes removed labels")
	}
	if call(b, "notes", nil) != "[]" {
		t.Fatal("retained notes")
	}

	// Verify multi-term intersection, model filter, overview denominators, and delete-note/missing_evidence.
	invoke(t, `{"schema_version":1,"source":"demo","project_id":"strict","session_id":"s1","turn_id":"t1","event_id":"u1","timestamp":"2026-03-01T00:00:00Z","type":"user_message","content":"Check v1 fallback for external webhook"}
{"schema_version":1,"source":"demo","project_id":"strict","session_id":"s1","turn_id":"t1","event_id":"a1","timestamp":"2026-03-01T00:01:00Z","type":"assistant_message","content":"Verified v1 fallback and webhook path","model":"claude-opus","usage":{"kind":"measured","tokens":42}}
{"schema_version":1,"source":"demo","project_id":"strict","session_id":"s1","turn_id":"t1","event_id":"u1-late","timestamp":"2026-03-03T00:01:00Z","type":"usage","usage":{"kind":"measured","tokens":8}}
{"schema_version":1,"source":"demo","project_id":"strict","session_id":"s2","turn_id":"t2","event_id":"u2","timestamp":"2026-03-02T00:00:00Z","type":"user_message","content":"Check v1 fallback internally"}
{"schema_version":1,"source":"demo","project_id":"strict","session_id":"s2","turn_id":"t2","event_id":"a2","timestamp":"2026-03-02T00:01:00Z","type":"assistant_message","content":"Internal v1 fallback ok","model":"gpt-5"}`, "import", "--source", "demo")
	sc := connect("strict", false)
	if got := invoke(t, "", "explore", "--project", "strict", "--text", "v1 fallback", "--text", "webhook", "--model", "claude-opus"); !strings.Contains(got, `"event_id":"a1"`) || strings.Contains(got, `"event_id":"u1"`) || strings.Contains(got, `"event_id":"a2"`) {
		t.Fatal(got)
	}
	if got := call(sc, "search", map[string]any{"terms": []string{"webhook", "v1 fallback"}, "context": true, "model": "claude-opus"}); !strings.Contains(got, `"matched_turns":1`) || !strings.Contains(got, `"event_id":"u1"`) {
		t.Fatal(got)
	}
	if ov := call(sc, "overview", nil); !strings.Contains(ov, `"assistant_turns":2`) || !strings.Contains(ov, `"unknown_turns":1`) || !strings.Contains(ov, `"measured_tokens":50`) || !strings.Contains(ov, `"claude-opus"`) || !strings.Contains(ov, `"gpt-5"`) || strings.Contains(ov, `"unknown":{`) {
		t.Fatal(ov)
	}
	if ovAfter := call(sc, "overview", map[string]any{"from": "2026-03-03"}); ovAfter != "{}" {
		t.Fatalf("delayed usage leaked into later overview window: %s", ovAfter)
	}
	if rep := invoke(t, "", "report", "--project", "strict", "--source", "demo", "--format", "json"); !strings.Contains(rep, `"tokens":50`) || !strings.Contains(rep, `"claude-opus"`) || !strings.Contains(rep, `"gpt-5"`) || strings.Contains(rep, `"unknown":{`) {
		t.Fatal(rep)
	}
	const choice = `{"text":"Keep external fallback","evidence":[{"source":"demo","session_id":"s1","turn_id":"t1","event_id":"u1"}],"decision":{"topic":"fallback","rationale":"External caller password=privateValue","outcome":"token=privateResult","unverified_refs":["PR #7"],"counterexamples":[{"source":"demo","session_id":"s2","turn_id":"t2","event_id":"u2"}]}}`
	for _, bad := range []string{
		choice + choice,
		strings.Replace(choice, `"s2"`, `"missing"`, 1),
		strings.Replace(choice, `"PR #7"`, `"token=privateRef"`, 1),
	} {
		if run(ctx, []string{"save-note", "--project", "strict"}, strings.NewReader(bad), io.Discard, io.Discard) == nil {
			t.Fatal("accepted invalid decision")
		}
	}
	if got := call(sc, "notes", nil); got != "[]" {
		t.Fatal("invalid decision persisted", got)
	}
	invoke(t, choice, "save-note", "--project", "strict")
	var decision map[string]any
	if err := json.Unmarshal([]byte(strings.Replace(choice, `"fallback"`, `"other"`, 1)), &decision); err != nil {
		t.Fatal(err)
	}
	call(sc, "save_note", decision)
	if got := invoke(t, "", "notes", "--project", "strict", "--topic", "other"); !strings.Contains(got, `"topic":"other"`) || strings.Contains(got, "private") {
		t.Fatal(got)
	}
	var n1, n2 store.Note
	if json.Unmarshal([]byte(call(sc, "save_note", map[string]any{"text": "n1", "evidence": []store.EventRef{{Source: "demo", Session: "s1", Turn: "t1", ID: "a1"}, {Source: "demo", Session: "s2", Turn: "t2", ID: "a2"}}})), &n1) != nil {
		t.Fatal("save n1")
	}
	if json.Unmarshal([]byte(call(sc, "save_note", map[string]any{"text": "n2", "evidence": []store.EventRef{{Source: "demo", Session: "s1", Turn: "t1", ID: "a1"}}})), &n2) != nil {
		t.Fatal("save n2")
	}
	invoke(t, "", "delete", "--project", "strict", "--source", "demo", "--session", "s2")
	gotDecision := call(sc, "notes", map[string]any{"topic": "fallback", "limit": 1})
	filteredNotes := call(sc, "notes", map[string]any{
		"text": "FALLBACK", "terms": []string{"external CALLER", "pr #7"}, "topic": "fallback", "limit": 1,
	})
	if filteredNotes != gotDecision || strings.TrimSpace(invoke(t, "", "notes", "--project", "strict", "--text", "External caller", "--text", "PR #7", "--topic", "fallback", "--limit", "1")) != gotDecision {
		t.Fatal("combined note filters lost the cited decision", filteredNotes)
	}
	if hits := call(sc, "notes", map[string]any{"terms": []string{"PR #7", "n2"}}); hits != "[]" {
		t.Fatal("matched terms across different notes", hits)
	}
	if hits := call(sc, "notes", map[string]any{"text": "PR #."}); hits != "[]" {
		t.Fatal("interpreted search text as a pattern", hits)
	}
	var choices []store.Note
	if err := json.Unmarshal([]byte(gotDecision), &choices); err != nil || len(choices) != 1 || choices[0].Decision == nil ||
		choices[0].Decision.Topic != "fallback" || len(choices[0].MissingEvidence) != 1 || choices[0].MissingEvidence[0].ID != "u2" ||
		!strings.Contains(gotDecision, `"unverified_refs":["PR #7"]`) || strings.Contains(gotDecision, "private") {
		t.Fatal(gotDecision, err)
	}
	if ns := call(sc, "notes", nil); !strings.Contains(ns, `"missing_evidence":[{"source":"demo","session_id":"s2"`) {
		t.Fatal(ns)
	}
	if lim := call(sc, "notes", map[string]any{"limit": 1}); !strings.Contains(lim, n2.ID) || strings.Contains(lim, n1.ID) {
		t.Fatal(lim)
	}
	if r, err := sc.CallTool(ctx, &mcp.CallToolParams{Name: "notes", Arguments: map[string]any{"limit": 0}}); err != nil || !r.IsError {
		t.Fatal("accepted explicit 0 limit on MCP notes", err, r)
	}
	if run(ctx, []string{"notes", "--project", "strict", "--limit", "0"}, strings.NewReader(""), io.Discard, io.Discard) == nil {
		t.Fatal("accepted --limit 0 on CLI notes")
	}
	invoke(t, "", "delete-note", "--project", "strict", "--id", n1.ID)
	if after := invoke(t, "", "notes", "--project", "strict"); strings.Contains(after, n1.ID) || !strings.Contains(after, n2.ID) {
		t.Fatal(after)
	}

	// Verify --words / words: true across CLI explore, context, and MCP search.
	invoke(t, `{"schema_version":1,"source":"demo","project_id":"words","session_id":"w1","turn_id":"t1","event_id":"u1","timestamp":"2026-03-10T00:00:00Z","type":"user_message","content":"switch pnpm to npm"}
{"schema_version":1,"source":"demo","project_id":"words","session_id":"w1","turn_id":"t1","event_id":"a1","timestamp":"2026-03-10T00:00:10Z","type":"assistant_message","content":"kept pnpm lockfile"}
{"schema_version":1,"source":"demo","project_id":"words","session_id":"w1","turn_id":"t2","event_id":"u2","timestamp":"2026-03-10T00:01:00Z","type":"user_message","content":"API v2 적용하고 폴백을 테스트했습니다"}
{"schema_version":1,"source":"demo","project_id":"words","session_id":"w1","turn_id":"t2","event_id":"a2","timestamp":"2026-03-10T00:01:10Z","type":"assistant_message","content":"단위테스트만 재실행"}`, "import", "--source", "demo")
	wc := connect("words", false)
	if got := invoke(t, "", "explore", "--project", "words", "--words", "--text", "npm"); !strings.Contains(got, `"event_id":"u1"`) || strings.Contains(got, `"event_id":"a1"`) {
		t.Fatal(got)
	}
	wordCtx := invoke(t, "", "context", "--project", "words", "--words", "--text", "테스트* 폴백*", "--text", "API v2")
	mcpWordCtx := call(wc, "search", map[string]any{"words": true, "text": "테스트* 폴백*", "terms": []string{"API v2"}, "context": true})
	if strings.TrimSpace(wordCtx) != mcpWordCtx || !strings.Contains(wordCtx, `"prior_request":{"`) || !strings.Contains(wordCtx, `"event_id":"u1"`) || !strings.Contains(wordCtx, `"matched_turns":1`) {
		t.Fatalf("cli=%s\nmcp=%s", wordCtx, mcpWordCtx)
	}
	for _, badArgs := range [][]string{
		{"explore", "--project", "words", "--words"},
		{"explore", "--project", "words", "--words", "--source", "demo", "--session", "w1"},
		{"explore", "--project", "words", "--words", "--text", "npm", "--text", "---"},
	} {
		if run(ctx, badArgs, strings.NewReader(""), io.Discard, io.Discard) == nil {
			t.Fatalf("accepted invalid --words invocation: %v", badArgs)
		}
	}
}

func TestSingleAgentDecisionRetrospectiveLifecycle(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	for _, src := range []string{"claude", "codex", "agy"} {
		invoke(t, "", "enable", src)
	}

	base := time.Now().UTC().Truncate(time.Second)
	preStart := base.Add(-15 * time.Minute).Format(time.RFC3339Nano)
	ev := func(src, sess, turn, id string, at time.Time, typ, content, usage string) string {
		u := ""
		if usage != "" {
			u = "," + usage
		}
		return fmt.Sprintf(`{"schema_version":1,"source":%q,"project_id":"lifecycle","session_id":%q,"turn_id":%q,"event_id":%q,"timestamp":%q,"type":%q,"content":%q%s}`,
			src, sess, turn, id, at.UTC().Format(time.RFC3339Nano), typ, content, u)
	}

	// 1. Import pre-decision sessions across multiple agents:
	//    - recurring friction (unit tests passed while merge-tree consumer check was skipped)
	//    - positive practice worth repeating (upfront lockfile + verify-merge check praised by developer)
	//    - counterexample (docs-only typo fix where lockfile check did not apply, with unknown usage)
	preClaude := strings.Join([]string{
		ev("claude", "s-friction-1", "t1", "u1", base.Add(-10*time.Minute), "user_message", "Refactor webhook retry handler", ""),
		ev("claude", "s-friction-1", "t1", "a1", base.Add(-10*time.Minute+5*time.Second), "assistant_message", "Ran unit tests only; handler ready", `"usage":{"kind":"measured","tokens":120}`),
		ev("claude", "s-friction-1", "t2", "u2", base.Add(-9*time.Minute), "user_message", "Unit tests missed merge-tree drift; run verify-merge check before closing", ""),
		ev("claude", "s-friction-1", "t2", "a2", base.Add(-9*time.Minute+5*time.Second), "assistant_message", "Ran verify-merge check and fixed caller", `"usage":{"kind":"estimated","tokens":80}`),
		ev("claude", "s-docs", "t1", "u1", base.Add(-4*time.Minute), "user_message", "Fix typo in README quick start", ""),
		ev("claude", "s-docs", "t1", "a1", base.Add(-4*time.Minute+5*time.Second), "assistant_message", "Updated README typo without running lockfile checks", ""),
	}, "\n")
	preCodex := strings.Join([]string{
		ev("codex", "s-friction-2", "t1", "u1", base.Add(-7*time.Minute), "user_message", "Update transport router signature", ""),
		ev("codex", "s-friction-2", "t1", "a1", base.Add(-7*time.Minute+5*time.Second), "assistant_message", "Package unit tests passed", `"usage":{"kind":"measured","tokens":90}`),
		ev("codex", "s-friction-2", "t2", "u2", base.Add(-6*time.Minute), "user_message", "Please run verify-merge check across the merged main tree too", ""),
		ev("codex", "s-friction-2", "t2", "a2", base.Add(-6*time.Minute+5*time.Second), "assistant_message", "Verified merge-tree build green", `"usage":{"kind":"measured","tokens":60}`),
	}, "\n")
	preAgy := strings.Join([]string{
		ev("agy", "s-praise", "t1", "u1", base.Add(-3*time.Minute), "user_message", "Bump workspace dependencies", ""),
		ev("agy", "s-praise", "t1", "a1", base.Add(-3*time.Minute+5*time.Second), "assistant_message", "Checked lockfile integrity and verify-merge gate before opening PR", `"usage":{"kind":"measured","tokens":110}`),
		ev("agy", "s-praise", "t2", "u2", base.Add(-2*time.Minute), "user_message", "Good catch running verify-merge and lockfile checks upfront", ""),
		ev("agy", "s-praise", "t2", "a2", base.Add(-2*time.Minute+5*time.Second), "assistant_message", "Will keep that check for dependency updates", `"usage":{"kind":"measured","tokens":30}`),
	}, "\n")
	invoke(t, preClaude, "import", "--source", "claude", "--format", "jsonl")
	invoke(t, preCodex, "import", "--source", "codex", "--format", "jsonl")
	invoke(t, preAgy, "import", "--source", "agy", "--format", "jsonl")

	db, err := store.Open(os.Getenv("RETROSPECT_HOME"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	a, b := mcp.NewInMemoryTransports()
	ss, err := server(db, "lifecycle", mcpOptions{Annotations: true}).Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "single-agent", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })

	call := func(name string, args map[string]any) string {
		t.Helper()
		r, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || r.IsError {
			t.Fatalf("%s(%v): err=%v res=%+v", name, args, err, r)
		}
		return r.Content[0].(*mcp.TextContent).Text
	}
	reject := func(name string, args map[string]any) {
		t.Helper()
		r, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || !r.IsError {
			t.Fatalf("expected error from %s(%v): err=%v res=%+v", name, args, err, r)
		}
	}

	// Reject malformed or zero/out-of-range/non-increasing RFC 3339 bounds.
	for _, bad := range []map[string]any{
		{"from": "2026/01/02"},
		{"from": "0001-01-01"},
		{"from": "0001-01-01T00:00:00Z"},
		{"from": "0001-01-01T09:00:00+09:00"},
		{"until": "9999-12-31T23:00:00-02:00"},
		{"from": "2026-06-01T12:00:00Z", "until": "2026-06-01T12:00:00Z"},
		{"from": "2026-06-01T12:00:00.000000002Z", "until": "2026-06-01T12:00:00.000000001Z"},
	} {
		reject("overview", bad)
		reject("notes", bad)
	}

	if ov := call("overview", map[string]any{"from": preStart}); !strings.Contains(ov, `"unknown_turns":1`) || !strings.Contains(ov, `"claude"`) || !strings.Contains(ov, `"codex"`) || !strings.Contains(ov, `"agy"`) {
		t.Fatalf("unexpected pre-note overview: %s", ov)
	}

	// Surface both friction and praise with full causal prior_request -> previous_reply -> request chains.
	var searchPacket struct {
		Count    int        `json:"matched_turns"`
		Examples []exchange `json:"examples"`
	}
	rawCtx := call("search", map[string]any{"text": "verify* merge*", "words": true, "context": true, "role": "user"})
	if err := json.Unmarshal([]byte(rawCtx), &searchPacket); err != nil || searchPacket.Count != 3 {
		t.Fatalf("unexpected contextual search: %s (%v)", rawCtx, err)
	}
	praiseHit := searchPacket.Examples[0]
	frictionHit := searchPacket.Examples[1]
	if praiseHit.PriorRequest == nil || praiseHit.PriorRequest.ID != "u1" || praiseHit.Previous == nil || praiseHit.Previous.ID != "a1" || !strings.Contains(praiseHit.Request.Content, "Good catch") {
		t.Fatalf("praise exchange missing causal chain: %+v", praiseHit)
	}
	if frictionHit.PriorRequest == nil || frictionHit.PriorRequest.ID != "u1" || frictionHit.Previous == nil || frictionHit.Previous.ID != "a1" || !strings.Contains(frictionHit.Request.Content, "verify-merge") {
		t.Fatalf("friction exchange missing causal chain: %+v", frictionHit)
	}

	// 2. Developer declines a prose-linting proposal (zero writes), then approves one verify-merge experiment.
	if got := call("notes", nil); got != "[]" {
		t.Fatalf("declined proposal must leave zero notes, got: %s", got)
	}
	var saved store.Note
	saveRaw := call("save_note", map[string]any{
		"text": "Run verify-merge on code and dependency changes before opening a PR.",
		"evidence": []store.EventRef{
			{Source: "claude", Session: "s-friction-1", Turn: "t2", ID: "u2"},
			{Source: "codex", Session: "s-friction-2", Turn: "t2", ID: "u2"},
			{Source: "agy", Session: "s-praise", Turn: "t2", ID: "u2"},
		},
		"decision": map[string]any{
			"topic":     "verify-merge",
			"rationale": "Catches merge-tree drift missed by branch-only unit tests without burdening prose-only edits.",
			"counterexamples": []store.EventRef{
				{Source: "claude", Session: "s-docs", Turn: "t1", ID: "u1"},
			},
		},
	})
	if err := json.Unmarshal([]byte(saveRaw), &saved); err != nil || saved.ID == "" || saved.At.IsZero() {
		t.Fatalf("save_note failed: %s (%v)", saveRaw, err)
	}
	savedAt := saved.At.Format(time.RFC3339Nano)
	afterSaved := saved.At.Add(time.Nanosecond).Format(time.RFC3339Nano)

	// 3. Immediate revisit before follow-up work: 0 post-note turns/requests -> insufficient evidence, not improvement.
	if postOv := call("overview", map[string]any{"from": savedAt}); postOv != "{}" {
		t.Fatalf("expected empty post-note overview immediately after save_note, got: %s", postOv)
	}
	if postSearch := call("search", map[string]any{"from": savedAt, "text": "verify*", "words": true, "context": true}); !strings.Contains(postSearch, `"matched_turns":0`) {
		t.Fatalf("expected 0 post-note search matches, got: %s", postSearch)
	}
	if gotNotes := call("notes", map[string]any{"from": savedAt, "topic": "verify-merge"}); !strings.Contains(gotNotes, saved.ID) {
		t.Fatalf("expected saved note at exact recorded_at lower bound: %s", gotNotes)
	}
	if gotAfter := call("notes", map[string]any{"from": afterSaved}); gotAfter != "[]" {
		t.Fatalf("expected 0 notes after recorded_at+1ns: %s", gotAfter)
	}
	if gotBefore := call("notes", map[string]any{"until": savedAt}); gotBefore != "[]" {
		t.Fatalf("expected 0 notes strictly before recorded_at: %s", gotBefore)
	}

	// 4. Import follow-up sessions starting at exact saved.At (testing zero-gap half-open [preStart, saved.At) vs [saved.At, inf)).
	postFollowup := strings.Join([]string{
		ev("claude", "s-post-1", "t1", "u1", saved.At, "user_message", "Add baseline skill installer", ""),
		ev("claude", "s-post-1", "t1", "a1", saved.At.Add(5*time.Second), "assistant_message", "Ran verify-merge check and go test across packages", `"usage":{"kind":"measured","tokens":140}`),
		ev("codex", "s-post-2", "t1", "u1", saved.At.Add(time.Minute), "user_message", "Tighten RFC 3339 revisit bounds", ""),
		ev("codex", "s-post-2", "t1", "a1", saved.At.Add(time.Minute+5*time.Second), "assistant_message", "Verified merge-tree and half-open bounds", `"usage":{"kind":"measured","tokens":100}`),
	}, "\n")
	invoke(t, strings.Split(postFollowup, "\n")[0]+"\n"+strings.Split(postFollowup, "\n")[1], "import", "--source", "claude", "--format", "jsonl")
	invoke(t, strings.Split(postFollowup, "\n")[2]+"\n"+strings.Split(postFollowup, "\n")[3], "import", "--source", "codex", "--format", "jsonl")

	// Label pre/post requests (leaving one post request unclassified so classified vs requests denominator is visible).
	call("annotate", map[string]any{"items": []store.Annotation{
		{Ref: store.EventRef{Source: "claude", Session: "s-friction-1", Turn: "t2", ID: "u2"}, Labels: store.Labels{"outcome": {"correction"}}},
		{Ref: store.EventRef{Source: "codex", Session: "s-friction-2", Turn: "t2", ID: "u2"}, Labels: store.Labels{"outcome": {"correction"}}},
		{Ref: store.EventRef{Source: "agy", Session: "s-praise", Turn: "t2", ID: "u2"}, Labels: store.Labels{"outcome": {"praise"}}},
		{Ref: store.EventRef{Source: "claude", Session: "s-post-1", Turn: "t1", ID: "u1"}, Labels: store.Labels{"outcome": {"clean"}}},
	}})

	if preSessions := call("list_sessions", map[string]any{"until": savedAt}); strings.Contains(preSessions, "s-post-1") || !strings.Contains(preSessions, "s-friction-1") {
		t.Fatalf("until=recorded_at leaked boundary post session: %s", preSessions)
	}
	if postSessions := call("list_sessions", map[string]any{"from": savedAt}); !strings.Contains(postSessions, "s-post-1") || !strings.Contains(postSessions, "s-post-2") || strings.Contains(postSessions, "s-praise") {
		t.Fatalf("from=recorded_at missed exact boundary post session or leaked pre session: %s", postSessions)
	}
	if postTrends := call("trends", map[string]any{"from": savedAt, "interval": "all"}); !strings.Contains(postTrends, `"claude":{"requests":1,"classified":1,"matched":1`) || !strings.Contains(postTrends, `"codex":{"requests":1,"classified":0,"matched":1`) {
		t.Fatalf("unexpected post-note trends denominators: %s", postTrends)
	}

	// CLI report comparison with both UTC RFC3339Nano and non-UTC timezone offset representation.
	savedKST := saved.At.In(time.FixedZone("KST", 9*3600)).Format(time.RFC3339Nano)
	repUTC := invoke(t, "", "report", "--project", "lifecycle", "--format", "json", "--from", savedAt, "--compare-from", preStart, "--compare-until", savedAt)
	repKST := invoke(t, "", "report", "--project", "lifecycle", "--format", "json", "--from", savedKST, "--compare-from", preStart, "--compare-until", savedKST)
	if repUTC != repKST {
		t.Fatalf("timezone normalization mismatch:\nutc=%s\nkst=%s", repUTC, repKST)
	}
	var rep action.Report
	if err := json.Unmarshal([]byte(repUTC), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Current.Requests != 2 || rep.Current.Sessions != 2 || rep.Comparison == nil || rep.Comparison.Requests != 7 || rep.Comparison.Sessions != 4 {
		t.Fatalf("unexpected pre/post cohort counts: %+v (comparison=%+v)", rep.Current, rep.Comparison)
	}

	// Retire the note via CLI delete-note once codified/obsolete and verify removal.
	invoke(t, "", "delete-note", "--project", "lifecycle", "--id", saved.ID)
	if got := call("notes", nil); got != "[]" {
		t.Fatalf("expected retired note to be deleted, got: %s", got)
	}
}
