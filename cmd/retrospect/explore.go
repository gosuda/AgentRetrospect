package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type scope struct {
	period
	Source string `json:"source,omitempty"`
}
type page struct {
	Offset int `json:"offset,omitempty"`
	Limit  int `json:"limit,omitempty"`
}
type browse struct {
	scope
	page
	Session string `json:"session_id,omitempty"`
}
type textQuery struct {
	Text  string   `json:"text,omitempty" jsonschema:"Case-insensitive literal substring"`
	Terms []string `json:"terms,omitempty" jsonschema:"1-16 case-insensitive literal substrings that must all appear in the same result"`
}
type searchQuery struct {
	browse
	textQuery
	Words   bool   `json:"words,omitempty" jsonschema:"Match all Unicode words across text and terms in any order instead of literal substrings; append * to a word for prefix matching"`
	Model   string `json:"model,omitempty" jsonschema:"Exact model identifier on the matched message"`
	Role    string `json:"role,omitempty" jsonschema:"user or assistant; omit for both"`
	Context bool   `json:"context,omitempty" jsonschema:"Return recent matching turns with adjacent messages instead of paged excerpts"`
}
type turnsQuery struct {
	browse
	Turns []string `json:"turn_ids"`
}
type sampleQuery struct {
	scope
	Limit int `json:"limit,omitempty"`
}
type results struct {
	Items []action.Event `json:"items"`
	Next  *int           `json:"next_offset,omitempty"`
}

func (p page) size() (int, error) {
	if p.Limit == 0 {
		p.Limit = 10
	}
	if p.Offset < 0 || p.Limit < 1 || p.Limit > 50 {
		return 0, errors.New("use a nonnegative offset and limit 1-50")
	}
	return p.Limit, nil
}

type queryMatcher struct {
	terms []*regexp.Regexp
	words store.WordQuery
	useW  bool
}

func (q searchQuery) compile() ([]string, queryMatcher, error) {
	terms := q.normalizedTerms()
	if q.Words {
		words, err := store.ParseWords(terms...)
		if err != nil {
			return nil, queryMatcher{}, err
		}
		return terms, queryMatcher{words: words, useW: true}, nil
	}
	matchers, err := store.CompileTerms(terms)
	if err != nil {
		return nil, queryMatcher{}, err
	}
	return terms, queryMatcher{terms: matchers}, nil
}

func (m queryMatcher) active() bool {
	return m.useW || len(m.terms) > 0
}

func (m queryMatcher) index(content string) int {
	if m.useW {
		return m.words.Index(content)
	}
	return matchTerms(m.terms, content)
}

func (q searchQuery) walk(db store.Store, project string, visit func(action.Event) error) error {
	return q.walkMatcher(db, project, nil, queryMatcher{}, false, visit)
}

func (q scope) walk(db store.Store, project string, visit func(action.Event) error) error {
	return (searchQuery{browse: browse{scope: q}}).walk(db, project, visit)
}

func (q searchQuery) walkMatcher(db store.Store, project string, terms []string, matcher queryMatcher, context bool, visit func(action.Event) error) error {
	o, err := q.options(project)
	if err != nil {
		return err
	}
	if !o.Until.IsZero() && !o.From.Before(o.Until) {
		return errors.New("use increasing dates")
	}
	emit := func(e action.Event) error {
		if q.Source != "" && e.Source != q.Source {
			return nil
		}
		return visit(e)
	}
	switch {
	case q.Source != "" && q.Session != "":
		err = db.ScanSession(project, q.Source, q.Session, o.From, o.Until, visit)
	case matcher.useW:
		err = db.ScanWords(project, o.From, o.Until, matcher.words, context, emit)
	default:
		err = db.ScanTerms(project, o.From, o.Until, terms, context, emit)
	}
	if errors.Is(err, store.ErrNoEvents) {
		return nil
	}
	return err
}

func (q textQuery) normalizedTerms() []string {
	if q.Text == "" && len(q.Terms) <= 1 {
		return q.Terms
	}
	var out []string
	if q.Text != "" {
		out = append(out, q.Text)
	}
	for _, t := range q.Terms {
		if !slices.Contains(out, t) {
			out = append(out, t)
			if len(out) > 16 {
				break // CompileTerms rejects the query; stop scanning oversized inputs.
			}
		}
	}
	return out
}

func matchTerms(matchers []*regexp.Regexp, content string) int {
	first := -1
	for _, re := range matchers {
		loc := re.FindStringIndex(content)
		if loc == nil {
			return -1
		}
		if first < 0 || loc[0] < first {
			first = loc[0]
		}
	}
	return first
}

