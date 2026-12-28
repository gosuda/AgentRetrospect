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
	From, Until, CompareFrom, CompareUntil time.Time
	Format                                 string
}

type Report struct {
	Project    string  `json:"project_id"`
	Current    window  `json:"current"`
	Comparison *window `json:"comparison,omitempty"`
	Note       string  `json:"note"`
}

type window struct {
	From        time.Time      `json:"from,omitzero"`
	Until       time.Time      `json:"until,omitzero"`
	Requests    int            `json:"requests"`
	Replies     int            `json:"replies"`
	Sessions    int            `json:"sessions"`
	TimeOrigins map[string]int `json:"time_origins"`
	Usage       usage          `json:"usage"`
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
	measured, estimated *tokens
	invalid             error
}

func (t *turn) observe(e Event) {
	if t.first.IsZero() || (!t.replied && e.Type == Assistant) {
		t.first = e.Time
	}
	t.replied = t.replied || e.Type == Assistant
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

// A later visible reply can move a usage-only turn into another window.
func (r *Report) countUsage(turns map[turnID]*turn) error {
	for _, t := range turns {
		for _, w := range []*window{&r.Current, r.Comparison} {
			if !w.contains(t.first) {
				continue
			}
			if t.invalid != nil {
				return t.invalid
			}
			w.Usage.Turns++
			if t.measured == nil && t.estimated == nil {
				w.Usage.UnknownTurns++
			}
			if err := mergeTokens(&w.Usage.Measured, t.measured); err != nil {
				return err
			}
			if err := mergeTokens(&w.Usage.Estimated, t.estimated); err != nil {
				return err
			}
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
	if (!opts.From.IsZero() && !opts.Until.IsZero() && !opts.From.Before(opts.Until)) ||
		(!opts.CompareUntil.IsZero() && (opts.CompareFrom.IsZero() || !opts.CompareFrom.Before(opts.CompareUntil))) {
		return Report{}, errors.New("invalid report interval")
	}
	r := Report{
		Project: opts.Project,
		Current: window{From: opts.From.UTC(), Until: opts.Until.UTC()},
		Note:    "A turn may have both measured and estimated increments; unknown means no usage was recorded.",
	}
	if !opts.CompareFrom.IsZero() {
		r.Comparison = &window{From: opts.CompareFrom.UTC(), Until: opts.CompareUntil.UTC()}
	}
	turns := make(map[turnID]*turn)
	current := make(map[session]bool)
	comparison := make(map[session]bool)
	err := scan(func(event Event) error {
		e := &event
		if e.Project != opts.Project {
			return nil
		}
		if e.Type == Assistant || e.Type == UsageOnly || e.Usage != nil {
			id := idOf(e)
			if turns[id] == nil {
				turns[id] = &turn{}
			}
			turns[id].observe(event)
		}
		if r.Current.contains(e.Time) {
			r.Current.count(event, current)
		}
		if r.Comparison.contains(e.Time) {
			r.Comparison.count(event, comparison)
		}
		return nil
	})
	if err != nil {
		return Report{}, err
	}
	if err := r.countUsage(turns); err != nil {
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

func (w *window) count(e Event, sessions map[session]bool) {
	sessions[session{e.Source, e.Session}] = true
	w.Sessions = len(sessions)
	switch e.Type {
	case User:
		w.Requests++
	case Assistant:
		w.Replies++
	}
	if w.TimeOrigins == nil {
		w.TimeOrigins = map[string]int{}
	}
	w.TimeOrigins[e.Clock()]++
}
