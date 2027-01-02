package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/store"
)

func TestBenchmarkReportsErrorsByOpaqueID(t *testing.T) {
	// The supplied labels deliberately disagree in both directions. Precision
	// and recall must have different denominators; the classifier is not truth.
	const data = `{"id":"hit","previous_reply":"I added a wrapper.","request":"Remove that wrapper.","label":"confirmed_correction"}
{"id":"extra","previous_reply":"I added a wrapper for PRIVATE.","request":"Drop the layer.","label":"unrelated"}
{"id":"miss-a","previous_reply":"I removed a wrapper.","request":"Okay.","label":"confirmed_correction"}
{"id":"miss-b","previous_reply":"I added a wrapper.","request":"Maybe keep it? PRIVATE", "label":"confirmed_correction"}`
	file := filepath.Join(t.TempDir(), "private.jsonl")
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := feedbackBenchmark([]string{"--file", file}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Total      int                       `json:"total"`
		Categories map[string]feedbackMetric `json:"categories"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	m := got.Categories["confirmed_correction"]
	if got.Total != 4 || m.Precision == nil || *m.Precision != 0.5 || m.Recall == nil || *m.Recall != 1.0/3 ||
		strings.Join(m.FalsePositives, ",") != "extra" || strings.Join(m.Misses, ",") != "miss-a,miss-b" {
		t.Fatal(out.String())
	}
	if absent, ok := got.Categories["positive_confirmation"]; !ok || absent.Precision != nil || absent.Recall != nil || strings.Contains(out.String(), "PRIVATE") || strings.Contains(out.String(), file) {
		t.Fatal(out.String())
	}
}

func TestBenchmarkRejectsBadDataWithoutEcho(t *testing.T) {
	const row = `{"id":"sample","previous_reply":"PRIVATE","request":"ok","label":"unrelated"}`
	file := filepath.Join(t.TempDir(), "samples.jsonl")
	for _, data := range []string{"", row + "\n" + row, row + "\nPRIVATE", strings.Replace(row, "unrelated", "PRIVATE", 1), strings.Replace(row, "sample", "sk-PRIVATE123", 1)} {
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err := feedbackBenchmark([]string{"--file", file}, &out, &out)
		if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "PRIVATE") {
			t.Fatalf("invalid case leaked or accepted: %v %s", err, &out)
		}
	}
}

func TestReflectPairsOnlyAdjacentHumanFollowUps(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	event := func(min int, session, id, role, text string) action.Event {
		return action.Event{Version: 1, Source: "codex", Session: session, Turn: "turn-" + id, ID: id, Time: start.Add(time.Duration(min) * time.Minute), Type: role, Content: text}
	}
	usage := event(3, "a", "usage", action.UsageOnly, "")
	usage.Usage = &action.Usage{Kind: "measured", Tokens: 20}
	for _, source := range []string{"codex", "omp", "webjjonku"} {
		if err := db.Configure("enable", source); err != nil {
			t.Fatal(err)
		}
	}
	rows := []action.Event{
		event(-1, "a", "outside", action.Assistant, "I removed the wrapper."),
		event(0, "a", "skip-early", action.User, "Good work removing the wrapper."),
		event(1, "a", "old", action.Assistant, "I added a wrapper."),
		event(2, "a", "done", action.Assistant, "I removed the PRIVATE wrapper."),
		usage,
		event(4, "b", "other", action.Assistant, "I added a wrapper."),
		event(5, "a", "praise", action.User, "wrapper 제거 잘했어. PRIVATE"),
		event(6, "a", "skip-repeat", action.User, "Great job."),
		event(7, "b", "permit", action.User, "좋아, 진행해."),
		event(8, "a", "brought-back", action.Assistant, "I added a wrapper."),
		event(9, "a", "exception", action.User, "이번에는 wrapper가 필요해."),
		event(10, "a", "legacy", action.Assistant, "I preserved backward compatibility."),
		event(11, "a", "late", action.User, "호환성 유지할 필요 없어."),
		event(12, "a", "check", action.Assistant, "I added a wrapper."),
		event(13, "a", "vague", action.User, "이 wrapper는 좀 그런데."),
		event(14, "a", "skip-bot-reply", action.Assistant, "I added a wrapper."),
		event(15, "a", "skip-bot", action.User, "fix: remove the wrapper"),
		event(16, "a", "skip-bridged", action.User, "Remove the wrapper."),
		event(17, "a", "skip-system-reply", action.Assistant, "I added a wrapper."),
		event(18, "a", "skip-system", action.User, "<system-reminder>Remove the wrapper.</system-reminder>"),
		event(19, "a", "skip-window", action.Assistant, "I added a wrapper."),
		event(20, "a", "skip-end", action.User, "Remove the wrapper."),
	}
	if _, err := db.Import("codex", "app", rows); err != nil {
		t.Fatal(err)
	}
	other := event(3, "a", "skip-source", action.User, "Nice work removing the wrapper!")
	other.Source = "omp"
	if _, err := db.Import("omp", "app", []action.Event{other}); err != nil {
		t.Fatal(err)
	}
	audit := []action.Event{event(1, "a", "skip-audit-reply", action.Assistant, "I added a wrapper."), event(2, "a", "skip-audit", action.User, "Remove the wrapper.")}
	for i := range audit {
		audit[i].Source = "webjjonku"
	}
	if _, err := db.Import("webjjonku", "app", audit); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := reflectCommand(db, []string{"--project", "app", "--from", "2026-06-01", "--until", "2026-06-01T00:20:00Z"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Prompts map[string]reflectionPrompt `json:"prompts"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	p := report.Prompts
	if len(p) != 6 || strings.Contains(out.String(), "PRIVATE") || strings.Contains(out.String(), "skip-") {
		t.Fatal(out.String())
	}
	for key, id := range map[string]string{"positive_confirmation/abstraction": "praise", "neutral_approval": "permit", "possible_exception/abstraction": "exception", "late_constraint/compatibility": "late", "uncertain": "vague"} {
		v := p[key]
		if v.Pairs != 1 || v.First.Request.ID != id || v.First.Source != "codex" || !strings.HasSuffix(v.Question, "?") || v.Experiment == "" {
			t.Errorf("missing grounded %s prompt: %+v", key, v)
		}
	}
	contrast := p["decision_contrast/abstraction"]
	if contrast.First.Reply.ID != "done" || contrast.First.Request.ID != "praise" || contrast.Latest == nil || contrast.Latest.Request.ID != "exception" {
		t.Fatal(out.String())
	}
	if _, err := os.Stat(db.DefaultInsightsDir()); !os.IsNotExist(err) {
		t.Fatalf("private reflection touched the vault: %v", err)
	}
}

func TestReflectRequiresBoundedProjectScope(t *testing.T) {
	for _, args := range [][]string{nil, {"--project", "a", "unexpected"}, {"--project", "a", "--from", "bad"}, {"--project", "a", "--from", "2026-06-01", "--until", "2026-06-01"}} {
		if err := reflectCommand(store.Store{}, args, io.Discard, io.Discard); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}
