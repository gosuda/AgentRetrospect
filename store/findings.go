package store

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

// EventRef identifies a visible message within the server project.
type EventRef struct {
	Source  string `json:"source"`
	Session string `json:"session_id"`
	Turn    string `json:"turn_id"`
	ID      string `json:"event_id"`
}

type Finding struct {
	ID              string     `json:"id,omitempty"`
	Hypothesis      string     `json:"hypothesis,omitempty"`
	Evaluation      string     `json:"evaluation,omitempty"`
	Evidence        []EventRef `json:"evidence,omitempty"`
	CounterEvidence []EventRef `json:"counter_evidence,omitempty"`
	Pattern         string     `json:"pattern_id,omitempty"`
	Analyst         string     `json:"analyst"`
	Observation     string     `json:"observation"`
	Experiment      string     `json:"experiment"`
	At              time.Time  `json:"recorded_at"`
}

func (s Store) SaveFinding(project string, f Finding) (Finding, error) {
	if !action.ValidID(project) || (f.Pattern != "" && !action.ValidID(f.Pattern)) || !action.ValidID(f.Analyst) || strings.TrimSpace(f.Observation) == "" || strings.TrimSpace(f.Experiment) == "" || len(f.Observation)+len(f.Experiment)+len(f.Hypothesis)+len(f.Evaluation) > 8192 {
		return Finding{}, errors.New("provide analyst, observation and experiment with valid identifiers (8192 bytes combined)")
	}
	if f.Pattern == "" && len(f.Evidence) == 0 || len(f.Evidence)+len(f.CounterEvidence) > 50 {
		return Finding{}, errors.New("provide supporting evidence or a pattern ID and at most 50 total references")
	}
	f.ID = "finding-" + rand.Text()
	f.Hypothesis = action.Redact(f.Hypothesis)
	f.Evaluation = action.Redact(f.Evaluation)
	f.Observation = action.Redact(f.Observation)
	f.Experiment = action.Redact(f.Experiment)
	f.At = time.Now().UTC()
	err := s.update(func(b *pebble.Batch) error {
		seen := map[EventRef]bool{}
		for _, refs := range [][]EventRef{f.Evidence, f.CounterEvidence} {
			for _, ref := range refs {
				if seen[ref] || !action.ValidSource(ref.Source) || !action.ValidID(ref.Session) || !action.ValidID(ref.Turn) || !action.ValidID(ref.ID) {
					return errors.New("invalid or duplicate evidence")
				}
				seen[ref] = true
				var row record
				ok, err := get(b, key("event", project, ref.Source, ref.Session, ref.ID), &row)
				if err != nil {
					return err
				}
				if !ok || row.Turn != ref.Turn || row.Type == action.UsageOnly {
					return errors.New("evidence does not match a visible message in this project")
				}
			}
		}
		return put(b, key("finding", project, f.At.Format("2006-01-02T15:04:05.000000000Z"), f.ID), f)
	})
	return f, err
}

func (s Store) Findings(project string) ([]Finding, error) {
	out := []Finding{}
	err := s.view(func(db *pebble.DB) error {
		return scan(db, []string{"finding", project}, func(_, v []byte) error {
			var f Finding
			if err := json.Unmarshal(v, &f); err != nil {
				return err
			}
			out = append(out, f)
			return nil
		})
	})
	return out, err
}
