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
