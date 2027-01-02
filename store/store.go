package store

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

var ErrDisabled = errors.New("source disabled; run retrospect enable SOURCE first")
var ErrNoEvents = errors.New("no matching events; see retrospect status")

// Policy is read once per snapshot, including within the atomic write batch.
type policy struct {
	Enabled     map[string]bool `json:"enabled"`
	Excluded    map[string]bool `json:"excluded"`
	DefaultUser string          `json:"default_user,omitempty"`
	InsightsDir string          `json:"insights_dir,omitempty"`
	SyncTargets []string        `json:"sync_targets,omitempty"`
}

func settings(r pebble.Reader) (policy, error) {
	p := policy{Enabled: map[string]bool{}, Excluded: map[string]bool{}}
	_, err := get(r, key("policy"), &p)
	return p, err
}

func (s Store) Configure(command, name string) error {
	return s.update(func(b *pebble.Batch) error {
		p, err := settings(b)
		if err != nil {
			return err
		}
		switch command {
		case "enable", "disable":
			if !action.ValidSource(name) {
				return errors.New("invalid source name")
			}
			if command == "enable" {
				p.Enabled[name] = true
			} else {
				delete(p.Enabled, name)
			}
		case "exclude", "include":
			if !action.ValidID(name) {
				return errors.New("invalid project ID")
			}
			if command == "exclude" {
				p.Excluded[name] = true
			} else {
				delete(p.Excluded, name)
			}
		default:
			return errors.New("unknown setting")
		}
		return put(b, key("policy"), p)
	})
}

// EnabledSources reads collection policy without enumerating stored sessions.
func (s Store) EnabledSources() ([]string, error) {
	var sources []string
	err := s.view(func(db *pebble.DB) error {
		p, err := settings(db)
		if err != nil {
			return err
		}
		sources = slices.Sorted(maps.Keys(p.Enabled))
		return nil
	})
	return sources, err
}

func (s Store) Enabled(source string) error {
	return s.view(func(db *pebble.DB) error {
		p, err := settings(db)
		if err != nil {
			return err
		}
		if !p.Enabled[source] {
			return ErrDisabled
		}
		return nil
	})
}

type Counts struct{ Added, Duplicate, Skipped int }

type record struct {
	Sequence int `json:"sequence"`
	action.Event
}

type Session struct {
	Project string `json:"project_id"`
	Source  string `json:"source"`
	ID      string `json:"session_id"`
	Events  int    `json:"events"`
}

// Import commits an entire input or nothing. Zero-count sessions are deletion
// markers: watching an unchanged source must not silently restore them.
func (s Store) Import(source, project string, items []action.Event) (Counts, error) {
	return s.importEvents(source, project, items, nil)
}

// ImportProjects restricts automatic collection to enrolled projects. A confirmed
// workspace mapping can change the destination after the caller filters events.
func (s Store) ImportProjects(source string, projects []string, items []action.Event) (Counts, error) {
	if len(projects) == 0 {
		return Counts{}, errors.New("empty project scope")
	}
	return s.importEvents(source, "", items, projects)
}

