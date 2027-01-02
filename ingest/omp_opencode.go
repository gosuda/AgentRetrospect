package ingest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
)

func messageOrUsage(e *core.Event) bool {
	if strings.TrimSpace(e.Content) != "" {
		return true
	}
	if e.Usage == nil {
		return false
	}
	e.Origin, e.Content = core.OriginUsage, ""
	return true
}

func decodeOMP(r io.Reader, _ string, emit func(core.Event) error) error {
	var session, cwd, forkedAt, lastTurn string
	turns := map[string]string{}
	dec := newJSONDecoder(r)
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
		switch entry.Type {
		case "title":
			continue
		case "session":
			if session != "" || entry.ID == "" {
				return errors.New("expected single OMP session")
			}
			session, cwd, forkedAt = entry.ID, entry.Cwd, entry.ForkedAt
			continue
		}
		if session == "" || entry.ID == "" {
			return errors.New("missing OMP session or entry ID")
		}
		turn := lastTurn
		if entry.ParentID != nil {
			turn = turns[*entry.ParentID]
		}
		m := entry.Message
		isUser := entry.Type == "message" && m.Role == "user" && !m.Synthetic && m.Attribution != "agent" && len(m.ParentIRC) == 0
		if isUser {
			turn = entry.ID
		}
		turns[entry.ID], lastTurn = turn, turn
		if forkedAt != "" {
			if entry.ID == forkedAt {
				forkedAt = ""
			}
			continue
		}
		if entry.Type != "message" || (!isUser && m.Role != "assistant") {
			continue
		}
		if turn == "" {
			turn = entry.ID
		}
		e := core.Event{
			Source: "omp", Workspace: cwd, Session: session,
			ID: entry.ID, Time: entry.Timestamp, Clock: "native", Turn: turn, Origin: core.OriginAgent,
		}
		if isUser {
			e.Origin = core.OriginHuman
		} else {
			e.Provider, e.Model = m.Provider, m.Model
			if n := m.Usage.TotalTokens; n != nil {
				e.Usage = &core.Usage{Kind: core.UsageMeasured, Tokens: *n}
			}
		}
		var content messageContent
		if content.decode(m.Content) != nil {
			return errors.New("invalid OMP content blocks")
		}
		if content.plain != nil {
			e.Content = *content.plain
		} else {
			var b strings.Builder
			for i := range content.blocks {
				appendLine(&b, content.blocks[i].visibleText())
			}
			e.Content = b.String()
		}
		if !messageOrUsage(&e) {
			continue
		}
		if err := emit(e); err != nil {
			return err
		}
	}
}

type openCodeTokens struct {
	Total, Input, Output *int64
	Reasoning            int64
	Cache                struct{ Read, Write int64 }
}

func (t openCodeTokens) usage() *core.Usage {
	if t.Total != nil {
		return &core.Usage{Kind: core.UsageMeasured, Tokens: *t.Total}
	}
	if t.Input == nil || t.Output == nil {
		return nil
	}
	var n int64
	for _, c := range [...]int64{*t.Input, *t.Output, t.Reasoning, t.Cache.Read, t.Cache.Write} {
		if c < 0 || c > math.MaxInt64-n {
			return nil
		}
		n += c
	}
	return &core.Usage{Kind: core.UsageMeasured, Tokens: n}
}

type openCodeMessage struct {
	ID, SessionID, ParentID, Role, Type string
	ProviderID, ModelID                 string
	Model                               struct{ ProviderID, ModelID, ID string }
	Time                                struct{ Created, Completed *int64 }
	Summary                             json.RawMessage
	Finish                              string
	Tokens                              openCodeTokens
}

type openCodePart struct {
	textBlock
	Tokens openCodeTokens
}

