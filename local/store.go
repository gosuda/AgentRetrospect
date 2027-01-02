// Package local implements a zero-DB local evidence and feedback store using
// append-only per-project JSONL streams and an atomically replaced state.json.
// Readers are completely lock-free; writers synchronize via an advisory lockfile.
package local

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
)

const stateSchemaVersion = 1

var (
	ErrSourceDisabled = errors.New("source disabled; bind or enable the source first")
	ErrNoEvents       = errors.New("no matching events")
)

type FileCursor struct {
	Size        int64 `json:"size"`
	ModUnixNano int64 `json:"mod_unix_nano"`
}

type AutoPolicy struct {
	Generation    string    `json:"generation"`
	Org           string    `json:"org"`
	User          string    `json:"user"`
	VaultDir      string    `json:"vault_dir"`
	Sources       []string  `json:"sources"`
	Traits        []string  `json:"traits,omitempty"`
	Workspaces    []string  `json:"workspaces"`
	Publish       bool      `json:"publish,omitempty"`
	Estimate      bool      `json:"estimate,omitempty"`
	Scheduled     bool      `json:"scheduled,omitempty"`
	EnabledByAuto []string  `json:"enabled_by_auto,omitempty"`
	RefreshedAt   time.Time `json:"refreshed_at,omitzero"`
	PublishedAt   time.Time `json:"published_at,omitzero"`
	PendingIdle   bool      `json:"pending_idle,omitempty"`
	DirtyPublish  bool      `json:"dirty_publish,omitempty"`
	FailedSteps   []string  `json:"failed_steps,omitempty"`
}

type State struct {
	SchemaVersion   int                         `json:"schema_version"`
	DefaultUser     string                      `json:"default_user,omitempty"`
	VaultDir        string                      `json:"vault_dir,omitempty"`
	EnabledSources  []string                    `json:"enabled_sources,omitempty"`
	Auto            *AutoPolicy                 `json:"auto,omitempty"`
	Bindings        []core.ProjectBinding       `json:"bindings,omitempty"`
	Cursors         map[string]FileCursor       `json:"cursors,omitempty"`
	DeletedSessions map[string]bool             `json:"deleted_sessions,omitempty"`
	Candidates      []core.Rule                 `json:"candidates,omitempty"`
	Deliveries      []core.DeliveryInterval     `json:"deliveries,omitempty"`
	Observations    map[string]core.Observation `json:"observations,omitempty"`
	LastObservedAt  time.Time                   `json:"last_observed_at,omitzero"`
}

type Store struct {
	root string
}

// Open validates a store root outside Git. Only writers create directories.
func Open(dir string) (Store, error) {
	if strings.TrimSpace(dir) == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return Store{}, err
		}
		dir = filepath.Join(base, "AgentRetrospect")
	}
	canon, err := core.CanonicalPath(dir)
	if err != nil {
		return Store{}, err
	}
	for p := canon; ; p = filepath.Dir(p) {
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			return Store{}, errors.New("choose a RETROSPECT_HOME outside Git working trees")
		} else if !os.IsNotExist(err) {
			return Store{}, err
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	return Store{root: canon}, nil
}

func (s Store) Root() string            { return s.root }
func (s Store) DefaultVaultDir() string { return filepath.Join(s.root, "vault") }
func (s Store) ReviewsDir() string      { return filepath.Join(s.root, "reviews") }
func (s Store) GitCacheDir() string     { return filepath.Join(s.root, "suda-cache.git") }
func (s Store) statePath() string       { return filepath.Join(s.root, "state.json") }
func (s Store) lockPath() string        { return filepath.Join(s.root, "state.lock") }
func (s Store) projectsDir() string     { return filepath.Join(s.root, "projects") }

func projectFileKey(projectID string) string {
	sum := sha256.Sum256([]byte(projectID))
	return hex.EncodeToString(sum[:16])
}

func (s Store) projectEventsPath(projectID string) string {
	return filepath.Join(s.projectsDir(), projectFileKey(projectID)+".jsonl")
}

