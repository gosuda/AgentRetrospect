package main

import (
	"errors"
	"math/rand/v2"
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
	Text string `json:"text"`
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
	o, err := q.options(project)
	if err != nil {
		return err
	}
	if !o.Until.IsZero() && !o.From.Before(o.Until) {
		return errors.New("use increasing dates")
	}
	err = db.ScanEvents(project, o.From, o.Until, func(e action.Event) error {
		if q.Source != "" && e.Source != q.Source {
			return nil
		}
		return visit(e)
	})
	if errors.Is(err, store.ErrNoEvents) {
		return nil
	}
	return err
}

var pageFull = errors.New("page full")

func explore(s *mcp.Server, db store.Store, project string) {
	register(s, "overview", "Count visible messages, sessions and usage records by source for the selected period.", func(q scope) (any, error) {
		type counts struct {
			TimeOrigins map[string]int `json:"time_origins"`
			Sessions    int            `json:"sessions"`
			Requests    int            `json:"requests"`
			Replies     int            `json:"replies"`
			Usage       int            `json:"usage_records"`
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
			if e.Usage != nil {
				c.Usage++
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
	messages := func(q browse, text string, turns []string) (any, error) {
		n, err := q.size()
		if err != nil {
			return nil, err
		}
		out := results{Items: []action.Event{}}
		matches := 0
		err = q.walk(db, project, func(e action.Event) error {
			if e.Type == action.UsageOnly || q.Session != "" && q.Session != e.Session {
				return nil
			}
			if len(turns) > 0 && !slices.Contains(turns, e.Turn) {
				return nil
			}
			if text != "" && !strings.Contains(strings.ToLower(e.Content), text) {
				return nil
			}
			for {
				var rest string
				if len(turns) > 0 {
					if len(e.Content) > 2048 {
						end := 2048
						for !utf8.RuneStart(e.Content[end]) {
							end--
						}
						rest = e.Content[end:]
						e.Content = e.Content[:end]
					}
				} else {
					e = action.Preview(e)
				}
				matches++
				if matches > q.Offset {
					if len(out.Items) == n {
						next := matches - 1
						out.Next = &next
						return pageFull
					}
					out.Items = append(out.Items, e)
				}
				if rest == "" {
					break
				}
				e.Content = rest
				e.Usage = nil
			}
			return nil
		})
		if errors.Is(err, pageFull) {
			err = nil
		}
		return out, err
	}
	register(s, "search", "Search visible messages by case-insensitive literal text. Returns excerpts.", func(q searchQuery) (any, error) {
		if strings.TrimSpace(q.Text) == "" {
			return nil, errors.New("supply text")
		}
		return messages(q.browse, strings.ToLower(q.Text), nil)
	})
	register(s, "read_session", "Read chronological message excerpts. Requires source and session_id.", func(q browse) (any, error) {
		if q.Source == "" || q.Session == "" {
			return nil, errors.New("supply source and session_id")
		}
		return messages(q, "", nil)
	})
	register(s, "read_turns", "Read sanitized messages for 1-50 turn_ids in a source and session_id. Join consecutive chunks with the same event_id across pages.", func(q turnsQuery) (any, error) {
		if q.Source == "" || q.Session == "" || len(q.Turns) < 1 || len(q.Turns) > 50 {
			return nil, errors.New("supply source, session_id and 1-50 turn_ids")
		}
		return messages(q.browse, "", q.Turns)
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
