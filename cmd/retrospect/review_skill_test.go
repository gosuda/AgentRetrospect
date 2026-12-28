package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/store"
)

func reviewFixture(t *testing.T) (string, string) {
	t.Helper()
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	invoke(t, "", "enable", "demo")
	invoke(t, "", "import", "--source", "demo", "../../examples/demo.jsonl")
	var report action.Report
	if err := json.Unmarshal([]byte(invoke(t, "", "report", "--project", "sample", "--format", "json")), &report); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(path, []byte("# Existing skill\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path, report.Patterns[0].ID
}

func readSkill(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestReviewApplySkill(t *testing.T) {
	path, id := reviewFixture(t)
	before := readSkill(t, path)
	args := []string{"review", "--project", "sample", "--pattern", id, "--apply-skill", path}
	const proposal = "private rationale\ntry\nInspect the lockfile password=privateValue\n"
	for _, input := range []string{"/skip\n", "/quit\n", proposal, proposal + "no\n"} {
		invoke(t, input, args...)
		if readSkill(t, path) != before || invoke(t, "", "brief", "--project", "sample") != "[]\n" {
			t.Fatal("updated state without confirmation")
		}
	}
	out := invoke(t, proposal+"yes\n", args...)
	if !strings.Contains(out, `SKILL.md"? [yes/no]`) || !strings.Contains(out, "Skill synced") {
		t.Fatal("missing target confirmation or receipt", out)
	}
	applied := readSkill(t, path)
	if !strings.HasPrefix(applied, before) || !strings.Contains(applied, "Inspect the lockfile [REDACTED]") || strings.Contains(applied, "private") || strings.Contains(applied, "pnpm") {
		t.Fatal(applied)
	}
	for i, choice := range []string{"revise\nTest the changed packages", "keep"} {
		event := fmt.Sprintf(`{"schema_version":1,"source":"demo","project_id":"sample","session_id":"s","turn_id":"t","event_id":"%d","timestamp":%q,"type":"user_message","content":"New work"}`, i, time.Now().UTC().Format(time.RFC3339Nano))
		invoke(t, event, "import", "--source", "demo")
		invoke(t, "private assessment\n"+choice+"\nyes\n", args...)
		got := readSkill(t, path)
		if strings.Contains(got, "lockfile") || strings.Contains(got, "private") || strings.Count(got, "Test the changed packages") != 1 {
			t.Fatal(got)
		}
	}
	invoke(t, "stop\nno\n", args...)
	if readSkill(t, path) == before {
		t.Fatal("unconfirmed withdrawal")
	}
	invoke(t, "stop\nyes\n", args...)
	invoke(t, "yes\n", append(args, "--retry")...)
	if readSkill(t, path) != before || invoke(t, "", "brief", "--project", "sample") != "[]\n" {
		t.Fatal("withdrawal left stale instructions")
	}
}

func TestSkillOptInAndFindingIsolation(t *testing.T) {
	path, id := reviewFixture(t)
	before := readSkill(t, path)
	invoke(t, "reason\ntry\nUnrelated approved plan\nyes\n", "review", "--project", "sample", "--pattern", id)
	db, err := store.Open(os.Getenv("RETROSPECT_HOME"))
	if err != nil {
		t.Fatal(err)
	}
	note, err := db.SaveFinding("sample", store.Finding{Pattern: id, Analyst: "analyst", Observation: "private observation", Experiment: "Proposed change"})
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"review", "--project", "sample", "--finding", note.ID, "--apply-skill", path}
	for _, command := range [][]string{
		{"mcp", "--project", "sample", "--apply-skill", path},
		{"review", "--project", "other", "--pattern", id, "--apply-skill", path, "--retry"},
		append(args, "--retry"),
	} {
		if err := run(t.Context(), command, strings.NewReader("yes\n"), io.Discard, io.Discard); err == nil {
			t.Fatal("allowed", command)
		}
	}
	invoke(t, "reason\ntry\nDeclined plan\nno\n", args...)
	if readSkill(t, path) != before {
		t.Fatal("wrote without consent")
	}
	invoke(t, "reason\ntry\nHuman plan\nyes\n", args...)
	got := readSkill(t, path)
	if !strings.Contains(got, "Human plan") || strings.Contains(got, "reason") || strings.Contains(got, "Unrelated") || strings.Contains(got, "observation") || strings.Contains(got, "Proposed") {
		t.Fatal(got)
	}
	invoke(t, "stop\nyes\n", args...)
	invoke(t, "yes\n", append(args, "--retry")...)
	if readSkill(t, path) != before {
		t.Fatal("finding not withdrawn")
	}
}

// Run a competing edit after the prompt, before supplying the final answer.
type beforeAnswer func()

func (edit beforeAnswer) Read([]byte) (int, error) {
	edit()
	return 0, io.EOF
}

func TestSkillNeedsSuccessfulSave(t *testing.T) {
	path, id := reviewFixture(t)
	before := readSkill(t, path)
	args := []string{"review", "--project", "sample", "--pattern", id, "--apply-skill", path}
	input := io.MultiReader(strings.NewReader("reason\ntry\nStale plan\n"), beforeAnswer(func() {
		invoke(t, "intentional\nnormal\nyes\n", args...)
	}), strings.NewReader("yes\n"))
	err := run(t.Context(), args, input, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "review changed") || readSkill(t, path) != before {
		t.Fatal("normal or failed save changed skill", err)
	}
}

func TestSkillRetryAfterConcurrentEdit(t *testing.T) {
	path, id := reviewFixture(t)
	args := []string{"review", "--project", "sample", "--pattern", id, "--apply-skill", path}
	const changed = "# User edit\n"
	input := io.MultiReader(strings.NewReader("reason\ntry\nRun the tests\n"), beforeAnswer(func() {
		if err := os.WriteFile(path, []byte(changed), 0600); err != nil {
			t.Fatal(err)
		}
	}), strings.NewReader("yes\n"))
	var out bytes.Buffer
	err := run(t.Context(), args, input, &out, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "saved locally") || !strings.Contains(err.Error(), "--retry") || strings.Contains(out.String(), "Skill synced") || readSkill(t, path) != changed {
		t.Fatal("expected recoverable write failure", err, out.String())
	}
	history := invoke(t, "", "history", "--project", "sample")
	retry := append(args, "--retry")
	invoke(t, "no\n", retry...)
	if readSkill(t, path) != changed {
		t.Fatal("retry without confirmation")
	}
	for range 2 {
		invoke(t, "yes\n", retry...)
	}
	got := readSkill(t, path)
	if !strings.HasPrefix(got, changed) || strings.Count(got, "Run the tests") != 1 || invoke(t, "", "history", "--project", "sample") != history {
		t.Fatal("retry lost edits, duplicated plan or changed history", got)
	}
	input = io.MultiReader(beforeAnswer(func() {
		invoke(t, "stop\nyes\n", args...)
	}), strings.NewReader("yes\n"))
	if err := run(t.Context(), retry, input, io.Discard, io.Discard); err == nil || readSkill(t, path) != changed {
		t.Fatal("stale retry restored a withdrawn plan", err)
	}
}
