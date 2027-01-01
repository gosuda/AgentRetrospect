package insight

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/store"
)

type RuleRecurrence struct {
	Ref            string   `json:"ref"`
	Title          string   `json:"title"`
	AppliedAt      string   `json:"applied_at"`
	Watch          []string `json:"watch"`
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

// CheckRecurrence measures pre-rule (< AppliedAt) vs. post-rule (>= AppliedAt) user correction rates
// directly in-process against Store without spawning subprocesses.
func CheckRecurrence(db store.Store, projects []string, cards []Card) ([]RuleRecurrence, error) {
	epoch := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	out := []RuleRecurrence{}

	for _, c := range cards {
		if c.State != StateActive || len(c.Watch) == 0 || c.AppliedAt == "" {
			continue
		}
		appliedAt, err := time.Parse(time.RFC3339Nano, c.AppliedAt)
		if err != nil {
			return nil, fmt.Errorf("%s:%s#%s invalid applied_at: %w", c.Scope, c.Topic, c.ID, err)
		}
		appliedAt = appliedAt.UTC()

		targetProjects := selectCardProjects(c, projects)
		if len(targetProjects) == 0 {
			continue
		}

		cited := map[[4]string]bool{}
		for _, ev := range c.Evidence {
			cited[[4]string{ev.Project, ev.Source, ev.Session, ev.ID}] = true
		}
		for _, ce := range c.Counterexamples {
			cited[[4]string{ce.Project, ce.Source, ce.Session, ce.ID}] = true
		}

		preReqTotal, postReqTotal := 0, 0
		preHitSet := map[[4]string]bool{}
		postHitSet := map[[4]string]bool{}

		parsedWatches := make([]store.WordQuery, len(c.Watch))
		for i, wq := range c.Watch {
			pq, err := store.ParseWords(wq)
			if err != nil {
				return nil, fmt.Errorf("%s:%s#%s watch %q: %w", c.Scope, c.Topic, c.ID, wq, err)
			}
			parsedWatches[i] = pq
		}

		for _, proj := range targetProjects {
			rep, err := action.AnalyzeStream(func(visit func(action.Event) error) error {
				return db.ScanEvents(proj, time.Time{}, time.Time{}, visit)
			}, action.ReportOptions{
				Project:      proj,
				From:         appliedAt,
				CompareFrom:  epoch,
				CompareUntil: appliedAt,
			})
			if errors.Is(err, store.ErrNoEvents) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("project %s: %w", proj, err)
			}
			preReqs := 0
			if rep.Comparison != nil {
				preReqs = rep.Comparison.Requests
			}
			postReqs := rep.Current.Requests
			preReqTotal += preReqs
			postReqTotal += postReqs

			for _, pq := range parsedWatches {
				if preReqs > 0 {
					err := db.ScanWords(proj, time.Time{}, appliedAt, pq, false, func(e action.Event) error {
						if e.Type == action.User && pq.Index(e.Content) >= 0 {
							preHitSet[[4]string{proj, e.Source, e.Session, e.ID}] = true
						}
						return nil
					})
					if err != nil && !errors.Is(err, store.ErrNoEvents) {
						return nil, err
					}
				}
				if postReqs > 0 {
					err := db.ScanWords(proj, appliedAt, time.Time{}, pq, false, func(e action.Event) error {
						if e.Type == action.User && pq.Index(e.Content) >= 0 {
							k := [4]string{proj, e.Source, e.Session, e.ID}
							if !cited[k] {
								postHitSet[k] = true
							}
						}
						return nil
					})
					if err != nil && !errors.Is(err, store.ErrNoEvents) {
						return nil, err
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

		out = append(out, RuleRecurrence{
			Ref:            fmt.Sprintf("%s:%s#%s", c.Scope, c.Topic, c.ID),
			Title:          c.Title,
			AppliedAt:      c.AppliedAt,
			Watch:          c.Watch,
			Projects:       targetProjects,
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

func selectCardProjects(c Card, supplied []string) []string {
	var all []string
	for _, p := range supplied {
		p = strings.TrimSpace(p)
		if p != "" && !slices.Contains(all, p) {
			all = append(all, p)
		}
	}
	for _, ev := range c.Evidence {
		if ev.Project != "" && !slices.Contains(all, ev.Project) {
			all = append(all, ev.Project)
		}
	}
	if c.Scope != ScopeProject {
		return all
	}
	var matched []string
	for _, p := range all {
		if p == c.Topic || ProjectSlug(p) == c.Topic {
			matched = append(matched, p)
		}
	}
	return matched
}
