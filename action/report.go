package action

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"
)

type ReportOptions struct {
	Project                                string
	From, Until, CompareFrom, CompareUntil time.Time
	Format                                 string
	Min                                    int
}

type Report struct {
	Project    string    `json:"project_id"`
	Current    window    `json:"current"`
	Comparison *window   `json:"comparison,omitempty"`
	Min        int       `json:"min_occurrences"`
	Patterns   []Pattern `json:"patterns"`
	Note       string    `json:"note"`
}

type window struct {
	From  time.Time `json:"from,omitzero"`
	Until time.Time `json:"until,omitzero"`
	Usage usage     `json:"usage"`
}

func (w *window) contains(t time.Time) bool {
	return w != nil && (w.From.IsZero() || !t.Before(w.From)) && (w.Until.IsZero() || t.Before(w.Until))
}

type usage struct {
	Turns        int     `json:"turns"`
	Measured     *tokens `json:"measured"`
	Estimated    *tokens `json:"estimated"`
	UnknownTurns int     `json:"unknown_turns"`
}

type tokens struct {
	Tokens int64 `json:"tokens"`
	Turns  int   `json:"turns"`
}

type session struct{ source, id string }
type turnID struct {
	session
	turn string
}
type turn struct {
	first               *Event
	measured, estimated bool
}

// A turn may have several visible replies and several distinct usage increments.
// Bucket the whole turn at its first reply, or first usage record if it has no reply.
func (r *Report) countUsage(events []Event, turns map[turnID]*turn) error {
	for i := range events {
		e := &events[i]
		if e.Project != r.Project || e.Usage == nil {
			continue
		}
		t := turns[idOf(e)]
		for _, w := range []*window{&r.Current, r.Comparison} {
			if !w.contains(t.first.Time) {
				continue
			}
			var total **tokens
			var seen bool
			switch e.Usage.Kind {
			case "measured":
				total, seen = &w.Usage.Measured, t.measured
			case "estimated":
				total, seen = &w.Usage.Estimated, t.estimated
			default:
				return errors.New("invalid usage kind")
			}
			if *total == nil {
				*total = &tokens{}
			}
			if !seen {
				(*total).Turns++
			}
			n := e.Usage.Tokens
			if n < 0 || n > math.MaxInt64-(*total).Tokens {
				return errors.New("token total out of range")
			}
			(*total).Tokens += n
		}
		if e.Usage.Kind == "measured" {
			t.measured = true
		} else {
			t.estimated = true
		}
	}
	for _, t := range turns {
		for _, w := range []*window{&r.Current, r.Comparison} {
			if !w.contains(t.first.Time) {
				continue
			}
			w.Usage.Turns++
			if !t.measured && !t.estimated {
				w.Usage.UnknownTurns++
			}
		}
	}
	return nil
}

func idOf(e *Event) turnID { return turnID{session{e.Source, e.Session}, e.Turn} }

type Pattern struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Current    Frequency  `json:"current"`
	Comparison *Frequency `json:"comparison,omitempty"`
	Suggestion string     `json:"suggestion"`
	Evidence   []Evidence `json:"evidence"`
}

type Frequency struct {
	Count    int                       `json:"count"`
	Sources  map[string]int            `json:"sources"`
	Sessions map[string]map[string]int `json:"sessions"` // source -> session ID -> count
}

func newFrequency() Frequency {
	return Frequency{Sources: make(map[string]int), Sessions: make(map[string]map[string]int)}
}

func (f *Frequency) add(e *Event) {
	f.Count++
	f.Sources[e.Source]++
	if f.Sessions[e.Source] == nil {
		f.Sessions[e.Source] = make(map[string]int)
	}
	f.Sessions[e.Source][e.Session]++
}

type Evidence struct {
	Anchor  string    `json:"anchor"`
	Window  string    `json:"window"`
	Source  string    `json:"source"`
	Session string    `json:"session_id"`
	Turn    string    `json:"turn_id"`
	ID      string    `json:"event_id"`
	Time    time.Time `json:"timestamp"`
	Excerpt string    `json:"excerpt"`
}

