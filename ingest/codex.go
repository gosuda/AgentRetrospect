package ingest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
)

type codexMessage struct {
	Type, ID, Role, Phase, Message string
	ClientID                       string `json:"client_id"`
	Content                        []struct{ Type, Text string }
}

func (m *codexMessage) extractText(origin string) string {
	if m.Phase != "" && m.Phase != "commentary" && m.Phase != "final_answer" {
		return ""
	}
	if len(m.Content) == 0 {
		return filterCodexText(origin, m.Message)
	}
	var b strings.Builder
	for _, part := range m.Content {
		switch part.Type {
		case "text", "Text":
		case "input_text":
			if origin != core.OriginHuman {
				continue
			}
		case "output_text":
			if origin != core.OriginAgent {
				continue
			}
		default:
			continue
		}
		text := filterCodexText(origin, part.Text)
		if text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(text)
	}
	return b.String()
}

func filterCodexText(origin, text string) string {
	text = strings.TrimSpace(text)
	if origin != core.OriginHuman {
		return text
	}
	if _, req, ok := strings.Cut(text, "## My request for Codex:"); ok {
		return strings.TrimSpace(req)
	}
	if core.IsSyntheticPrompt(text) {
		return ""
	}
	for _, pfx := range []string{"<skill>", "<additional_context>", "<developer_instructions>"} {
		if strings.HasPrefix(text, pfx) {
			return ""
		}
	}
	return text
}

type codexTokens struct {
	Total *int64 `json:"total_tokens"`
}

type codexPayload struct {
	codexMessage
	Turn        string `json:"turn_id"`
	Thread      string `json:"thread_id"`
	StartedAt   int64  `json:"started_at"`
	CompletedAt int64  `json:"completed_at_ms"`
	Cwd, Model  string
	Item        codexMessage
	Response    string      `json:"response_id"`
	Usage       codexTokens `json:"usage"`
	ThreadUsage codexTokens `json:"thread_token_usage"`
	Info        struct {
		Total codexTokens `json:"total_token_usage"`
		Last  codexTokens `json:"last_token_usage"`
	}
}

const (
	codexRepFallback = iota + 1
	codexRepDisplay
	codexRepCompleted
)

type codexMirror struct {
	origin, text string
	tokens       int64
}

type codexTurn struct {
	id, fallback string
	mirrors      map[codexMirror][codexRepCompleted + 1]int
}

func (t *codexTurn) add(e core.Event, rep int, emit func(core.Event) error) error {
	if t.mirrors == nil {
		t.mirrors = map[codexMirror][codexRepCompleted + 1]int{}
	}
	k := codexMirror{origin: e.Origin, text: e.Content}
	if e.Usage != nil {
		k.tokens = e.Usage.Tokens
	}
	counts := t.mirrors[k]
	counts[rep]++
	t.mirrors[k] = counts
	for i, n := range counts {
		if i != rep && n >= counts[rep] {
			return nil
		}
	}
	e.Turn = t.id
	if e.Turn == "" {
		if t.fallback == "" || e.Origin == core.OriginHuman {
			t.fallback = e.ID
		}
		e.Turn = t.fallback
	}
	return emit(e)
}

func (t *codexTurn) reset() {
	t.id, t.fallback = "", ""
	clear(t.mirrors)
}