func tupleKey(parts ...string) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteByte('|')
		}
		fmt.Fprintf(&b, "%d:%s", len(p), p)
	}
	return b.String()
}

func sessionKey(project, source, session string) string {
	return tupleKey(project, source, session)
}

func observationKey(project, source, session, eventID, revision string) string {
	return tupleKey(project, source, session, eventID, revision)
}

func CursorKey(scope, source, canonicalFilePath string) string {
	return tupleKey(scope, source, core.PathKey(canonicalFilePath))
}

func emptyState() State {
	return State{
		SchemaVersion:   stateSchemaVersion,
		Cursors:         map[string]FileCursor{},
		DeletedSessions: map[string]bool{},
		Observations:    map[string]core.Observation{},
	}
}

// ReadState reads state.json without acquiring any lock.
func (s Store) ReadState() (State, error) {
	raw, err := os.ReadFile(s.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return emptyState(), nil
	}
	if err != nil {
		return State{}, err
	}
	st := emptyState()
	if err := json.Unmarshal(raw, &st); err != nil {
		return State{}, fmt.Errorf("corrupt state.json: %w", err)
	}
	if st.SchemaVersion == 0 {
		st.SchemaVersion = stateSchemaVersion
	}
	if st.SchemaVersion != stateSchemaVersion {
		return State{}, fmt.Errorf("unsupported local state schema %d", st.SchemaVersion)
	}
	if st.Cursors == nil {
		st.Cursors = map[string]FileCursor{}
	}
	if st.DeletedSessions == nil {
		st.DeletedSessions = map[string]bool{}
	}
	if st.Observations == nil {
		st.Observations = map[string]core.Observation{}
	}
	return st, nil
}

// UpdateState serializes writers via state.lock and replaces state.json atomically.
func (s Store) UpdateState(fn func(*State) error) error {
	return core.WithFileLock(s.lockPath(), 5*time.Second, func() error {
		st, err := s.ReadState()
		if err != nil {
			return err
		}
		if err := fn(&st); err != nil {
			return err
		}
		st.SchemaVersion = stateSchemaVersion
		raw, err := json.MarshalIndent(st, "", "  ")
		if err != nil {
			return err
		}
		raw = append(raw, '\n')
		return core.WriteAtomic(s.statePath(), raw, 0600)
	})
}

func (s Store) SetDefaults(user, vaultDir string) error {
	if user != "" && !core.ValidSlug(user) {
		return errors.New("invalid user handle slug")
	}
	var canonDir string
	if strings.TrimSpace(vaultDir) != "" {
		var err error
		canonDir, err = core.CanonicalPath(vaultDir)
		if err != nil {
			return err
		}
		if core.SameOrWithinPath(s.root, canonDir) && canonDir != s.DefaultVaultDir() && core.SameOrWithinPath(s.projectsDir(), canonDir) {
			return errors.New("vault directory overlaps local event storage")
		}
	}
	return s.UpdateState(func(st *State) error {
		if user != "" {
			st.DefaultUser = user
		}
		if canonDir != "" {
			st.VaultDir = canonDir
		}
		return nil
	})
}

func (st *State) changeSources(enable, disable []string) error {
	for _, names := range [][]string{enable, disable} {
		for _, src := range names {
			if !core.ValidSource(src) {
				return fmt.Errorf("invalid source %q", src)
			}
		}
	}
	for _, src := range enable {
		if !slices.Contains(st.EnabledSources, src) {
			st.EnabledSources = append(st.EnabledSources, src)
		}
	}
	st.EnabledSources = slices.DeleteFunc(st.EnabledSources, func(src string) bool {
		return slices.Contains(disable, src)
	})
	slices.Sort(st.EnabledSources)
	return nil
}

func (s Store) SetSources(enable, disable []string) error {
	return s.UpdateState(func(st *State) error {
		if err := st.changeSources(enable, disable); err != nil {
			return err
		}
		// An explicit choice takes ownership back from automation.
		if st.Auto != nil {
			st.Auto.EnabledByAuto = slices.DeleteFunc(st.Auto.EnabledByAuto, func(src string) bool {
				return slices.Contains(enable, src) || slices.Contains(disable, src)
			})
		}
		return nil
	})
}

