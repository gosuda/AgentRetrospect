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
	Sessions     int                     `json:"sessions"`
	Requests     int                     `json:"requests"`
	Replies      int                     `json:"replies"`
	UsageRecords int                     `json:"usage_records"`
	TimeOrigins  map[string]int          `json:"time_origins"`
	Usage        UsageSummary            `json:"usage"`
	Models       map[string]ModelSummary `json:"models,omitempty"`
}

type ModelSummary struct {
	Replies      int     `json:"replies"`
	UsageRecords int     `json:"usage_records"`
	Turns        int     `json:"turns"`
	Measured     *Tokens `json:"measured"`
	Estimated    *Tokens `json:"estimated"`
	UnknownTurns int     `json:"unknown_turns"`
}

type window struct {
	From         time.Time                `json:"from,omitzero"`
	Until        time.Time                `json:"until,omitzero"`
	Requests     int                      `json:"requests"`
	Replies      int                      `json:"replies"`
	Sessions     int                      `json:"sessions"`
	UsageRecords int                      `json:"usage_records"`
	TimeOrigins  map[string]int           `json:"time_origins"`
	Usage        UsageSummary             `json:"usage"`
	Sources      map[string]SourceSummary `json:"sources,omitempty"`
	Models       map[string]ModelSummary  `json:"models,omitempty"`
}

func (w *window) contains(t time.Time) bool {
	return w != nil && (w.From.IsZero() || !t.Before(w.From)) && (w.Until.IsZero() || t.Before(w.Until))
}

type UsageSummary struct {
	Turns        int     `json:"turns"`
	Measured     *Tokens `json:"measured"`
	Estimated    *Tokens `json:"estimated"`
	UnknownTurns int     `json:"unknown_turns"`
}

type Tokens struct {
	Tokens int64 `json:"tokens"`
	Turns  int   `json:"turns"`
}

type session struct{ source, id string }
type turnID struct {
	session
	turn string
}

type modelUsage struct {
	replies             int
	usageRecords        int
	measured, estimated *Tokens
}

type turn struct {
	first               time.Time
	replied             bool
	hasReplyModel       bool
	defaultModel        string
	activeModel         string
	replies             int
	usageRecords        int
	origins             map[string]int
	measured, estimated *Tokens
	byModel             map[string]*modelUsage
}

func (t *turn) observe(e Event) error {
	if t.first.IsZero() || (!t.replied && e.Type == Assistant) {
		t.first = e.Time
	}
	if e.Type == Assistant {
		t.replied = true
		t.replies++
	}
	if e.Model != "" {
		if t.defaultModel == "" || (!t.hasReplyModel && e.Type == Assistant) {
			t.defaultModel = e.Model
		}
		if e.Type == Assistant {
			t.hasReplyModel = true
		}
		t.activeModel = e.Model
	}
	modelKey := e.Model
	if modelKey == "" {
		modelKey = t.activeModel
	}
	if t.byModel == nil {
		t.byModel = map[string]*modelUsage{}
	}
	mu := t.byModel[modelKey]
	if mu == nil {
		mu = &modelUsage{}
		t.byModel[modelKey] = mu
	}
	if e.Type == Assistant {
		mu.replies++
	}
	if t.origins == nil {
		t.origins = map[string]int{}
	}
	t.origins[e.Clock()]++
	if e.Usage == nil {
		return nil
	}
	t.usageRecords++
	mu.usageRecords++
	var turnBucket, modelBucket **Tokens
	switch e.Usage.Kind {
	case "measured":
		turnBucket, modelBucket = &t.measured, &mu.measured
	case "estimated":
		turnBucket, modelBucket = &t.estimated, &mu.estimated
	default:
		return errors.New("invalid usage kind")
	}
	if err := recordTurnTokens(turnBucket, e.Usage.Tokens); err != nil {
		return err
	}
	return recordTurnTokens(modelBucket, e.Usage.Tokens)
}

