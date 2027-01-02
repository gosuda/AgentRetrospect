package store

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

// Encode tie breakers in byte order, including identifiers containing JSON escapes.
func timelineKey(r record) []byte {
	return key("timeline", r.Project, stamp(r.Time), hex.EncodeToString([]byte(r.Source)), hex.EncodeToString([]byte(r.Session)), sequenceKey(r.Sequence))
}
func stamp(t time.Time) string        { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }
func sequenceKey(sequence int) string { return fmt.Sprintf("%020d", sequence) }

// Backfill databases created before the timeline existed, atomically with the
// marker. Normal imports maintain the index even before the first scan.
func (s Store) ensureTimeline(project string) error {
	marker := key("indexed", project)
	var ready bool
	err := s.view(func(db *pebble.DB) error {
		_, err := get(db, marker, &ready)
		return err
	})
	if err != nil || ready {
		return err
	}
	return s.update(func(b *pebble.Batch) error {
		if _, err := get(b, marker, &ready); err != nil || ready {
			return err
		}
		err := scan(b, []string{"event", project}, func(k, v []byte) error {
			var r record
			if json.Unmarshal(v, &r) != nil {
				return errors.New("invalid stored event")
			}
			return b.Set(timelineKey(r), k, nil)
		})
		if err != nil {
			return err
		}
		return put(b, marker, true)
	})
}

// ScanEvents streams [from,until) in conversation order. The visitor must
// finish before another operation can acquire the database lock.
func (s Store) ScanEvents(project string, from, until time.Time, visit func(action.Event) error) error {
	return s.scanTimeline(project, from, until, func(_ *pebble.DB, e action.Event) error {
		return visit(e)
	})
}

func (s Store) scanTimeline(project string, from, until time.Time, visit func(*pebble.DB, action.Event) error) error {
	if err := s.ensureTimeline(project); err != nil {
		return err
	}
	return s.view(func(db *pebble.DB) error {
		span := bounds("timeline", project)
		if !from.IsZero() {
			span.LowerBound = bounds("timeline", project, stamp(from)).LowerBound
		}
		if !until.IsZero() {
			span.UpperBound = bounds("timeline", project, stamp(until)).LowerBound
		}
		it, err := db.NewIter(span)
		if err != nil {
			return err
		}
		defer it.Close()
		found := false
		for ok := it.First(); ok; ok = it.Next() {
			k, err := it.ValueAndErr()
			if err != nil {
				return err
			}
			var r record
			exists, err := get(db, k, &r)
			if err != nil {
				return err
			}
			if !exists || r.Project != project {
				return errors.New("invalid timeline reference")
			}
			found = true
			if err := visit(db, r.Event); err != nil {
				return err
			}
		}
		if err := it.Error(); err != nil {
			return err
		}
		if !found {
			return ErrNoEvents
		}
		return nil
	})
}

// ScanProjectsEvents streams stored events across multiple projects in a single read-only
// Pebble snapshot without acquiring write locks or reopening the database per project.
func (s Store) ScanProjectsEvents(projects []string, from, until time.Time, visit func(project string, e action.Event) error) error {
	if len(projects) == 0 {
		return nil
	}
	return s.view(func(db *pebble.DB) error {
		for _, project := range projects {
			if project == "" {
				continue
			}
			err := scan(db, []string{"event", project}, func(_, v []byte) error {
				var row record
				if json.Unmarshal(v, &row) != nil {
					return errors.New("invalid stored event")
				}
				if (!from.IsZero() && row.Time.Before(from)) || (!until.IsZero() && !row.Time.Before(until)) {
					return nil
				}
				return visit(project, row.Event)
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
}