var pageFull = errors.New("page full")

func addTextFlag(f *flag.FlagSet, q *searchQuery, usage string) {
	f.Func("text", usage, func(v string) error {
		if v == "" {
			return nil
		}
		if strings.TrimSpace(v) == "" {
			return errors.New("search text must not be blank")
		}
		q.Terms = append(q.Terms, v)
		return nil
	})
}

func exploreCommand(db store.Store, args []string, out, diagnostics io.Writer) error {
	f := flag.NewFlagSet("explore", flag.ContinueOnError)
	f.SetOutput(diagnostics)
	project := f.String("project", "", "project ID (required)")
	var q searchQuery
	q.scope.flags(f)
	q.page.flags(f)
	f.StringVar(&q.Session, "session", "", "session ID")
	addTextFlag(f, &q, "case-insensitive literal text or --words terms (repeatable)")
	f.BoolVar(&q.Words, "words", false, "require all Unicode words in --text in any order (append * for prefix)")
	f.StringVar(&q.Model, "model", "", "exact model identifier")
	f.StringVar(&q.Role, "role", "", "user or assistant (default both)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || !action.ValidID(*project) {
		return errors.New("supply --project ID and flags only")
	}
	r, err := q.messages(db, *project, nil)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(r)
}

func (q *scope) flags(f *flag.FlagSet) {
	f.StringVar(&q.Source, "source", "", "agent source")
	f.StringVar(&q.From, "from", "", "inclusive UTC date (YYYY-MM-DD) or RFC 3339 timestamp")
	f.StringVar(&q.Until, "until", "", "exclusive UTC date (YYYY-MM-DD) or RFC 3339 timestamp")
}

func (p *page) flags(f *flag.FlagSet) {
	f.IntVar(&p.Offset, "offset", 0, "skip matches")
	f.IntVar(&p.Limit, "limit", 10, "page size (1-50)")
}

// Keep some leading context even for a match deep inside a long message.
func previewAt(e action.Event, start int) action.Event {
	for range 48 {
		if start == 0 {
			break
		}
		_, size := utf8.DecodeLastRuneInString(e.Content[:start])
		start -= size
	}
	e.Content = e.Content[start:]
	e = action.Preview(e)
	if start > 0 {
		e.Content = "…" + e.Content
	}
	return e
}

func (q searchQuery) messages(db store.Store, project string, turns []string) (results, error) {
	out := results{Items: []action.Event{}}
	n, err := q.size()
	if err != nil {
		return out, err
	}
	if q.Role != "" && q.Role != "user" && q.Role != "assistant" {
		return out, errors.New("use role user or assistant")
	}
	terms, matcher, err := q.compile()
	if err != nil {
		return out, err
	}
	skip := q.Offset
	err = q.walkMatcher(db, project, terms, matcher, false, func(e action.Event) error {
		if e.Type == action.UsageOnly || q.Session != "" && q.Session != e.Session ||
			q.Role != "" && e.Type != q.Role+"_message" || q.Model != "" && e.Model != q.Model ||
			len(turns) > 0 && !slices.Contains(turns, e.Turn) {
			return nil
		}
		start := 0
		if matcher.active() {
			start = matcher.index(e.Content)
			if start < 0 {
				return nil
			}
		}
		for {
			var rest string
			if len(turns) > 0 && len(e.Content) > 2048 {
				end := 2048
				for !utf8.RuneStart(e.Content[end]) {
					end--
				}
				rest = e.Content[end:]
				e.Content = e.Content[:end]
			}
			if skip > 0 {
				skip--
			} else {
				if len(out.Items) == n {
					next := q.Offset + n
					out.Next = &next
					return pageFull
				}
				if len(turns) == 0 {
					e = previewAt(e, start)
				}
				out.Items = append(out.Items, e)
			}
			if rest == "" {
				return nil
			}
			e.Content = rest
			e.Usage = nil
		}
	})
	if errors.Is(err, pageFull) {
		err = nil
	}
	return out, err
}

type exchange struct {
	PriorRequest *action.Event `json:"prior_request,omitempty"`
	Previous     *action.Event `json:"previous_reply,omitempty"`
	Request      *action.Event `json:"request,omitempty"`
	Match        *action.Event `json:"earlier_matching_reply,omitempty"`
	Reply        *action.Event `json:"last_reply,omitempty"`
	Next         *action.Event `json:"next_request,omitempty"`
}

