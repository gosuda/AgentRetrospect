package local

import (
	"errors"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gosuda/AgentRetrospect/core"
)

type QueryFilter struct {
	Project string
	Source  string
	Session string
	Turns   []string
	Terms   []string
	Words   bool
	Role    string // "", "human"/"user", "agent"/"assistant"
	Model   string
	From    time.Time
	Until   time.Time
	Offset  int
	Limit   int
}

type PageResult[T any] struct {
	Items      []T  `json:"items"`
	NextOffset *int `json:"next_offset,omitempty"`
}

type Exchange struct {
	PriorRequest         *core.Event `json:"prior_request,omitempty"`
	PreviousReply        *core.Event `json:"previous_reply,omitempty"`
	Request              *core.Event `json:"request,omitempty"`
	EarlierMatchingReply *core.Event `json:"earlier_matching_reply,omitempty"`
	LastReply            *core.Event `json:"last_reply,omitempty"`
	NextRequest          *core.Event `json:"next_request,omitempty"`
}

type ContextResult struct {
	MatchedTurns int         `json:"matched_turns"`
	Examples     []*Exchange `json:"examples"`
}

type matcher struct {
	words   *core.WordQuery
	lits    []*regexp.Regexp
	origin  string
	model   string
	hasText bool
}

func compileMatcher(f QueryFilter) (matcher, error) {
	if !f.From.IsZero() && !f.Until.IsZero() && !f.From.Before(f.Until) {
		return matcher{}, errors.New("from timestamp must precede until")
	}
	var m matcher
	m.model = f.Model
	switch f.Role {
	case "":
	case "user", "human":
		m.origin = core.OriginHuman
	case "assistant", "agent":
		m.origin = core.OriginAgent
	default:
		return matcher{}, errors.New("role must be user/human or assistant/agent")
	}
	var nonEmpty []string
	for _, t := range f.Terms {
		if strings.TrimSpace(t) != "" {
			nonEmpty = append(nonEmpty, t)
		}
	}
	if len(nonEmpty) > 0 {
		m.hasText = true
		if f.Words {
			wq, err := core.ParseWords(nonEmpty...)
			if err != nil {
				return matcher{}, err
			}
			m.words = &wq
		} else {
			lits, err := core.CompileLiterals(nonEmpty)
			if err != nil {
				return matcher{}, err
			}
			m.lits = lits
		}
	}
	return m, nil
}

func (m matcher) match(e core.Event) int {
	if m.origin != "" && e.Origin != m.origin {
		return -1
	}
	if m.origin == "" && e.Origin == core.OriginSystem {
		return -1
	}
	if m.model != "" && e.Model != m.model {
		return -1
	}
	if m.words != nil {
		return m.words.Index(e.Content)
	}
	if len(m.lits) == 0 {
		return 0
	}
	first := -1
	for _, re := range m.lits {
		loc := re.FindStringIndex(e.Content)
		if loc == nil {
			return -1
		}
		if first < 0 || loc[0] < first {
			first = loc[0]
		}
	}
	return first
}

func inWindow(t, from, until time.Time) bool {
	return (from.IsZero() || !t.Before(from)) && (until.IsZero() || t.Before(until))
}

func checkPage(offset, limit, defaultLimit int) (int, error) {
	if limit == 0 {
		limit = defaultLimit
	}
	if offset < 0 || limit < 1 || limit > 50 {
		return 0, errors.New("offset must be >= 0 and limit must be 1-50")
	}
	return limit, nil
}

func QueryMessages(events []core.Event, f QueryFilter) (PageResult[core.Event], error) {
	out := PageResult[core.Event]{Items: []core.Event{}}
	limit, err := checkPage(f.Offset, f.Limit, 10)
	if err != nil {
		return out, err
	}
	m, err := compileMatcher(f)
	if err != nil {
		return out, err
	}
	skip := f.Offset
	fullTurns := len(f.Turns) > 0
	for _, e := range events {
		if e.Origin == core.OriginUsage || e.Origin == core.OriginSystem {
			continue
		}
		if f.Source != "" && e.Source != f.Source || f.Session != "" && e.Session != f.Session {
			continue
		}
		if !inWindow(e.Time, f.From, f.Until) {
			continue
		}
		if fullTurns && !slices.Contains(f.Turns, e.Turn) {
			continue
		}
		pos := m.match(e)
		if pos < 0 {
			continue
		}
		cur := e
		for {
			var rest string
			if fullTurns && len(cur.Content) > 2048 {
				end := 2048
				for !utf8.RuneStart(cur.Content[end]) {
					end--
				}
				rest = cur.Content[end:]
				cur.Content = cur.Content[:end]
			}
			if skip > 0 {
				skip--
			} else {
				if len(out.Items) == limit {
					next := f.Offset + limit
					out.NextOffset = &next
					return out, nil
				}
				item := cur
				if !fullTurns {
					item = core.PreviewAt(cur, pos)
				}
				out.Items = append(out.Items, item)
			}
			if rest == "" {
				break
			}
			cur.Content = rest
			cur.Usage = nil
		}
	}
	return out, nil
}

