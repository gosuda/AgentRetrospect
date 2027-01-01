package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/skill"
	"github.com/gosuda/AgentRetrospect/store"
)

func invoke(t *testing.T, input string, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := run(context.Background(), args, strings.NewReader(input), &out, &out); err != nil {
		t.Fatalf("%v: %v %s", args, err, out.String())
	}
	return out.String()
}

func TestNativeReplayAndCrossAgentReport(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	dir := t.TempDir()
	const agyID = "3571a0bf-379c-48ad-8e80-05439f717ded"
	cases := []struct{ source, name, body string }{
		{"agy", filepath.Join(agyID, ".system_generated", "logs", "transcript_full.jsonl"), `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-01-02T12:00:00Z","content":"<USER_REQUEST>No, use pnpm, not npm.</USER_REQUEST>private"}`},
		{"omp", "omp.jsonl", `{"type":"session","id":"omp1","cwd":"/work"}
{"type":"message","id":"u","timestamp":"2026-01-03T12:00:00Z","message":{"role":"user","content":"아니, npm 말고 pnpm 써줘"}}
{"type":"message","id":"a","parentId":"u","timestamp":"2026-01-03T12:00:01Z","message":{"role":"assistant","content":[{"type":"thinking","text":"private"},{"type":"text","text":"Checked password=hunter42"}]}}`},
		{"codex", "rollout.jsonl", `{"type":"session_meta","payload":{"id":"cx"}}
{"type":"event_msg","timestamp":"2026-01-08T12:00:00Z","payload":{"type":"user_message","message":"Use pnpm instead of npm"}}`},
		{"opencode", "export.json", `{"info":{"id":"op"},"messages":[{"info":{"role":"user","id":"a","time":{"created":1768046400000}},"parts":[{"type":"text","text":"Use pnpm instead of npm"}]}]}`},
	}
	for _, tc := range cases {
		path := filepath.Join(dir, tc.name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		invoke(t, "", "enable", tc.source)
		invoke(t, "", "import", "--source", tc.source, "--project", "demo", path)
		if text := invoke(t, "", "import", "--source", tc.source, "--project", "demo", path); !strings.Contains(text, "added=0 duplicate=") {
			t.Fatalf("duplicate replay: %s", text)
		}
	}
	invoke(t, "", "import", "--source", "omp", "--project", "demo-2", filepath.Join(dir, "omp.jsonl"))
	var report action.Report
	text := invoke(t, "", "report", "--project", "demo", "--format", "json", "--from", "2026-01-08", "--until", "2026-01-15", "--compare-from", "2026-01-01", "--compare-until", "2026-01-08")
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatal(err)
	}
	if report.Current.Requests != 2 || report.Comparison.Requests != 2 || report.Current.Sessions != 2 || report.Comparison.Sessions != 2 || report.Comparison.Usage.UnknownTurns != 1 || report.Comparison.Usage.Measured != nil {
		t.Fatal(text)
	}
	var hits results
	found := invoke(t, "", "explore", "--project", "demo", "--role", "user", "--text", "pnpm")
	if err := json.Unmarshal([]byte(found), &hits); err != nil || len(hits.Items) != 4 {
		t.Fatal(found)
	}
	for _, ev := range hits.Items {
		turn := invoke(t, "", "show", "--project", "demo", "--source", ev.Source, "--session", ev.Session, "--turn", ev.Turn)
		if strings.Contains(turn, "private") || strings.Contains(turn, "hunter42") || !strings.Contains(turn, "pnpm") {
			t.Fatal(turn)
		}
	}
}

func TestWatchRetriesPartialSnapshotAndStopsOnDisable(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	c := collector{db: db, source: "custom", format: "auto", out: &output}
	seen := map[string]stamp{}
	path := filepath.Join(t.TempDir(), "custom.jsonl")
	poll := func() error { return c.scan([]string{path}, seen, io.Discard) }
	if err := poll(); !errors.Is(err, store.ErrDisabled) {
		t.Fatal("not opt-in", err)
	}
	if err := db.Configure("enable", c.source); err != nil {
		t.Fatal(err)
	}
	const first = `{"schema_version":1,"source":"custom","project_id":"p","session_id":"s","turn_id":"1","event_id":"a","timestamp":"2026-01-01T00:00:00Z","type":"user_message","content":"Run tests"}`
	const second = `{"schema_version":1,"source":"custom","project_id":"p","session_id":"s","turn_id":"1","event_id":"b","timestamp":"2026-01-01T00:00:01Z","type":"assistant_message","content":"Failed"}`
	for i, body := range []string{first, first + "\n" + second[:22], first + "\n" + second} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := poll(); err != nil {
			t.Fatal(err)
		}
		rows, err := db.Events("p")
		if err != nil || len(rows) != []int{1, 1, 2}[i] {
			t.Fatalf("poll %d: %+v %v", i, rows, err)
		}
	}
	if strings.Contains(output.String(), "duplicate=1") {
		t.Fatal("replayed committed prefix", output.String())
	}
	replacement := strings.Replace(first, "Run tests", "Changed original request", 1) + "\n" + second
	if err := os.WriteFile(path, []byte(replacement), 0600); err != nil {
		t.Fatal(err)
	}
	var diagnostics bytes.Buffer
	if err := c.scan([]string{path}, seen, &diagnostics); err != nil || !strings.Contains(diagnostics.String(), "event ID reused") {
		t.Fatal("rewrite missed", err, diagnostics.String())
	}
	if err := db.Configure("disable", c.source); err != nil {
		t.Fatal(err)
	}
	if err := poll(); !errors.Is(err, store.ErrDisabled) {
		t.Fatal("watch did not stop", err)
	}
}

