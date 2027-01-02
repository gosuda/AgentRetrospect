package store

import (
	"bytes"
	"testing"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

func TestFeedbackDeliveryPeriods(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Unix(1000, 0).UTC()
	change := start.Add(time.Second)
	withdraw := change.Add(time.Second)
	reinstall := withdraw.Add(time.Second)
	sync := func(at time.Time, rules ...string) {
		t.Helper()
		if err := s.ReplaceDeliveries("host", "app", "codex", rules, at); err != nil {
			t.Fatal(err)
		}
	}
	sync(start, "one", "two")
	sync(change, "two", "two", "three")
	sync(withdraw)
	if err := s.ReplaceDeliveries("host", "app", "codex", []string{"one"}, change); err == nil {
		t.Fatal("stale sync restored withdrawn rules")
	}
	sync(reinstall, "two")
	if err := s.ReplaceDeliveries("host", "app", "codex", []string{"one", ""}, reinstall.Add(time.Second)); err == nil {
		t.Fatal("accepted a partial replacement with an invalid ID")
	}
	log, err := s.Feedback("app")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		rule     string
		at, want time.Time
	}{
		{"one", start.Add(-time.Nanosecond), time.Time{}},
		{"one", start, start},
		{"one", change, time.Time{}},
		{"two", change, start},
		{"three", change, change},
		{"two", withdraw.Add(-time.Nanosecond), start},
		{"two", withdraw, time.Time{}},
		{"two", reinstall.Add(-time.Nanosecond), time.Time{}},
		{"two", reinstall, reinstall},
		{"two", reinstall.Add(time.Hour), reinstall},
		{"one", reinstall.Add(time.Hour), time.Time{}},
	} {
		got, ok := log.SyncedAt("codex", tc.rule, tc.at)
		if !got.Equal(tc.want) || ok != !tc.want.IsZero() {
			t.Errorf("rule %q at %v: got %v, %v; want %v", tc.rule, tc.at, got, ok, tc.want)
		}
	}
}

