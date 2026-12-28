package adapter

import (
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
)

// OMP reads the session JSONL itself, not a rendered or model-facing transcript.
func OMP(r io.Reader, emit func(action.Event) error) error {
	return decodeOMP(r, emit, &Diagnostics{})
}
func decodeOMP(r io.Reader, emit func(action.Event) error, d *Diagnostics) error {
	var session, cwd, forkedAt, lastTurn string
	turns := make(map[string]string)
	dec := decoder(r)
	for {
		var entry struct {
			Type, ID, Cwd, ForkedAt string
			ParentID                *string
			Timestamp               time.Time
			Message                 struct {
				Role, Provider, Model, Attribution string
				Content, ParentIRC                 json.RawMessage
				Synthetic                          bool
				Usage                              struct{ TotalTokens *int64 }
			}
		}
		err := dec.Decode(&entry)
		if err == io.EOF {
			if session == "" || forkedAt != "" {
				return errors.New("missing OMP session header or fork boundary")
			}
			return nil
		}
		if err != nil {
			return errors.New("invalid OMP session record")
		}
		d.record(!slices.Contains([]string{"title", "session", "message", "compaction", "branch_summary", "model_change", "thinking_level_change", "custom", "custom_message", "label", "session_info"}, entry.Type))
		switch entry.Type {
		case "title": // Fixed-width title slot before the session header.
			continue
		case "session":
			if session != "" || entry.ID == "" {
				return errors.New("expected one OMP session")
			}
			session, cwd, forkedAt = entry.ID, entry.Cwd, entry.ForkedAt
			continue
		}
		if session == "" || entry.ID == "" {
			return errors.New("missing OMP session or entry ID")
		}
		// Messages on a branch inherit the closest user turn through non-message
		// parents (e.g. compaction, tool results, model changes).
		turn := lastTurn
		if entry.ParentID != nil {
			turn = turns[*entry.ParentID]
		}
		m := entry.Message
		if entry.Type == "message" && !slices.Contains([]string{"user", "assistant", "toolResult", "tool", "system", "custom", "bashExecution"}, m.Role) {
			d.Unknown++
		}
		user := entry.Type == "message" && m.Role == "user" && !m.Synthetic && m.Attribution != "agent" && len(m.ParentIRC) == 0
		if user {
			turn = entry.ID
		}
		turns[entry.ID], lastTurn = turn, turn
		if forkedAt != "" {
			if entry.ID == forkedAt {
				forkedAt = ""
			}
			continue
		}
		if entry.Type != "message" || (!user && m.Role != "assistant") {
			continue
		}
		if turn == "" {
			turn = entry.ID
		}
		e := action.Event{Version: 1, Source: "omp", Workspace: cwd, Session: session,
			ID: entry.ID, Time: entry.Timestamp, Turn: turn, Type: action.Assistant}
		if user {
			e.Type = action.User
		} else {
			e.Provider, e.Model = m.Provider, m.Model
			if n := m.Usage.TotalTokens; n != nil {
				e.Usage = &action.Usage{Kind: "measured", Tokens: *n}
			}
		}
		if len(m.Content) > 0 && m.Content[0] == '"' {
			if json.Unmarshal(m.Content, &e.Content) != nil {
				return errors.New("invalid OMP message text")
			}
		} else {
			var blocks []struct{ Type, Text string }
			if json.Unmarshal(m.Content, &blocks) != nil {
				return errors.New("invalid OMP content blocks")
			}
			var text strings.Builder
			for _, block := range blocks {
				if block.Type != "text" {
					continue
				}
				if text.Len() > 0 {
					text.WriteByte('\n')
				}
				text.WriteString(block.Text)
			}
			e.Content = text.String()
		}
		if strings.TrimSpace(e.Content) == "" {
			if e.Usage == nil {
				continue
			}
			e.Type, e.Content = action.UsageOnly, ""
		}
		if err := emit(e); err != nil {
			return err
		}
	}
}