func TestInvalidJSONLDoesNotCommitOrLeak(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	invoke(t, "", "enable", "custom")
	const head = `{"schema_version":1,"source":"custom","project_id":"p","session_id":"s","turn_id":"1","event_id":"a","timestamp":"2026-01-01T00:00:00Z","type":"assistant_message","content":"Run tests"`
	for _, suffix := range []string{`,"usage":{"kind":"measured"}}`, `,"tool_output":"private"}`, `,"usage":{"kind":"measured","tokens":-1}}`, `,"usage":{"kind":"estimated","tokens":null}}`} {
		input := head + "}\n" + strings.Replace(head, `"event_id":"a"`, `"event_id":"b"`, 1) + suffix
		err := run(context.Background(), []string{"import", "--source", "custom"}, strings.NewReader(input), io.Discard, io.Discard)
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal(err)
		}
	}
	if got := invoke(t, "", "status"); !strings.Contains(got, `"sessions":[]`) {
		t.Fatal(got)
	}
}

func TestSkillInstallCLISkipsStoreOpenAndProtectsLocalEdits(t *testing.T) {
	// Point RETROSPECT_HOME inside a simulated Git working tree where store.Open
	// refuses to open, proving `retrospect skill install` runs without touching Pebble.
	gitCheckout := t.TempDir()
	if err := os.Mkdir(filepath.Join(gitCheckout, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(gitCheckout, "db")
	t.Setenv("RETROSPECT_HOME", home)

	skillsDir := t.TempDir()
	if out := invoke(t, "", "skill", "install", "--dir", skillsDir); out != "" {
		t.Fatalf("unexpected output on initial install: %s", out)
	}
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("skill install created RETROSPECT_HOME: %v", err)
	}
	for _, name := range skill.Names() {
		want, ok := skill.Bundled(name)
		if !ok {
			t.Fatalf("missing bundled %s", name)
		}
		got, err := os.ReadFile(filepath.Join(skillsDir, name, "SKILL.md"))
		if err != nil || string(got) != want {
			t.Fatalf("%s mismatch: %v", name, err)
		}
	}

	target := filepath.Join(skillsDir, "agent-retrospect", "SKILL.md")
	edited := "# Locally customized agent-retrospect\n"
	if err := os.WriteFile(target, []byte(edited), 0644); err != nil {
		t.Fatal(err)
	}
	declined := invoke(t, "no\n", "skill", "install", "--dir", skillsDir, "--skill", "agent-retrospect")
	if !strings.Contains(declined, "-# Locally customized agent-retrospect") || !strings.Contains(declined, "[yes/no]") {
		t.Fatalf("missing diff or prompt: %s", declined)
	}
	if got, _ := os.ReadFile(target); string(got) != edited {
		t.Fatalf("declined CLI install overwrote local file: %q", got)
	}

	accepted := invoke(t, "yes\n", "skill", "install", "--dir", skillsDir, "--skill", "agent-retrospect")
	if !strings.Contains(accepted, "[yes/no]") {
		t.Fatalf("missing confirmation prompt: %s", accepted)
	}
	want, _ := skill.Bundled("agent-retrospect")
	if got, _ := os.ReadFile(target); string(got) != want {
		t.Fatalf("confirmed CLI install did not update file: %q", got)
	}

	for _, bad := range [][]string{
		{"skill"},
		{"skill", "install"},
		{"skill", "install", "--dir", skillsDir, "--skill", "unknown"},
		{"skill", "install", "--dir", skillsDir, "extra"},
	} {
		if err := run(context.Background(), bad, strings.NewReader(""), io.Discard, io.Discard); err == nil {
			t.Fatalf("accepted invalid args: %v", bad)
		}
	}
}
