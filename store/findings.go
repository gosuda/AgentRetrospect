package store

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"iter"
	"regexp"
	"slices"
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

type Decision struct {
	Topic           string     `json:"topic" jsonschema:"Stable topic for retrieving related choices"`
	Rationale       string     `json:"rationale"`
	Counterexamples []EventRef `json:"counterexamples,omitempty"`
	Outcome         string     `json:"outcome,omitempty" jsonschema:"Reported result; omit if unknown"`
	UnverifiedRefs  []string   `json:"unverified_refs,omitempty" jsonschema:"Commit, PR or CI references supplied by the caller, never fetched"`
}

type NoteInput struct {
	Text     string     `json:"text"`
	Evidence []EventRef `json:"evidence"`
	Decision *Decision  `json:"decision,omitempty"`
}

func (input NoteInput) citations() iter.Seq[EventRef] {
	return func(yield func(EventRef) bool) {
		for _, ref := range input.Evidence {
			if !yield(ref) {
				return
			}
		}
		if input.Decision != nil {
			slices.Values(input.Decision.Counterexamples)(yield)
		}
	}
}

type Note struct {
	NoteInput
	ID              string          `json:"id"`
	At              time.Time       `json:"recorded_at"`
	MissingEvidence []EventRef      `json:"missing_evidence,omitempty"`
	Legacy          json.RawMessage `json:"legacy,omitempty"`
}

