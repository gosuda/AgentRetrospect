package store

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

// Labels describe a request, never the project's approved policy.
type Labels map[string][]string

func (l Labels) Validate() error {
	for axis, values := range l {
		if !action.ValidSource(axis) {
			return errors.New("use lowercase slug names for dimensions")
		}
		if len(values) == 0 || len(values) > 16 {
			return errors.New("use 1-16 labels per dimension")
		}
		for i, v := range values {
			if !action.ValidSource(v) || slices.Contains(values[:i], v) {
				return errors.New("use distinct lowercase slug labels per dimension")
			}
		}
	}
	return nil
}

type Annotation struct {
	Ref    EventRef `json:"ref"`
	Labels Labels   `json:"labels"`
	Clear  bool     `json:"clear,omitempty"`
}

type Classification struct {
	Ref    EventRef  `json:"ref"`
	Time   time.Time `json:"timestamp"`
	Labels Labels    `json:"labels"`
}

// Annotate replaces whole label sets atomically. Clearing requires explicit intent.
func (s Store) Annotate(project string, items []Annotation) error {
	return s.annotate(project, items, false)
}

// AddLabels unions labels in the same atomic batch that validates the requests.
func (s Store) AddLabels(project string, items []Annotation) error {
	return s.annotate(project, items, true)
}

func (s Store) annotate(project string, items []Annotation, addOnly bool) error {
	if !action.ValidID(project) || len(items) == 0 || len(items) > 500 {
		return errors.New("provide a project and 1-500 annotations")
	}
	return s.update(func(b *pebble.Batch) error {
		seen := make(map[EventRef]bool, len(items))
		for i, a := range items {
			r := a.Ref
			if seen[r] || !action.ValidSource(r.Source) || !action.ValidID(r.Session) || !action.ValidID(r.Turn) || !action.ValidID(r.ID) {
				return fmt.Errorf("item %d: invalid or duplicate reference", i+1)
			}
			seen[r] = true
			if addOnly && a.Clear {
				return errors.New("clearing labels requires the CLI")
			}
			if a.Clear != (len(a.Labels) == 0) {
				return fmt.Errorf("item %d: supply labels or explicitly clear them", i+1)
			}
			if err := a.Labels.Validate(); err != nil {
				return fmt.Errorf("item %d: %w", i+1, err)
			}
			var row record
			ok, err := get(b, key("event", project, r.Source, r.Session, r.ID), &row)
			if err != nil {
				return err
			}
			if !ok || row.Turn != r.Turn || row.Type != action.User {
				return fmt.Errorf("item %d: no matching user request in this project", i+1)
			}
			k := key("annotation", project, r.Source, r.Session, r.ID)
			if addOnly {
				var existing Labels
				found, err := get(b, k, &existing)
				if err != nil {
					return err
				}
				if found {
					changed := false
					for axis, values := range a.Labels {
						for _, value := range values {
							if !slices.Contains(existing[axis], value) {
								existing[axis] = append(existing[axis], value)
								changed = true
							}
						}
					}
					if !changed {
						continue
					}
					if err := existing.Validate(); err != nil {
						return fmt.Errorf("item %d after merging: %w", i+1, err)
					}
					a.Labels = existing
				}
			}
			if a.Clear {
				err = b.Delete(k, nil)
			} else {
				err = put(b, k, a.Labels)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// ClearAnnotations removes only the selected project's request labels.
func (s Store) ClearAnnotations(project string) error {
	if !action.ValidID(project) {
		return errors.New("invalid project")
	}
	return s.update(func(b *pebble.Batch) error {
		span := bounds("annotation", project)
		return b.DeleteRange(span.LowerBound, span.UpperBound, nil)
	})
}

// ScanClassifications joins labels and requests in one snapshot, including unlabelled requests.
func (s Store) ScanClassifications(project, source string, from, until time.Time, visit func(Classification) error) error {
	return s.scanTimeline(project, from, until, func(db *pebble.DB, e action.Event) error {
		if e.Type != action.User || source != "" && source != e.Source {
			return nil
		}
		var labels Labels
		if _, err := get(db, key("annotation", project, e.Source, e.Session, e.ID), &labels); err != nil {
			return err
		}
		return visit(Classification{EventRef{Source: e.Source, Session: e.Session, Turn: e.Turn, ID: e.ID}, e.Time, labels})
	})
}
