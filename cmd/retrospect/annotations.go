package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type annotationBatch struct {
	Items []store.Annotation `json:"items"`
}
type classificationFilter struct {
	scope
	Labels store.Labels `json:"labels,omitempty"`
}
type annotationQuery struct {
	classificationFilter
	page
	Unclassified bool `json:"unclassified,omitempty"`
}
type trendQuery struct {
	classificationFilter
	Interval string `json:"interval,omitempty"`
}

func (q classificationFilter) walk(db store.Store, project string, visit func(store.Classification, bool) error) error {
	o, err := q.options(project)
	if err != nil {
		return err
	}
	if !o.Until.IsZero() && !o.From.Before(o.Until) {
		return errors.New("use increasing dates")
	}
	if q.Source != "" && !action.ValidSource(q.Source) {
		return errors.New("invalid source")
	}
	if err := q.Labels.Validate(); err != nil {
		return err
	}
	err = db.ScanClassifications(project, q.Source, o.From, o.Until, func(c store.Classification) error {
		for axis, values := range q.Labels {
			for _, v := range values {
				if !slices.Contains(c.Labels[axis], v) {
					return visit(c, false)
				}
			}
		}
		return visit(c, true)
	})
	if errors.Is(err, store.ErrNoEvents) || errors.Is(err, pageFull) {
		return nil
	}
	return err
}

func (q annotationQuery) list(db store.Store, project string) (any, error) {
	limit, err := q.size()
	if err != nil {
		return nil, err
	}
	items := []store.Classification{}
	skip := q.Offset
	var next *int
	err = q.walk(db, project, func(c store.Classification, match bool) error {
		if !match || q.Unclassified && len(c.Labels) > 0 {
			return nil
		}
		if skip > 0 {
			skip--
			return nil
		}
		if len(items) == limit {
			n := q.Offset + limit
			next = &n
			return pageFull
		}
		items = append(items, c)
		return nil
	})
	return struct {
		Items []store.Classification `json:"items"`
		Next  *int                   `json:"next_offset,omitempty"`
	}{items, next}, err
}

type trendBucket struct {
	Requests   int                       `json:"requests"`
	Classified int                       `json:"classified"`
	Matched    int                       `json:"matched"`
	Counts     map[string]map[string]int `json:"counts"`
}

func (q trendQuery) trends(db store.Store, project string) (any, error) {
	if q.Interval == "" {
		q.Interval = "month"
	}
	var bucket func(time.Time) string
	switch q.Interval {
	case "day":
		bucket = func(t time.Time) string { return t.Format(time.DateOnly) }
	case "week":
		bucket = func(t time.Time) string { y, w := t.ISOWeek(); return fmt.Sprintf("%04d-W%02d", y, w) }
	case "month":
		bucket = func(t time.Time) string { return t.Format("2006-01") }
	case "quarter":
		bucket = func(t time.Time) string { return fmt.Sprintf("%04d-Q%d", t.Year(), (t.Month()-1)/3+1) }
	case "year":
		bucket = func(t time.Time) string { return t.Format("2006") }
	case "all":
		bucket = func(time.Time) string { return "all" }
	default:
		return nil, errors.New("use day, week, month, quarter, year or all")
	}
	// Keys sort chronologically in JSON. Do not invent zeroes for missing periods.
	periods := map[string]map[string]*trendBucket{}
	err := q.walk(db, project, func(c store.Classification, match bool) error {
		period := bucket(c.Time.UTC())
		bySource := periods[period]
		if bySource == nil {
			bySource = map[string]*trendBucket{}
			periods[period] = bySource
		}
		b := bySource[c.Ref.Source]
		if b == nil {
			b = &trendBucket{Counts: map[string]map[string]int{}}
			bySource[c.Ref.Source] = b
		}
		b.Requests++
		if len(c.Labels) > 0 {
			b.Classified++
		}
		if !match {
			return nil
		}
		b.Matched++
		for axis, values := range c.Labels {
			if b.Counts[axis] == nil {
				b.Counts[axis] = map[string]int{}
			}
			for _, v := range values {
				b.Counts[axis][v]++
			}
		}
		return nil
	})
	return map[string]any{"project_id": project, "interval": q.Interval, "periods": periods}, err
}

func (b annotationBatch) save(db store.Store, project string) (any, error) {
	if err := db.Annotate(project, b.Items); err != nil {
		return nil, err
	}
	return map[string]int{"processed": len(b.Items)}, nil
}

func classificationTools(s *mcp.Server, db store.Store, project string) {
	register(s, "annotate", "With consent, replace request labels. Choose dimensions relevant to the question; each maps to an array of lowercase slugs. Use clear:true with empty labels to remove. Not a decision.", func(b annotationBatch) (any, error) { return b.save(db, project) })
	register(s, "annotations", "Page user request references and labels. Require all supplied labels; unclassified selects requests without labels.", func(q annotationQuery) (any, error) { return q.list(db, project) })
	register(s, "trends", "Count requests, classification coverage and matches per UTC period and source. Label counts cover matches only. Interval: day, week, month (default), quarter, year or all.", func(q trendQuery) (any, error) { return q.trends(db, project) })
}

func classificationCommand(db store.Store, command string, args []string, in io.Reader, out, diagnostics io.Writer) error {
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	f.SetOutput(diagnostics)
	project := f.String("project", "", "project ID (required)")
	var q annotationQuery
	var interval string
	if command != "annotate" {
		q.scope.flags(f)
		q.Labels = store.Labels{}
		for _, axis := range []string{"task", "intent", "topic", "principle", "stance"} {
			f.Func(axis, "required label (repeatable)", func(v string) error { q.Labels[axis] = append(q.Labels[axis], v); return nil })
		}
		f.Func("label", "required dimension=value (repeatable)", func(v string) error {
			axis, value, ok := strings.Cut(v, "=")
			if !ok {
				return errors.New("expected dimension=value")
			}
			q.Labels[axis] = append(q.Labels[axis], value)
			return nil
		})
		if command == "annotations" {
			q.page.flags(f)
			f.BoolVar(&q.Unclassified, "unclassified", false, "only unlabelled requests")
		} else {
			f.StringVar(&interval, "interval", "month", "day, week, month, quarter, year or all")
		}
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || !action.ValidID(*project) {
		return errors.New("supply --project ID and flags only")
	}
	var result any
	var err error
	switch command {
	case "annotate":
		var batch annotationBatch
		dec := json.NewDecoder(in)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&batch); err != nil {
			return err
		}
		if dec.Decode(new(any)) != io.EOF {
			return errors.New("expected one JSON batch")
		}
		result, err = batch.save(db, *project)
	case "annotations":
		result, err = q.list(db, *project)
	case "trends":
		result, err = (trendQuery{q.classificationFilter, interval}).trends(db, *project)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}
