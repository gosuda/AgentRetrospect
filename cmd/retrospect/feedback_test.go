package main

import (
	"encoding/json"
	"fmt"
	"github.com/gosuda/AgentRetrospect/insight"
	"github.com/gosuda/AgentRetrospect/store"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPrivateCheckoutMount(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	runGit(t, repo, "init", "--quiet")
	runGit(t, repo, "remote", "add", "origin", "https://github.com/gosuda/app.git")
	t.Chdir(repo)
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		if err := os.WriteFile(name, []byte("Existing project guidance\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const project = "github.com/gosuda/app"
	dir := filepath.Join(home, ".agents", "insights")
	invoke(t, "", "enable", "codex")
	invoke(t, "", "insight", "init", "--user", "alice", "--dir", dir)
	invoke(t, `{"schema_version":1,"source":"codex","project_id":"github.com/gosuda/app","session_id":"s","turn_id":"t","event_id":"u","timestamp":"2024-01-01T00:00:00Z","type":"user_message","content":"Use direct calls."}`, "import", "--source", "codex", "--format", "jsonl")
	invoke(t, `{"items":[{"scope":"project","topic":"app","id":"direct","title":"Direct calls","rule":"Call the private owner directly.","rejected":"Forwarding helpers.","trigger":"Refactoring internal calls.","impact":"maintainability","verify":"Trace the call graph.","watch":["wrapper*"],"evidence":[{"source":"codex","session_id":"s","turn_id":"t","event_id":"u"}]}]}`, "insight", "upsert", "--project", project)
	args := []string{"sync", "--user", "alice", "--home", home, "--workspace", repo, "--offline"}
	invoke(t, "", append(args, "--dry-run")...)
	if out := invoke(t, "", "insight", "personal", "--source", "codex"); out != "" {
		t.Fatal(out)
	}
	invoke(t, "", args...)
	for _, file := range []string{"AGENTS.md", "CLAUDE.md"} {
		b, err := os.ReadFile(file)
		if err != nil || string(b) != "Existing project guidance\n" {
			t.Fatalf("shared instructions: %s (%v)", b, err)
		}
	}
	if out := invoke(t, "", "insight", "personal", "--source", "codex"); !strings.Contains(out, "private owner") {
		t.Fatal(out)
	}
}
func TestFeedbackWindowAndDelivery(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RETROSPECT_HOME", home)
	dir := t.TempDir()
	invoke(t, "", "enable", "codex")
	invoke(t, "", "insight", "init", "--user", "alice", "--dir", dir)
	var stream strings.Builder
	for day := 1; day <= 9; day++ {
		fmt.Fprintf(&stream, `{"schema_version":1,"source":"codex","project_id":"app","session_id":"private-session","turn_id":"day%d","event_id":"user%d","timestamp":"2024-01-%02dT00:00:00Z","type":"user_message","content":"Use direct calls."}`+"\n", day, day, day)
	}
	invoke(t, stream.String(), "import", "--source", "codex", "--format", "jsonl")
	invoke(t, `{"items":[{"scope":"global","topic":"architecture","id":"direct","title":"Direct calls","rule":"Call the owner directly.","rejected":"Forwarding helpers.","trigger":"Refactoring internal calls.","impact":"maintainability","verify":"Trace the call graph.","applied_at":"2024-01-02T00:00:00Z","watch":["wrapper*"],"evidence":[{"source":"codex","session_id":"private-session","turn_id":"day1","event_id":"user1"}]}]}`, "insight", "upsert", "--project", "app")
	db, err := store.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	v, err := insight.Open(dir, db.DatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	const ref = "global:architecture#direct"
	c, err := resolveFeedbackRule(v, "alice", "app", ref)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2024, 1, 5, 0, 0, 0, 0, time.UTC)
	if err := db.ReplaceDeliveries("file", "app", "codex", []string{c.Revision()}, at); err != nil {
		t.Fatal(err)
	}
	for day, label := range map[int]string{3: "confirmed_correction", 5: "positive_confirmation", 6: "legitimate_exception", 7: "unrelated", 8: "uncertain", 9: "confirmed_correction"} {
		invoke(t, "", "insight", "observe", "--project", "app", "--ref", ref, "--source", "codex", "--session", "private-session", "--turn", fmt.Sprintf("day%d", day), "--event", fmt.Sprintf("user%d", day), "--label", label)
	}
	snap, err := insight.CollectTelemetry(db, v, insight.TelemetryOptions{User: "alice", Projects: []string{"app"}, From: at.AddDate(0, 0, -2), Until: at.AddDate(0, 0, 4)})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(snap)
	if len(snap.Recurrence) != 1 || snap.Totals.Requests != 6 || strings.Contains(string(raw), "private-session") {
		t.Fatal(string(raw))
	}
	r := snap.Recurrence[0]
	if r.Undelivered != 1 || r.Confirmed.Relevant != 1 || r.Confirmed.Positive != 1 || r.Confirmed.Exceptions != 1 || r.Confirmed.Unrelated != 1 || r.Confirmed.Uncertain != 1 || r.Verdict != "holding" {
		t.Fatal(string(raw))
	}
	local := invoke(t, "", "insight", "feedback", "--project", "app", "--ref", ref)
	if !strings.Contains(local, `"synced_at":"2024-01-05T00:00:00Z"`) || !strings.Contains(local, `"observed_at"`) || strings.Contains(local, "Use direct calls") {
		t.Fatal(local)
	}
}