func (r *Report) addPattern(g *group) {
	if len(g.hits) < r.Min {
		return
	}
	p := Pattern{Kind: g.kind, Current: newFrequency()}
	if r.Comparison != nil {
		f := newFrequency()
		p.Comparison = &f
	}
	for _, e := range g.hits {
		if e.in&inCurrent != 0 {
			p.Current.add(e.Event)
		}
		if e.in&inComparison != 0 {
			p.Comparison.add(e.Event)
		}
	}
	if p.Current.Count < r.Min && (p.Comparison == nil || p.Comparison.Count < r.Min) {
		return
	}
	// A review survives changing date ranges, counts, and example selection.
	p.ID = fmt.Sprintf("%x", sha256.Sum256([]byte(r.Project+"\x00"+g.kind+"\x00"+g.text)))
	p.Evidence = make([]Evidence, 0, len(g.hits))
	for _, e := range g.hits {
		label := "current"
		if e.in&inComparison != 0 {
			if e.in&inCurrent != 0 {
				label = "both"
			} else {
				label = "comparison"
			}
		}
		p.Evidence = append(p.Evidence, Evidence{Window: label, Source: e.Source, Session: e.Session, Turn: e.Turn, ID: e.ID, Time: e.Time.UTC(), Excerpt: excerpt(e.Content)})
	}
	p.Suggestion = suggestion(g.prompt, p.Evidence[0].Excerpt)
	r.Patterns = append(r.Patterns, p)
}

// Analyze expects deduplicated events in conversation order. Windows are half-open;
// a zero bound is open, and a nonzero CompareFrom enables comparison. A pattern
// qualifies if it reaches Min (default 2) in either window independently.
func Analyze(events []Event, opts ReportOptions) (Report, error) {
	if strings.TrimSpace(opts.Project) == "" {
		return Report{}, errors.New("report requires one project")
	}
	if opts.Min < 0 {
		return Report{}, errors.New("invalid minimum occurrence count")
	}
	if opts.Min == 0 {
		opts.Min = 2
	}
	if (!opts.From.IsZero() && !opts.Until.IsZero() && !opts.From.Before(opts.Until)) ||
		(!opts.CompareUntil.IsZero() && (opts.CompareFrom.IsZero() || !opts.CompareFrom.Before(opts.CompareUntil))) {
		return Report{}, errors.New("invalid report interval")
	}
	r := Report{
		Project: opts.Project, Min: opts.Min, Patterns: []Pattern{},
		Current: window{From: opts.From.UTC(), Until: opts.Until.UTC()},
		Note:    "Patterns are review candidates, not proof of waste. Retry counts include the initial attempt. A turn may have both measured and estimated increments; unknown means no usage was recorded.",
	}
	if !opts.CompareFrom.IsZero() {
		r.Comparison = &window{From: opts.CompareFrom.UTC(), Until: opts.CompareUntil.UTC()}
	}
	turns := make(map[turnID]*turn)
	d := newDetector()
	for i := range events {
		e := &events[i]
		if e.Project != opts.Project {
			continue
		}
		if e.Type == Assistant || e.Type == UsageOnly || e.Usage != nil {
			id := idOf(e)
			t := turns[id]
			if t == nil {
				turns[id] = &turn{first: e}
			} else if e.Type == Assistant && t.first.Type != Assistant {
				t.first = e
			}
		}
		var in windows
		if r.Current.contains(e.Time) {
			in |= inCurrent
		}
		if r.Comparison.contains(e.Time) {
			in |= inComparison
		}
		d.observe(e, in)
	}
	if err := r.countUsage(events, turns); err != nil {
		return Report{}, err
	}
	for _, g := range d.groups {
		r.addPattern(g)
	}
	slices.SortStableFunc(r.Patterns, func(a, b Pattern) int {
		if n := cmp.Compare(b.Current.Count, a.Current.Count); n != 0 || a.Comparison == nil {
			return n
		}
		return cmp.Compare(b.Comparison.Count, a.Comparison.Count)
	})
	for i, p := range r.Patterns {
		for j := range p.Evidence {
			p.Evidence[j].Anchor = fmt.Sprintf("evidence-%d-%d", i+1, j+1)
		}
	}
	return r, nil
}

// WriteReport renders an analysis as Markdown (the default) or JSON.
func WriteReport(w io.Writer, events []Event, opts ReportOptions) error {
	if opts.Format != "" && opts.Format != "markdown" && opts.Format != "json" {
		return errors.New("invalid report format")
	}
	r, err := Analyze(events, opts)
	if err != nil {
		return err
	}
	if opts.Format == "json" {
		return json.NewEncoder(w).Encode(r)
	}
	return r.markdown(w)
}
