package adapter

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
)

type codexMessage struct {
	Type, ID, Role, Phase, Message string
	ClientID                       string `json:"client_id"`
	Content                        []struct{ Type, Text string }
}

func (m *codexMessage) text(role string) string {
	if m.Phase != "" && m.Phase != "commentary" && m.Phase != "final_answer" {
		return ""
	}
	if len(m.Content) == 0 {
		return codexText(role, m.Message)
	}
	var b strings.Builder
	for _, part := range m.Content {
		switch part.Type {
		case "text", "Text":
		case "input_text":
			if role != action.User {
				continue
			}
		case "output_text":
			if role != action.Assistant {
				continue
			}
		default:
			continue
		}
		text := codexText(role, part.Text)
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

func codexText(role, text string) string {
	text = strings.TrimSpace(text)
	if role != action.User {
		return text
	}
	if _, request, ok := strings.Cut(text, "## My request for Codex:"); ok {
		return strings.TrimSpace(request)
	}
	// Older model-facing histories used the user role for context blocks.
	for _, prefix := range [...]string{
		"# AGENTS.md instructions", "# Context from my IDE", "<INSTRUCTIONS>",
		"<environment_context>", "<user_instructions>", "<turn_aborted>",
		"<subagent_notification>", "<user_shell_command>", "<skill>",
		"<system-reminder>", "<additional_context>", "<developer_instructions>",
	} {
		if strings.HasPrefix(text, prefix) {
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
	Response    string `json:"response_id"`
	Usage       codexTokens
	ThreadUsage codexTokens `json:"thread_token_usage"`
	Info        struct {
		Total codexTokens `json:"total_token_usage"`
		Last  codexTokens `json:"last_token_usage"`
	}
}

const (
	codexFallback  = iota + 1 // legacy response items or usage snapshots
	codexDisplay              // display events or explicit usage records
	codexCompleted            // paginated item_completed
)

// Different representations can arrive in either order. Keep the first copy
// of each occurrence so that a prefix import and a full import agree. Two
// identical requests in the same representation remain distinct events.
type codexTurn struct {
	id, fallback string
	mirrors      map[codexMirror][codexCompleted + 1]int
}

type codexMirror struct {
	kind, text string
	tokens     int64
}

func (t *codexTurn) add(e action.Event, representation int, emit func(action.Event) error) error {
	if t.mirrors == nil {
		t.mirrors = make(map[codexMirror][codexCompleted + 1]int)
	}
	key := codexMirror{kind: e.Type, text: e.Content}
	if e.Usage != nil {
		key.tokens = e.Usage.Tokens
	}
	counts := t.mirrors[key]
	counts[representation]++
	t.mirrors[key] = counts
	for i, n := range counts {
		if i != representation && n >= counts[representation] {
			return nil
		}
	}
	e.Turn = t.id
	if e.Turn == "" {
		if t.fallback == "" || e.Type == action.User {
			t.fallback = e.ID
		}
		e.Turn = t.fallback
	}
	if strings.HasPrefix(e.ID, "record-") {
		e.IDOrigin = "ordinal"
	} else if e.Type == action.UsageOnly {
		e.IDOrigin = "derived"
	}
	return emit(e)
}

func (t *codexTurn) reset() {
	t.id, t.fallback = "", ""
	clear(t.mirrors)
}

// Codex reads one uncompressed rollout from the beginning. Record numbers are
// stable across append-only snapshots when the producer supplied no item ID.
func Codex(r io.Reader, emit func(action.Event) error) error {
	return decodeCodex(r, emit, &Diagnostics{})
}
func decodeCodex(r io.Reader, emit func(action.Event) error, d *Diagnostics) error {
	var meta struct {
		ID, Cwd      string
		Provider     string `json:"model_provider"`
		Mode         string `json:"history_mode"`
		Source       json.RawMessage
		ThreadSource string  `json:"thread_source"`
		Parent       string  `json:"forked_from_id"`
		Boundary     *uint64 `json:"forked_from_ordinal_exclusive"`
		Timestamp    time.Time
	}
	var turn codexTurn
	var model string
	var lastTotal *int64
	var inherited bool
	dec := decoder(r)
	for n := 1; ; n++ {
		var row struct {
			Type      string
			Timestamp time.Time
			Ordinal   *uint64
			Payload   json.RawMessage
			Metadata  json.RawMessage
		}
		err := dec.Decode(&row)
		if err == io.EOF && meta.ID != "" {
			return nil
		}
		if err != nil || row.Type == "" || len(row.Payload) == 0 {
			return fmt.Errorf("invalid Codex rollout at record %d", n)
		}
		d.record(false)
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
			return errors.New("expected one Codex rollout")
		}
		if meta.Parent != "" && ((meta.Boundary != nil && row.Ordinal != nil && *row.Ordinal < *meta.Boundary) || (!row.Timestamp.IsZero() && row.Timestamp.Before(meta.Timestamp))) {
			continue
		}
		// Discriminate before decoding: e.g. a tool's content need not even
		// have the same JSON type as a message's content.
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
				if tag.Type != "message" {
					switch tag.Type {
					case "reasoning", "function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output", "web_search_call", "local_shell_call", "compaction", "ghost_snapshot", "image_generation_call", "tool_search_call", "tool_search_output":
					default:
						d.Unknown++
					}
					continue
				}
				if tag.Role != "user" && tag.Role != "assistant" && tag.Role != "system" && tag.Role != "developer" {
					d.Unknown++
				}
				if meta.Mode != "" || len(row.Metadata) > 0 || (tag.Role != "user" && tag.Role != "assistant") {
					continue
				}
			} else {
				switch tag.Type {
				case "item_completed":
					if tag.Item.Type != "UserMessage" && tag.Item.Type != "AgentMessage" {
						switch tag.Item.Type {
						case "Reasoning", "CommandExecution", "FileChange", "McpToolCall", "WebSearch", "Plan", "ContextCompaction", "ImageGeneration", "CollabAgentToolCall", "DynamicToolCall", "EnteredReviewMode", "ExitedReviewMode":
						default:
							d.Unknown++
						}
						continue
					}
				case "user_message", "agent_message", "token_count", "task_started", "turn_started", "task_complete", "turn_complete", "turn_aborted":
				case "agent_reasoning", "agent_reasoning_raw_content", "exec_command_begin", "exec_command_end", "patch_apply_begin", "patch_apply_end", "turn_diff", "mcp_tool_call_begin", "mcp_tool_call_end", "context_compacted", "thread_rolled_back":
					continue
				default:
					d.Unknown++
					continue
				}
			}
			kind = tag.Type
		case "turn_context", "token_usage_record":
		case "compacted", "session_meta", "thread_started":
			continue
		default:
			d.Unknown++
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
		e := action.Event{Version: 1, Source: "codex", Session: meta.ID, Workspace: meta.Cwd, Time: row.Timestamp, Provider: meta.Provider, Model: model, ID: "record-" + strconv.Itoa(n)}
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
			priority, tokens := codexFallback, p.Info.Last.Total
			if kind == "token_usage_record" {
				priority, tokens = codexDisplay, p.Usage.Total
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
				// Rate limit updates repeat the previous usage snapshot.
				if lastTotal != nil && *lastTotal == *total {
					continue
				}
				lastTotal = total
			}
			if tokens == nil {
				continue
			}
			e.Type, e.Usage = action.UsageOnly, &action.Usage{Kind: "measured", Tokens: *tokens}
			if err := turn.add(e, priority, emit); err != nil {
				return err
			}
		default:
			m, priority := &p.codexMessage, codexDisplay
			if kind == "item_completed" {
				m, priority = &p.Item, codexCompleted
				if p.CompletedAt > 0 {
					e.Time = time.UnixMilli(p.CompletedAt).UTC()
				}
			} else if kind == "message" {
				priority = codexFallback
			}
			e.Type = action.Assistant
			if kind == "user_message" || m.Type == "UserMessage" || m.Role == "user" {
				e.Type = action.User
			}
			e.Content = m.text(e.Type)
			if e.Content == "" {
				if m.Message == "" && len(m.Content) == 0 {
					d.Unknown++
				}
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
