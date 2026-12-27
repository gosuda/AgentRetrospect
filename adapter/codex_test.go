package adapter

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/action"
)

func readCodex(t *testing.T, rollout string) []action.Event {
	t.Helper()
	var events []action.Event
	err := Codex(strings.NewReader(rollout), func(e action.Event) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestCodexAppendBetweenMirrors(t *testing.T) {
	const prefix = `{"type":"session_meta","payload":{"id":"root","cwd":"/repo","model_provider":"local","base_instructions":{"text":"private"}}}
{"type":"turn_context","payload":{"turn_id":"turn1","model":"small"}}
{"type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"private"}]}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions for /repo\nprivate"}]}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>private</environment_context>"}]}}
{"timestamp":"2026-03-01T05:00:01Z","type":"response_item","payload":{"id":"prompt","type":"message","role":"user","content":[{"type":"input_text","text":"# Context from my IDE setup:\nprivate\n## My request for Codex:\nTest it"},{"type":"input_image","image_url":"private"}]}}
`
	const tail = `{"timestamp":"2026-03-01T05:00:01.999Z","type":"event_msg","payload":{"type":"user_message","message":"Test it"}}
{"type":"response_item","payload":{"type":"function_call_output","output":"private"}}
{"type":"event_msg","payload":{"type":"agent_reasoning","text":"private"}}
{"timestamp":"2026-03-01T05:00:02Z","type":"event_msg","payload":{"type":"agent_message","message":"OK"}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"OK"}]}}
{"timestamp":"2026-03-01T05:00:03Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":17},"total_token_usage":{"total_tokens":900}}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn1","last_agent_message":"OK"}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn2"}}
{"timestamp":"2026-03-01T05:00:04Z","type":"event_msg","payload":{"type":"user_message","message":"Test it"}}
{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":17},"total_token_usage":{"total_tokens":900}}}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":920}}}}`
	first := readCodex(t, prefix)
	got := readCodex(t, prefix+tail)
	if len(first) != 1 || len(got) != 4 || !reflect.DeepEqual(got[0], first[0]) || got[0].ID != "prompt" || got[0].Content != "Test it" || got[0].Turn != "turn1" {
		t.Fatalf("mirrored user: %+v -> %+v", first, got)
	}
	if a := got[1]; a.Type != action.Assistant || a.Content != "OK" || a.Time.Second() != 2 || a.Workspace != "/repo" || a.Model != "small" || a.Provider != "local" || a.Usage != nil {
		t.Fatalf("assistant: %+v", a)
	}
	if got[2].Type != action.UsageOnly || got[2].Usage == nil || got[2].Usage.Tokens != 17 || got[2].Usage.Kind != "measured" || got[3].Turn != "turn2" || got[3].Content != "Test it" || got[3].ID == got[0].ID {
		t.Fatalf("usage or repeated prompt: %+v", got)
	}
}

func TestCodexCompletedItemMirrors(t *testing.T) {
	const start = `{"type":"session_meta","payload":{"id":"s"}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"t"}}
`
	const display = `{"timestamp":"2026-03-01T00:00:01Z","type":"event_msg","payload":{"type":"agent_message","message":"Done"}}
`
	const item = `{"timestamp":"2026-03-01T00:00:02Z","type":"event_msg","payload":{"type":"item_completed","turn_id":"t","item":{"id":"a","type":"AgentMessage","content":[{"type":"Text","text":"Done"}]}}}
`
	for _, pair := range [][2]string{{display, item}, {item, display}} {
		before := readCodex(t, start+pair[0])
		after := readCodex(t, start+pair[0]+pair[1])
		if len(before) != 1 || !reflect.DeepEqual(before, after) {
			t.Fatalf("changed identity: %+v -> %+v", before, after)
		}
	}
}

func TestCodexDistinctCommentarySurvivesCompletedFinal(t *testing.T) {
	const stream = `{"type":"session_meta","payload":{"id":"s"}}
{"timestamp":"2026-03-01T00:00:01Z","type":"event_msg","payload":{"type":"agent_message","message":"Checking"}}
{"timestamp":"2026-03-01T00:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"id":"a","type":"AgentMessage","content":[{"type":"Text","text":"Done"}]}}}
{"timestamp":"2026-03-01T00:00:03Z","type":"event_msg","payload":{"type":"agent_message","message":"Done"}}`
	got := readCodex(t, stream)
	if len(got) != 2 || got[0].Content != "Checking" || got[1].Content != "Done" {
		t.Fatal(got)
	}
}

func TestCodexPaginatedFork(t *testing.T) {
	got := readCodex(t, `{"type":"session_meta","payload":{"id":"child","session_id":"root","forked_from_id":"root","forked_from_ordinal_exclusive":4,"history_mode":"paginated"}}
{"type":"event_msg","ordinal":2,"payload":{"type":"user_message","message":"copied"}}
{"type":"event_msg","payload":{"type":"item_completed","thread_id":"root","item":{"type":"UserMessage","content":[{"type":"text","text":"copied"}]}}}
{"type":"turn_context","payload":{"turn_id":"t","cwd":"/src"}}
{"type":"event_msg","payload":{"type":"item_completed","turn_id":"t","thread_id":"child","completed_at_ms":1700000000000,"item":{"type":"UserMessage","id":"u","content":[{"type":"text","text":"Test"}]}}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"Reasoning","content":["private"]}}}
{"type":"event_msg","payload":{"type":"item_completed","completed_at_ms":1700000001000,"item":{"type":"AgentMessage","id":"a","content":[{"type":"Text","text":"Done"}]}}}
{"timestamp":"2026-05-01T00:00:01Z","type":"token_usage_record","payload":{"thread_id":"child","turn_id":"t","response_id":"r","usage":{"total_tokens":14},"thread_token_usage":{"total_tokens":99}}}
{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":14}}}}`)
	if len(got) != 3 || got[0].Session != "child" || got[0].ID != "u" || got[0].Turn != "t" || got[0].Workspace != "/src" || got[0].Content != "Test" || got[1].ID != "a" || got[1].Time.Unix() != 1700000001 || got[1].Content != "Done" || got[2].Usage == nil || got[2].Usage.Tokens != 14 {
		t.Fatalf("fork: %+v", got)
	}
}

func TestCodexTruncationAndCallbackErrors(t *testing.T) {
	const data = `{"type":"session_meta","payload":{"id":"s"}}
{"timestamp":"2026-06-01T00:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"Test"}}`
	stop := errors.New("stop")
	if err := Codex(strings.NewReader(data), func(action.Event) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("callback error: %v", err)
	}
	if err := Codex(strings.NewReader(data+`{"type":"private`), func(action.Event) error { return nil }); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("truncation: %v", err)
	}
}
