package store_test

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/store"
)

func TestJSONKVPrivacyAndDeletion(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Configure("enable", "local"); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure("exclude", "secret-project"); err != nil {
		t.Fatal(err)
	}
	e := action.Event{Version: 1, Source: "local", Project: `proj/"x`, Session: "s", Turn: "1", ID: "z", Time: time.Unix(10000, 0), Type: action.User, Content: "Run tests with API_KEY=sampleCanarySecret", Model: "Bearer sampleCanaryToken"}
	other := e
	other.Session = "s2"
	blocked := e
	blocked.Project = "secret-project"
	a := e
	a.ID = "a"
	a.Type = action.Assistant
	a.Content = "ok"
	a.Usage = &action.Usage{Kind: "measured", Tokens: 1}
	counts, err := s.Import("local", e.Project, []action.Event{e, other, e, blocked, a})
	if err != nil || counts != (store.Counts{Added: 3, Duplicate: 1, Skipped: 1}) {
		t.Fatal(counts, err)
	}
	rows, err := s.Events(e.Project)
	if err != nil || len(rows) != 3 || rows[0].ID != "z" || rows[1].ID != "a" {
		t.Fatalf("lost source order: %+v %v", rows, err)
	}
	var out bytes.Buffer
	if err := action.WriteReport(&out, rows, action.ReportOptions{Project: e.Project}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out.Bytes(), []byte("Run tests")) || !bytes.Contains([]byte(rows[0].Content), []byte("[REDACTED]")) {
		t.Fatal(out.String())
	}
	db, err := pebble.Open(filepath.Join(dir, "pebble"), &pebble.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	it, err := db.NewIter(nil)
	if err != nil {
		t.Fatal(err)
	}
	for ok := it.First(); ok; ok = it.Next() {
		for _, data := range [][]byte{it.Key(), it.Value()} {
			if !json.Valid(data) || bytes.Contains(data, []byte("sampleCanary")) {
				t.Fatalf("unsafe KV %s", data)
			}
		}
	}
	if err := it.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	conflict := e
	conflict.Content = "replacement"
	fresh := e
	fresh.ID = "never-commit"
	if _, err := s.Import("local", "", []action.Event{fresh, conflict}); err == nil {
		t.Fatal("accepted conflicting reuse")
	}
	status, err := s.Status()
	if err != nil || len(status.Sessions) != 2 || status.Sessions[0].Events != 2 {
		t.Fatal(status, err)
	}
	if err := s.Delete(e.Project, "local", "s"); err != nil {
		t.Fatal(err)
	}
	counts, err = s.Import("local", "", []action.Event{e, other, a})
	if err != nil || counts.Skipped != 2 || counts.Duplicate != 1 {
		t.Fatal(counts, err)
	}
	rows, err = s.Events(e.Project)
	if err != nil || len(rows) != 1 || rows[0].Session != "s2" {
		t.Fatal(rows, err)
	}
}

func TestImportProjectsRejectsEmptyScope(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Configure("enable", "local"); err != nil {
		t.Fatal(err)
	}
	e := action.Event{Version: 1, Source: "local", Project: "app", Session: "s", Turn: "t", ID: "u", Time: time.Unix(1, 0), Type: action.User, Content: "private"}
	if _, err := s.ImportProjects("local", nil, []action.Event{e}); err == nil {
		t.Fatal("empty scope permitted unrestricted collection")
	}
	if st, err := s.Status(); err != nil || len(st.Sessions) != 0 {
		t.Fatalf("unexpected stored sessions: %+v %v", st.Sessions, err)
	}
}

func TestVerifyInsightCitationsAndDefaults(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Configure("enable", "local"); err != nil {
		t.Fatal(err)
	}
	base := time.Unix(20000, 0).UTC()
	events := []action.Event{
		{Version: 1, Source: "local", Project: "p1", Session: "s1", Turn: "1", ID: "u1", Time: base, Type: action.User, Content: "Delete legacy compat wrappers immediately."},
		{Version: 1, Source: "local", Project: "p1", Session: "s1", Turn: "1", ID: "a1", Time: base.Add(time.Second), Type: action.Assistant, Content: "Removed legacy wrappers."},
		{Version: 1, Source: "local", Project: "p1", Session: "s1", Turn: "2", ID: "bot1", Time: base.Add(2 * time.Second), Type: action.User, Content: "FIX: keep backward shim"},
		{Version: 1, Source: "local", Project: "p2", Session: "s2", Turn: "1", ID: "c1", Time: base.Add(3 * time.Second), Type: action.User, Content: "Keep v1 webhook endpoint until mobile rollout completes."},
	}
	if _, err := s.Import("local", "", events); err != nil {
		t.Fatal(err)
	}

	ev, ce, err := s.VerifyInsightCitations("p1", store.LiveJudgment,
		[]store.InsightEvidence{{Source: "local", Session: "s1", Turn: "1", ID: "u1"}, {Project: "p1", Source: "local", Session: "s1", Turn: "1", ID: "a1"}},
		[]store.InsightEvidence{{Project: "p2", Source: "local", Session: "s2", Turn: "1", ID: "c1"}},
	)
	if err != nil || len(ev) != 2 || ev[0].Project != "p1" || len(ce) != 1 || ce[0].Project != "p2" {
		t.Fatalf("unexpected verified citations: ev=%+v ce=%+v err=%v", ev, ce, err)
	}

	// Reject cross-project counterexample when locked to MCP server project.
	if _, _, err := s.VerifyInsightCitations("p1", store.ProjectProposal,
		[]store.InsightEvidence{{Source: "local", Session: "s1", Turn: "1", ID: "u1"}},
		[]store.InsightEvidence{{Project: "p2", Source: "local", Session: "s2", Turn: "1", ID: "c1"}},
	); err == nil {
		t.Fatal("accepted cross-project citation under lockToDefaultProject")
	}

	// Reject overlap between evidence and counterexamples.
	if _, _, err := s.VerifyInsightCitations("p1", store.LiveJudgment,
		[]store.InsightEvidence{{Project: "p1", Source: "local", Session: "s1", Turn: "1", ID: "u1"}},
		[]store.InsightEvidence{{Project: "p1", Source: "local", Session: "s1", Turn: "1", ID: "u1"}},
	); err == nil {
		t.Fatal("accepted duplicate citation across evidence and counterexamples")
	}

	// Reject assistant-only or synthetic review dump evidence.
	if _, _, err := s.VerifyInsightCitations("p1", store.LiveJudgment,
		[]store.InsightEvidence{{Project: "p1", Source: "local", Session: "s1", Turn: "1", ID: "a1"}},
		nil,
	); err == nil {
		t.Fatal("accepted assistant-only evidence without human user turn")
	}
	if _, _, err := s.VerifyInsightCitations("p1", store.LiveJudgment,
		[]store.InsightEvidence{{Project: "p1", Source: "local", Session: "s1", Turn: "2", ID: "bot1"}},
		nil,
	); err == nil {
		t.Fatal("accepted synthetic review dump as human user request")
	}

	if err := s.Configure("enable", "webjjonku"); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{action.User, action.Assistant} {
		audit := action.Event{Version: 1, Source: "webjjonku", Project: "p1", Session: "audit", Turn: "tool", ID: kind, Type: kind, Time: base, Content: "update_plan"}
		if _, err := s.Import("webjjonku", "", []action.Event{audit}); err != nil {
			t.Fatal(err)
		}
		refs := []store.InsightEvidence{{Source: "webjjonku", Session: "audit", Turn: "tool", ID: kind, Proof: "passed"}}
		if _, _, err := s.VerifyInsightCitations("p1", store.ProjectProposal, refs, nil); err == nil {
			t.Fatalf("tool activity %s qualified as evidence", kind)
		}
	}

	if err := s.SetInsightDefaults(store.InsightDefaults{User: "gosunuts", Dir: filepath.Join(dir, "insights"), SyncTargets: []string{filepath.Join(dir, "rule.md")}}); err != nil {
		t.Fatal(err)
	}
	cfg, err := s.GetInsightDefaults()
	if err != nil || cfg.User != "gosunuts" || len(cfg.SyncTargets) != 1 {
		t.Fatalf("unexpected insight defaults: %+v %v", cfg, err)
	}
}
