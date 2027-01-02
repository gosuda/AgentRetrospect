package store

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

// Delivery records a successful sync, not whether a host used the rule.
// Only a personal home target may use project "*". Sources are always exact.
type Delivery struct {
	Project  string    `json:"project_id"`
	Source   string    `json:"source"`
	Rule     string    `json:"rule"`
	Target   string    `json:"target"`
	SyncedAt time.Time `json:"synced_at"`
}

// Observation references a human request without copying its content.
type Observation struct {
	Project    string    `json:"project_id"`
	Source     string    `json:"source"`
	Session    string    `json:"session_id"`
	Turn       string    `json:"turn_id"`
	ID         string    `json:"event_id"`
	Rule       string    `json:"rule"`
	Label      string    `json:"label"`
	ObservedAt time.Time `json:"observed_at"`
	Inferred   bool      `json:"inferred"`
}

func ValidFeedback(label string) bool {
	switch label {
	case "confirmed_correction", "positive_confirmation", "legitimate_exception", "unrelated", "uncertain":
		return true
	}
	return false
}

// Keep the current set separate so resync never has to scan or rewrite history.
// Even an empty set keeps a high-water mark against out-of-order writes.
type deliverySet struct {
	UpdatedAt time.Time            `json:"updated_at"`
	Active    map[string]time.Time `json:"active"`
}

type deliveryPeriod struct {
	Delivery
	Until time.Time `json:"until,omitzero"`
}

// ReplaceDeliveries updates just one target/project/source. Periods are
// [synced_at, until); reinstalling after a withdrawal starts a new period.
func (s Store) ReplaceDeliveries(target, project, source string, rules []string, at time.Time) error {
	at = at.UTC()
	if !action.ValidID(target) || !action.ValidID(project) || !action.ValidSource(source) || at.IsZero() || at.After(time.Now()) {
		return errors.New("invalid delivery target, project, source or sync time")
	}
	next := deliverySet{UpdatedAt: at, Active: make(map[string]time.Time, len(rules))}
	for _, rule := range rules {
		if !action.ValidID(rule) {
			return errors.New("invalid delivery rule ID")
		}
		next.Active[rule] = at
	}
	return s.update(func(b *pebble.Batch) error {
		k := key("delivery_set", project, source, target)
		var prev deliverySet
		if _, err := get(b, k, &prev); err != nil {
			return err
		}
		if at.Before(prev.UpdatedAt) {
			return errors.New("sync predates the previous delivery set")
		}
		writePeriod := func(rule string, start, end time.Time) error {
			p := deliveryPeriod{Delivery{project, source, rule, target, start}, end}
			return put(b, key("delivery", project, source, target, rule, stamp(start)), p)
		}
		for rule, start := range prev.Active {
			if _, kept := next.Active[rule]; kept {
				next.Active[rule] = start
			} else if err := writePeriod(rule, start, at); err != nil {
				return err
			}
		}
		for rule := range next.Active {
			if _, kept := prev.Active[rule]; !kept {
				if err := writePeriod(rule, at, time.Time{}); err != nil {
					return err
				}
			}
		}
		return put(b, k, next)
	})
}

// Observe resolves the citation in the same batch as the upsert. Explicit
// judgments supersede estimates regardless of when either was submitted.
func (s Store) Observe(o Observation) error {
	o.ObservedAt = o.ObservedAt.UTC()
	if !ValidFeedback(o.Label) || !action.ValidID(o.Rule) || o.ObservedAt.IsZero() || o.ObservedAt.After(time.Now()) {
		return errors.New("invalid feedback label, rule ID or observation time")
	}
	if o.Project == "*" || !action.ValidID(o.Project) || !action.ValidSource(o.Source) || !action.ValidID(o.Session) || !action.ValidID(o.Turn) || !action.ValidID(o.ID) {
		return errors.New("invalid feedback event reference")
	}
	return s.update(func(b *pebble.Batch) error {
		var row record
		found, err := get(b, key("event", o.Project, o.Source, o.Session, o.ID), &row)
		if err != nil {
			return err
		}
		if !found || row.Turn != o.Turn || !HumanRequest(row.Event) {
			return errors.New("feedback must reference a visible human request")
		}
		if row.Time.After(o.ObservedAt) {
			return errors.New("feedback predates its event")
		}
		k := key("observation", o.Project, o.Source, o.Session, o.Turn, o.ID, o.Rule)
		var prev Observation
		found, err = get(b, k, &prev)
		if err != nil {
			return err
		}
		if found && (prev == o || !prev.Inferred && o.Inferred) {
			return nil
		}
		if found && prev.Inferred == o.Inferred && o.ObservedAt.Before(prev.ObservedAt) {
			return errors.New("feedback predates the previous observation")
		}
		if err := put(b, k, o); err != nil {
			return err
		}
		return put(b, key("latest_observation"), time.Now().UTC())
	})
}

