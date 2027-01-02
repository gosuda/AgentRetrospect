package ingest

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/core"
)

func TestRealTranscriptFixturesDecodeAndNormalize(t *testing.T) {
	for _, tc := range []struct {
		source string
		file   string
	}{
		{"claude", "claude.jsonl"},
		{"cursor", "cursor-cli.jsonl"},
		{"cursor", "cursor-ide.jsonl"},
	} {
		path := filepath.Join("testdata", tc.file)
		events, err := DecodeFile(tc.source, "auto", path)
		if err != nil || len(events) == 0 {
			t.Fatalf("%s (%s): got %d events, err=%v", tc.source, tc.file, len(events), err)
		}
		for i := range events {
			if err := events[i].Normalize(tc.source, "app"); err != nil {
				t.Fatalf("%s (%s) event %d failed normalize: %v", tc.source, tc.file, i, err)
			}
		}
	}
}

func TestCodexAndAgyDecodersFilterSubagentsAndExtractUserRequest(t *testing.T) {
	const codexRollout = `{"type":"session_meta","timestamp":"2027-01-02T01:00:00Z","payload":{"id":"sess-1","cwd":"/repo","model_provider":"openai"}}
{"type":"turn_context","timestamp":"2027-01-02T01:00:01Z","payload":{"model":"gpt-5"}}
{"type":"event_msg","timestamp":"2027-01-02T01:00:02Z","payload":{"type":"user_message","message":"# AGENTS.md instructions\nignored"}}
{"type":"event_msg","timestamp":"2027-01-02T01:00:03Z","payload":{"type":"user_message","message":"Remove the wrapper"}}
{"type":"event_msg","timestamp":"2027-01-02T01:00:04Z","payload":{"type":"agent_message","message":"Removed."}}
{"type":"token_usage_record","timestamp":"2027-01-02T01:00:05Z","payload":{"response_id":"r1","usage":{"total_tokens":42}}}`

	evs, err := Decode("codex", "auto", "", strings.NewReader(codexRollout))
	if err != nil || len(evs) != 3 {
		t.Fatalf("unexpected codex events: %+v, %v", evs, err)
	}
	if evs[0].Origin != core.OriginHuman || evs[0].Content != "Remove the wrapper" || evs[2].Usage.Tokens != 42 {
		t.Fatalf("unexpected codex event payloads: %+v", evs)
	}

	const agyStream = `{"step_index":0,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2027-01-02T01:00:00Z","content":"<user_information>\nCommand Working Directory: C:\\workspace\\app\n</user_information>"}
{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2027-01-02T01:00:01Z","content":"<USER_REQUEST>\nDelete dead flag\n</USER_REQUEST>\n<ADDITIONAL_METADATA>ignored</ADDITIONAL_METADATA>"}
{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2027-01-02T01:00:02Z","model":"gemini-3","input_tokens":10,"cache_read_tokens":5,"output_tokens":7,"content":"Deleted."}`

	agyPath := filepath.Join("11111111-2222-3333-4444-555555555555", ".system_generated", "logs", "transcript_full.jsonl")
	agyEvs, err := Decode("agy", "auto", agyPath, strings.NewReader(agyStream))
	if err != nil || len(agyEvs) != 2 {
		t.Fatalf("unexpected agy events: %+v, %v", agyEvs, err)
	}
	if agyEvs[0].Content != "Delete dead flag" || agyEvs[0].Workspace != `C:\workspace\app` || agyEvs[1].Usage.Tokens != 22 {
		t.Fatalf("unexpected agy event extraction: %+v", agyEvs)
	}
}

