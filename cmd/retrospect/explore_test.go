package main

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestExploreWordLimitCountsDistinctWordsNotPhrases(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	invoke(t, "", "enable", "demo")
	invoke(t, `{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"one","event_id":"a","timestamp":"2026-01-01T00:00:00Z","type":"user_message","content":"check"}
{"schema_version":1,"source":"demo","project_id":"app","session_id":"s","turn_id":"two","event_id":"b","timestamp":"2026-01-01T00:01:00Z","type":"user_message","content":"check status"}`, "import", "--source", "demo")

	// Distinct literal phrases can reduce to the same word. Later inputs
	// still have to constrain the result and pass word validation.
	args := []string{"explore", "--project", "app", "--words"}
	for i := range 17 {
		args = append(args, "--text", "check"+strings.Repeat(" ", i))
	}
	data := invoke(t, "", append(args, "--text", "status")...)
	var got results
	if err := json.Unmarshal([]byte(data), &got); err != nil || len(got.Items) != 1 || got.Items[0].ID != "b" {
		t.Fatalf("late word did not narrow the results: %s (%v)", data, err)
	}
	if err := run(t.Context(), append(args, "--text", "---"), strings.NewReader(""), io.Discard, io.Discard); err == nil {
		t.Fatal("accepted a trailing phrase with no words")
	}
}