// LatestObservation returns the last local write time, not the date of the
// cited event or supplied judgment. Ignored estimates do not trigger reports.
func (s Store) LatestObservation() (time.Time, error) {
	var at time.Time
	err := s.view(func(db *pebble.DB) error {
		_, err := get(db, key("latest_observation"), &at)
		return err
	})
	return at, err
}

type deliveryKey struct{ source, rule string }
type coverage struct{ start, end time.Time }
type deliveryIndex map[deliveryKey][]coverage
type observationKey struct{ project, source, session, turn, id, rule string }

// FeedbackLog is an immutable project snapshot. Home deployments can be shared
// across projects; observations always belong to one exact project and event.
type FeedbackLog struct {
	local, home  deliveryIndex
	observations map[observationKey]Observation
}

func readDeliveries(db pebble.Reader, project string) (deliveryIndex, error) {
	var index deliveryIndex
	err := scan(db, []string{"delivery", project}, func(_, v []byte) error {
		var p deliveryPeriod
		if json.Unmarshal(v, &p) != nil {
			return errors.New("invalid stored rule delivery")
		}
		if index == nil {
			index = make(deliveryIndex)
		}
		k := deliveryKey{p.Source, p.Rule}
		index[k] = append(index[k], coverage{p.SyncedAt, p.Until})
		return nil
	})
	return index, err
}

func (s Store) Feedback(project string) (FeedbackLog, error) {
	logs, err := s.FeedbackForProjects([]string{project})
	return logs[project], err
}

// FeedbackForProjects reads all selected projects and the personal deployment
// history in one snapshot. A project need not have any imported events yet.
func (s Store) FeedbackForProjects(projects []string) (map[string]FeedbackLog, error) {
	logs := make(map[string]FeedbackLog, len(projects))
	if len(projects) == 0 {
		return logs, nil
	}
	err := s.view(func(db *pebble.DB) error {
		home, err := readDeliveries(db, "*")
		if err != nil {
			return err
		}
		for _, project := range projects {
			if !action.ValidID(project) {
				return errors.New("invalid feedback project ID")
			}
			if _, ok := logs[project]; ok {
				continue
			}
			log := FeedbackLog{home: home}
			if project != "*" {
				log.local, err = readDeliveries(db, project)
				if err != nil {
					return err
				}
			}
			err = scan(db, []string{"observation", project}, func(_, v []byte) error {
				var o Observation
				if json.Unmarshal(v, &o) != nil {
					return errors.New("invalid stored feedback observation")
				}
				if log.observations == nil {
					log.observations = make(map[observationKey]Observation)
				}
				log.observations[observationKey{o.Project, o.Source, o.Session, o.Turn, o.ID, o.Rule}] = o
				return nil
			})
			if err != nil {
				return err
			}
			logs[project] = log
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return logs, nil
}

// SyncedAt returns the earliest start among deployments covering eventTime.
func (log FeedbackLog) SyncedAt(source, rule string, eventTime time.Time) (time.Time, bool) {
	var earliest time.Time
	k := deliveryKey{source, rule}
	for _, index := range [...]deliveryIndex{log.local, log.home} {
		for _, p := range index[k] {
			if eventTime.Before(p.start) || !p.end.IsZero() && !eventTime.Before(p.end) {
				continue
			}
			if earliest.IsZero() || p.start.Before(earliest) {
				earliest = p.start
			}
		}
	}
	return earliest, !earliest.IsZero()
}

func (log FeedbackLog) Lookup(rule string, e action.Event) (Observation, bool) {
	o, ok := log.observations[observationKey{e.Project, e.Source, e.Session, e.Turn, e.ID, rule}]
	return o, ok
}
