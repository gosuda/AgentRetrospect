package store

import (
	"errors"
	"testing"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

func TestTimelineMigrationRangeAndDelete(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Configure("enable", "demo"); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(200, 0).UTC()
	e := action.Event{Version: 1, Source: "demo", Project: "app", Session: "s", Turn: "x", ID: "z", Time: at, Type: action.User, Content: "test"}
	if err := s.update(func(b *pebble.Batch) error {
		if err := put(b, key("session", "app", "demo", "s"), 1); err != nil {
			return err
		}
		return put(b, key("event", "app", "demo", "s", "z"), record{1, e})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Events("app"); err != nil {
		t.Fatal(err)
	}
	e.ID = "a"
	late := e
	late.ID = "b"
	late.Time = at.Add(time.Nanosecond)
	early := e
	early.ID = "c"
	early.Time = at.Add(-time.Nanosecond)
	if _, err := s.Import("demo", "", []action.Event{late, e, early}); err != nil {
		t.Fatal(err)
	}
	var ids string
	err = s.ScanEvents("app", at, late.Time, func(e action.Event) error { ids += e.ID; return nil })
	if err != nil || ids != "za" {
		t.Fatal(ids, err)
	}
	if err := s.Delete("app", "demo", "s"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Events("app"); !errors.Is(err, ErrNoEvents) {
		t.Fatal(err)
	}
}