func decodeCodex(r io.Reader, _ string, emit func(core.Event) error) error {
	var meta struct {
		ID           string          `json:"id"`
		Cwd          string          `json:"cwd"`
		Provider     string          `json:"model_provider"`
		Mode         string          `json:"history_mode"`
		Source       json.RawMessage `json:"source"`
		ThreadSource string          `json:"thread_source"`
		Parent       string          `json:"forked_from_id"`
		Boundary     *uint64         `json:"forked_from_ordinal_exclusive"`
		Timestamp    time.Time       `json:"timestamp"`
	}
	var turn codexTurn
	var model string
	var lastTotal *int64
	var inherited bool
	dec := newJSONDecoder(r)
	for n := 1; ; n++ {
		var row struct {
			Type      string          `json:"type"`
			Timestamp time.Time       `json:"timestamp"`
			Ordinal   *uint64         `json:"ordinal"`
			Payload   json.RawMessage `json:"payload"`
			Metadata  json.RawMessage `json:"metadata"`
		}
		err := dec.Decode(&row)
		if err == io.EOF && meta.ID != "" {
			return nil
		}
		if err != nil || row.Type == "" || len(row.Payload) == 0 {
			return fmt.Errorf("invalid Codex rollout at record %d", n)
		}
		if n == 1 {
			if row.Type != "session_meta" || json.Unmarshal(row.Payload, &meta) != nil || meta.ID == "" {
				return errors.New("expected Codex session_meta with id")
			}
			if meta.ThreadSource == "subagent" || (len(meta.Source) > 0 && meta.Source[0] == '{') {
				return nil
			}
			if meta.Timestamp.IsZero() {
				meta.Timestamp = row.Timestamp
			}
			continue
		}
		if row.Type == "session_meta" {
			return errors.New("expected single Codex rollout")
		}
		if meta.Parent != "" && ((meta.Boundary != nil && row.Ordinal != nil && *row.Ordinal < *meta.Boundary) || (!row.Timestamp.IsZero() && row.Timestamp.Before(meta.Timestamp))) {
			continue
		}
		kind := row.Type
		switch row.Type {
		case "event_msg", "response_item":
			var tag struct {
				Type, Role string
				Item       struct{ Type string }
			}
			if json.Unmarshal(row.Payload, &tag) != nil {
				return fmt.Errorf("invalid Codex payload at record %d", n)
			}
			if row.Type == "response_item" {
				if tag.Type != "message" || meta.Mode != "" || len(row.Metadata) > 0 || (tag.Role != "user" && tag.Role != "assistant") {
					continue
				}
			} else {
				switch tag.Type {
				case "item_completed":
					if tag.Item.Type != "UserMessage" && tag.Item.Type != "AgentMessage" {
						continue
					}
				case "user_message", "agent_message", "token_count", "task_started", "turn_started", "task_complete", "turn_complete", "turn_aborted":
				default:
					continue
				}
			}
			kind = tag.Type
		case "turn_context", "token_usage_record":
		default:
			continue
		}

		var p codexPayload
		if json.Unmarshal(row.Payload, &p) != nil {
			return fmt.Errorf("invalid Codex payload at record %d", n)
		}
		if p.Thread != "" && p.Thread != meta.ID {
			continue
		}
		start := kind == "task_started" || kind == "turn_started"
		if start || (p.Turn != "" && turn.id != "" && p.Turn != turn.id) {
			turn.reset()
		}
		if p.Turn != "" {
			turn.id = p.Turn
		}
		if start {
			inherited = meta.Parent != "" && p.StartedAt != 0 && p.StartedAt < meta.Timestamp.Unix()
			continue
		}
		if inherited {
			continue
		}

		e := core.Event{
			Source: "codex", Session: meta.ID, Workspace: meta.Cwd,
			Time: row.Timestamp, Clock: "native", Provider: meta.Provider, Model: model,
			ID: "record-" + strconv.Itoa(n),
		}
		switch kind {
		case "turn_context":
			if p.Cwd != "" {
				meta.Cwd = p.Cwd
			}
			if p.Model != "" {
				model = p.Model
			}
		case "task_complete", "turn_complete", "turn_aborted":
			turn.reset()
		case "token_count", "token_usage_record":
			priority, tokens := codexRepFallback, p.Info.Last.Total
			if kind == "token_usage_record" {
				priority, tokens = codexRepDisplay, p.Usage.Total
				if p.ThreadUsage.Total != nil {
					lastTotal = p.ThreadUsage.Total
				}
				if p.Response != "" {
					e.ID = "usage-" + p.Response
				}
				if p.Model != "" {
					e.Model = p.Model
				}
			} else if total := p.Info.Total.Total; total != nil {
				if lastTotal != nil && *lastTotal == *total {
					continue
				}
				lastTotal = total
			}
			if tokens == nil {
				continue
			}
			e.Origin = core.OriginUsage
			e.Usage = &core.Usage{Kind: core.UsageMeasured, Tokens: *tokens}
			if err := turn.add(e, priority, emit); err != nil {
				return err
			}
		default:
			m, priority := &p.codexMessage, codexRepDisplay
			if kind == "item_completed" {
				m, priority = &p.Item, codexRepCompleted
				if p.CompletedAt > 0 {
					e.Time = time.UnixMilli(p.CompletedAt).UTC()
				}
			} else if kind == "message" {
				priority = codexRepFallback
			}
			e.Origin = core.OriginAgent
			if kind == "user_message" || m.Type == "UserMessage" || m.Role == "user" {
				e.Origin = core.OriginHuman
			}
			e.Content = m.extractText(e.Origin)
			if e.Content == "" {
				continue
			}
			if m.ID != "" {
				e.ID = m.ID
			} else if m.ClientID != "" {
				e.ID = m.ClientID
			}
			if err := turn.add(e, priority, emit); err != nil {
				return err
			}
		}
	}
}