func QueryContext(events []core.Event, f QueryFilter) (ContextResult, error) {
	limit, err := checkPage(f.Offset, f.Limit, 6)
	if err != nil {
		return ContextResult{}, err
	}
	if f.Offset != 0 {
		return ContextResult{}, errors.New("context query does not support offset")
	}
	m, err := compileMatcher(f)
	if err != nil {
		return ContextResult{}, err
	}
	if !m.hasText {
		return ContextResult{}, errors.New("context query requires search text")
	}

	type cursor struct {
		turn         string
		current      *Exchange
		lastRequest  *core.Event
		matched      bool
		replyMatched bool
	}
	sessions := map[[2]string]*cursor{}
	recent := make([]*Exchange, 0, limit)
	count := 0

	linkNext := func(req *core.Event) {
		for _, x := range recent {
			ev := x.Request
			if ev == nil {
				ev = x.LastReply
			}
			if x.NextRequest == nil && ev != nil && ev.Source == req.Source && ev.Session == req.Session {
				x.NextRequest = req
			}
		}
	}

	for _, e := range events {
		if e.Origin == core.OriginUsage || e.Origin == core.OriginSystem {
			continue
		}
		if f.Source != "" && e.Source != f.Source || f.Session != "" && e.Session != f.Session {
			continue
		}
		if !inWindow(e.Time, f.From, f.Until) {
			continue
		}
		key := [2]string{e.Source, e.Session}
		c := sessions[key]
		isHuman := e.Origin == core.OriginHuman
		if c == nil {
			c = &cursor{turn: e.Turn, current: &Exchange{}}
			sessions[key] = c
		} else if isHuman || c.turn != e.Turn {
			if isHuman {
				previewNext := core.PreviewAt(e, 0)
				c.current.NextRequest = &previewNext
				if c.current.Request == nil {
					linkNext(&previewNext)
				}
			}
			if c.current.Request != nil {
				c.lastRequest = c.current.Request
			}
			*c = cursor{
				turn:        e.Turn,
				current:     &Exchange{PriorRequest: c.lastRequest, PreviousReply: c.current.LastReply},
				lastRequest: c.lastRequest,
			}
		}

		pos := m.match(e)
		preview := core.PreviewAt(e, max(0, pos))
		if isHuman {
			c.current.Request = &preview
		} else {
			if c.replyMatched && c.current.EarlierMatchingReply == nil {
				c.current.EarlierMatchingReply = c.current.LastReply
			}
			c.replyMatched = pos >= 0
			c.current.LastReply = &preview
		}
		if pos >= 0 && !c.matched {
			c.matched = true
			if len(recent) < limit {
				recent = append(recent, c.current)
			} else {
				recent[count%limit] = c.current
			}
			count++
		}
	}
	if count > limit {
		split := count % limit
		slices.Reverse(recent[:split])
		slices.Reverse(recent[split:])
	} else {
		slices.Reverse(recent)
	}
	return ContextResult{MatchedTurns: count, Examples: recent}, nil
}

func ListSessions(project string, events []core.Event, f QueryFilter) (PageResult[SessionInfo], error) {
	out := PageResult[SessionInfo]{Items: []SessionInfo{}}
	limit, err := checkPage(f.Offset, f.Limit, 10)
	if err != nil {
		return out, err
	}
	if !f.From.IsZero() && !f.Until.IsZero() && !f.From.Before(f.Until) {
		return out, errors.New("from timestamp must precede until")
	}
	seen := map[[2]string]int{}
	for _, e := range events {
		if f.Source != "" && e.Source != f.Source || !inWindow(e.Time, f.From, f.Until) {
			continue
		}
		id := [2]string{e.Source, e.Session}
		pos, ok := seen[id]
		if !ok {
			if out.NextOffset != nil {
				continue
			}
			pos = len(seen) - f.Offset
			if pos == limit {
				next := f.Offset + limit
				out.NextOffset = &next
				continue
			}
			seen[id] = pos
			if pos >= 0 {
				out.Items = append(out.Items, SessionInfo{Project: project, Source: e.Source, ID: e.Session})
			}
		}
		if pos >= 0 {
			out.Items[pos].Events++
		}
	}
	return out, nil
}

