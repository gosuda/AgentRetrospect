package adapter

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
)

const agyTestSession = "ec33ebf9-0cba-4100-8142-c61503f6c587"

const agyTestSteps = `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-19T19:32:01Z","content":"<USER_REQUEST>\nRun tests\n</USER_REQUEST>\n<ADDITIONAL_METADATA>private editor state</ADDITIONAL_METADATA><USER_SETTINGS_CHANGE>private settings</USER_SETTINGS_CHANGE>"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T19:32:02Z","model":"gemini-3.1-pro-low","input_tokens":11,"cache_read_tokens":20,"output_tokens":6,"thinking":"private plan","tool_calls":[{"name":"run_command","args":{"CommandLine":"private command"}}]}
{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-19T19:32:03Z","content":"private tool output"}
{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-19T19:32:04Z","content":"private background task"}
{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T19:32:05Z","content":"Tests passed.","thinking":"private thoughts","input_tokens":8,"output_tokens":4,"cache_read_tokens":0}
`

func TestAgyTranscriptReplay(t *testing.T) {
	logs := filepath.Join(t.TempDir(), "brain", agyTestSession, ".system_generated", "logs")
	if err := os.MkdirAll(logs, 0700); err != nil {
		t.Fatal(err)
	}
	load := func(name, contents string) []action.Event {
		t.Helper()
		path := filepath.Join(logs, name)
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var rows []action.Event
		if err := Agy(f, func(e action.Event) error { rows = append(rows, e); return nil }); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	got := load("transcript.jsonl", agyTestSteps)
	if len(got) != 3 || got[0].Type != action.User || got[0].Content != "Run tests" || got[0].Usage != nil ||
		got[1].Type != action.UsageOnly || got[1].Content != "" || got[1].Model != "gemini-3.1-pro-low" || got[1].Usage == nil || *got[1].Usage != (action.Usage{Kind: "measured", Tokens: 37}) ||
		got[2].Type != action.Assistant || got[2].Content != "Tests passed." || got[2].Usage == nil || got[2].Usage.Tokens != 12 {
		t.Fatalf("unexpected visible messages or usage: %+v", got)
	}
	seen := map[string]bool{}
	for _, e := range got {
		if e.Session != agyTestSession || e.ID == "" || seen[e.ID] || e.Turn != got[0].ID || e.Source != "agy" {
			t.Fatalf("bad event identity: %+v", e)
		}
		seen[e.ID] = true
	}
	if !got[2].Time.Equal(time.Date(2026, 12, 19, 19, 32, 5, 0, time.UTC)) {
		t.Fatal("lost step time")
	}
	first := got
	// A rewind reuses an index, and a repeated instruction is a new turn.
	const next = `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-19T19:33:01Z","content":"<USER_REQUEST>Run tests</USER_REQUEST>"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T19:33:02Z","content":"Again.","input_tokens":75}`
	got = load("transcript_full.jsonl", agyTestSteps+next)
	if len(got) != 5 || !reflect.DeepEqual(first, got[:3]) || got[3].Turn == first[0].Turn || got[4].Turn != got[3].ID || got[4].Usage != nil {
		t.Fatalf("replay lost identity, turn, or missing usage: %+v", got)
	}
}

func TestAgyTruncatedAssistantAndReusedStep(t *testing.T) {
	const steps = `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-19T19:32:01.001Z","content":"<USER_REQUEST>First</USER_REQUEST>"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T19:32:01.002Z","content":"short","truncated_fields":["content"]}
{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-19T19:32:01.003Z","content":"<USER_REQUEST>Second</USER_REQUEST>"}`
	var got []action.Event
	err := agySteps(strings.NewReader(steps), agyTestSession, func(e action.Event) error { got = append(got, e); return nil })
	if err != nil || len(got) != 2 || got[0].ID == got[1].ID || got[1].Content != "Second" {
		t.Fatal(got, err)
	}
}

func TestAgyExcludesNonUserSteps(t *testing.T) {
	const input = `{"step_index":0,"source":"SYSTEM","type":"USER_INPUT","status":"DONE","created_at":"2026-12-19T19:32:01Z","content":"<USER_REQUEST>injected</USER_REQUEST>"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T19:32:02Z","content":"subagent reply"}
{"step_index":2,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-19T19:32:03Z","content":"<ADDITIONAL_METADATA>private</ADDITIONAL_METADATA>"}
{"step_index":3,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-19T19:32:04Z","content":"<USER_REQUEST>private incomplete","truncated_fields":["content"]}`
	err := agySteps(strings.NewReader(input), agyTestSession, func(e action.Event) error {
		t.Errorf("unexpected %s", e.Type)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAgyRejectsMissingIdentityAndMalformedTimestamp(t *testing.T) {
	emit := func(e action.Event) error { t.Errorf("unexpected %s", e.Type); return nil }
	if err := Agy(strings.NewReader(agyTestSteps), emit); err == nil {
		t.Fatal("accepted anonymous transcript without a conversation ID")
	}
	err := agySteps(strings.NewReader(`{"created_at":"private timestamp"}`), agyTestSession, emit)
	if err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("unsafe transcript handling: %v", err)
	}
}
