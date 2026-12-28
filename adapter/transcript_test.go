package adapter

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/action"
)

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
