package action

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var day = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

func message(hour int, source, session, turn, kind, text string) Event {
	return Event{Version: 1, Project: "app", Source: source, Session: session, Turn: turn, ID: fmt.Sprint(hour), Time: day.Add(time.Duration(hour) * time.Hour), Type: kind, Content: text}
}

func analyze(t *testing.T, events []Event, opts ReportOptions) Report {
	t.Helper()
	r, err := Analyze(events, opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestCrossSourceCorrectionAndReviewIdentity(t *testing.T) {
	events := []Event{
		message(-24, "one", "s", "old", User, "No, use pnpm, not npm."),
		message(-1, "two", "s", "old", User, "아니, npm 말고 pnpm 써줘"),
		message(0, "one", "s", "new", User, "Please use pnpm instead of npm!"),
		message(1, "two", "s", "other", User, "Use pnpm instead of npm"),
		message(2, "two", "s", "reply", Assistant, "Use pnpm instead of npm"),
		message(3, "two", "s", "opposite", User, "Use npm instead of pnpm"),
		message(24, "two", "s", "outside", User, "Use pnpm instead of npm"),
	}
	events[3].Project = "other"
	opts := ReportOptions{Project: "app", From: day, Until: day.Add(24 * time.Hour), CompareFrom: day.Add(-24 * time.Hour), CompareUntil: day}
	r := analyze(t, events, opts)
	if len(r.Patterns) != 1 {
		t.Fatalf("expected one comparison-qualified correction: %+v", r.Patterns)
	}
	p := r.Patterns[0]
	if p.Kind != "correction" || p.Current.Count != 1 || p.Comparison.Count != 2 || len(p.Evidence) != 3 {
		t.Fatalf("wrong windows: %+v", p)
	}
	if p.Comparison.Sessions["one"]["s"] != 1 || p.Comparison.Sessions["two"]["s"] != 1 || p.Current.Sources["two"] != 0 {
		t.Fatalf("sources or sessions conflated: %+v", p)
	}
	if p.Evidence[0].Window != "comparison" || p.Evidence[2].Turn != "new" || p.Evidence[2].Window != "current" {
		t.Fatalf("wrong evidence: %+v", p.Evidence)
	}
	fresh := analyze(t, events[2:3], ReportOptions{Project: "app", Min: 1})
	if len(fresh.Patterns) != 1 || fresh.Patterns[0].ID == "" || fresh.Patterns[0].ID != p.ID {
		t.Fatalf("cannot track singleton across review windows: %+v", fresh)
	}
}

func TestRequestFramesPreserveMeaningAndOverlap(t *testing.T) {
	texts := []string{"Run the tests first.", "먼저 테스트를 실행해 주세요", "Could you please execute the test suite first?", "테스트부터 돌려줘", "Run tests before finishing.", "Do not run the tests first", "Run tool --Target", "Run tool --target"}
	var events []Event
	for i, text := range texts {
		events = append(events, message(i, "one", fmt.Sprint(i), "1", User, text))
	}
	r := analyze(t, events, ReportOptions{Project: "app", CompareFrom: day.Add(time.Hour)})
	if len(r.Patterns) != 1 {
		t.Fatalf("unrelated requests combined: %+v", r.Patterns)
	}
	p := r.Patterns[0]
	if p.Kind != "instruction" || p.Current.Count != 4 || p.Comparison.Count != 3 || len(p.Evidence) != 4 || p.Evidence[1].Window != "both" {
		t.Fatalf("overlap should not duplicate evidence: %+v", p)
	}
}

func TestRetryChainsAreSessionLocal(t *testing.T) {
	events := []Event{
		message(0, "one", "s", "1", User, "Fix the build"),
		message(1, "two", "s", "1", User, "Fix the build"),
		message(2, "one", "s", "1", Assistant, "done"),
		message(3, "two", "s", "2", User, "Fix the build"), // no reply in this session
		message(4, "one", "s", "2", User, "Please fix the build"),
		message(5, "one", "s", "2", Assistant, "done"),
		message(6, "one", "s", "3", User, "다시 해줘"),
		message(7, "one", "s", "4", User, "Try again!"),
		message(8, "one", "s", "5", User, "Update the example"),
		message(9, "one", "s", "6", User, "Fix the build"),
	}
	r := analyze(t, events, ReportOptions{Project: "app"})
	for _, p := range r.Patterns {
		if p.Kind != "retry" {
			continue
		}
		if p.Current.Count != 4 || p.Current.Sources["two"] != 0 || p.Evidence[0].ID != "0" || p.Evidence[3].ID != "7" {
			t.Fatalf("wrong retry chain: %+v", p)
		}
		return
	}
	t.Fatal("missing retry chain")
}

func TestRetryDoesNotChangeAnotherWindowOrBranch(t *testing.T) {
	events := []Event{
		message(0, "one", "s", "1", User, "Fix the build"),
		message(1, "one", "s", "other", Assistant, "Checking"),
		message(2, "one", "s", "2", User, "Fix the build"),
		message(24, "one", "s", "3", User, "Try again"),
	}
	opts := ReportOptions{Project: "app", Min: 1, From: day, Until: day.Add(24 * time.Hour), CompareFrom: day.Add(24 * time.Hour)}
	r := analyze(t, events, opts)
	for _, p := range r.Patterns {
		if p.Kind == "retry" {
			if p.Current.Count != 0 || p.Comparison.Count != 1 || len(p.Evidence) != 1 || p.Evidence[0].Turn != "3" {
				t.Fatal(p)
			}
			return
		}
	}
	t.Fatal("expected retry in the later window")
}

func TestRedactionPreservesOrdinaryRequests(t *testing.T) {
	text := "Run basic tests\nAuthorization: Token opaqueCredential\nAuthorization: Basic privateHeader\nBearer privateToken\nRun basic lint"
	if got := Redact(text); got != "Run basic tests\n[REDACTED]\n[REDACTED]\n[REDACTED]\nRun basic lint" {
		t.Fatal(got)
	}
}

func TestUsageByTurnWithIncrementalEvents(t *testing.T) {
	events := []Event{
		message(-1, "one", "s", "1", UsageOnly, ""),
		message(0, "one", "s", "1", Assistant, "part"),
		message(1, "one", "s", "1", Assistant, "rest"),
		message(2, "one", "s", "1", UsageOnly, ""),
		message(3, "two", "s", "1", Assistant, "no usage"),
		message(4, "two", "s", "1", Assistant, "still unknown"),
		message(5, "one", "s", "2", UsageOnly, ""),
		message(6, "one", "s", "3", User, "no reply"),
	}
	events[0].Usage = &Usage{Kind: "measured", Tokens: 3}
	events[1].Usage = &Usage{Kind: "measured", Tokens: 4}
	events[3].Usage = &Usage{Kind: "estimated", Tokens: 5}
	events[6].Usage = &Usage{Kind: "measured", Tokens: 0}
	r := analyze(t, events, ReportOptions{Project: "app", From: day, CompareFrom: day.Add(-time.Hour), CompareUntil: day})
	u := r.Current.Usage
	if u.Turns != 3 || u.UnknownTurns != 1 || u.Measured == nil || *u.Measured != (tokens{Tokens: 7, Turns: 2}) || u.Estimated == nil || *u.Estimated != (tokens{Tokens: 5, Turns: 1}) {
		t.Fatalf("incorrect usage: %+v, %+v, %+v", u, u.Measured, u.Estimated)
	}
	if r.Comparison.Usage.Turns != 0 || r.Comparison.Usage.Measured != nil {
		t.Fatal("one turn was split across windows")
	}
	events[1].Usage.Tokens = math.MaxInt64
	if err := WriteReport(io.Discard, events, ReportOptions{Project: "app"}); err == nil {
		t.Fatal("overflow accepted")
	}
}

func TestMarkdownUsesOnlyLocalAnchorsAndSafeExcerpts(t *testing.T) {
	text := "[link](javascript:danger)\n<img src=x>\n# header\x1b" + strings.Repeat("한", 200)
	e := message(0, "<source>", "s\n# heading", "`turn`", User, text)
	a := message(1, "one", "s", "1", Assistant, "assistant-only")
	var buf bytes.Buffer
	opts := ReportOptions{Project: "app", Format: "json", Min: 1}
	if err := WriteReport(&buf, []Event{e, a}, opts); err != nil {
		t.Fatal(err)
	}
	var r Report
	if err := json.Unmarshal(buf.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Current.Usage.Measured != nil || r.Current.Usage.Estimated != nil || r.Current.Usage.UnknownTurns != 1 || !strings.Contains(buf.String(), `"measured":null`) {
		t.Fatalf("unknown usage must not become zero: %s", buf.String())
	}
	hit := r.Patterns[0].Evidence[0]
	if !strings.HasSuffix(hit.Excerpt, "…") || !utf8.ValidString(hit.Excerpt) || strings.Contains(hit.Excerpt, "\x1b") {
		t.Fatalf("unsafe excerpt: %q", hit.Excerpt)
	}
	buf.Reset()
	opts.Format = "markdown"
	if err := WriteReport(&buf, []Event{e, a}, opts); err != nil {
		t.Fatal(err)
	}
	md := buf.String()
	for _, bad := range []string{"[link](", "<img", "<source>", "\n# heading", "\x1b", "assistant-only"} {
		if strings.Contains(md, bad) {
			t.Fatalf("unsafe output %q: %s", bad, md)
		}
	}
	if !strings.Contains(md, "](#"+hit.Anchor+")") || !strings.Contains(md, `<a id="`+hit.Anchor+`"></a>`) || !strings.Contains(md, day.Format(time.RFC3339)) {
		t.Fatalf("missing local reference: %s", md)
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestWriterFailureIsReturned(t *testing.T) {
	for _, f := range []string{"json", "markdown"} {
		if err := WriteReport(brokenWriter{}, nil, ReportOptions{Project: "app", Format: f}); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("%s: %v", f, err)
		}
	}
}