// SetAutomation replaces the enrollment and its source grants in one state write.
// A nil policy revokes only the sources granted by the previous enrollment.
func (s Store) SetAutomation(policy *AutoPolicy) error {
	return s.UpdateState(func(st *State) error {
		if st.Auto != nil {
			if err := st.changeSources(nil, st.Auto.EnabledByAuto); err != nil {
				return err
			}
		}
		st.Auto = nil
		if policy == nil {
			return nil
		}
		next := *policy
		next.Generation = rand.Text()
		next.EnabledByAuto = nil
		for _, src := range next.Sources {
			if !slices.Contains(st.EnabledSources, src) {
				next.EnabledByAuto = append(next.EnabledByAuto, src)
			}
		}
		if err := st.changeSources(next.EnabledByAuto, nil); err != nil {
			return err
		}
		st.Auto = &next
		if st.DefaultUser == "" {
			st.DefaultUser = next.User
		}
		if st.VaultDir == "" {
			st.VaultDir = next.VaultDir
		}
		return nil
	})
}

// FinishAutoTick commits progress, never a stale copy of the user's policy.
func (s Store) FinishAutoTick(tick AutoPolicy) error {
	return s.UpdateState(func(st *State) error {
		current := st.Auto
		if current == nil || current.Generation != tick.Generation {
			return errors.New("automation was disabled or reconfigured during tick")
		}
		current.RefreshedAt = tick.RefreshedAt
		current.PublishedAt = tick.PublishedAt
		current.PendingIdle = tick.PendingIdle
		current.DirtyPublish = tick.DirtyPublish
		current.FailedSteps = tick.FailedSteps
		return nil
	})
}

func (s Store) UpsertBinding(b core.ProjectBinding) (core.ProjectBinding, error) {
	canon, err := core.CanonicalPath(b.Path)
	if err != nil {
		return core.ProjectBinding{}, err
	}
	b.Path = canon
	b.Project = core.CanonicalProjectID(b.Project)
	if !core.ValidID(b.Project) || core.IsLocalPath(b.Project) {
		return core.ProjectBinding{}, errors.New("binding requires a portable non-path project_id")
	}
	if b.Remote != "" {
		b.Remote = core.CanonicalProjectID(b.Remote)
	}
	cleanTraits := make([]string, 0, len(b.Traits))
	for _, tr := range b.Traits {
		if !core.ValidSlug(tr) {
			return core.ProjectBinding{}, fmt.Errorf("invalid trait slug %q", tr)
		}
		if !slices.Contains(cleanTraits, tr) {
			cleanTraits = append(cleanTraits, tr)
		}
	}
	slices.Sort(cleanTraits)
	b.Traits = cleanTraits

	err = s.UpdateState(func(st *State) error {
		key := core.PathKey(b.Path)
		for i := range st.Bindings {
			if core.PathKey(st.Bindings[i].Path) == key {
				st.Bindings[i] = b
				return nil
			}
		}
		st.Bindings = append(st.Bindings, b)
		slices.SortFunc(st.Bindings, func(a, c core.ProjectBinding) int {
			return strings.Compare(core.PathKey(a.Path), core.PathKey(c.Path))
		})
		return nil
	})
	return b, err
}

// ResolveBinding returns the longest-prefix ProjectBinding covering rawPath.
func ResolveBinding(bindings []core.ProjectBinding, rawPath string) (core.ProjectBinding, bool) {
	canon, err := core.CanonicalPath(rawPath)
	if err != nil {
		return core.ProjectBinding{}, false
	}
	var best core.ProjectBinding
	found := false
	for _, b := range bindings {
		if core.SameOrWithinPath(b.Path, canon) {
			if !found || len(b.Path) > len(best.Path) {
				best = b
				found = true
			}
		}
	}
	return best, found
}

// StageCandidate stores an unapproved rule candidate locally without touching Git.
func (s Store) StageCandidate(r core.Rule) error {
	return s.StageCandidates([]core.Rule{r})
}

