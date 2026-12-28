package store

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

func (s Store) History(project string) ([]action.Decision, error) {
	list := []action.Decision{}
	err := s.view(func(db *pebble.DB) error {
		return scan(db, []string{"review", project}, func(_, v []byte) error {
			var d action.Decision
			if err := json.Unmarshal(v, &d); err != nil {
				return errors.New("invalid review history")
			}
			list = append(list, d)
			return nil
		})
	})
	return list, err
}

// WithCurrentDecision prevents a delayed confirmation from restoring a
// superseded plan. Keep the database lock only for the local file update.
func (s Store) WithCurrentDecision(project string, expected action.Decision, apply func(string, action.Decision) error) error {
	return s.view(func(db *pebble.DB) error {
		it, err := db.NewIter(bounds("review", project))
		if err != nil {
			return err
		}
		defer it.Close()
		for valid := it.Last(); valid; valid = it.Prev() {
			v, err := it.ValueAndErr()
			if err != nil {
				return err
			}
			var d action.Decision
			if json.Unmarshal(v, &d) != nil {
				return errors.New("invalid review history")
			}
			if d.Pattern != expected.Pattern {
				continue
			}
			if d.At.Equal(expected.At) {
				return apply(project, d)
			}
			break
		}
		return errors.Join(it.Error(), errors.New("review changed during confirmation"))
	})
}

// A second reviewer may change a plan while the first waits for user input.
func (s Store) SaveDecision(project string, previous time.Time, d action.Decision) error {
	if !action.ValidID(project) || !action.ValidID(d.Pattern) || !d.At.After(previous) {
		return errors.New("invalid project, pattern or decision time")
	}
	d.Reason = action.Redact(d.Reason)
	d.Plan = action.Redact(d.Plan)
	return s.update(func(b *pebble.Batch) error {
		it, err := b.NewIter(bounds("review", project))
		if err != nil {
			return err
		}
		defer it.Close()
		var last action.Decision
		if it.Last() {
			v, err := it.ValueAndErr()
			if err != nil {
				return err
			}
			if json.Unmarshal(v, &last) != nil {
				return errors.New("invalid review history")
			}
		}
		if err := it.Error(); err != nil {
			return err
		}
		if !last.At.Equal(previous) {
			return errors.New("review changed during conversation; reopen review")
		}
		stamp := d.At.UTC().Format("2006-01-02T15:04:05.000000000Z")
		return put(b, key("review", project, stamp), d)
	})
}

func (s Store) ClearReviews(project string) error {
	return s.update(func(b *pebble.Batch) error {
		findings := bounds("finding", project)
		if err := b.DeleteRange(findings.LowerBound, findings.UpperBound, nil); err != nil {
			return err
		}
		span := bounds("review", project)
		return b.DeleteRange(span.LowerBound, span.UpperBound, nil)
	})
}
