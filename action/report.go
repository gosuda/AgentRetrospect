package action

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"time"
)

type ReportOptions struct {
	Project                                string
	Source                                 string
	From, Until, CompareFrom, CompareUntil time.Time
	Format                                 string
}

type Report struct {
	Project    string  `json:"project_id"`
	Source     string  `json:"source,omitempty"`
	Current    window  `json:"current"`
	Comparison *window `json:"comparison,omitempty"`
	Note       string  `json:"note"`
}

type SourceSummary struct {
	Sessions int   `json:"sessions"`
	Requests int   `json:"requests"`
	Replies  int   `json:"replies"`
	Usage    usage `json:"usage"`
}

type window struct {
	From        time.Time                `json:"from,omitzero"`
	Until       time.Time                `json:"until,omitzero"`
	Requests    int                      `json:"requests"`
	Replies     int                      `json:"replies"`
	Sessions    int                      `json:"sessions"`
	TimeOrigins map[string]int           `json:"time_origins"`
	Usage       usage                    `json:"usage"`
	Sources     map[string]SourceSummary `json:"sources,omitempty"`
	Models      map[string]usage         `json:"models,omitempty"`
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
	first               time.Time
	replied             bool
	model               string
	usageOrigins        map[string]int
	measured, estimated *tokens
	invalid             error
}

func (t *turn) observe(e Event) {
	if t.first.IsZero() || (!t.replied && e.Type == Assistant) {
		t.first = e.Time
	}
	if e.Model != "" && (t.model == "" || (!t.replied && e.Type == Assistant)) {
		t.model = e.Model
	}
	t.replied = t.replied || e.Type == Assistant
	if e.Type == UsageOnly {
		if t.usageOrigins == nil {
			t.usageOrigins = map[string]int{}
		}
		t.usageOrigins[e.Clock()]++
	}
	if e.Usage == nil {
		return
	}
	var bucket **tokens
	switch e.Usage.Kind {
	case "measured":
		bucket = &t.measured
	case "estimated":
		bucket = &t.estimated
	default:
		t.invalid = errors.New("invalid usage kind")
		return
	}
	if *bucket == nil {
		*bucket = &tokens{Turns: 1}
	}
	if err := (*bucket).add(e.Usage.Tokens); err != nil {
		t.invalid = err
	}
}
func (t *tokens) add(n int64) error {
	if n < 0 || n > math.MaxInt64-t.Tokens {
		return errors.New("token total out of range")
	}
	t.Tokens += n
	return nil
}
func mergeTokens(dst **tokens, src *tokens) error {
	if src == nil {
		return nil
	}
	if *dst == nil {
		*dst = &tokens{}
	}
	(*dst).Turns++
	return (*dst).add(src.Tokens)
}

func addTurnUsage(dst *usage, t *turn) error {
	dst.Turns++
	if t.measured == nil && t.estimated == nil {
		dst.UnknownTurns++
	}
	if err := mergeTokens(&dst.Measured, t.measured); err != nil {
		return err
	}
	return mergeTokens(&dst.Estimated, t.estimated)
}

type windowState struct {
	sessions       map[session]bool
	sourceSessions map[string]map[string]bool
}

func newWindowState() *windowState {
	return &windowState{
		sessions:       map[session]bool{},
		sourceSessions: map[string]map[string]bool{},
	}
}

func (w *window) recordSession(s session, state *windowState) SourceSummary {
	state.sessions[s] = true
	w.Sessions = len(state.sessions)
	if state.sourceSessions[s.source] == nil {
		state.sourceSessions[s.source] = map[string]bool{}
	}
	state.sourceSessions[s.source][s.id] = true
	if w.Sources == nil {
		w.Sources = map[string]SourceSummary{}
	}
	summary := w.Sources[s.source]
	summary.Sessions = len(state.sourceSessions[s.source])
	w.Sources[s.source] = summary
	return summary
}

