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

func TestSessionCountsRespectSourcesAndOverlappingWindows(t *testing.T) {
	events := []Event{
		message(-1, "one", "s", "1", User, "start"),
		message(0, "one", "s", "1", Assistant, "done"),
		message(1, "two", "s", "1", User, "another source"),
		message(2, "two", "s", "2", User, "outside"),
	}
	r := analyze(t, events, ReportOptions{Project: "app", From: day, Until: day.Add(2 * time.Hour), CompareFrom: day.Add(-time.Hour), CompareUntil: day.Add(time.Hour)})
	if r.Current.Sessions != 2 || r.Current.Requests != 1 || r.Current.Replies != 1 ||
		r.Comparison.Sessions != 1 || r.Comparison.Requests != 1 || r.Comparison.Replies != 1 {
		t.Fatalf("wrong window counts: %+v %+v", r.Current, r.Comparison)
	}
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
	if u.Turns != 3 || u.UnknownTurns != 1 || u.Measured == nil || *u.Measured != (Tokens{Tokens: 7, Turns: 2}) || u.Estimated == nil || *u.Estimated != (Tokens{Tokens: 5, Turns: 1}) {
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

func TestOverlappingWindowsResolveBlankUsageOnce(t *testing.T) {
	before := message(-1, "codex", "s", "t", UsageOnly, "")
	before.Usage = &Usage{Kind: "estimated", Tokens: 3}
	reply := message(0, "codex", "s", "t", Assistant, "done")
	reply.Model = "model"
	reply.Usage = &Usage{Kind: "estimated", Tokens: 7}
	r := analyze(t, []Event{before, reply}, ReportOptions{
		Project: "app", From: day, CompareFrom: day.Add(-time.Hour), CompareUntil: day.Add(time.Hour),
	})
	for _, w := range []*window{&r.Current, r.Comparison} {
		for _, models := range []map[string]ModelSummary{w.Models, w.Sources["codex"].Models} {
			m := models["model"]
			if len(models) != 1 || m.Turns != 1 || m.UsageRecords != 2 || m.Estimated == nil || *m.Estimated != (Tokens{Tokens: 10, Turns: 1}) {
				t.Fatalf("misattributed usage: %+v", models)
			}
		}
	}
}

func TestReportsOmitTranscriptsAndPreviewBoundsText(t *testing.T) {
	text := "[link](javascript:danger)\n<img src=x>\n# header\x1b" + strings.Repeat("한", 200)
	e := message(0, "<source>", "s\n# heading", "`turn`", User, text)
	a := message(1, "one", "s", "1", Assistant, "assistant-only")
	var buf bytes.Buffer
	opts := ReportOptions{Project: "app", Format: "json"}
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
	if strings.Contains(buf.String(), "javascript:danger") || strings.Contains(buf.String(), "assistant-only") {
		t.Fatal("JSON report contains message content")
	}
	hit := Preview(e).Content
	if !strings.HasSuffix(hit, "…") || !utf8.ValidString(hit) || strings.Contains(hit, "\x1b") {
		t.Fatalf("unsafe excerpt: %q", hit)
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
	if !strings.Contains(md, "Sessions: 2") || !strings.Contains(md, "Requests: 1") {
		t.Fatalf("missing counts: %s", md)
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

func TestDelayedUsageDoesNotInflateLaterWindowAndPreservesSourceModelDenominators(t *testing.T) {
	req := message(-1, "codex", "s1", "t1", User, "check")
	req.TimeOrigin = "native"
	rep := message(-1, "codex", "s1", "t1", Assistant, "done")
	rep.TimeOrigin = "native"
	rep.Model = "gpt-5"
	delayed := message(1, "codex", "s1", "t1", UsageOnly, "")
	delayed.TimeOrigin = "native"
	delayed.Usage = &Usage{Kind: "measured", Tokens: 120}

	curReply := message(2, "claude", "s2", "t2", Assistant, "ok")
	curReply.Model = "<unsafe>[m](javascript:bad)"
	curUnknown := message(3, "codex", "s3", "t3", Assistant, "no usage")

	r := analyze(t, []Event{req, rep, delayed, curReply, curUnknown}, ReportOptions{
		Project:      "app",
		From:         day,
		Until:        day.Add(6 * time.Hour),
		CompareFrom:  day.Add(-2 * time.Hour),
		CompareUntil: day,
	})
	if r.Comparison.Sessions != 1 || r.Comparison.TimeOrigins["native"] != 3 ||
		r.Comparison.Usage.Turns != 1 || r.Comparison.Models["gpt-5"].Measured == nil ||
		r.Comparison.Models["gpt-5"].Measured.Tokens != 120 {
		t.Fatalf("comparison lost turn-attributed usage/origins: %+v", r.Comparison)
	}
	// Delayed UsageOnly for t1 must not create a codex session in s1 during Current.
	if r.Current.Sessions != 2 || r.Current.Sources["codex"].Sessions != 1 || r.Current.Sources["claude"].Sessions != 1 {
		t.Fatalf("delayed usage inflated current sessions: %+v", r.Current)
	}
	if r.Current.Usage.Turns != 2 || r.Current.Usage.UnknownTurns != 2 ||
		r.Current.Models["unknown"].UnknownTurns != 1 ||
		r.Current.Models["<unsafe>[m](javascript:bad)"].UnknownTurns != 1 {
		t.Fatalf("model denominators mismatch: %+v", r.Current)
	}
	filtered := analyze(t, []Event{req, rep, delayed, curReply, curUnknown}, ReportOptions{
		Project: "app",
		Source:  "claude",
		From:    day,
		Until:   day.Add(6 * time.Hour),
	})
	if filtered.Current.Sessions != 1 || filtered.Current.Replies != 1 || len(filtered.Current.Sources) != 1 {
		t.Fatalf("source filter failed: %+v", filtered.Current)
	}
	var buf bytes.Buffer
	if err := filtered.Write(&buf, "markdown"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "<unsafe>") || strings.Contains(buf.String(), "[m](") {
		t.Fatalf("unescaped model markdown: %s", buf.String())
	}

	// Pre-reply UsageOnly (empty model), multi-reply turn across a window boundary,
	// and multi-model turn must conserve tokens, replies, and usage_records without splitting turns.
	preUsage := message(-2, "codex", "s4", "t4", UsageOnly, "")
	preUsage.Usage = &Usage{Kind: "measured", Tokens: 10}
	firstReply := message(-1, "codex", "s4", "t4", Assistant, "step 1")
	firstReply.Model = "claude-haiku"
	firstReply.Usage = &Usage{Kind: "measured", Tokens: 20}
	secondReplyAfterBoundary := message(1, "codex", "s4", "t4", Assistant, "step 2")
	secondReplyAfterBoundary.Model = "claude-sonnet"
	secondReplyAfterBoundary.Usage = &Usage{Kind: "measured", Tokens: 100}
	trailingBlankUsage := message(2, "codex", "s4", "t4", UsageOnly, "")
	trailingBlankUsage.Usage = &Usage{Kind: "measured", Tokens: 25}

	multi := analyze(t, []Event{preUsage, firstReply, secondReplyAfterBoundary, trailingBlankUsage}, ReportOptions{
		Project:      "app",
		From:         day,
		Until:        day.Add(6 * time.Hour),
		CompareFrom:  day.Add(-3 * time.Hour),
		CompareUntil: day,
	})
	if multi.Current.Sessions != 0 || multi.Current.Replies != 0 || multi.Current.Usage.Turns != 0 || multi.Current.UsageRecords != 0 {
		t.Fatalf("multi-reply turn leaked into later window: %+v", multi.Current)
	}
	cmp := multi.Comparison
	if cmp.Replies != 2 || cmp.UsageRecords != 4 || cmp.Usage.Turns != 1 || cmp.Usage.Measured == nil || cmp.Usage.Measured.Tokens != 155 {
		t.Fatalf("comparison turn conservation broken: %+v", cmp)
	}
	if cmp.Models["claude-haiku"].Measured == nil || cmp.Models["claude-haiku"].Measured.Tokens != 30 || cmp.Models["claude-haiku"].Measured.Turns != 1 ||
		cmp.Models["claude-sonnet"].Measured == nil || cmp.Models["claude-sonnet"].Measured.Tokens != 125 || cmp.Models["claude-sonnet"].Measured.Turns != 1 {
		t.Fatalf("multi-model attribution mismatch: %+v", cmp.Models)
	}
	if _, hasUnknown := cmp.Models["unknown"]; hasUnknown {
		t.Fatalf("blank UsageOnly created phantom unknown model: %+v", cmp.Models)
	}

	badUser := message(0, "codex", "s5", "t5", User, "bad")
	badUser.Usage = &Usage{Kind: "measured", Tokens: 1}
	if _, err := Analyze([]Event{badUser}, ReportOptions{Project: "app"}); err == nil {
		t.Fatal("accepted usage attached to user_message")
	}
}