func (s Store) importEvents(source, project string, items []action.Event, projects []string) (Counts, error) {
	var counts Counts
	err := s.update(func(b *pebble.Batch) error {
		p, err := settings(b)
		if err != nil {
			return err
		}
		if !p.Enabled[source] {
			return ErrDisabled
		}
		var total int
		var session []byte
		var lastProject, lastID string
		flush := func() error {
			if session == nil {
				return nil
			}
			return put(b, session, total)
		}
		var index *indexWriter
		var indexProject string
		mappings := map[string]string{}
		for i, e := range items {
			if p.Excluded[project] || p.Excluded[e.Project] || p.Excluded[e.Workspace] {
				counts.Skipped++
				continue
			}
			target := project
			if target == "" && e.Workspace != "" {
				mapped, ok := mappings[e.Workspace]
				if !ok {
					var w Workspace
					if _, err := get(b, key("workspace", e.Workspace), &w); err != nil {
						return err
					}
					mapped = w.Project
					mappings[e.Workspace] = mapped
				}
				target = mapped
			}
			if p.Excluded[target] {
				counts.Skipped++
				continue
			}
			if err := e.Prepare(source, target); err != nil {
				return fmt.Errorf("item %d: %w", i+1, err)
			}
			if projects != nil && !slices.Contains(projects, e.Project) {
				counts.Skipped++
				continue
			}
			if e.Project != lastProject || e.Session != lastID {
				if err := flush(); err != nil {
					return err
				}
				lastProject, lastID = e.Project, e.Session
				session = nil
				total = 0
				k := key("session", e.Project, source, e.Session)
				found, err := get(b, k, &total)
				if err != nil {
					return err
				}
				if found && total == 0 {
					total = -1
				}
			}
			if total < 0 {
				counts.Skipped++
				continue
			}
			id := key("event", e.Project, source, e.Session, e.ID)
			var prev record
			found, err := get(b, id, &prev)
			if err != nil {
				return err
			}
			if found {
				// Timestamp-free Cursor snapshots have a new mtime after every append.
				if e.FileTime {
					e.Time = prev.Time
				}
				if !sameEvent(prev.Event, e) {
					return fmt.Errorf("item %d: event ID reused with different data", i+1)
				}
				counts.Duplicate++
				continue
			}
			if session == nil {
				session = key("session", e.Project, source, e.Session)
			}
			total++
			row := record{total, e}
			if err := b.Set(timelineKey(row), id, nil); err != nil {
				return err
			}
			if err := put(b, id, row); err != nil {
				return err
			}
			if e.Project != indexProject {
				if index != nil {
					if err := index.finish(b); err != nil {
						return err
					}
				}
				indexProject = e.Project
				index, err = openIndex(b, e.Project)
				if err != nil {
					return err
				}
			}
			if index != nil {
				if err := index.add(b, row, id); err != nil {
					return err
				}
			}
			counts.Added++
		}
		if index != nil {
			if err := index.finish(b); err != nil {
				return err
			}
		}
		return flush()
	})
	if err != nil {
		return Counts{}, err
	}
	return counts, nil
}

func sameEvent(a, b action.Event) bool {
	if a.Usage != nil && b.Usage != nil && *a.Usage == *b.Usage {
		a.Usage = b.Usage
	}
	if a.TimeOrigin == "" {
		b.TimeOrigin = ""
	}
	if a.IDOrigin == "" {
		b.IDOrigin = ""
	}
	a.FileTime, b.FileTime = false, false
	return a == b
}

func (s Store) Delete(project, source, session string) error {
	return s.update(func(b *pebble.Batch) error {
		k := key("session", project, source, session)
		var n int
		_, err := get(b, k, &n)
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("unknown session")
		}
		if err := scan(b, []string{"event", project, source, session}, func(_, v []byte) error {
			var row record
			if json.Unmarshal(v, &row) != nil {
				return errors.New("invalid stored event")
			}
			return b.Delete(timelineKey(row), nil)
		}); err != nil {
			return err
		}
		span := bounds("event", project, source, session)
		if err := b.DeleteRange(span.LowerBound, span.UpperBound, nil); err != nil {
			return err
		}
		span = bounds("observation", project, source, session)
		if err := b.DeleteRange(span.LowerBound, span.UpperBound, nil); err != nil {
			return err
		}
		// Drop derived postings with the session. Rebuild from remaining
		// sanitized events on the next indexed search, never from source files.
		search := bounds(searchVersion, project)
		if err := b.DeleteRange(search.LowerBound, search.UpperBound, nil); err != nil {
			return err
		}
		return put(b, k, 0)
	})
}

type Status struct {
	Path        string    `json:"database"`
	DefaultUser string    `json:"default_user,omitempty"`
	InsightsDir string    `json:"insights_dir,omitempty"`
	SyncTargets []string  `json:"sync_targets,omitempty"`
	Enabled     []string  `json:"enabled"`
	Excluded    []string  `json:"excluded"`
	Sessions    []Session `json:"sessions"`
}

func (s Store) DatabasePath() string { return s.path }

func (s Store) DefaultInsightsDir() string {
	return filepath.Join(filepath.Dir(s.path), "insights")
}

type InsightDefaults struct {
	User        string
	Dir         string
	SyncTargets []string
}