// After reply-only turns, link the next request to all still-visible matches
// in that session. Only the bounded result buffer needs updating.
func linkNextRequest(recent []*exchange, request *action.Event) {
	for _, x := range recent {
		event := x.Request
		if event == nil {
			event = x.Reply
		}
		if x.Next == nil && event.Source == request.Source && event.Session == request.Session {
			x.Next = request
		}
	}
}

func (q searchQuery) exchanges(db store.Store, project string) (any, error) {
	terms, matcher, err := q.compile()
	if err != nil {
		return nil, err
	}
	if !matcher.active() || q.Offset != 0 {
		return nil, errors.New("context requires text and does not support offset")
	}
	if q.Limit == 0 {
		q.Limit = 6
	}
	limit, err := q.size()
	if err != nil {
		return nil, err
	}
	if q.Role != "" && q.Role != "user" && q.Role != "assistant" {
		return nil, errors.New("use role user or assistant")
	}
	// Keep only the current turn per session and the most recent matches.
	type cursor struct {
		turn         string
		current      *exchange
		lastRequest  *action.Event
		matched      bool
		replyMatched bool
	}
	sessions := make(map[[2]string]*cursor)
	recent := make([]*exchange, 0, limit)
	count := 0
	err = q.walkMatcher(db, project, terms, matcher, true, func(e action.Event) error {
		if e.Type == action.UsageOnly || q.Session != "" && e.Session != q.Session {
			return nil
		}
		key := [2]string{e.Source, e.Session}
		c := sessions[key]
		if c == nil {
			c = &cursor{turn: e.Turn, current: &exchange{}}
			sessions[key] = c
		} else if e.Type == action.User || c.turn != e.Turn {
			if e.Type == action.User {
				c.current.Next = &e
				if c.current.Request == nil {
					linkNextRequest(recent, &e)
				}
			}
			if c.current.Request != nil {
				c.lastRequest = c.current.Request
			}
			*c = cursor{
				turn:        e.Turn,
				current:     &exchange{PriorRequest: c.lastRequest, Previous: c.current.Reply},
				lastRequest: c.lastRequest,
			}
		}
		start := -1
		if (q.Role == "" || e.Type == q.Role+"_message") && (q.Model == "" || e.Model == q.Model) {
			start = matcher.index(e.Content)
		}
		if start >= 0 {
			e = previewAt(e, start)
		} else {
			e = action.Preview(e)
		}
		if e.Type == action.User {
			c.current.Request = &e
		} else {
			if c.replyMatched && c.current.Match == nil {
				c.current.Match = c.current.Reply
			}
			c.replyMatched = start >= 0
			c.current.Reply = &e
		}
		if start >= 0 && !c.matched {
			c.matched = true
			if len(recent) < limit {
				recent = append(recent, c.current)
			} else {
				recent[count%limit] = c.current
			}
			count++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if count > limit {
		split := count % limit
		slices.Reverse(recent[:split])
		slices.Reverse(recent[split:])
	} else {
		slices.Reverse(recent)
	}
	return map[string]any{"matched_turns": count, "examples": recent}, nil
}

func tokenTotal(t *action.Tokens) *int64 {
	if t == nil {
		return nil
	}
	v := t.Tokens
	return &v
}

func explore(s *mcp.Server, db store.Store, project string) {
	register(s, "overview", "Count messages, sessions, assistant turns (including unknown_turns without usage) and usage records by source and model. Shares turn-level attribution with report: delayed usage and blank usage models attach to the turn's first reply (or first usage event); null means no records of that kind.", func(q scope) (any, error) {
		type modelCounts struct {
			Replies        int    `json:"replies"`
			AssistantTurns int    `json:"assistant_turns"`
			UnknownTurns   int    `json:"unknown_turns"`
			Usage          int    `json:"usage_records"`
			Measured       *int64 `json:"measured_tokens"`
			Estimated      *int64 `json:"estimated_tokens"`
		}
		type counts struct {
			TimeOrigins    map[string]int          `json:"time_origins"`
			Sessions       int                     `json:"sessions"`
			Requests       int                     `json:"requests"`
			Replies        int                     `json:"replies"`
			AssistantTurns int                     `json:"assistant_turns"`
			UnknownTurns   int                     `json:"unknown_turns"`
			Usage          int                     `json:"usage_records"`
			Measured       *int64                  `json:"measured_tokens"`
			Estimated      *int64                  `json:"estimated_tokens"`
			Models         map[string]*modelCounts `json:"models,omitempty"`
		}
		o, err := q.options(project)
		if err != nil {
			return nil, err
		}
		if !o.Until.IsZero() && !o.From.Before(o.Until) {
			return nil, errors.New("use increasing dates")
		}
		o.Source = q.Source
		rep, err := action.AnalyzeStream(func(visit func(action.Event) error) error {
			err := db.ScanEvents(project, time.Time{}, time.Time{}, visit)
			if errors.Is(err, store.ErrNoEvents) {
				return nil
			}
			return err
		}, o)
		if err != nil {
			return nil, err
		}
		out := make(map[string]*counts, len(rep.Current.Sources))
		for src, summary := range rep.Current.Sources {
			c := &counts{
				TimeOrigins:    summary.TimeOrigins,
				Sessions:       summary.Sessions,
				Requests:       summary.Requests,
				Replies:        summary.Replies,
				AssistantTurns: summary.Usage.Turns,
				UnknownTurns:   summary.Usage.UnknownTurns,
				Usage:          summary.UsageRecords,
				Measured:       tokenTotal(summary.Usage.Measured),
				Estimated:      tokenTotal(summary.Usage.Estimated),
			}
			if len(summary.Models) > 0 {
				c.Models = make(map[string]*modelCounts, len(summary.Models))
				for model, ms := range summary.Models {
					c.Models[model] = &modelCounts{
						Replies:        ms.Replies,
						AssistantTurns: ms.Turns,
						UnknownTurns:   ms.UnknownTurns,
						Usage:          ms.UsageRecords,
						Measured:       tokenTotal(ms.Measured),
						Estimated:      tokenTotal(ms.Estimated),
					}
				}
			}
			out[src] = c
		}
		return out, nil
	})
	register(s, "list_sessions", "Page sessions by first event in the period. Use next_offset for the next page.", func(q browse) (any, error) {
		n, err := q.size()
		if err != nil {
			return nil, err
		}
		out := struct {
			Items []store.Session `json:"items"`
			Next  *int            `json:"next_offset,omitempty"`
		}{Items: []store.Session{}}
		seen := map[[2]string]int{}
		err = (searchQuery{browse: q}).walk(db, project, func(e action.Event) error {
			if q.Session != "" && q.Session != e.Session {
				return nil
			}
			id := [2]string{e.Source, e.Session}
			i, ok := seen[id]
			if !ok {
				i = len(seen) - q.Offset
				seen[id] = i
				if i >= n && out.Next == nil {
					next := q.Offset + n
					out.Next = &next
				}
				if i >= 0 && i < n {
					out.Items = append(out.Items, store.Session{Project: project, Source: e.Source, ID: e.Session})
				}
			}
			if i >= 0 && i < n {
				out.Items[i].Events++
			}
			return nil
		})
		return out, err
	})
	register(s, "search", "Search case-insensitive literal text/terms (or unordered Unicode words/prefixes with words=true) or browse a source and session_id. Set context=true with text/terms for recent exchanges (no offset). Role and model filter matches, not surrounding messages.", func(q searchQuery) (any, error) {
		if q.Context {
			return q.exchanges(db, project)
		}
		if q.Text == "" && len(q.Terms) == 0 && (q.Source == "" || q.Session == "") {
			return nil, errors.New("supply text or source and session_id")
		}
		return q.messages(db, project, nil)
	})
	register(s, "read_turns", "Read sanitized messages for 1-50 turn_ids in a source and session_id. Join consecutive chunks with the same event_id across pages.", func(q turnsQuery) (any, error) {
		if q.Source == "" || q.Session == "" || len(q.Turns) < 1 || len(q.Turns) > 50 {
			return nil, errors.New("supply source, session_id and 1-50 turn_ids")
		}
		return (searchQuery{browse: q.browse}).messages(db, project, q.Turns)
	})
	register(s, "sample", "Uniform sample of user requests without replacement. Limit 1-50.", func(q sampleQuery) (any, error) {
		n, err := (page{Limit: q.Limit}).size()
		if err != nil {
			return nil, err
		}
		out := []action.Event{}
		seen := 0
		err = q.walk(db, project, func(e action.Event) error {
			if e.Type != action.User {
				return nil
			}
			seen++
			if seen <= n {
				out = append(out, action.Preview(e))
			} else if i := rand.IntN(seen); i < n {
				out[i] = action.Preview(e)
			}
			return nil
		})
		return out, err
	})
}