// SaveNote appends a note only if every reference resolves in this project.
func (s Store) SaveNote(project string, input NoteInput) (Note, error) {
	if !action.ValidID(project) || strings.TrimSpace(input.Text) == "" || len(input.Text) > 8192 || len(input.Evidence) == 0 || len(input.Evidence) > 50 {
		return Note{}, errors.New("provide a project, text (1-8192 bytes) and 1-50 message references")
	}
	if input.Decision != nil {
		d := *input.Decision
		if !action.ValidID(d.Topic) || strings.TrimSpace(d.Rationale) == "" || len(d.Rationale)+len(d.Outcome) > 8192 {
			return Note{}, errors.New("provide a valid topic and rationale (8192 bytes including outcome)")
		}
		if len(d.Counterexamples)+len(input.Evidence) > 50 || len(d.UnverifiedRefs) > 50 {
			return Note{}, errors.New("use at most 50 total message citations and 50 unverified references")
		}
		for _, ref := range d.UnverifiedRefs {
			if !action.ValidID(ref) {
				return Note{}, errors.New("invalid unverified reference")
			}
		}
		d.Rationale = action.Redact(d.Rationale)
		d.Outcome = action.Redact(d.Outcome)
		input.Decision = &d
	}
	input.Text = action.Redact(input.Text)
	n := Note{NoteInput: input, ID: "note-" + rand.Text(), At: time.Now().UTC()}
	err := s.update(func(b *pebble.Batch) error {
		seen := make(map[EventRef]bool, len(input.Evidence))
		for ref := range input.citations() {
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
	return s.NotesFiltered(project, "", time.Time{}, time.Time{}, 0)
}

func (n *Note) matches(terms []*regexp.Regexp) bool {
	for _, term := range terms {
		if term.MatchString(n.Text) {
			continue
		}
		d := n.Decision
		if d == nil || !(term.MatchString(d.Topic) || term.MatchString(d.Rationale) ||
			term.MatchString(d.Outcome) || slices.ContainsFunc(d.UnverifiedRefs, term.MatchString)) {
			return false
		}
	}
	return true
}

// NotesFiltered checks each cited EventRef against live records in the same read
// snapshot and reports references whose session was later deleted in MissingEvidence.
// A positive limit (1-500) scans backward from the window's upper bound and stops
// as soon as limit matching notes are collected; limit 0 returns all matches.
// An exact topic and all supplied literal terms must match before limiting.
func (s Store) NotesFiltered(project, topic string, from, until time.Time, limit int, terms ...string) ([]Note, error) {
	if topic != "" && !action.ValidID(topic) {
		return nil, errors.New("invalid decision topic")
	}
	if !action.ValidID(project) {
		return nil, errors.New("invalid project")
	}
	if limit < 0 || limit > 500 {
		return nil, errors.New("use note limit 1-500")
	}
	if !from.IsZero() && !until.IsZero() && !from.Before(until) {
		return nil, errors.New("use increasing dates")
	}
	matchers, err := CompileTerms(terms)
	if err != nil {
		return nil, err
	}
	out := make([]Note, 0, limit)
	err = s.view(func(db *pebble.DB) error {
		span := bounds("finding", project)
		if !from.IsZero() && from.UTC().Year() >= 0 && from.UTC().Year() <= 9999 {
			span.LowerBound = bounds("finding", project, stamp(from)).LowerBound
		}
		if !until.IsZero() && until.UTC().Year() >= 0 && until.UTC().Year() <= 9999 {
			span.UpperBound = bounds("finding", project, stamp(until)).LowerBound
		}
		it, err := db.NewIter(span)
		if err != nil {
			return err
		}
		defer it.Close()
		valid := false
		step := it.Next
		if limit > 0 {
			valid = it.Last()
			step = it.Prev
		} else {
			valid = it.First()
		}
		for ; valid; valid = step() {
			v, err := it.ValueAndErr()
			if err != nil {
				return err
			}
			var row struct {
				Note
				Observation string `json:"observation"`
			}
			if err := json.Unmarshal(v, &row); err != nil {
				return err
			}
			if !from.IsZero() && row.At.Before(from) || !until.IsZero() && !row.At.Before(until) {
				continue
			}
			if topic != "" && (row.Decision == nil || row.Decision.Topic != topic) {
				continue
			}
			if row.Observation != "" {
				row.Text = row.Observation
				row.Legacy = append(json.RawMessage(nil), v...)
			}
			if !row.matches(matchers) {
				continue
			}
			row.MissingEvidence = nil
			for ref := range row.citations() {
				var ev record
				ok, err := get(db, key("event", project, ref.Source, ref.Session, ref.ID), &ev)
				if err != nil {
					return err
				}
				if !ok || ev.Turn != ref.Turn || ev.Type == action.UsageOnly {
					row.MissingEvidence = append(row.MissingEvidence, ref)
				}
			}
			out = append(out, row.Note)
			if limit > 0 && len(out) == limit {
				break
			}
		}
		return it.Error()
	})
	if err != nil {
		return nil, err
	}
	if limit > 0 {
		slices.Reverse(out)
	}
	return out, nil
}

// DeleteNote removes a single note by ID without clearing other project notes.
func (s Store) DeleteNote(project, id string) error {
	if !action.ValidID(project) || !action.ValidID(id) {
		return errors.New("provide a valid project and note ID")
	}
	return s.update(func(b *pebble.Batch) error {
		var targets [][]byte
		if err := scan(b, []string{"finding", project}, func(k, v []byte) error {
			var row struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(v, &row); err != nil {
				return err
			}
			if row.ID == id {
				targets = append(targets, append([]byte(nil), k...))
			}
			return nil
		}); err != nil {
			return err
		}
		if len(targets) == 0 {
			return errors.New("unknown note ID")
		}
		for _, k := range targets {
			if err := b.Delete(k, nil); err != nil {
				return err
			}
		}
		return nil
	})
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

// InsightEvidence identifies a visible message in a named project for 2nd-stage distillation.
type InsightEvidence struct {
	Project string `json:"project_id"`
	Source  string `json:"source"`
	Session string `json:"session_id"`
	Turn    string `json:"turn_id"`
	ID      string `json:"event_id"`
}

var syntheticReviewPrefixes = []string{
	"fix:",
	"<!-- coderabbit",
	"@coderabbitai",
	"greptile review",
	"copilot review",
}

func isSyntheticReviewDump(content string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(content))
	for _, p := range syntheticReviewPrefixes {
		if strings.HasPrefix(trimmed, p) {
			return true
		}
	}
	return false
}

// VerifyInsightEvidence resolves 1-50 evidence references in a single Pebble snapshot and
// enforces that at least one cited message is a non-synthetic human user request.
func (s Store) VerifyInsightEvidence(defaultProject string, lockToDefaultProject bool, refs []InsightEvidence) ([]InsightEvidence, error) {
	if len(refs) == 0 || len(refs) > 50 {
		return nil, errors.New("supply 1-50 evidence references")
	}
	resolved := make([]InsightEvidence, len(refs))
	err := s.view(func(db *pebble.DB) error {
		seen := make(map[InsightEvidence]bool, len(refs))
		hasHumanUser := false
		for i, ref := range refs {
			if strings.TrimSpace(ref.Project) == "" {
				ref.Project = defaultProject
			}
			if lockToDefaultProject && ref.Project != defaultProject {
				return errors.New("evidence project_id must match the MCP server project")
			}
			if !action.ValidID(ref.Project) || !action.ValidSource(ref.Source) || !action.ValidID(ref.Session) || !action.ValidID(ref.Turn) || !action.ValidID(ref.ID) {
				return errors.New("invalid evidence reference")
			}
			if seen[ref] {
				return errors.New("duplicate evidence reference")
			}
			seen[ref] = true
			var row record
			ok, err := get(db, key("event", ref.Project, ref.Source, ref.Session, ref.ID), &row)
			if err != nil {
				return err
			}
			if !ok || row.Turn != ref.Turn || row.Type == action.UsageOnly {
				return errors.New("evidence does not match a visible message in project " + ref.Project)
			}
			if row.Type == action.User && !isSyntheticReviewDump(row.Content) {
				hasHumanUser = true
			}
			resolved[i] = ref
		}
		if !hasHumanUser {
			return errors.New("insight evidence must cite at least one human user request (excluding synthetic review dumps)")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resolved, nil
}
