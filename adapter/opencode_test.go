package adapter

import (
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/action"
)

func readOpenCode(t *testing.T, export string) []action.Event {
	t.Helper()
	var events []action.Event
	err := OpenCode(strings.NewReader(export), func(e action.Event) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestOpenCodeVisiblePartsAndIncrementalSnapshot(t *testing.T) {
	const export = `{"info":{"id":"s","directory":"/repo","time":{"created":100}},"messages":[
{"info":{"id":"old","role":"user","time":{"created":1}},"parts":[{"type":"text","text":"inherited"}]},
{"info":{"id":"u","role":"user","sessionID":"s","time":{"created":101},"model":{"providerID":"local","modelID":"small"},"summary":{"title":"private"},"system":"private"},"parts":[{"type":"text","text":"private","synthetic":true},{"type":"text","text":"Test"},{"type":"text","text":"private","ignored":true},{"type":"file","text":"private"}]},
{"info":{"id":"step","parentID":"u","role":"assistant","time":{"created":102,"completed":103},"tokens":{"input":5,"output":4,"reasoning":3,"cache":{"read":2,"write":1}}},"parts":[{"type":"tool","state":{"output":"private"}},{"type":"step-finish","tokens":{"total":15}}]},
{"info":{"id":"summary","role":"assistant","time":{"created":104},"summary":true},"parts":[{"type":"text","text":"private"}]},
{"info":{"id":"a","parentID":"u","role":"assistant","time":{"created":105},"modelID":"small","providerID":"local"},"parts":[{"type":"reasoning","text":"private"},{"type":"text","text":"Testing","time":{"start":106}}]}]}`
	initial := readOpenCode(t, export)
	if len(initial) != 2 || initial[0].Content != "Test" || initial[0].Turn != "u" || initial[0].Time.UnixMilli() != 101 || initial[0].Workspace != "/repo" || initial[0].Model != "small" || initial[1].Type != action.UsageOnly || initial[1].Turn != "u" || initial[1].Usage == nil || initial[1].Usage.Tokens != 15 {
		t.Fatalf("initial: %+v", initial)
	}
	complete := strings.Replace(export, `"Testing","time":{"start":106}`, `"Tested","time":{"start":106,"end":107}},{"type":"text","text":"OK"`, 1)
	if pending := readOpenCode(t, complete); len(pending) != 2 {
		t.Fatalf("text parts ended before message: %+v", pending)
	}
	complete = strings.Replace(complete, `"created":105`, `"created":105,"completed":108`, 1)
	got := readOpenCode(t, complete)
	if len(got) != 3 || got[0].ID != initial[0].ID || got[1].ID != initial[1].ID {
		t.Fatalf("replay: %+v", got)
	}
	if a := got[2]; a.ID != "a" || a.Turn != "u" || a.Content != "Tested\nOK" || a.Type != action.Assistant || a.Usage != nil || a.Provider != "local" || a.Model != "small" {
		t.Fatalf("completed: %+v", a)
	}
}

func TestOpenCodeSessionExport(t *testing.T) {
	got := readOpenCode(t, `{"info":{"id":"child","location":{"directory":"/repo"},"fork":{"sessionID":"original"},"time":{"created":100},"tokens":{"total":200}},"messages":[
{"type":"user","id":"old","time":{"created":10},"text":"copied"},
{"type":"user","id":"u","time":{"created":100},"text":"Test"},
{"type":"synthetic","id":"s","time":{"created":101},"text":"private"},
{"type":"assistant","id":"a","time":{"created":102,"completed":103},"model":{"providerID":"local","id":"m"},"content":[{"type":"reasoning","text":"private"},{"type":"tool","text":"private"},{"type":"text","text":"OK"}],"tokens":{"total":8,"input":5,"output":3}}]}`)
	if len(got) != 2 || got[0].Session != "child" || got[0].Content != "Test" || got[0].Workspace != "/repo" || got[1].Turn != "u" || got[1].Content != "OK" || got[1].Model != "m" || got[1].Usage == nil || got[1].Usage.Tokens != 8 {
		t.Fatalf("flat export: %+v", got)
	}
}

func TestOpenCodeFlatVisibilityAndRoleDiagnostics(t *testing.T) {
	const input = `{"info":{"id":"s"},"messages":[
{"type":"user","id":"u","time":{"created":1},"text":"request"},
{"type":"synthetic","id":"s","time":{"created":2},"text":"private"},
{"type":"user","role":"assistant","id":"wrong","time":{"created":3},"text":"private"},
{"type":"user","id":"hidden","time":{"created":4},"text":"private","content":[{"type":"text","ignored":true,"text":"private"}]},
{"type":"assistant","id":"a","time":{"created":5,"completed":6},"content":[{"type":"text","text":"answer"}]}]}`
	var got []action.Event
	d, err := Inspect("opencode", "auto", strings.NewReader(input), func(e action.Event) error {
		got = append(got, e)
		return nil
	})
	if err != nil || d.Unknown != 1 || d.Ignored != 2 || len(got) != 2 {
		t.Fatal(d, got, err)
	}
	if got[0].Content != "request" || got[1].Type != action.Assistant || got[1].Turn != "u" || got[1].Content != "answer" {
		t.Fatal(got)
	}
}

func TestOpenCodeRejectsIncompleteOrMixedSnapshots(t *testing.T) {
	const start = `{"info":{"id":"s"},"messages":[{"info":{"role":"user","id":"u","time":{"created":100}},"parts":[{"type":"text","text":"private"}]}]`
	for _, raw := range []string{start, start + `}{}`, strings.Replace(start, `"role":"user"`, `"role":"user","sessionID":"other"`, 1) + `}`} {
		err := OpenCode(strings.NewReader(raw), func(action.Event) error { t.Fatal("imported incomplete or mismatched snapshot"); return nil })
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Fatalf("unsafe error: %v", err)
		}
	}
}
