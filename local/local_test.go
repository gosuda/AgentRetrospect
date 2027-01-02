package local

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
)

func newEventStore(t *testing.T) Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSources([]string{"codex"}, nil); err != nil {
		t.Fatal(err)
	}
	return s
}

func sessionEvent(session string) core.Event {
	return core.Event{
		Project: "app", Source: "codex", Session: session, Turn: "t1", ID: session,
		Time: time.Unix(100, 0).UTC(), Origin: core.OriginHuman, Content: "request " + session,
	}
}

func addEvents(t *testing.T, s Store, events ...core.Event) {
	t.Helper()
	counts, err := s.AppendEvents("codex", "", nil, events)
	if err != nil || counts.Added != len(events) {
		t.Fatalf("append: %+v, %v", counts, err)
	}
}

func requireEvents(t *testing.T, reader interface {
	Events(string) ([]core.Event, error)
}, want ...core.Event) {
	t.Helper()
	got, err := reader.Events("app")
	if err != nil || len(got) != len(want) {
		t.Fatalf("got %d events, want %d: %v", len(got), len(want), err)
	}
	for i := range want {
		if !core.SameEvent(got[i], want[i]) {
			t.Fatalf("event %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestAppendRepairsInterruptedRecord(t *testing.T) {
	s := newEventStore(t)
	if err := os.MkdirAll(s.projectsDir(), 0700); err != nil {
		t.Fatal(err)
	}
	path := s.projectEventsPath("app")
	tail := []byte(`{"content":"` + strings.Repeat("unfinished", 100))
	if err := os.WriteFile(path, tail, 0600); err != nil {
		t.Fatal(err)
	}
	if projects, err := s.ListProjects(); err != nil || len(projects) != 0 {
		t.Fatalf("incomplete first line: %v, %v", projects, err)
	}
	cache := NewCache(s)
	requireEvents(t, cache)
	a, b := sessionEvent("a"), sessionEvent("b")
	addEvents(t, s, a)
	requireEvents(t, cache, a)
	if err := appendLinesSynced(path, tail); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, s, a)
	requireEvents(t, cache, a)
	if raw, err := os.ReadFile(path); err != nil || !bytes.HasSuffix(raw, tail) {
		t.Fatalf("reader changed the uncommitted tail: %v", err)
	}
	addEvents(t, s, b)
	requireEvents(t, s, a, b)
	requireEvents(t, cache, a, b)
	if raw, err := os.ReadFile(path); err != nil || !bytes.HasSuffix(raw, []byte{'\n'}) {
		t.Fatalf("writer left trailing bytes: %v", err)
	}
}

func TestCorruptCompleteEventStopsReadersAndWriters(t *testing.T) {
	s := newEventStore(t)
	path := s.projectEventsPath("app")
	a, b := sessionEvent("a"), sessionEvent("b")
	addEvents(t, s, a)
	cache := NewCache(s)
	requireEvents(t, cache, a)
	if err := appendLinesSynced(path, []byte("{broken}\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Events("app"); err == nil {
		t.Fatal("reader ignored corrupt event")
	}
	for range 2 {
		if _, err := cache.Events("app"); err == nil {
			t.Fatal("cache skipped or checkpointed corrupt event")
		}
	}
	if _, err := s.AppendEvents("codex", "", nil, []core.Event{b}); err == nil {
		t.Fatal("append succeeded past corrupt event")
	}
	if err := s.DeleteSession("app", "codex", a.Session); err == nil {
		t.Fatal("delete rewrote corrupt stream")
	}
	for _, line := range []string{"{broken}\n", "null\n", "{}\n"} {
		if err := os.WriteFile(path, []byte(line), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ListProjects(); err == nil {
			t.Fatalf("project listing ignored invalid first row %q", line)
		}
	}
}

func TestCacheDeleteThenRegrowBeforeRead(t *testing.T) {
	s := newEventStore(t)
	cache := NewCache(s)
	a, b, c := sessionEvent("a"), sessionEvent("b"), sessionEvent("c")
	addEvents(t, s, a, b)
	requireEvents(t, cache, a, b)
	if err := s.DeleteSession("app", "codex", a.Session); err != nil {
		t.Fatal(err)
	}
	c.Content = strings.Repeat("longer than the deleted event ", 100)
	addEvents(t, s, c)
	requireEvents(t, cache, b, c)
}

func TestCacheDeltaAndSameSizeReplacement(t *testing.T) {
	s := newEventStore(t)
	cache := NewCache(s)
	a, b := sessionEvent("a"), sessionEvent("b")
	b.Time = a.Time.Add(-time.Second)
	addEvents(t, s, a)
	requireEvents(t, cache, a)
	addEvents(t, s, b)
	requireEvents(t, cache, b, a)
	requireEvents(t, cache, b, a)

	path := s.projectEventsPath("app")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	c := sessionEvent("c")
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for i, e := range []core.Event{c, b} {
		if err := enc.Encode(StoredEvent{Seq: i + 1, Event: e}); err != nil {
			t.Fatal(err)
		}
	}
	if int64(buf.Len()) != info.Size() {
		t.Fatal("replacement must preserve file size")
	}
	if err := core.WriteAtomic(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, cache, b, c)
}

func TestStoreAppendContextStatsAndCascadeDelete(t *testing.T) {
	s := newEventStore(t)
	base := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	events := []core.Event{
		{Project: "app", Session: "s1", Turn: "t1", ID: "u1", Time: base, Clock: "native", Origin: core.OriginHuman, Content: "Can we remove the v1 wrapper?"},
		{Project: "app", Session: "s1", Turn: "t1", ID: "a1", Time: base.Add(time.Second), Clock: "native", Origin: core.OriginAgent, Model: "gpt-5", Content: "Removed the v1 wrapper."},
		{Project: "app", Session: "s1", Turn: "t1", ID: "u-tok", Time: base.Add(2 * time.Second), Clock: "native", Origin: core.OriginUsage, Usage: &core.Usage{Kind: core.UsageMeasured, Tokens: 120}},
		{Project: "app", Session: "s1", Turn: "t2", ID: "u2", Time: base.Add(time.Minute), Clock: "native", Origin: core.OriginHuman, Content: "Keep external v1 fallback until Q3."},
	}
	counts, err := s.AppendEvents("codex", "", nil, events)
	if err != nil || counts.Added != 4 {
		t.Fatalf("unexpected append counts: %+v, %v", counts, err)
	}
	dup, err := s.AppendEvents("codex", "", nil, events)
	if err != nil || dup.Duplicate != 4 || dup.Added != 0 {
		t.Fatalf("expected idempotent duplicate import: %+v, %v", dup, err)
	}

	cache := NewCache(s)
	loaded, err := cache.Events("app")
	if err != nil || len(loaded) != 4 {
		t.Fatalf("cache load failed: %d, %v", len(loaded), err)
	}

	ctxRes, err := QueryContext(loaded, QueryFilter{Terms: []string{"wrapper*"}, Words: true})
	if err != nil || ctxRes.MatchedTurns != 1 || ctxRes.Examples[0].NextRequest == nil || ctxRes.Examples[0].NextRequest.ID != "u2" {
		t.Fatalf("unexpected context result: %+v, %v", ctxRes, err)
	}

	stats, err := ComputeStats("app", loaded, "", time.Time{}, time.Time{})
	if err != nil || stats.Steering.Sessions != 1 || stats.Steering.ShortSessions1To2 != 1 {
		t.Fatalf("unexpected steering stats: %+v, %v", stats, err)
	}
	ms := stats.Sources["codex"].Models["gpt-5"]
	if ms == nil || ms.MeasuredTokens == nil || *ms.MeasuredTokens != 120 {
		t.Fatalf("delayed usage did not fold into turn reply model: %+v", stats.Sources["codex"])
	}

	// Delivery intervals + observation monotonicity + session delete cascade.
	if err := s.ReplaceDeliveries(core.SurfaceMCP, "mcp", "app", "codex", []string{"rev1"}, base); err != nil {
		t.Fatal(err)
	}
	obsEst := core.Observation{
		Project: "app", Source: "codex", Session: "s1", Turn: "t2", EventID: "u2",
		Revision: "rev1", Provenance: core.ProvEstimated, Outcome: core.OutcomeUncertain, ObservedAt: base.Add(2 * time.Minute),
	}
	obsConf := obsEst
	obsConf.Provenance, obsConf.Outcome = core.ProvConfirmed, core.OutcomeException
	if err := s.RecordObservation(obsEst); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordObservation(obsConf); err != nil {
		t.Fatal(err)
	}
	// Estimated observation must never overwrite Confirmed observation.
	if err := s.RecordObservation(obsEst); err != nil {
		t.Fatal(err)
	}
	st, err := s.ReadState()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := LookupObservation(st.Observations, "rev1", loaded[3]); !ok || got.Provenance != core.ProvConfirmed || got.Outcome != core.OutcomeException {
		t.Fatalf("confirmed observation lost: %+v, %v", got, ok)
	}

	if err := s.DeleteSession("app", "codex", "s1"); err != nil {
		t.Fatal(err)
	}
	afterDel, err := cache.Events("app")
	if err != nil || len(afterDel) != 0 {
		t.Fatalf("events survived session delete: %+v, %v", afterDel, err)
	}
	st, _ = s.ReadState()
	if _, ok := LookupObservation(st.Observations, "rev1", loaded[3]); ok {
		t.Fatal("observation survived session deletion")
	}
	rescan, err := s.AppendEvents("codex", "", nil, events)
	if err != nil || rescan.Added != 0 || rescan.Skipped != 4 {
		t.Fatalf("tombstoned session resurrected on rescan: %+v, %v", rescan, err)
	}
}

func TestWordLimitCountsDistinctWordsAndRejectsEmptyPhrase(t *testing.T) {
	base := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	events := []core.Event{
		{Project: "app", Source: "codex", Session: "s", Turn: "t1", ID: "a", Time: base, Origin: core.OriginHuman, Content: "check"},
		{Project: "app", Source: "codex", Session: "s", Turn: "t2", ID: "b", Time: base.Add(time.Minute), Origin: core.OriginHuman, Content: "check status"},
	}
	var phrases []string
	for i := range 17 {
		phrases = append(phrases, "check"+strings.Repeat(" ", i))
	}
	got, err := QueryMessages(events, QueryFilter{Terms: append(phrases, "status"), Words: true})
	if err != nil || len(got.Items) != 1 || got.Items[0].ID != "b" {
		t.Fatalf("late word did not narrow results: %+v, %v", got, err)
	}
	for _, bad := range []string{"---", "   ", ""} {
		if _, err := QueryMessages(events, QueryFilter{Terms: append(phrases, bad), Words: true}); err == nil {
			t.Fatalf("accepted wordless trailing phrase %q", bad)
		}
	}
}

func TestReflectProjectAndBenchmarkOffline(t *testing.T) {
	base := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	events := []core.Event{
		{Project: "app", Source: "codex", Session: "s1", Turn: "t1", ID: "a1", Time: base, Origin: core.OriginAgent, Content: "I preserved backward compatibility for external callers."},
		{Project: "app", Source: "codex", Session: "s1", Turn: "t2", ID: "u1", Time: base.Add(time.Minute), Origin: core.OriginHuman, Content: "Keeping compatibility was the right call."},
		{Project: "app", Source: "codex", Session: "s1", Turn: "t2", ID: "a2", Time: base.Add(2 * time.Minute), Origin: core.OriginAgent, Content: "I added a wrapper around the store."},
		{Project: "app", Source: "codex", Session: "s1", Turn: "t3", ID: "sys", Time: base.Add(3 * time.Minute), Origin: core.OriginSystem, Content: "<system-reminder>audit</system-reminder>"},
		{Project: "app", Source: "codex", Session: "s1", Turn: "t4", ID: "u2", Time: base.Add(4 * time.Minute), Origin: core.OriginHuman, Content: "Remove that wrapper."},
		{Project: "app", Source: "codex", Session: "s2", Turn: "t1", ID: "a3", Time: base.Add(5 * time.Minute), Origin: core.OriginAgent, Content: "I preserved backward compatibility."},
		{Project: "app", Source: "codex", Session: "s2", Turn: "t2", ID: "u3", Time: base.Add(6 * time.Minute), Origin: core.OriginHuman, Content: "Compatibility is no longer required."},
	}
	rep, err := ReflectProject("app", events, "", time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	// System row between a2 and u2 must prevent bridging a2 to u2.
	if _, bridged := rep.Prompts["possible_correction/abstraction"]; bridged {
		t.Fatalf("reply bridged across synthetic system row: %+v", rep.Prompts)
	}
	if rep.Prompts["positive_confirmation/compatibility"] == nil || rep.Prompts["late_constraint/compatibility"] == nil || rep.Prompts["decision_contrast/compatibility"] == nil {
		t.Fatalf("missing expected reflection prompts: %+v", rep.Prompts)
	}
	rawJSON, _ := json.Marshal(rep)
	if strings.Contains(string(rawJSON), "external callers") {
		t.Fatalf("reflection report leaked transcript prose: %s", rawJSON)
	}

	bench, err := BenchmarkFeedback(nil)
	if err != nil || bench.Total != 24 || bench.Categories[core.OutcomeViolation].Actual == 0 {
		t.Fatalf("unexpected synthetic benchmark: %+v, %v", bench, err)
	}
	custom := `{"id":"c1","previous_reply":"I added a wrapper.","request":"Remove that extra layer.","label":"confirmed_correction"}
{"id":"c2","previous_reply":"I removed the wrapper.","request":"Nice work removing the wrapper!","outcome":"ok"}`
	cBench, err := BenchmarkFeedback(strings.NewReader(custom))
	if err != nil || cBench.Dataset != "labeled_jsonl" || cBench.Total != 2 || cBench.Categories[core.OutcomeViolation].TruePositives != 1 || cBench.Categories[core.OutcomeOK].TruePositives != 1 {
		t.Fatalf("unexpected custom JSONL benchmark: %+v, %v", cBench, err)
	}
	if _, err := BenchmarkFeedback(strings.NewReader(custom + "\n" + custom)); err == nil {
		t.Fatal("accepted duplicate benchmark case IDs")
	}
}