// StageCandidates validates and merges an entire batch of unapproved rule
// candidates atomically, rejecting invalid reference unions without partial writes.
func (s Store) StageCandidates(batch []core.Rule) error {
	if len(batch) == 0 {
		return errors.New("supply at least one candidate rule")
	}
	now := time.Now().UTC()
	normalized := make([]core.Rule, len(batch))
	for i := range batch {
		norm, err := batch[i].Normalize(batch[i].Owner, core.StateCandidate, now)
		if err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
		normalized[i] = norm
	}
	return s.UpdateState(func(st *State) error {
		next := slices.Clone(st.Candidates)
		for _, norm := range normalized {
			mergedExisting := false
			for i := range next {
				c := next[i]
				if c.Owner == norm.Owner && c.Scope == norm.Scope && c.Topic == norm.Topic && c.ID == norm.ID {
					if err := norm.InheritReferences(c); err != nil {
						return fmt.Errorf("%s: %w", norm.Ref(), err)
					}
					next[i] = norm
					mergedExisting = true
					break
				}
			}
			if !mergedExisting {
				next = append(next, norm)
			}
		}
		st.Candidates = next
		return nil
	})
}

// TakeCandidates removes matching staged candidates (or all when acceptAll is true)
// for owner, separating accepted from dropped items.
func (s Store) TakeCandidates(owner string, acceptAll bool, accept, drop []string, dryRun bool) (accepted []core.Rule, dropped []string, remaining []core.Rule, err error) {
	if !core.ValidSlug(owner) {
		return nil, nil, nil, errors.New("supply a valid owner slug")
	}
	if acceptAll && (len(accept) > 0 || len(drop) > 0) {
		return nil, nil, nil, errors.New("use --all alone or specify explicit accept/drop selectors")
	}
	for _, a := range accept {
		if slices.Contains(drop, a) {
			return nil, nil, nil, fmt.Errorf("selector %q appears in both accept and drop", a)
		}
	}
	run := func(st *State) error {
		accepted, dropped, remaining = nil, nil, nil
		matched := map[string]bool{}
		var nextAll []core.Rule
		for _, c := range st.Candidates {
			if c.Owner != owner {
				nextAll = append(nextAll, c)
				continue
			}
			ref := c.Ref()
			if acceptAll {
				accepted = append(accepted, c)
				continue
			}
			if sel, ok := matchRuleSelector(c, ref, accept); ok {
				matched[sel] = true
				accepted = append(accepted, c)
				continue
			}
			if sel, ok := matchRuleSelector(c, ref, drop); ok {
				matched[sel] = true
				dropped = append(dropped, ref)
				continue
			}
			remaining = append(remaining, c)
			nextAll = append(nextAll, c)
		}
		for _, sel := range append(slices.Clone(accept), drop...) {
			if !matched[sel] {
				return fmt.Errorf("staged candidate %q not found for owner %s", sel, owner)
			}
		}
		if !dryRun {
			st.Candidates = nextAll
		}
		return nil
	}
	if dryRun {
		st, readErr := s.ReadState()
		if readErr != nil {
			return nil, nil, nil, readErr
		}
		err = run(&st)
		return accepted, dropped, remaining, err
	}
	err = s.UpdateState(run)
	return accepted, dropped, remaining, err
}

func matchRuleSelector(r core.Rule, ref string, selectors []string) (string, bool) {
	for _, s := range selectors {
		if s == ref || s == r.ID {
			return s, true
		}
	}
	return "", false
}

