package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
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
type searchQuery struct {
	browse
	Text    string `json:"text,omitempty"`
	Words   bool   `json:"words,omitempty" jsonschema:"Match all ASCII words in text in any order in one field"`
	Pending bool   `json:"missing_search_text,omitempty" jsonschema:"List messages without search text for incremental indexing; omit text and context"`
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

func (q scope) walk(db store.Store, project string, visit func(action.Event) error) error {
	return (searchQuery{browse: browse{scope: q}}).walkText(db, project, nil, visit)
}

func (q searchQuery) walkText(db store.Store, project string, match *textMatch, visit func(action.Event) error) error {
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
	case q.Pending:
		err = db.ScanPending(project, o.From, o.Until, emit)
	case q.Words:
		err = db.ScanWords(project, o.From, o.Until, match.words, q.Context, emit)
	default:
		err = db.ScanCandidates(project, o.From, o.Until, q.Text, q.Context, emit)
	}
	if errors.Is(err, store.ErrNoEvents) {
		return nil
	}
	return err
}

var pageFull = errors.New("page full")

func exploreCommand(db store.Store, args []string, out, diagnostics io.Writer) error {
	f := flag.NewFlagSet("explore", flag.ContinueOnError)
	f.SetOutput(diagnostics)
	project := f.String("project", "", "project ID (required)")
	var q searchQuery
	q.scope.flags(f)
	q.page.flags(f)
	f.StringVar(&q.Session, "session", "", "session ID")
	f.StringVar(&q.Text, "text", "", "case-insensitive literal text")
	f.BoolVar(&q.Words, "words", false, "require all ASCII words in --text in any order")
	f.BoolVar(&q.Pending, "missing-search-text", false, "list messages still missing search text")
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
	f.StringVar(&q.From, "from", "", "inclusive UTC date")
	f.StringVar(&q.Until, "until", "", "exclusive UTC date")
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

type textMatch struct {
	literal *regexp.Regexp
	words   store.WordQuery
}

func (q searchQuery) matcher() (*textMatch, error) {
	if q.Pending && (q.Words || q.Text != "" || q.Context) {
		return nil, errors.New("list missing search text without text, words or context")
	}
	if q.Words {
		words, err := store.ParseWords(q.Text)
		if err != nil {
			return nil, err
		}
		return &textMatch{words: words}, nil
	}
	if q.Text == "" {
		return nil, nil
	}
	re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(q.Text))
	if err != nil {
		return nil, errors.New("invalid search text")
	}
	return &textMatch{literal: re}, nil
}

func (m *textMatch) index(text string) int {
	if m.literal == nil {
		return m.words.Index(text)
	}
	if loc := m.literal.FindStringIndex(text); loc != nil {
		return loc[0]
	}
	return -1
}

func (m *textMatch) start(e action.Event) int {
	if offset := m.index(e.Content); offset >= 0 {
		return offset
	}
	if e.SearchText != "" && m.index(e.SearchText) >= 0 {
		return 0
	}
	return -1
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
	match, err := q.matcher()
	if err != nil {
		return out, err
	}
	skip := q.Offset
	err = q.walkText(db, project, match, func(e action.Event) error {
		if e.Type == action.UsageOnly || q.Session != "" && q.Session != e.Session ||
			q.Role != "" && e.Type != q.Role+"_message" || len(turns) > 0 && !slices.Contains(turns, e.Turn) {
			return nil
		}
		start := 0
		if match != nil {
			start = match.start(e)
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
	Previous *action.Event `json:"previous_reply,omitempty"`
	Request  *action.Event `json:"request,omitempty"`
	Match    *action.Event `json:"earlier_matching_reply,omitempty"`
	Reply    *action.Event `json:"last_reply,omitempty"`
	Next     *action.Event `json:"next_request,omitempty"`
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
	if strings.TrimSpace(q.Text) == "" || q.Offset != 0 {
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
	q.Context = true
	match, err := q.matcher()
	if err != nil {
		return nil, err
	}
	// Keep only the current turn per session and the most recent matches.
	type cursor struct {
		turn         string
		current      *exchange
		matched      bool
		replyMatched bool
	}
	sessions := make(map[[2]string]*cursor)
	recent := make([]*exchange, 0, limit)
	count := 0
	err = q.walkText(db, project, match, func(e action.Event) error {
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
			*c = cursor{turn: e.Turn, current: &exchange{Previous: c.current.Reply}}
		}
		start := -1
		if q.Role == "" || e.Type == q.Role+"_message" {
			start = match.start(e)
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

func explore(s *mcp.Server, db store.Store, project string) {
	register(s, "overview", "Count messages, sessions and usage records by source. Token totals use record timestamps; null means no records of that kind.", func(q scope) (any, error) {
		type counts struct {
			TimeOrigins map[string]int `json:"time_origins"`
			Sessions    int            `json:"sessions"`
			Requests    int            `json:"requests"`
			Replies     int            `json:"replies"`
			Usage       int            `json:"usage_records"`
			Measured    *int64         `json:"measured_tokens"`
			Estimated   *int64         `json:"estimated_tokens"`
		}
		out := map[string]*counts{}
		seen := map[[2]string]bool{}
		err := q.walk(db, project, func(e action.Event) error {
			c := out[e.Source]
			if c == nil {
				c = &counts{TimeOrigins: map[string]int{}}
				out[e.Source] = c
			}
			c.TimeOrigins[e.Clock()]++
			id := [2]string{e.Source, e.Session}
			if !seen[id] {
				seen[id] = true
				c.Sessions++
			}
			if e.Type == action.User {
				c.Requests++
			}
			if e.Type == action.Assistant {
				c.Replies++
			}
			if u := e.Usage; u != nil {
				c.Usage++
				total := &c.Measured
				if u.Kind == "estimated" {
					total = &c.Estimated
				}
				if *total == nil {
					*total = new(int64)
				}
				if u.Tokens > math.MaxInt64-**total {
					return errors.New("token total out of range")
				}
				**total += u.Tokens
			}
			return nil
		})
		return out, err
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
		err = q.walk(db, project, func(e action.Event) error {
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
	register(s, "search", "Search original content and English hints by literal text or unordered words. Set context=true for recent exchanges (no offset). Browse a source and session_id, or request missing_search_text for backfill.", func(q searchQuery) (any, error) {
		if q.Context {
			return q.exchanges(db, project)
		}
		if !q.Pending && strings.TrimSpace(q.Text) == "" && (q.Source == "" || q.Session == "") {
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
