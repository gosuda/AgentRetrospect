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

// Finding is an agent hypothesis, never an approved handoff.
type Finding struct {
	Pattern     string    `json:"pattern_id"`
	Analyst     string    `json:"analyst"`
	Observation string    `json:"observation"`
	Experiment  string    `json:"experiment"`
	At          time.Time `json:"recorded_at"`
}

func (s Store) SaveFinding(project string, f Finding) (Finding, error) {
	if !action.ValidID(project) || !action.ValidID(f.Pattern) || !action.ValidID(f.Analyst) || strings.TrimSpace(f.Observation) == "" || strings.TrimSpace(f.Experiment) == "" || len(f.Observation)+len(f.Experiment) > 8192 {
		return Finding{}, errors.New("provide analyst, pattern ID, observation and experiment (8192 bytes combined)")
	}
	f.Observation = action.Redact(f.Observation)
	f.Experiment = action.Redact(f.Experiment)
	f.At = time.Now().UTC()
	err := s.update(func(b *pebble.Batch) error {
		return put(b, key("finding", project, f.At.Format("2006-01-02T15:04:05.000000000Z"), rand.Text()), f)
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