func TestOMPOpenCodeAndCursorVisibilityBoundaries(t *testing.T) {
	const ompInput = `{"type":"session","id":"s"}
{"type":"message","id":"u","timestamp":"2027-01-02T01:00:00Z","message":{"role":"user","content":[{"type":"text","synthetic":true,"text":"private"},{"type":"text","text":"  keep  "},{"type":"text","ignored":true,"text":"private"},{"type":"text","text":"spacing"}]}}
{"type":"message","id":"a","timestamp":"2027-01-02T01:00:01Z","message":{"role":"assistant","content":[{"type":"text","ignored":true,"text":"private"}],"usage":{"totalTokens":7}}}`
	ompEvs, err := Decode("omp", "auto", "", strings.NewReader(ompInput))
	if err != nil || len(ompEvs) != 2 || ompEvs[0].Origin != core.OriginHuman || ompEvs[0].Content != "  keep  \nspacing" {
		t.Fatalf("unexpected omp events: %+v, %v", ompEvs, err)
	}
	if a := ompEvs[1]; a.Origin != core.OriginUsage || a.Content != "" || a.Turn != "u" || a.Usage == nil || a.Usage.Tokens != 7 {
		t.Fatalf("unexpected omp usage-only event: %+v", a)
	}

	const ocInput = `{"info":{"id":"s"},"messages":[
{"type":"user","id":"u","time":{"created":1},"text":"request"},
{"type":"synthetic","id":"s","time":{"created":2},"text":"private"},
{"type":"user","role":"assistant","id":"wrong","time":{"created":3},"text":"private"},
{"type":"user","id":"hidden","time":{"created":4},"text":"private","content":[{"type":"text","ignored":true,"text":"private"}]},
{"type":"assistant","id":"a","time":{"created":5,"completed":6},"content":[{"type":"text","text":"answer"}]}]}`
	ocEvs, err := Decode("opencode", "auto", "", strings.NewReader(ocInput))
	if err != nil || len(ocEvs) != 2 || ocEvs[0].Content != "request" || ocEvs[1].Origin != core.OriginAgent || ocEvs[1].Turn != "u" || ocEvs[1].Content != "answer" {
		t.Fatalf("unexpected opencode events: %+v, %v", ocEvs, err)
	}

	const cursorInput = `{"type":"system","subtype":"init","session_id":"s"}
{"type":"user","role":"assistant","timestamp_ms":1,"message":{"content":"private"}}
{"role":"user","timestamp_ms":2,"message":{"content":[{"type":"text","text":"private"},{"type":"text","text":"<user_query> </user_query>"}]}}
{"role":"user","timestamp_ms":3,"message":{"content":[{"type":"text","text":"<user_query>truncated"},{"type":"text","text":"private"}]}}
{"role":"user","message":{"content":[{"type":"text","synthetic":true,"text":"<timestamp>Thursday, Jul 23, 2026, 11:20 PM (UTC+2)</timestamp>"},{"type":"text","text":"<user_query> ask </user_query>"},{"type":"text","text":null},{"type":"future","text":"private"}]}}
{"role":"assistant","message":{"content":[{"type":"text","text":""},{"type":"text","text":"<user_query>literal</user_query>"}]}}`
	curEvs, err := Decode("cursor", "auto", "", strings.NewReader(cursorInput))
	if err != nil || len(curEvs) != 2 {
		t.Fatalf("unexpected cursor events: %+v, %v", curEvs, err)
	}
	u, a := curEvs[0], curEvs[1]
	if u.Origin != core.OriginHuman || u.Content != "ask" || u.ID != "record-5" || u.Session != "s" || u.Clock != "request_clock" || u.Time.Hour() != 21 {
		t.Fatalf("unexpected cursor user event: %+v", u)
	}
	if a.Origin != core.OriginAgent || a.Content != "<user_query>literal</user_query>" || a.Turn != u.ID || a.Clock != "inherited" || !a.Time.Equal(u.Time) {
		t.Fatalf("unexpected cursor assistant event: %+v", a)
	}

	const conflictInput = `{"type":"user","sessionId":"private","session_id":"s","timestamp_ms":1,"message":{"content":"private"}}`
	if _, err := Decode("cursor", "auto", "", strings.NewReader(conflictInput)); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("expected scrubbed session conflict error, got %v", err)
	}
}