func SampleRequests(events []core.Event, f QueryFilter) ([]core.Event, error) {
	limit, err := checkPage(0, f.Limit, 10)
	if err != nil {
		return nil, err
	}
	if !f.From.IsZero() && !f.Until.IsZero() && !f.From.Before(f.Until) {
		return nil, errors.New("from timestamp must precede until")
	}
	out := []core.Event{}
	seen := 0
	for _, e := range events {
		if e.Origin != core.OriginHuman || (f.Source != "" && e.Source != f.Source) || !inWindow(e.Time, f.From, f.Until) {
			continue
		}
		seen++
		p := core.PreviewAt(e, 0)
		if seen <= limit {
			out = append(out, p)
		} else if idx := rand.IntN(seen); idx < limit {
			out[idx] = p
		}
	}
	return out, nil
}

type ModelStats struct {
	Replies        int    `json:"replies"`
	AgentTurns     int    `json:"agent_turns"`
	UnknownTurns   int    `json:"unknown_turns"`
	UsageRecords   int    `json:"usage_records"`
	MeasuredTokens *int64 `json:"measured_tokens"`
	EstTokens      *int64 `json:"estimated_tokens"`
}

type SourceStats struct {
	Sessions       int                    `json:"sessions"`
	HumanRequests  int                    `json:"human_requests"`
	Replies        int                    `json:"replies"`
	AgentTurns     int                    `json:"agent_turns"`
	UnknownTurns   int                    `json:"unknown_turns"`
	UsageRecords   int                    `json:"usage_records"`
	MeasuredTokens *int64                 `json:"measured_tokens"`
	EstTokens      *int64                 `json:"estimated_tokens"`
	ClockOrigins   map[string]int         `json:"clock_origins"`
	Models         map[string]*ModelStats `json:"models,omitempty"`
}

type StatsReport struct {
	Project  string                  `json:"project_id"`
	From     string                  `json:"from,omitempty"`
	Until    string                  `json:"until,omitempty"`
	Steering core.SteeringTotals     `json:"steering"`
	Sources  map[string]*SourceStats `json:"sources"`
}

func addTokens(dst **int64, delta int64) error {
	if *dst == nil {
		v := delta
		*dst = &v
		return nil
	}
	if delta < 0 || delta > math.MaxInt64-**dst {
		return errors.New("token count overflow")
	}
	**dst += delta
	return nil
}

