package store

import (
	"encoding/json"

	"github.com/cockroachdb/pebble/v2"
)

// History exports decisions from earlier releases without interpreting their rationale.
func (s Store) History(project string) ([]json.RawMessage, error) {
	list := []json.RawMessage{}
	err := s.view(func(db *pebble.DB) error {
		return scan(db, []string{"review", project}, func(_, v []byte) error {
			list = append(list, append(json.RawMessage(nil), v...))
			return nil
		})
	})
	return list, err
}

type Plan struct {
	Pattern string `json:"pattern_id"`
	Action  string `json:"action"`
	Plan    string `json:"plan"`
}

// Brief reads only the latest decision per ID, never exposing private rationale.
func (s Store) Brief(project string) ([]Plan, error) {
	plans := []Plan{}
	err := s.view(func(db *pebble.DB) error {
		it, err := db.NewIter(bounds("review", project))
		if err != nil {
			return err
		}
		defer it.Close()
		seen := map[string]bool{}
		for ok := it.Last(); ok; ok = it.Prev() {
			v, err := it.ValueAndErr()
			if err != nil {
				return err
			}
			var p Plan
			if err := json.Unmarshal(v, &p); err != nil {
				return err
			}
			if seen[p.Pattern] {
				continue
			}
			seen[p.Pattern] = true
			switch p.Action {
			case "try", "revise", "keep":
				plans = append(plans, p)
			}
		}
		return it.Error()
	})
	return plans, err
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
