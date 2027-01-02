package insight

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/store"
)

// Revision binds observations to a specific owner's approved instruction, not
// a mutable title, watch query, or evidence list. Applied-At is the vault's
// approval clock; only a local receipt establishes delivery to a host.
func (c Card) Revision() string {
	h := sha256.New()
	for _, s := range []string{c.User, c.Scope, c.Topic, c.ID, c.AppliedAt, c.Rule, c.Trigger, c.Rejected, c.Impact, c.Verify} {
		fmt.Fprintf(h, "%d:%s", len(s), s)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (c Card) Cites(project string, e action.Event) bool {
	for _, list := range [][]Evidence{c.Evidence, c.Counterexamples} {
		for _, x := range list {
			if (x.Project == project || x.Project == e.Project) && x.Source == e.Source && x.Session == e.Session && x.ID == e.ID {
				return true
			}
		}
	}
	return false
}

type FeedbackCounts struct {
	Corrections int      `json:"corrections"`
	Positive    int      `json:"positive"`
	Exceptions  int      `json:"exceptions"`
	Unrelated   int      `json:"unrelated"`
	Uncertain   int      `json:"uncertain"`
	Relevant    int      `json:"relevant"`
	Rate        *float64 `json:"rate"`
}

func (f *FeedbackCounts) add(other FeedbackCounts) {
	f.Corrections += other.Corrections
	f.Positive += other.Positive
	f.Exceptions += other.Exceptions
	f.Unrelated += other.Unrelated
	f.Uncertain += other.Uncertain
}

func (f FeedbackCounts) summary() string {
	if f.Rate == nil {
		return "no sample"
	}
	return fmt.Sprintf("%d/%d (%.1f%%)", f.Corrections, f.Relevant, *f.Rate*100)
}

func (f *FeedbackCounts) finish() {
	f.Relevant = f.Corrections + f.Positive
	if f.Relevant != 0 {
		rate := float64(f.Corrections) / float64(f.Relevant)
		f.Rate = &rate
	}
}

type Measurement struct {
	Before      FeedbackCounts `json:"before"`
	Confirmed   FeedbackCounts `json:"confirmed"`
	Estimated   FeedbackCounts `json:"estimated"`
	Candidates  int            `json:"watch_candidates"`
	Undelivered int            `json:"undelivered"`
	Verdict     string         `json:"verdict"`
}

func (m *Measurement) finish() {
	m.Before.finish()
	m.Confirmed.finish()
	m.Estimated.finish()
	switch {
	case m.Confirmed.Relevant == 0:
		m.Verdict = "insufficient_data"
	case m.Confirmed.Corrections == 0:
		m.Verdict = "holding"
	case m.Before.Rate != nil && *m.Confirmed.Rate < *m.Before.Rate:
		m.Verdict = "improved"
	default:
		m.Verdict = "recurring"
	}
}

type RuleRecurrence struct {
	Ref        string   `json:"ref"`
	Owner      string   `json:"owner"`
	Revision   string   `json:"revision"`
	Title      string   `json:"title,omitempty"`
	ApprovedAt string   `json:"approved_at"`
	Watch      []string `json:"watch,omitempty"`
	Projects   []string `json:"projects"`
	Measurement
}

// CheckRecurrence evaluates all three scopes. Unlike a prompt mount, a report
// can span multiple projects; project rules stay within the selected set.
func (v Vault) CheckRecurrence(db store.Store, projects, users []string, canonicalMap map[string]string) ([]RuleRecurrence, error) {
	local, slugs, canon, err := discoverStoreProjects(db, canonicalMap)
	if err != nil {
		return nil, err
	}
	selected := selectProjects(local, canon, projects)
	return v.checkRecurrence(db, users, selected, slugs, canon, time.Time{}, time.Time{})
}

// Resolve selectors once. A repository basename is not authorization for a
// different repository with the same name.
func selectProjects(local []string, canon map[string]string, selectors []string) []string {
	var selected []string
	for _, p := range local {
		if IsScratchProject(p) || canon[p] == "" || IsScratchProject(canon[p]) {
			continue
		}
		if len(selectors) == 0 || slices.Contains(selectors, p) || slices.Contains(selectors, canon[p]) {
			selected = append(selected, p)
		}
	}
	return selected
}

func (v Vault) checkRecurrence(db store.Store, users, selected []string, slugMap map[string][]string, canonOf map[string]string, from, until time.Time) ([]RuleRecurrence, error) {
	out := []RuleRecurrence{}
	if len(selected) == 0 {
		return out, nil
	}
	cards, err := v.List(ListFilter{Users: users, States: []string{StateActive, StateMechanized}})
	if err != nil {
		return nil, err
	}
	type activeCardPlan struct {
		card          Card
		appliedAt     time.Time
		targets       []string
		parsedWatches []store.WordQuery
	}
	var plans []activeCardPlan
	seen := make(map[[3]string]bool)
	var neededProjects []string
	for _, c := range cards {
		// Match mount precedence: a mechanized organization rule hides member copies.
		key := [3]string{c.Scope, c.Topic, c.ID}
		if seen[key] {
			continue
		}
		seen[key] = true
		if c.State != StateActive || c.AppliedAt == "" {
			continue
		}
		appliedAt, err := time.Parse(time.RFC3339Nano, c.AppliedAt)
		if err != nil {
			return nil, fmt.Errorf("%s:%s#%s invalid applied_at: %w", c.Scope, c.Topic, c.ID, err)
		}
		appliedAt = appliedAt.UTC()
		targets := selected
		if c.Scope == ScopeProject {
			targets = nil
			for _, p := range selected {
				if slices.Contains(slugMap[p], c.Topic) {
					targets = append(targets, p)
				}
			}
		}
		if len(targets) == 0 {
			continue
		}
		parsedWatches := make([]store.WordQuery, len(c.Watch))
		for i, wq := range c.Watch {
			pq, err := store.ParseWords(wq)
			if err != nil {
				return nil, fmt.Errorf("%s:%s#%s watch %q: %w", c.Scope, c.Topic, c.ID, wq, err)
			}
			parsedWatches[i] = pq
		}
		for _, p := range targets {
			if !slices.Contains(neededProjects, p) {
				neededProjects = append(neededProjects, p)
			}
		}
		plans = append(plans, activeCardPlan{
			card:          c,
			appliedAt:     appliedAt,
			targets:       targets,
			parsedWatches: parsedWatches,
		})
	}
	if len(plans) == 0 {
		return out, nil
	}

	logs, err := db.FeedbackForProjects(neededProjects)
	if err != nil {
		return nil, err
	}
	// Event order in Pebble is not chronological. Select one classification
	// per task (source/session/turn), preferring explicit evidence, then a
	// correction over a positive note on the same turn.
	type task struct{ project, source, session, turn string }
	type assessment struct {
		label                       string
		inferred, before, delivered bool
	}
	tasks := make([]map[task]assessment, len(plans))
	byProject := make(map[string][]int)
	for i, pl := range plans {
		c := pl.card
		r := RuleRecurrence{Ref: c.Scope + ":" + c.Topic + "#" + c.ID, Owner: c.User, Revision: c.Revision(), Title: c.Title, ApprovedAt: c.AppliedAt, Watch: c.Watch}
		for _, p := range pl.targets {
			byProject[p] = append(byProject[p], i)
			if !slices.Contains(r.Projects, canonOf[p]) {
				r.Projects = append(r.Projects, canonOf[p])
			}
		}
		out = append(out, r)
		tasks[i] = make(map[task]assessment)
	}
	if err := db.ScanProjectsEvents(neededProjects, from, until, func(p string, e action.Event) error {
		if !store.HumanRequest(e) {
			return nil
		}
		key := task{p, e.Source, e.Session, e.Turn}
		log := logs[p]
		for _, i := range byProject[p] {
			pl := &plans[i]
			if pl.card.Cites(canonOf[p], e) {
				continue
			}
			r := &out[i]
			o, labeled := log.Lookup(r.Revision, e)
			old, seen := tasks[i][key]
			if !labeled {
				if !seen && slices.ContainsFunc(pl.parsedWatches, func(w store.WordQuery) bool { return w.Index(e.Content) >= 0 }) {
					tasks[i][key] = assessment{}
				}
				continue
			}
			if old.label != "" && (old.inferred != o.Inferred && !old.inferred || old.inferred == o.Inferred && feedbackPriority(old.label) >= feedbackPriority(o.Label)) {
				continue
			}
			_, delivered := log.SyncedAt(e.Source, r.Revision, e.Time)
			tasks[i][key] = assessment{o.Label, o.Inferred, e.Time.Before(pl.appliedAt), delivered}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for i, group := range tasks {
		r := &out[i]
		for _, a := range group {
			var f *FeedbackCounts
			switch {
			case a.label == "":
				r.Candidates++
				continue
			case a.before && !a.inferred:
				f = &r.Before
			case !a.delivered || a.before:
				r.Undelivered++
				continue
			case a.inferred:
				f = &r.Estimated
			default:
				f = &r.Confirmed
			}
			switch a.label {
			case "confirmed_correction":
				f.Corrections++
			case "positive_confirmation":
				f.Positive++
			case "legitimate_exception":
				f.Exceptions++
			case "unrelated":
				f.Unrelated++
			case "uncertain":
				f.Uncertain++
			}
		}
		r.finish()
	}
	return out, nil
}

func feedbackPriority(label string) int {
	switch label {
	case "confirmed_correction":
		return 5
	case "positive_confirmation":
		return 4
	case "legitimate_exception":
		return 3
	case "unrelated":
		return 2
	default:
		return 1
	}
}

func discoverStoreProjects(db store.Store, overrides map[string]string) (projects []string, slugs map[string][]string, canon map[string]string, err error) {
	st, err := db.Status()
	if err != nil {
		return nil, nil, nil, err
	}
	workspaces, _ := db.Workspaces()
	slugs = map[string][]string{}
	canon = map[string]string{}
	addSlug := func(p, sl string) {
		if sl != "" && !slices.Contains(slugs[p], sl) {
			slugs[p] = append(slugs[p], sl)
		}
	}
	for _, sess := range st.Sessions {
		if sess.Project != "" && !slices.Contains(projects, sess.Project) {
			projects = append(projects, sess.Project)
		}
	}
	slices.Sort(projects)
	for _, p := range projects {
		cp := CanonicalProject(p)
		if ov, ok := overrides[p]; ok && ov != "" {
			cp = CanonicalProject(ov)
		}
		for _, w := range workspaces {
			if w.Path == p || w.Project == p {
				if !IsLocalPath(w.Project) && w.Project != "" {
					cp = CanonicalProject(w.Project)
				} else if w.Remote != "" {
					cp = CanonicalProject(w.Remote)
				}
				addSlug(p, ProjectSlug(w.Project))
				if w.Remote != "" {
					addSlug(p, ProjectSlug(w.Remote))
				}
			}
		}
		canon[p] = cp
		addSlug(p, ProjectSlug(p))
		addSlug(p, ProjectSlug(cp))
	}
	return projects, slugs, canon, nil
}