// ReplaceDeliveries updates active delivery intervals [Start, End) for one
// (surface, target, project, source) tuple.
func (s Store) ReplaceDeliveries(surface, target, project, source string, revisions []string, at time.Time) error {
	at = at.UTC()
	if !core.ValidID(surface) || !core.ValidID(target) || !core.ValidID(project) || !core.ValidSource(source) || at.IsZero() || at.After(time.Now().Add(time.Minute)) {
		return errors.New("invalid delivery surface, target, project, source, or timestamp")
	}
	wanted := make(map[string]bool, len(revisions))
	for _, rev := range revisions {
		if !core.ValidID(rev) {
			return errors.New("invalid delivery rule revision")
		}
		wanted[rev] = true
	}
	return s.UpdateState(func(st *State) error {
		stillOpen := make(map[string]bool)
		for i := range st.Deliveries {
			d := &st.Deliveries[i]
			if d.Surface != surface || d.Target != target || d.Project != project || d.Source != source {
				continue
			}
			if at.Before(d.Start) || (!d.End.IsZero() && at.Before(d.End)) {
				return errors.New("delivery timestamp predates existing delivery history")
			}
			if d.End.IsZero() {
				if wanted[d.Revision] {
					stillOpen[d.Revision] = true
				} else {
					d.End = at
				}
			}
		}
		for _, rev := range revisions {
			if wanted[rev] && !stillOpen[rev] {
				st.Deliveries = append(st.Deliveries, core.DeliveryInterval{
					Surface:  surface,
					Target:   target,
					Project:  project,
					Source:   source,
					Revision: rev,
					Start:    at,
				})
				stillOpen[rev] = true
			}
		}
		return nil
	})
}

// DeliveredAt returns the earliest active delivery start covering eventTime across
// project-specific and global ("*") deliveries for (source, revision).
func DeliveredAt(deliveries []core.DeliveryInterval, project, source, revision string, eventTime time.Time) (time.Time, bool) {
	var earliest time.Time
	for _, d := range deliveries {
		if d.Source != source || d.Revision != revision || (d.Project != project && d.Project != "*") {
			continue
		}
		if !d.Covers(eventTime) {
			continue
		}
		if earliest.IsZero() || d.Start.Before(earliest) {
			earliest = d.Start
		}
	}
	return earliest, !earliest.IsZero()
}

// RecordObservation validates the cited human request event on disk and enforces
// Confirmed > Estimated monotonicity.
func (s Store) RecordObservation(o core.Observation) error {
	o.ObservedAt = o.ObservedAt.UTC()
	if !core.ValidOutcome(o.Outcome) || !core.ValidProvenance(o.Provenance) || !core.ValidID(o.Revision) || o.ObservedAt.IsZero() || o.ObservedAt.After(time.Now().Add(time.Minute)) {
		return errors.New("invalid observation outcome, provenance, revision, or timestamp")
	}
	if o.Project == "*" || !core.ValidID(o.Project) || !core.ValidSource(o.Source) || !core.ValidID(o.Session) || !core.ValidID(o.Turn) || !core.ValidID(o.EventID) {
		return errors.New("invalid observation event reference")
	}
	return core.WithFileLock(s.lockPath(), 5*time.Second, func() error {
		st, err := s.ReadState()
		if err != nil {
			return err
		}
		rows, err := s.readProjectRows(o.Project)
		if err != nil {
			return err
		}
		var matched *StoredEvent
		for i := range rows {
			r := &rows[i]
			if r.Source == o.Source && r.Session == o.Session && r.ID == o.EventID {
				matched = r
				break
			}
		}
		if matched == nil || matched.Turn != o.Turn || matched.Origin != core.OriginHuman {
			return errors.New("observation must reference a stored human request event")
		}
		if matched.Time.After(o.ObservedAt) {
			return errors.New("observation timestamp predates its event")
		}
		k := observationKey(o.Project, o.Source, o.Session, o.EventID, o.Revision)
		prev, exists := st.Observations[k]
		if exists {
			if prev == o || (prev.Provenance == core.ProvConfirmed && o.Provenance == core.ProvEstimated) {
				return nil
			}
			if prev.Provenance == o.Provenance && o.ObservedAt.Before(prev.ObservedAt) {
				return errors.New("observation predates previous observation")
			}
		}
		st.Observations[k] = o
		st.LastObservedAt = time.Now().UTC()
		raw, err := json.MarshalIndent(st, "", "  ")
		if err != nil {
			return err
		}
		return core.WriteAtomic(s.statePath(), append(raw, '\n'), 0600)
	})
}

func LookupObservation(observations map[string]core.Observation, revision string, e core.Event) (core.Observation, bool) {
	o, ok := observations[observationKey(e.Project, e.Source, e.Session, e.ID, revision)]
	return o, ok
}
