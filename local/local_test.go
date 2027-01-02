package local

import (
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
)

func TestStoreAppendContextStatsAndCascadeDelete(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSources([]string{"codex"}, nil); err != nil {
		t.Fatal(err)
	}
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
