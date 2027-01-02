package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEventNormalizeRedactsAndDemotesSyntheticPrompts(t *testing.T) {
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	human := Event{
		Project: "app", Source: "codex", Session: "s1", Turn: "t1", ID: "e1",
		Time: now, Origin: OriginHuman, Content: "Use token sk-secret1234567890 here",
	}
	if err := human.Normalize("codex", ""); err != nil {
		t.Fatal(err)
	}
	if human.Origin != OriginHuman || strings.Contains(human.Content, "sk-secret") {
		t.Fatalf("expected redacted human event, got %+v", human)
	}

	for _, noise := range []string{
		"FIX: drop redundant wrapper",
		"@coderabbitai review",
		"<system-reminder>run checks</system-reminder>",
		"# AGENTS.md instructions for workspace",
	} {
		ev := Event{
			Project: "app", Session: "s1", Turn: "t2", ID: "e2",
			Time: now, Origin: OriginHuman, Content: noise,
		}
		if err := ev.Normalize("claude", ""); err != nil {
			t.Fatal(err)
		}
		if ev.Origin != OriginSystem {
			t.Fatalf("synthetic prompt %q stayed %q", noise, ev.Origin)
		}
	}
}

func TestRuleNormalizeAndRecurrenceVerdicts(t *testing.T) {
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	base := Rule{
		Scope:    ScopeProject,
		Topic:    "https://user:pass@github.com/gosuda/portal-tunnel.git",
		ID:       "no-wrappers",
		Title:    "Delete pass-through wrappers",
		Impact:   "maintainability",
		Rule:     "Call owning packages directly.",
		Rejected: "Single-caller pass-through wrappers.",
		Trigger:  "Adding helper wrappers.",
		Verify:   "Trace callers without the wrapper.",
		Watch:    []string{"wrapper*", "WRAPPER*", "래퍼* 없애*"},
		Citations: []Citation{
			{Project: "https://github.com/gosuda/portal-tunnel.git", Source: "codex", Session: "s1", Turn: "t1", EventID: "e1"},
		},
	}
	norm, err := base.Normalize("gosunuts", StateActive, now)
	if err != nil {
		t.Fatal(err)
	}
	if norm.ProjectID != "github.com/gosuda/portal-tunnel" || norm.Topic != "portal-tunnel" || len(norm.Watch) != 2 {
		t.Fatalf("unexpected normalized rule: %+v", norm)
	}

	style := base
	style.Rule = "Always reply in Korean concisely."
	if _, err := style.Normalize("gosunuts", StateActive, now); err == nil {
		t.Fatal("accepted conversation style preference as engineering rule")
	}

	overlap := base
	overlap.Counterexamples = overlap.Citations
	if _, err := overlap.Normalize("gosunuts", StateActive, now); err == nil {
		t.Fatal("accepted overlapping citation and counterexample")
	}

	var h RuleHealth
	h.Before.Record(OutcomeViolation)
	h.Before.Record(OutcomeOK) // 0.50
	h.Confirmed.Record(OutcomeViolation)
	h.Confirmed.Record(OutcomeOK)
	h.Confirmed.Record(OutcomeOK) // 0.33 < 0.50
	h.Finish()
	if h.Verdict != "improved" {
		t.Fatalf("expected improved verdict, got %+v", h)
	}
}

func TestWordQueryUnicodeOrderAndPrefixes(t *testing.T) {
	q, err := ParseWords("래퍼* 없애*", "wrapper*")
	if err != nil {
		t.Fatal(err)
	}
	if q.Index("불필요한 wrappers와 래퍼들을 없애자") < 0 {
		t.Fatal("expected bilingual prefix match")
	}
	if q.Index("불필요한 래퍼만 확인") >= 0 {
		t.Fatal("matched incomplete word set")
	}
}

func TestAtomicWriteAndFileLock(t *testing.T) {
	dir := t.TempDir()
	target, err := ConfinePath(dir, "sub", "state.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ConfinePath(dir, "..", "escape.json"); err == nil {
		t.Fatal("allowed path traversal outside root")
	}
	lock := filepath.Join(dir, "state.lock")
	err = WithFileLock(lock, time.Second, func() error {
		return WriteAtomic(target, []byte(`{"ok":true}`), 0600)
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(target)
	if err != nil || string(raw) != `{"ok":true}` {
		t.Fatalf("unexpected written file: %q, %v", raw, err)
	}
}
