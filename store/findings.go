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

type NoteInput struct {
	Text     string     `json:"text"`
	Evidence []EventRef `json:"evidence"`
}

type Note struct {
	NoteInput
	ID     string          `json:"id"`
	At     time.Time       `json:"recorded_at"`
	Legacy json.RawMessage `json:"legacy,omitempty"`
}

// SaveNote appends a note only if every reference resolves in this project.
func (s Store) SaveNote(project string, input NoteInput) (Note, error) {
	if !action.ValidID(project) || strings.TrimSpace(input.Text) == "" || len(input.Text) > 8192 || len(input.Evidence) == 0 || len(input.Evidence) > 50 {
		return Note{}, errors.New("provide a project, text (1-8192 bytes) and 1-50 message references")
	}
	input.Text = action.Redact(input.Text)
	n := Note{NoteInput: input, ID: "note-" + rand.Text(), At: time.Now().UTC()}
	err := s.update(func(b *pebble.Batch) error {
		seen := make(map[EventRef]bool, len(input.Evidence))
		for _, ref := range input.Evidence {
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
		return put(b, key("finding", project, n.At.Format("2006-01-02T15:04:05.000000000Z"), n.ID), n)
	})
	if err != nil {
		return Note{}, err
	}
	return n, nil
}

// Notes keeps the original key order and exposes prior findings without rewriting them.
func (s Store) Notes(project string) ([]Note, error) {
	out := []Note{}
	err := s.view(func(db *pebble.DB) error {
		return scan(db, []string{"finding", project}, func(_, v []byte) error {
			var row struct {
				Note
				Observation string `json:"observation"`
			}
			if err := json.Unmarshal(v, &row); err != nil {
				return err
			}
			if row.Observation != "" {
				row.Text = row.Observation
				row.Legacy = append(json.RawMessage(nil), v...)
			}
			out = append(out, row.Note)
			return nil
		})
	})
	return out, err
}

// ClearNotes removes project notes alongside any findings or decisions from earlier releases.
func (s Store) ClearNotes(project string) error {
	if !action.ValidID(project) {
		return errors.New("invalid project")
	}
	return s.update(func(b *pebble.Batch) error {
		for _, prefix := range []string{"finding", "review"} {
			span := bounds(prefix, project)
			if err := b.DeleteRange(span.LowerBound, span.UpperBound, nil); err != nil {
				return err
			}
		}
		return nil
	})
}