func (t *turn) resolvedModels() (map[string]*modelUsage, error) {
	fallback := t.defaultModel
	if fallback == "" {
		fallback = "unknown"
	}
	out := make(map[string]*modelUsage, len(t.byModel))
	for k, mu := range t.byModel {
		if k != "" {
			cp := *mu
			if mu.measured != nil {
				m := *mu.measured
				cp.measured = &m
			}
			if mu.estimated != nil {
				e := *mu.estimated
				cp.estimated = &e
			}
			out[k] = &cp
		}
	}
	if pending := t.byModel[""]; pending != nil {
		dst := out[fallback]
		if dst == nil {
			dst = &modelUsage{}
			out[fallback] = dst
		}
		dst.replies += pending.replies
		dst.usageRecords += pending.usageRecords
		if pending.measured != nil {
			if err := recordTurnTokens(&dst.measured, pending.measured.Tokens); err != nil {
				return nil, err
			}
		}
		if pending.estimated != nil {
			if err := recordTurnTokens(&dst.estimated, pending.estimated.Tokens); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func recordTurnTokens(dst **Tokens, n int64) error {
	if *dst == nil {
		*dst = &Tokens{Turns: 1}
	}
	return (*dst).add(n)
}

func (t *Tokens) add(n int64) error {
	if n < 0 || n > math.MaxInt64-t.Tokens {
		return errors.New("token total out of range")
	}
	t.Tokens += n
	return nil
}

func mergeTokens(dst **Tokens, src *Tokens) error {
	if src == nil {
		return nil
	}
	if *dst == nil {
		*dst = &Tokens{}
	}
	(*dst).Turns++
	return (*dst).add(src.Tokens)
}

func addTurnUsage(dst *UsageSummary, t *turn) error {
	dst.Turns++
	if t.measured == nil && t.estimated == nil {
		dst.UnknownTurns++
	}
	if err := mergeTokens(&dst.Measured, t.measured); err != nil {
		return err
	}
	return mergeTokens(&dst.Estimated, t.estimated)
}

func addModelUsage(dst *map[string]ModelSummary, model string, mu *modelUsage) error {
	if *dst == nil {
		*dst = map[string]ModelSummary{}
	}
	ms := (*dst)[model]
	ms.Replies += mu.replies
	ms.UsageRecords += mu.usageRecords
	ms.Turns++
	if mu.measured == nil && mu.estimated == nil {
		ms.UnknownTurns++
	}
	if err := mergeTokens(&ms.Measured, mu.measured); err != nil {
		return err
	}
	if err := mergeTokens(&ms.Estimated, mu.estimated); err != nil {
		return err
	}
	(*dst)[model] = ms
	return nil
}

func addOrigin(dst *map[string]int, origin string, n int) {
	if *dst == nil {
		*dst = map[string]int{}
	}
	(*dst)[origin] += n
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

// Attribute every assistant turn (replies, usage records, session presence,
// time origins, and resolved model buckets) atomically to t.first's window.
func (r *Report) countUsage(turns map[turnID]*turn, currentState, compareState *windowState) error {
	targets := []struct {
		w     *window
		state *windowState
	}{{&r.Current, currentState}, {r.Comparison, compareState}}
	for id, t := range turns {
		var models map[string]*modelUsage
		for _, target := range targets {
			w := target.w
			if !w.contains(t.first) {
				continue
			}
			if models == nil {
				var err error
				models, err = t.resolvedModels()
				if err != nil {
					return err
				}
			}
			summary := w.recordSession(id.session, target.state)
			w.Replies += t.replies
			summary.Replies += t.replies
			w.UsageRecords += t.usageRecords
			summary.UsageRecords += t.usageRecords
			for origin, n := range t.origins {
				addOrigin(&w.TimeOrigins, origin, n)
				addOrigin(&summary.TimeOrigins, origin, n)
			}
			if err := addTurnUsage(&w.Usage, t); err != nil {
				return err
			}
			if err := addTurnUsage(&summary.Usage, t); err != nil {
				return err
			}
			for model, mu := range models {
				if err := addModelUsage(&w.Models, model, mu); err != nil {
					return err
				}
				if err := addModelUsage(&summary.Models, model, mu); err != nil {
					return err
				}
			}
			w.Sources[id.source] = summary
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
		if e.Type == Assistant || e.Type == UsageOnly {
			id := idOf(e)
			if turns[id] == nil {
				turns[id] = &turn{}
			}
			return turns[id].observe(event)
		}
		if e.Usage != nil {
			return errors.New("attach usage to an assistant message or a usage event")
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
	if e.Type == User {
		w.Requests++
		summary.Requests++
	}
	addOrigin(&w.TimeOrigins, e.Clock(), 1)
	addOrigin(&summary.TimeOrigins, e.Clock(), 1)
	w.Sources[e.Source] = summary
}
