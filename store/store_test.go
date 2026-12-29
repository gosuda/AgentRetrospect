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

func TestLegacyFindingsRemainReadableAndClearable(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	db, err := pebble.Open(filepath.Join(dir, "pebble"), &pebble.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		`["review","p","1"]`:      `{"pattern_id":"a","action":"keep","plan":"old"}`,
		`["finding","p","1","f"]`: `{"id":"f","observation":"one-off","pattern_id":"a","hypothesis":"uncertain"}`,
		`["finding","q","1","g"]`: `{"id":"g","observation":"keep-other-project"}`,
	} {
		if err := db.Set([]byte(key), []byte(value), pebble.Sync); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	notes, err := s.Notes("p")
	if err != nil || len(notes) != 1 || notes[0].Text != "one-off" || !bytes.Contains(notes[0].Legacy, []byte("uncertain")) {
		t.Fatal(notes, err)
	}
	if err := s.ClearNotes(""); err == nil {
		t.Fatal("accepted empty project")
	}
	if err := s.ClearNotes("p"); err != nil {
		t.Fatal(err)
	}
	if notes, err = s.Notes("p"); err != nil || len(notes) != 0 {
		t.Fatal(notes, err)
	}
	if other, err := s.Notes("q"); err != nil || len(other) != 1 {
		t.Fatal(other, err)
	}
	db, err = pebble.Open(filepath.Join(dir, "pebble"), &pebble.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, closer, err := db.Get([]byte(`["review","p","1"]`)); err == nil {
		closer.Close()
		t.Fatal("retained legacy review record after ClearNotes")
	}
}
