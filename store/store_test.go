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
	if bytes.Contains(out.Bytes(), []byte("sampleCanary")) || !bytes.Contains(out.Bytes(), []byte("REDACTED")) {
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

func TestConcurrentDecisionCannotSupersedeNewPlan(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := action.Decision{Pattern: "test", At: time.Unix(100, 0), Action: "try", Plan: "Run tests", Reason: "password=secretCanary"}
	if err := s.SaveDecision("p", time.Time{}, d); err != nil {
		t.Fatal(err)
	}
	d.At = d.At.Add(time.Hour)
	d.Action = "stop"
	if err := s.SaveDecision("p", time.Time{}, d); err == nil {
		t.Fatal("accepted stale decision")
	}
	history, err := s.History("p")
	if err != nil || len(history) != 1 || history[0].Action != "try" || history[0].Reason != "[REDACTED]" {
		t.Fatal(history, err)
	}
}
