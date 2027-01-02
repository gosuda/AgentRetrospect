package insight

import (
	"fmt"
	"slices"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/store"
)

type RuleRecurrence struct {
	Ref            string   `json:"ref"`
	Title          string   `json:"title,omitempty"`
	AppliedAt      string   `json:"applied_at"`
	Watch          []string `json:"watch,omitempty"`
	Projects       []string `json:"projects"`
	PreRequests    int      `json:"pre_requests"`
	PreHits        int      `json:"pre_hits"`
	PreRate        float64  `json:"pre_rate"`
	PostRequests   int      `json:"post_requests"`
	PostHits       int      `json:"post_hits"`
	PostRate       float64  `json:"post_rate"`
	Verdict        string   `json:"verdict"` // insufficient_data, holding, improved, recurring
	Recommendation string   `json:"recommendation,omitempty"`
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
		if c.State != StateActive || len(c.Watch) == 0 || c.AppliedAt == "" {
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

	userEventsByProj := map[string][]action.Event{}
	if err := db.ScanProjectsEvents(neededProjects, from, until, func(proj string, e action.Event) error {
		if store.HumanRequest(e) {
			userEventsByProj[proj] = append(userEventsByProj[proj], e)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	for _, pl := range plans {
		c := pl.card
		appliedAt := pl.appliedAt
		targetProjects := pl.targets

		citedBySlug := map[[4]string]bool{}
		citedExact := map[[4]string]bool{}
		recordCite := func(ev Evidence) {
			citedExact[[4]string{ev.Project, ev.Source, ev.Session, ev.ID}] = true
			if ev.Project != "" {
				citedBySlug[[4]string{ProjectSlug(ev.Project), ev.Source, ev.Session, ev.ID}] = true
			}
		}
		for _, ev := range c.Evidence {
			recordCite(ev)
		}
		for _, ce := range c.Counterexamples {
			recordCite(ce)
		}
		isCited := func(proj string, e action.Event) bool {
			if citedExact[[4]string{proj, e.Source, e.Session, e.ID}] {
				return true
			}
			for _, sl := range slugMap[proj] {
				if citedBySlug[[4]string{sl, e.Source, e.Session, e.ID}] {
					return true
				}
			}
			return citedBySlug[[4]string{ProjectSlug(proj), e.Source, e.Session, e.ID}]
		}

		preReqTotal, postReqTotal := 0, 0
		preHitSet := map[[4]string]bool{}
		postHitSet := map[[4]string]bool{}

		var reportProjects []string
		for _, proj := range targetProjects {
			cp := canonOf[proj]
			if cp == "" {
				cp = CanonicalProject(proj)
			}
			if cp != "" && !slices.Contains(reportProjects, cp) {
				reportProjects = append(reportProjects, cp)
			}

			for _, e := range userEventsByProj[proj] {
				isPre := e.Time.Before(appliedAt)
				if isPre {
					preReqTotal++
				} else {
					postReqTotal++
				}
				if !isPre && isCited(proj, e) {
					continue
				}
				for _, pq := range pl.parsedWatches {
					if pq.Index(e.Content) >= 0 {
						k := [4]string{proj, e.Source, e.Session, e.ID}
						if isPre {
							preHitSet[k] = true
						} else {
							postHitSet[k] = true
						}
						break
					}
				}
			}
		}

		preHits := len(preHitSet)
		postHits := len(postHitSet)
		var preRate, postRate float64
		if preReqTotal > 0 {
			preRate = float64(preHits) / float64(preReqTotal)
		}
		if postReqTotal > 0 {
			postRate = float64(postHits) / float64(postReqTotal)
		}

		verdict := "holding"
		rec := ""
		switch {
		case postReqTotal == 0:
			verdict = "insufficient_data"
			rec = "no post-rule requests recorded yet; keep observing before judging"
		case postHits == 0:
			verdict = "holding"
		case preReqTotal > 0 && postRate < preRate:
			verdict = "improved"
			rec = "recurrence rate decreased but remains nonzero; sharpen Trigger/Rejected or mechanize into a lint/test"
		default:
			verdict = "recurring"
			rec = "prose rule did not stop recurrence; mechanize into an executable check and run 'retrospect insight mechanize'"
		}

		ref := fmt.Sprintf("%s:%s#%s", c.Scope, c.Topic, c.ID)
		out = append(out, RuleRecurrence{
			Ref:            ref,
			Title:          c.Title,
			AppliedAt:      c.AppliedAt,
			Watch:          c.Watch,
			Projects:       reportProjects,
			PreRequests:    preReqTotal,
			PreHits:        preHits,
			PreRate:        preRate,
			PostRequests:   postReqTotal,
			PostHits:       postHits,
			PostRate:       postRate,
			Verdict:        verdict,
			Recommendation: rec,
		})
	}
	return out, nil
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