func (s Store) SetInsightDefaults(cfg InsightDefaults) error {
	if cfg.User != "" && !action.ValidSource(cfg.User) {
		return errors.New("invalid user handle")
	}
	if cfg.Dir != "" && !action.ValidID(cfg.Dir) {
		return errors.New("invalid insights directory")
	}
	for _, t := range cfg.SyncTargets {
		if !action.ValidID(t) {
			return errors.New("invalid sync target path")
		}
	}
	return s.update(func(b *pebble.Batch) error {
		p, err := settings(b)
		if err != nil {
			return err
		}
		if cfg.User != "" {
			p.DefaultUser = cfg.User
		}
		if cfg.Dir != "" {
			p.InsightsDir = cfg.Dir
		}
		if len(cfg.SyncTargets) > 0 {
			p.SyncTargets = slices.Clone(cfg.SyncTargets)
		}
		return put(b, key("policy"), p)
	})
}

func (s Store) GetInsightDefaults() (InsightDefaults, error) {
	var out InsightDefaults
	err := s.view(func(db *pebble.DB) error {
		p, err := settings(db)
		if err != nil {
			return err
		}
		out = InsightDefaults{
			User:        p.DefaultUser,
			Dir:         p.InsightsDir,
			SyncTargets: slices.Clone(p.SyncTargets),
		}
		return nil
	})
	return out, err
}

func (s Store) Status() (Status, error) {
	out := Status{Path: s.path, Enabled: []string{}, Excluded: []string{}, Sessions: []Session{}}
	err := s.view(func(db *pebble.DB) error {
		p, err := settings(db)
		if err != nil {
			return err
		}
		out.DefaultUser = p.DefaultUser
		out.InsightsDir = p.InsightsDir
		out.SyncTargets = slices.Clone(p.SyncTargets)
		out.Enabled = slices.AppendSeq(out.Enabled, maps.Keys(p.Enabled))
		out.Excluded = slices.AppendSeq(out.Excluded, maps.Keys(p.Excluded))
		slices.Sort(out.Enabled)
		slices.Sort(out.Excluded)
		return scan(db, []string{"session"}, func(k, v []byte) error {
			var parts []string
			var n int
			if json.Unmarshal(k, &parts) != nil || len(parts) != 4 || json.Unmarshal(v, &n) != nil {
				return errors.New("invalid session index")
			}
			if n > 0 {
				out.Sessions = append(out.Sessions, Session{parts[1], parts[2], parts[3], n})
			}
			return nil
		})
	})
	return out, err
}

func (s Store) Events(project string) ([]action.Event, error) {
	var events []action.Event
	err := s.ScanEvents(project, time.Time{}, time.Time{}, func(e action.Event) error { events = append(events, e); return nil })
	return events, err
}

func (s Store) SessionEvents(project, source, session, turn string) ([]action.Event, error) {
	rows, err := s.sessionRows(project, source, session, turn, time.Time{}, time.Time{})
	if err != nil {
		return nil, err
	}
	out := make([]action.Event, len(rows))
	for i := range rows {
		out[i] = rows[i].Event
	}
	return out, nil
}

// ScanSession reads only one session's events instead of walking the project timeline.
func (s Store) ScanSession(project, source, session string, from, until time.Time, visit func(action.Event) error) error {
	if !action.ValidID(project) {
		return errors.New("invalid project ID")
	}
	rows, err := s.sessionRows(project, source, session, "", from, until)
	if err != nil {
		return err
	}
	for i := range rows {
		if err := visit(rows[i].Event); err != nil {
			return err
		}
	}
	return nil
}

// A session outside the requested window is empty, not missing. Retain only
// matching rows and release the database lock before invoking the visitor.
func (s Store) sessionRows(project, source, session, turn string, from, until time.Time) ([]record, error) {
	var rows []record
	found := false
	err := s.view(func(db *pebble.DB) error {
		return scan(db, []string{"event", project, source, session}, func(_, v []byte) error {
			var row record
			if json.Unmarshal(v, &row) != nil {
				return errors.New("invalid stored event")
			}
			if turn != "" && row.Turn != turn {
				return nil
			}
			found = true
			if (!from.IsZero() && row.Time.Before(from)) || (!until.IsZero() && !row.Time.Before(until)) {
				return nil
			}
			rows = append(rows, row)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNoEvents
	}
	slices.SortFunc(rows, func(a, b record) int {
		return cmp.Or(a.Time.Compare(b.Time), cmp.Compare(a.Sequence, b.Sequence))
	})
	return rows, nil
}
