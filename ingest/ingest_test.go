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