// ComputeStats attributes delayed usage events and blank usage models to the
// turn's first agent reply while computing steering turn-length buckets.
func ComputeStats(project string, events []core.Event, source string, from, until time.Time) (StatsReport, error) {
	if !from.IsZero() && !until.IsZero() && !from.Before(until) {
		return StatsReport{}, errors.New("from timestamp must precede until")
	}
	rep := StatsReport{
		Project: project,
		Sources: map[string]*SourceStats{},
	}
	if !from.IsZero() {
		rep.From = from.UTC().Format(time.RFC3339)
	}
	if !until.IsZero() {
		rep.Until = until.UTC().Format(time.RFC3339)
	}

	type turnKey struct{ src, sess, turn string }
	type modelAcc struct {
		replies, usageRecs int
		measured, est      *int64
	}
	type turnAcc struct {
		first         time.Time
		hasReplyModel bool
		defaultModel  string
		activeModel   string
		replies       int
		usageRecs     int
		clocks        map[string]int
		measured, est *int64
		byModel       map[string]*modelAcc
	}

	turns := map[turnKey]*turnAcc{}
	var turnOrder []turnKey
	sessSeen := map[[2]string]bool{}
	sessHumanReqs := map[[2]string]int{}
	sessAgentTurns := map[[2]string]int{}

	getSource := func(src string) *SourceStats {
		ss := rep.Sources[src]
		if ss == nil {
			ss = &SourceStats{ClockOrigins: map[string]int{}}
			rep.Sources[src] = ss
		}
		return ss
	}
	markSession := func(src, sess string) {
		k := [2]string{src, sess}
		if !sessSeen[k] {
			sessSeen[k] = true
			getSource(src).Sessions++
		}
	}

	for _, e := range events {
		if source != "" && e.Source != source {
			continue
		}
		switch e.Origin {
		case core.OriginAgent, core.OriginUsage:
			tk := turnKey{e.Source, e.Session, e.Turn}
			ta := turns[tk]
			if ta == nil {
				ta = &turnAcc{clocks: map[string]int{}, byModel: map[string]*modelAcc{}}
				turns[tk] = ta
				turnOrder = append(turnOrder, tk)
			}
			if ta.first.IsZero() || (ta.replies == 0 && e.Origin == core.OriginAgent) {
				ta.first = e.Time
			}
			if e.Origin == core.OriginAgent {
				ta.replies++
			}
			if e.Model != "" {
				if ta.defaultModel == "" || (!ta.hasReplyModel && e.Origin == core.OriginAgent) {
					ta.defaultModel = e.Model
				}
				if e.Origin == core.OriginAgent {
					ta.hasReplyModel = true
				}
				ta.activeModel = e.Model
			}
			ma := ta.byModel[ta.activeModel]
			if ma == nil {
				ma = &modelAcc{}
				ta.byModel[ta.activeModel] = ma
			}
			if e.Origin == core.OriginAgent {
				ma.replies++
			}
			ta.clocks[e.ClockOrigin()]++
			if e.Usage != nil {
				ta.usageRecs++
				ma.usageRecs++
				if e.Usage.Kind == core.UsageMeasured {
					if err := addTokens(&ta.measured, e.Usage.Tokens); err != nil {
						return StatsReport{}, err
					}
					if err := addTokens(&ma.measured, e.Usage.Tokens); err != nil {
						return StatsReport{}, err
					}
				} else {
					if err := addTokens(&ta.est, e.Usage.Tokens); err != nil {
						return StatsReport{}, err
					}
					if err := addTokens(&ma.est, e.Usage.Tokens); err != nil {
						return StatsReport{}, err
					}
				}
			}
		case core.OriginHuman:
			if !inWindow(e.Time, from, until) {
				continue
			}
			markSession(e.Source, e.Session)
			ss := getSource(e.Source)
			ss.HumanRequests++
			ss.ClockOrigins[e.ClockOrigin()]++
			sessHumanReqs[[2]string{e.Source, e.Session}]++
		}
	}

	for _, tk := range turnOrder {
		ta := turns[tk]
		if !inWindow(ta.first, from, until) {
			continue
		}
		if pending := ta.byModel[""]; pending != nil {
			delete(ta.byModel, "")
			fallback := ta.defaultModel
			if fallback == "" {
				fallback = "unknown"
			}
			dst := ta.byModel[fallback]
			if dst == nil {
				ta.byModel[fallback] = pending
			} else {
				dst.replies += pending.replies
				dst.usageRecs += pending.usageRecs
				if pending.measured != nil {
					if err := addTokens(&dst.measured, *pending.measured); err != nil {
						return StatsReport{}, err
					}
				}
				if pending.est != nil {
					if err := addTokens(&dst.est, *pending.est); err != nil {
						return StatsReport{}, err
					}
				}
			}
		}

		markSession(tk.src, tk.sess)
		sessAgentTurns[[2]string{tk.src, tk.sess}]++
		ss := getSource(tk.src)
		ss.Replies += ta.replies
		ss.AgentTurns++
		ss.UsageRecords += ta.usageRecs
		if ta.measured == nil && ta.est == nil {
			ss.UnknownTurns++
		}
		if ta.measured != nil {
			if err := addTokens(&ss.MeasuredTokens, *ta.measured); err != nil {
				return StatsReport{}, err
			}
		}
		if ta.est != nil {
			if err := addTokens(&ss.EstTokens, *ta.est); err != nil {
				return StatsReport{}, err
			}
		}
		for clk, n := range ta.clocks {
			ss.ClockOrigins[clk] += n
		}
		if len(ta.byModel) > 0 && ss.Models == nil {
			ss.Models = map[string]*ModelStats{}
		}
		for model, ma := range ta.byModel {
			ms := ss.Models[model]
			if ms == nil {
				ms = &ModelStats{}
				ss.Models[model] = ms
			}
			ms.Replies += ma.replies
			ms.UsageRecords += ma.usageRecs
			ms.AgentTurns++
			if ma.measured == nil && ma.est == nil {
				ms.UnknownTurns++
			}
			if ma.measured != nil {
				if err := addTokens(&ms.MeasuredTokens, *ma.measured); err != nil {
					return StatsReport{}, err
				}
			}
			if ma.est != nil {
				if err := addTokens(&ms.EstTokens, *ma.est); err != nil {
					return StatsReport{}, err
				}
			}
		}
	}

	for sk, reqs := range sessHumanReqs {
		if reqs == 0 {
			continue
		}
		rep.Steering.Sessions++
		rep.Steering.HumanRequests += reqs
		rep.Steering.AgentTurns += sessAgentTurns[sk]
		switch {
		case reqs <= 2:
			rep.Steering.ShortSessions1To2++
		case reqs <= 5:
			rep.Steering.MediumSessions3To5++
		default:
			rep.Steering.LongSessions6Plus++
		}
	}
	rep.Steering.Finalize()
	return rep, nil
}
