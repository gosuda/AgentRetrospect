package action

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// ContextPacket deliberately excludes full transcripts and private review notes.
type ContextPacket struct {
	PatternID   string         `json:"pattern_id"`
	Kind        string         `json:"kind"`
	Occurrences int            `json:"occurrences"`
	Sources     map[string]int `json:"sources"`
	Examples    []Exchange     `json:"examples"`
}

type Exchange struct {
	Before  *Evidence `json:"previous_reply,omitempty"`
	Request Evidence  `json:"request"`
	After   *Evidence `json:"last_reply,omitempty"`
}

// Context keeps the end of replies, where questions and outcomes tend to be.
// Adjacency is local to one source and session, and never crosses a date bound.
func Context(events []Event, opts ReportOptions, id string, limit int) (ContextPacket, error) {
	if id == "" || limit < 1 || limit > 50 {
		return ContextPacket{}, errors.New("supply --pattern ID and --limit between 1 and 50")
	}
	opts = ReportOptions{Project: opts.Project, From: opts.From, Until: opts.Until, Min: 1}
	result, err := Analyze(events, opts)
	if err != nil {
		return ContextPacket{}, err
	}
	var packet ContextPacket
	targets := make(map[session]map[string]Evidence)
	for _, p := range result.Patterns {
		if p.ID != id {
			continue
		}
		packet = ContextPacket{PatternID: id, Kind: p.Kind, Occurrences: p.Current.Count, Sources: p.Current.Sources}
		for _, ev := range p.Evidence {
			s := session{ev.Source, ev.Session}
			if targets[s] == nil {
				targets[s] = map[string]Evidence{}
			}
			targets[s][ev.ID] = ev
		}
		break
	}
	if len(targets) == 0 {
		return packet, errors.New("pattern not found in project and window")
	}
	type state struct {
		prior, reply *Event
		turn         string
		index        int
	}
	states := make(map[session]*state)
	var examples []Exchange
	for i := range events {
		e := &events[i]
		s := session{e.Source, e.Session}
		if targets[s] == nil || e.Project != opts.Project || !result.Current.contains(e.Time) {
			continue
		}
		c := states[s]
		if c == nil {
			c = &state{index: -1}
			states[s] = c
		}
		switch e.Type {
		case User:
			c.prior, c.reply, c.turn, c.index = c.reply, nil, e.Turn, -1
			if ev, ok := targets[s][e.ID]; ok {
				c.index = len(examples)
				examples = append(examples, Exchange{Before: replyEvidence(c.prior), Request: ev})
			}
		case Assistant:
			if c.turn != "" && e.Turn != c.turn {
				continue
			}
			c.reply = e
			if c.index >= 0 {
				examples[c.index].After = replyEvidence(e)
			}
		}
	}
	// Prefer the newest example from each source before filling remaining slots.
	seen := map[string]bool{}
	var rest []Exchange
	for i := len(examples) - 1; i >= 0 && len(packet.Examples) < limit; i-- {
		x := examples[i]
		if seen[x.Request.Source] {
			if len(rest) < limit {
				rest = append(rest, x)
			}
			continue
		}
		seen[x.Request.Source] = true
		packet.Examples = append(packet.Examples, x)
	}
	packet.Examples = append(packet.Examples, rest[:min(len(rest), limit-len(packet.Examples))]...)
	return packet, nil
}

func replyEvidence(e *Event) *Evidence {
	if e == nil {
		return nil
	}
	s := strings.TrimSpace(e.Content)
	start := len(s)
	for n := 0; n < 155 && start > 0; n++ {
		_, size := utf8.DecodeLastRuneInString(s[:start])
		start -= size
	}
	if start > 0 {
		s = "…" + s[start:]
	}
	return &Evidence{Source: e.Source, Session: e.Session, Turn: e.Turn, ID: e.ID, Time: e.Time, Window: "current", Excerpt: excerpt(s)}
}