func decodeOpenCode(r io.Reader, _ string, emit func(core.Event) error) error {
	var data struct {
		Info struct {
			ID, Directory, ParentID string
			Location                struct{ Directory string }
			Time                    struct{ Created *int64 }
			Fork                    struct{ SessionID string }
		}
		Messages []struct {
			Info  openCodeMessage
			Parts []openCodePart
			openCodeMessage
			Text    string
			Content []openCodePart
		}
	}
	dec := newJSONDecoder(r)
	if dec.Decode(&data) != nil || dec.Decode(new(struct{})) != io.EOF || data.Info.ID == "" || data.Messages == nil {
		return errors.New("expected complete OpenCode session export with info.id and messages")
	}
	if data.Info.ParentID != "" && data.Info.Fork.SessionID == "" {
		return nil
	}
	workspace := data.Info.Directory
	if workspace == "" {
		workspace = data.Info.Location.Directory
	}
	var turn string
	for idx := range data.Messages {
		row := &data.Messages[idx]
		m, parts, role := &row.Info, row.Parts, row.Info.Role
		flat := role == ""
		if flat {
			m, parts, role = &row.openCodeMessage, row.Content, row.Type
		}
		if role != "user" && role != "assistant" {
			continue
		}
		if m.ID == "" || m.Time.Created == nil || (m.SessionID != "" && m.SessionID != data.Info.ID) {
			return fmt.Errorf("invalid OpenCode message identity at message %d", idx+1)
		}
		if flat && m.Role != "" && m.Role != role {
			continue
		}
		if start := data.Info.Time.Created; start != nil && *m.Time.Created < *start {
			continue
		}
		e := core.Event{
			Source: "opencode", Session: data.Info.ID, Workspace: workspace,
			ID: m.ID, Time: time.UnixMilli(*m.Time.Created).UTC(), Clock: "native",
			Provider: m.Model.ProviderID, Model: m.Model.ModelID,
		}
		if e.Model == "" {
			e.Model = m.Model.ID
		}
		if role == "user" {
			e.Origin, e.Turn = core.OriginHuman, m.ID
		} else {
			if string(m.Summary) == "true" || (m.Time.Completed == nil && m.Finish == "") {
				continue
			}
			e.Origin, e.Usage = core.OriginAgent, m.Tokens.usage()
			if !flat {
				e.Provider, e.Model = m.ProviderID, m.ModelID
			}
			e.Turn = m.ParentID
		}
		if e.Turn == "" {
			e.Turn = turn
		}
		if e.Turn == "" {
			e.Turn = m.ID
		}
		var text strings.Builder
		hasTextPart := false
		for i := range parts {
			part := &parts[i]
			if part.Type == "step-finish" && e.Origin == core.OriginAgent && e.Usage == nil {
				e.Usage = part.Tokens.usage()
			}
			if part.Type == "text" {
				hasTextPart = true
				appendLine(&text, part.visibleText())
			}
		}
		e.Content = text.String()
		if flat && e.Origin == core.OriginHuman && !hasTextPart {
			e.Content = row.Text
		}
		if !messageOrUsage(&e) {
			continue
		}
		if e.Origin == core.OriginHuman {
			turn = e.ID
		}
		if err := emit(e); err != nil {
			return err
		}
	}
	return nil
}

// decodeJSONL reads canonical JSONL events (accepting either "origin" or v1 "type").
func decodeJSONL(source string, r io.Reader, emit func(core.Event) error) error {
	dec := newJSONDecoder(r)
	for i := 1; ; i++ {
		var row struct {
			Project   string    `json:"project_id"`
			Workspace string    `json:"workspace"`
			Source    string    `json:"source"`
			Session   string    `json:"session_id"`
			Turn      string    `json:"turn_id"`
			ID        string    `json:"event_id"`
			Time      time.Time `json:"timestamp"`
			Clock     string    `json:"clock"`
			Origin    string    `json:"origin"`
			LegacyTyp string    `json:"type"`
			Provider  string    `json:"provider"`
			Model     string    `json:"model"`
			Content   string    `json:"content"`
			Usage     *struct {
				Kind   string `json:"kind"`
				Tokens *int64 `json:"tokens"`
			} `json:"usage"`
		}
		err := dec.Decode(&row)
		if err == io.EOF {
			if i == 1 {
				return errors.New("empty JSONL event stream")
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("invalid JSONL at line %d: %w", i, err)
		}
		if row.Source != "" && row.Source != source {
			return fmt.Errorf("line %d: source %q does not match %q", i, row.Source, source)
		}
		origin := row.Origin
		if origin == "" {
			switch row.LegacyTyp {
			case "user_message":
				origin = core.OriginHuman
			case "assistant_message":
				origin = core.OriginAgent
			case "usage":
				origin = core.OriginUsage
			}
		}
		ev := core.Event{
			Project:   row.Project,
			Workspace: row.Workspace,
			Source:    source,
			Session:   row.Session,
			Turn:      row.Turn,
			ID:        row.ID,
			Time:      row.Time,
			Clock:     row.Clock,
			Origin:    origin,
			Provider:  row.Provider,
			Model:     row.Model,
			Content:   row.Content,
		}
		if row.Usage != nil {
			if row.Usage.Tokens == nil {
				return fmt.Errorf("line %d: usage requires tokens", i)
			}
			ev.Usage = &core.Usage{Kind: row.Usage.Kind, Tokens: *row.Usage.Tokens}
		}
		if err := emit(ev); err != nil {
			return err
		}
	}
}