func TestFeedbackProjectAndTargetScope(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := func(n int64) time.Time { return time.Unix(n, 0).UTC() }
	for _, d := range []Delivery{
		{"app", "codex", "r", "first", at(1)},
		{"*", "codex", "r", "home", at(2)},
		{"app", "codex", "r", "second", at(3)},
		{"app", "claude", "r", "first", at(4)},
		{"other", "codex", "local", "first", at(5)},
	} {
		if err := s.ReplaceDeliveries(d.Target, d.Project, d.Source, []string{d.Rule}, d.SyncedAt); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ReplaceDeliveries("first", "app", "codex", nil, at(6)); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceDeliveries("home", "*", "codex", nil, at(7)); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceDeliveries("home", "*", "*", []string{"r"}, at(8)); err == nil {
		t.Fatal("accepted a wildcard source")
	}
	logs, err := s.FeedbackForProjects([]string{"app", "other", "app"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		project, source, rule string
		when, want            int64
	}{
		{"app", "codex", "r", 5, 1},
		{"app", "codex", "r", 6, 2},
		{"app", "codex", "r", 7, 3},
		{"app", "claude", "r", 7, 4},
		{"app", "codex", "local", 7, 0},
		{"other", "codex", "r", 1, 0},
		{"other", "codex", "r", 6, 2},
		{"other", "claude", "r", 6, 0},
		{"other", "codex", "r", 7, 0},
		{"other", "codex", "local", 7, 5},
	} {
		got, ok := logs[tc.project].SyncedAt(tc.source, tc.rule, at(tc.when))
		if ok != (tc.want != 0) || ok && !got.Equal(at(tc.want)) {
			t.Errorf("%+v: got %v, %v", tc, got, ok)
		}
	}
}

func TestFeedbackRequiresExactHumanEvidence(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Configure("enable", "codex"); err != nil {
		t.Fatal(err)
	}
	e := action.Event{Version: 1, Project: "app", Source: "codex", Session: "s", Turn: "turn", ID: "request", Type: action.User, Time: time.Unix(100, 0).UTC(), Content: "private transcript fragment"}
	assistant, dump := e, e
	assistant.ID, assistant.Type = "reply", action.Assistant
	dump.ID, dump.Content = "dump", "@coderabbitai review"
	if _, err := s.Import(e.Source, e.Project, []action.Event{e, assistant, dump}); err != nil {
		t.Fatal(err)
	}
	o := Observation{Project: e.Project, Source: e.Source, Session: e.Session, Turn: e.Turn, ID: e.ID, Rule: "rule", Label: "confirmed_correction", ObservedAt: e.Time}
	for _, change := range []func(*Observation){
		func(x *Observation) { x.Project = "other" },
		func(x *Observation) { x.Source = "claude" },
		func(x *Observation) { x.Session = "s2" },
		func(x *Observation) { x.Turn = "other" },
		func(x *Observation) { x.ID = assistant.ID },
		func(x *Observation) { x.ID = dump.ID },
		func(x *Observation) { x.ID = "missing" },
		func(x *Observation) { x.Label = "maybe" },
		func(x *Observation) { x.Rule = "" },
		func(x *Observation) { x.ObservedAt = time.Time{} },
		func(x *Observation) { x.ObservedAt = e.Time.Add(-time.Nanosecond) },
		func(x *Observation) { x.ObservedAt = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC) },
	} {
		bad := o
		change(&bad)
		if err := s.Observe(bad); err == nil {
			t.Errorf("accepted invalid observation %+v", bad)
		}
	}
	if err := s.Observe(o); err != nil {
		t.Fatal(err)
	}
	if err := s.view(func(db *pebble.DB) error {
		return scan(db, []string{"observation"}, func(k, v []byte) error {
			if bytes.Contains(k, []byte(e.Content)) || bytes.Contains(v, []byte(e.Content)) {
				t.Error("feedback copied message content")
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	log, err := s.Feedback("app")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := log.Lookup(o.Rule, e); !ok || got != o {
		t.Fatal(got, ok)
	}
	for _, change := range []func(*action.Event){
		func(x *action.Event) { x.Project = "other" },
		func(x *action.Event) { x.Source = "claude" },
		func(x *action.Event) { x.Session = "s2" },
		func(x *action.Event) { x.Turn = "other" },
		func(x *action.Event) { x.ID = "other" },
	} {
		other := e
		change(&other)
		if _, ok := log.Lookup(o.Rule, other); ok {
			t.Error("feedback leaked across event identities")
		}
	}
	if err := s.Delete(e.Project, e.Source, e.Session); err != nil {
		t.Fatal(err)
	}
	log, err = s.Feedback(e.Project)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := log.Lookup(o.Rule, e); ok {
		t.Error("feedback survived session deletion")
	}
	if err := s.Observe(o); err == nil {
		t.Error("accepted feedback for deleted event")
	}
}

func TestFeedbackExplicitSupersedesEstimate(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Configure("enable", "codex"); err != nil {
		t.Fatal(err)
	}
	e := action.Event{Version: 1, Project: "app", Source: "codex", Session: "s", Turn: "t", ID: "id", Type: action.User, Time: time.Unix(100, 0).UTC(), Content: "Remove this wrapper"}
	if _, err := s.Import(e.Source, e.Project, []action.Event{e}); err != nil {
		t.Fatal(err)
	}
	estimate := Observation{Project: e.Project, Source: e.Source, Session: e.Session, Turn: e.Turn, ID: e.ID, Rule: "r", Label: "uncertain", ObservedAt: e.Time.Add(time.Minute), Inferred: true}
	explicit := estimate
	explicit.Inferred, explicit.Label, explicit.ObservedAt = false, "legitimate_exception", e.Time
	other := estimate
	other.Rule, other.Label = "other", "unrelated"
	if at, err := s.LatestObservation(); err != nil || !at.IsZero() {
		t.Fatal(at, err)
	}
	before := time.Now()
	for _, o := range []Observation{estimate, other, explicit} {
		if err := s.Observe(o); err != nil {
			t.Fatal(err)
		}
	}
	written, err := s.LatestObservation()
	if err != nil || written.Before(before) || written.After(time.Now()) {
		t.Fatal(written, err)
	}
	if err := s.Observe(estimate); err != nil {
		t.Fatal(err)
	}
	if at, err := s.LatestObservation(); err != nil || !at.Equal(written) {
		t.Fatalf("ignored estimate changed the report trigger: %v, %v", at, err)
	}
	check := func(want Observation) {
		t.Helper()
		log, err := s.Feedback(e.Project)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := log.Lookup(want.Rule, e); !ok || got != want {
			t.Fatalf("got %+v, %v; want %+v", got, ok, want)
		}
	}
	check(explicit)
	check(other)
	corrected := explicit
	corrected.Label, corrected.ObservedAt = "positive_confirmation", estimate.ObservedAt
	if err := s.Observe(corrected); err != nil {
		t.Fatal(err)
	}
	if err := s.Observe(explicit); err == nil {
		t.Fatal("accepted stale explicit feedback")
	}
	check(corrected)
}
