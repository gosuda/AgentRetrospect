package core

import (
	"errors"
	"os"
	"os/exec"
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

func TestFileLockReleasedOnProcessExit(t *testing.T) {
	const variable = "RETROSPECT_TEST_CHILD_LOCK"
	if path := os.Getenv(variable); path != "" {
		err := WithFileLock(path, 0, func() error {
			// Exit without running the deferred release.
			os.Exit(23)
			return nil
		})
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state.lock")
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestFileLockReleasedOnProcessExit$")
	child.Env = append(os.Environ(), variable+"="+path)
	var exit *exec.ExitError
	if output, err := child.CombinedOutput(); !errors.As(err, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("child did not acquire lock: %s, %v", output, err)
	}
	target := filepath.Join(filepath.Dir(path), "recovered")
	if err := WithFileLock(path, 0, func() error {
		return os.WriteFile(target, []byte("committed"), 0600)
	}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "committed" {
		t.Fatalf("next writer could not commit: %q, %v", b, err)
	}
}

func TestLiveLockDoesNotExpire(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	aborted := errors.New("writer aborted")
	err := WithFileLock(path, 0, func() error {
		err := WithFileLock(path, 20*time.Millisecond, func() error {
			t.Fatal("second writer entered the critical section")
			return nil
		})
		if !errors.Is(err, ErrLockBusy) {
			t.Fatalf("contended lock: %v", err)
		}
		return aborted
	})
	if !errors.Is(err, aborted) {
		t.Fatalf("writer error: %v", err)
	}
	if err := WithFileLock(path, 0, func() error { return aborted }); !errors.Is(err, aborted) {
		t.Fatalf("failed writer retained lock: %v", err)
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

func TestClassifyFeedbackRequiresCompatibleContext(t *testing.T) {
	for _, tc := range []struct{ reply, request, want string }{
		{"I added a wrapper.", "Remove that extra layer.", OutcomeViolation},
		{"I removed the wrapper.", "Remove that extra layer.", OutcomeUncertain},
		{"I added a dependency.", "Remove that extra layer.", OutcomeUncertain},
		{"Should I add a wrapper?", "Remove that extra layer.", OutcomeUncertain},
		{"", "Remove the wrapper again.", OutcomeUncertain},
		{"I didn't remove the wrapper.", "Nice work removing the wrapper!", OutcomeUncertain},
		{"I added a wrapper.", "Nice work removing the wrapper!", OutcomeUncertain},
		{"I removed the wrapper.", "Nice work removing the wrapper!", OutcomeOK},
		{"I restored the wrapper.", "Great job, but undo that.", OutcomeUncertain},
		{"I added a wrapper.", "Do we really need this wrapper?", OutcomeUncertain},
		{"wrapper를 추가했어.", "이 wrapper 제거해.", OutcomeViolation},
		{"wrapper를 제거했어.", "wrapper 제거 잘했어.", OutcomeOK},
		{"wrapper를 도입했어.", "이번엔 외부 호환 때문에 필요해.", OutcomeException},
		{"wrapper를 추가했어.", "이 wrapper는 좀 그런데.", OutcomeUncertain},
		{"wrapper를 도입했어.", "기존 wrapper 관련 테스트 확인해.", OutcomeUnrelated},
		{"I kept the wrapper.", "We intentionally repeat the call here.", OutcomeException},
		{"테스트를 추가했습니다.", "의도적으로 반복한 거야.", OutcomeException},
		{"I added a wrapper.", "Translate 'Remove that wrapper' into Korean.", OutcomeUnrelated},
		{"I added a wrapper.", "> Remove the wrapper\nWhich issue was this from?", OutcomeUnrelated},
		{"wrapper를 추가했어.", "문서의 “wrapper 제거해”를 검색해줘.", OutcomeUnrelated},
		{"I added a wrapper.", "```text\nRemove that wrapper.\n```", OutcomeUnrelated},
		{"I removed the wrapper.", "Please respond in Korean. Great job!", OutcomeUnrelated},
		{"래퍼를 제거했어.", "한국어로 짧게 대답해. 잘했어.", OutcomeUnrelated},
	} {
		if got := ClassifyFeedback(tc.reply, tc.request); got != tc.want {
			t.Errorf("%q -> %q: got %q, want %q", tc.reply, tc.request, got, tc.want)
		}
	}
}

func TestFeedbackSeparatesPermissionAndChangedRequirements(t *testing.T) {
	for _, q := range []string{"OK", "Sounds good", "LGTM", "Approved", "좋아", "네", "진행해", "좋아요, 진행해줘."} {
		h := ReviewFeedback("I removed the wrapper.", q)
		if h.Outcome != OutcomeUnrelated || !h.Approval || h.Decision != "" {
			t.Errorf("permission %q became a practice: %+v", q, h)
		}
	}
	for _, q := range []string{"Compatibility is no longer required.", "이제 하위 호환성 유지할 필요 없어."} {
		h := ReviewFeedback("I preserved backward compatibility.", q)
		if h.Outcome != OutcomeUncertain || !h.Constraint || h.Decision != "remove" || h.Topic != "compatibility" {
			t.Errorf("new requirement %q treated as a confirmed violation: %+v", q, h)
		}
	}
}
