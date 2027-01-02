package adapter

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/action"
)

func TestCursorQueryVisibilityAndDiagnostics(t *testing.T) {
	const input = `{"type":"system","subtype":"init","session_id":"s"}
{"type":"user","role":"assistant","timestamp_ms":1,"message":{"content":"private"}}
{"role":"user","timestamp_ms":2,"message":{"content":[{"type":"text","text":"private"},{"type":"text","text":"<user_query> </user_query>"}]}}
{"role":"user","timestamp_ms":3,"message":{"content":[{"type":"text","text":"<user_query>truncated"},{"type":"text","text":"private"}]}}
{"role":"user","message":{"content":[{"type":"text","synthetic":true,"text":"<timestamp>Thursday, Jul 23, 2026, 11:20 PM (UTC+2)</timestamp>"},{"type":"text","text":"<user_query> ask </user_query>"},{"type":"text","text":null},{"type":"future","text":"private"}]}}
{"role":"assistant","message":{"content":[{"type":"text","text":""},{"type":"text","text":"<user_query>literal</user_query>"}]}}`
	var got []action.Event
	d, err := Inspect("cursor", "auto", strings.NewReader(input), func(e action.Event) error {
		got = append(got, e)
		return nil
	})
	if err != nil || d.Unknown != 1 || d.Partial != 1 || d.Ignored != 3 || len(got) != 2 {
		t.Fatal(d, got, err)
	}
	u, a := got[0], got[1]
	if u.Type != action.User || u.Content != "ask" || u.ID != "record-5" || u.Session != "s" || u.TimeOrigin != "request_clock" || u.Time.Hour() != 21 {
		t.Fatal(u)
	}
	if a.Type != action.Assistant || a.Content != "<user_query>literal</user_query>" || a.Turn != u.ID || a.TimeOrigin != "inherited" || !a.Time.Equal(u.Time) {
		t.Fatal(a)
	}
}

func TestCursorRejectsConflictingSessionIDs(t *testing.T) {
	const input = `{"type":"user","sessionId":"private","session_id":"s","timestamp_ms":1,"message":{"content":"private"}}`
	err := Cursor(strings.NewReader(input), func(action.Event) error {
		t.Fatal("emitted a message with ambiguous identity")
		return nil
	})
	if err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
}

func TestClaudeUnknownLayoutWithoutTurn(t *testing.T) {
	const input = `{"type":"assistant","sessionId":"s","uuid":"a","message":{"content":[{"type":"text","text":"orphan"},{"type":"future"}]}}
{"type":"user","sessionId":"s","uuid":"u","timestamp":"2026-01-01T00:00:00Z","message":{"content":[{"type":"text","text":"question"},{"type":"text"}]}}`
	var got []action.Event
	d, err := Inspect("claude", "auto", strings.NewReader(input), func(e action.Event) error {
		got = append(got, e)
		return nil
	})
	if err != nil || d.Unknown != 1 || d.Partial != 1 || d.Ignored != 0 || len(got) != 1 || got[0].Content != "question" {
		t.Fatal(d, got, err)
	}
}

func TestTranscriptBoundaries(t *testing.T) {
	for _, source := range []string{"claude", "cursor"} {
		t.Run(source, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "subagents")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "child.jsonl")
			body := `{"type":"user","uuid":"x","sessionId":"s","timestamp":"2026-01-01T00:00:00Z","message":{"content":"private"}}`
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			var got []action.Event
			add := func(e action.Event) error { got = append(got, e); return nil }
			if err := Decode(source, "auto", f, add); err != nil || len(got) != 0 {
				t.Fatal(err, got)
			}
			synthetic := strings.Replace(body, `"type"`, `"toolUseResult":{"stdout":"private"},"type"`, 1)
			if err := Decode(source, "auto", strings.NewReader(synthetic), add); err != nil || len(got) != 0 {
				t.Fatal(err, got)
			}
			canonical := `{"schema_version":1,"source":"` + source + `","session_id":"s","event_id":"u","turn_id":"u","project_id":"app","timestamp":"2026-01-01T00:00:00Z","type":"user_message","content":"visible"}`
			if err := Decode(source, "jsonl", strings.NewReader(canonical), add); err != nil || len(got) != 1 || got[0].Content != "visible" {
				t.Fatal(err, got)
			}
		})
	}
}