// A later visible reply can move a usage-only turn into another window.
// Attribute UsageOnly session presence and time origins to the owning turn's window.
func (r *Report) countUsage(turns map[turnID]*turn, currentState, compareState *windowState) error {
	targets := []struct {
		w     *window
		state *windowState
	}{{&r.Current, currentState}, {r.Comparison, compareState}}
	for id, t := range turns {
		for _, target := range targets {
			w := target.w
			if !w.contains(t.first) {
				continue
			}
			if t.invalid != nil {
				return t.invalid
			}
			summary := w.recordSession(id.session, target.state)
			for origin, n := range t.usageOrigins {
				if w.TimeOrigins == nil {
					w.TimeOrigins = map[string]int{}
				}
				w.TimeOrigins[origin] += n
			}
			if err := addTurnUsage(&w.Usage, t); err != nil {
				return err
			}
			if err := addTurnUsage(&summary.Usage, t); err != nil {
				return err
			}
			w.Sources[id.source] = summary
			model := t.model
			if model == "" {
				model = "unknown"
			}
			if w.Models == nil {
				w.Models = map[string]usage{}
			}
			mu := w.Models[model]
			if err := addTurnUsage(&mu, t); err != nil {
				return err
			}
			w.Models[model] = mu
		}
	}
	return nil
}

func idOf(e *Event) turnID { return turnID{session{e.Source, e.Session}, e.Turn} }

// Analyze expects deduplicated events in conversation order. Windows are half-open.
func Analyze(events []Event, opts ReportOptions) (Report, error) {
	return AnalyzeStream(func(yield func(Event) error) error {
		for _, e := range events {
			if err := yield(e); err != nil {
				return err
			}
		}
		return nil
	}, opts)
}

// AnalyzeStream consumes ordered events once without retaining reply bodies.
func AnalyzeStream(scan func(func(Event) error) error, opts ReportOptions) (Report, error) {
	if strings.TrimSpace(opts.Project) == "" {
		return Report{}, errors.New("report requires one project")
	}
	if opts.Source != "" && !ValidSource(opts.Source) {
		return Report{}, errors.New("invalid source name")
	}
	if (!opts.From.IsZero() && !opts.Until.IsZero() && !opts.From.Before(opts.Until)) ||
		(!opts.CompareUntil.IsZero() && (opts.CompareFrom.IsZero() || !opts.CompareFrom.Before(opts.CompareUntil))) {
		return Report{}, errors.New("invalid report interval")
	}
	r := Report{
		Project: opts.Project,
		Source:  opts.Source,
		Current: window{From: opts.From.UTC(), Until: opts.Until.UTC()},
		Note:    "A turn may have both measured and estimated increments; unknown means no usage was recorded.",
	}
	if !opts.CompareFrom.IsZero() {
		r.Comparison = &window{From: opts.CompareFrom.UTC(), Until: opts.CompareUntil.UTC()}
	}
	turns := make(map[turnID]*turn)
	current := newWindowState()
	comparison := newWindowState()
	err := scan(func(event Event) error {
		e := &event
		if e.Project != opts.Project || opts.Source != "" && e.Source != opts.Source {
			return nil
		}
		if e.Type == Assistant || e.Type == UsageOnly || e.Usage != nil {
			id := idOf(e)
			if turns[id] == nil {
				turns[id] = &turn{}
			}
			turns[id].observe(event)
		}
		if e.Type == UsageOnly {
			return nil
		}
		if r.Current.contains(e.Time) {
			r.Current.countMessage(event, current)
		}
		if r.Comparison.contains(e.Time) {
			r.Comparison.countMessage(event, comparison)
		}
		return nil
	})
	if err != nil {
		return Report{}, err
	}
	if err := r.countUsage(turns, current, comparison); err != nil {
		return Report{}, err
	}
	return r, nil
}

// WriteReport renders an analysis as Markdown (the default) or JSON.
func WriteReport(w io.Writer, events []Event, opts ReportOptions) error {
	r, err := Analyze(events, opts)
	if err != nil {
		return err
	}
	return r.Write(w, opts.Format)
}

func (r Report) Write(w io.Writer, format string) error {
	if format != "" && format != "markdown" && format != "json" {
		return errors.New("invalid report format")
	}
	if format == "json" {
		return json.NewEncoder(w).Encode(r)
	}
	return r.markdown(w)
}

func (w *window) countMessage(e Event, state *windowState) {
	summary := w.recordSession(session{e.Source, e.Session}, state)
	switch e.Type {
	case User:
		w.Requests++
		summary.Requests++
	case Assistant:
		w.Replies++
		summary.Replies++
	}
	w.Sources[e.Source] = summary
	if w.TimeOrigins == nil {
		w.TimeOrigins = map[string]int{}
	}
	w.TimeOrigins[e.Clock()]++
}
