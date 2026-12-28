package adapter

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
)

// Both formats wrap display text in message.content. Decode only text blocks.
type transcriptRow struct {
	ToolUseResult                                                            json.RawMessage
	Type, Role, UUID, ParentUUID, SessionID, Cwd, AgentID, Subtype           string
	StreamID                                                                 string `json:"session_id"`
	Timestamp                                                                time.Time
	Millis                                                                   *int64 `json:"timestamp_ms"`
	IsSidechain, IsMeta, IsCompactSummary, IsSummary, Synthetic, IsSynthetic bool
	Payload                                                                  json.RawMessage `json:"message"`
	Message                                                                  struct {
		Role, Model string
		Content     json.RawMessage
	} `json:"-"`
}

func (r transcriptRow) visible(user, cursor bool) (string, error) {
	raw := r.Message.Content
	if len(raw) == 0 {
		return "", nil
	}
	var blocks []struct {
		Type, Text         string
		Synthetic, Ignored bool
	}
	if raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return "", errors.New("invalid message text")
		}
		return displayText(text, user, cursor), nil
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return "", errors.New("invalid message blocks")
	}
	var parts []string
	for _, b := range blocks {
		if b.Type != "text" || b.Synthetic || b.Ignored {
			continue
		}
		if text := displayText(b.Text, user, cursor); text != "" {
			if user && cursor && strings.Contains(b.Text, "<user_query>") {
				return text, nil
			}
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n"), nil
}

func displayText(text string, user, cursor bool) string {
	text = strings.TrimSpace(text)
	if !user {
		return text
	}
	if cursor {
		if _, tail, ok := strings.Cut(text, "<user_query>"); ok {
			body, _, closed := strings.Cut(tail, "</user_query>")
			if !closed {
				return ""
			}
			return strings.TrimSpace(body)
		}
	}
	for _, prefix := range []string{"<system-reminder>", "<local-command-", "<command-", "<task-notification>", "<teammate-message", "<environment_details>", "<timestamp>", "<user_info>", "<attached_files>", "<open_and_recently_viewed_files>", "[Request interrupted by user", "This session is being continued from a previous conversation"} {
		if strings.HasPrefix(text, prefix) {
			return ""
		}
	}
	return text
}

var cursorClock = regexp.MustCompile(`^<timestamp>([^<]+) [(]UTC([+-])([0-9]{1,2})(?::([0-9]{2}))?[)]</timestamp>`)

// Some local Cursor transcripts have only a minute-precision user clock.
func cursorTime(raw json.RawMessage) time.Time {
	var blocks []struct{ Type, Text string }
	if json.Unmarshal(raw, &blocks) != nil {
		return time.Time{}
	}
	for _, b := range blocks {
		if b.Type != "text" {
			continue
		}
		m := cursorClock.FindStringSubmatch(strings.TrimSpace(b.Text))
		if m == nil {
			continue
		}
		h, _ := strconv.Atoi(m[3])
		minutes, _ := strconv.Atoi(m[4])
		if h > 14 || minutes > 59 {
			continue
		}
		offset := (h*60 + minutes) * 60
		if m[2] == "-" {
			offset = -offset
		}
		if t, err := time.ParseInLocation("Monday, Jan 2, 2006, 3:04 PM", m[1], time.FixedZone("", offset)); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func Claude(r io.Reader, emit func(action.Event) error) error {
	return decodeClaude(r, emit, &Diagnostics{})
}
func decodeClaude(r io.Reader, emit func(action.Event) error, d *Diagnostics) error {
	return transcript(r, "claude", emit, d)
}
func Cursor(r io.Reader, emit func(action.Event) error) error {
	return decodeCursor(r, emit, &Diagnostics{})
}
func decodeCursor(r io.Reader, emit func(action.Event) error, d *Diagnostics) error {
	return transcript(r, "cursor", emit, d)
}

func transcript(r io.Reader, source string, emit func(action.Event) error, d *Diagnostics) error {
	cursor := source == "cursor"
	var session, turn, cwd, pathID string
	var modified, requestTime time.Time
	if f, ok := r.(*os.File); ok {
		path := filepath.Clean(f.Name())
		for _, part := range strings.Split(filepath.ToSlash(path), "/") {
			if strings.EqualFold(part, "subagents") {
				return nil
			}
		}
		base := filepath.Base(path)
		if cursor && strings.HasSuffix(base, ".jsonl") {
			pathID = strings.TrimSuffix(base, ".jsonl")
			if info, err := f.Stat(); err == nil {
				modified = info.ModTime().UTC()
			}
		}
	}
	dec := decoder(r)
	parents := map[string]string{}
	recognized := false
	for n := 1; ; n++ {
		var row transcriptRow
		err := dec.Decode(&row)
		if err == io.EOF && recognized {
			return nil
		}
		if err != nil {
			return fmt.Errorf("invalid %s transcript at record %d", source, n)
		}
		d.record(false)
		if row.IsSidechain || row.AgentID != "" {
			recognized = true
			continue
		}
		role := row.Type
		if cursor {
			if row.StreamID != "" {
				row.SessionID = row.StreamID
			}
			if role == "" {
				role = row.Role
			}
			if role == "system" && row.Subtype == "init" {
				if session != "" && row.SessionID != session {
					return errors.New("mixed Cursor sessions")
				}
				session = row.SessionID
				cwd = row.Cwd
			}
			if row.SessionID == "" {
				row.SessionID = session
			}
		}
		if role != "user" && role != "assistant" {
			switch role {
			case "system", "summary", "progress", "attachment", "file-history-snapshot", "queue-operation", "custom-title", "last-prompt", "permission-mode", "mode", "pr-link", "tool_call", "tool_result", "result", "thinking", "metadata", "turn_ended", "tool":
			default:
				d.Unknown++
			}
			continue
		}
		recognized = true
		if json.Unmarshal(row.Payload, &row.Message) != nil {
			return fmt.Errorf("invalid %s message at record %d", source, n)
		}
		if row.Message.Role != "" && row.Message.Role != role {
			d.Unknown++
			continue
		}
		if (role == "user" && len(row.ToolUseResult) > 0 && string(row.ToolUseResult) != "null") || row.Subtype == "summary" || row.IsMeta || row.IsCompactSummary || row.IsSummary || row.Synthetic || row.IsSynthetic || row.Message.Model == "<synthetic>" {
			continue
		}
		id := row.SessionID
		if cursor && id == "" {
			id = pathID
		}
		if id == "" || session != "" && id != session {
			return fmt.Errorf("missing or mixed %s session at record %d", source, n)
		}
		session = id
		if row.Cwd != "" {
			cwd = row.Cwd
		}
		eventID := row.UUID
		if cursor && eventID == "" {
			eventID = fmt.Sprintf("record-%d", n)
		}
		if eventID == "" {
			return fmt.Errorf("missing message uuid at record %d", n)
		}
		user := role == "user"
		text, err := row.visible(user, cursor)
		if err != nil {
			return err
		}
		if row.unknownContent() {
			if text == "" {
				d.Unknown++
			} else {
				d.Partial++
			}
		}
		if parent := parents[row.ParentUUID]; parent != "" {
			turn = parent
		}
		if user && text != "" {
			turn = eventID
		}
		if !cursor {
			parents[eventID] = turn
		}
		if text == "" || turn == "" {
			continue
		}
		e := action.Event{Version: 1, Source: source, Session: session, Workspace: cwd, ID: eventID, Turn: turn, Content: text, Time: row.Timestamp, Type: action.User}
		e.TimeOrigin = "native"
		e.IDOrigin = "native"
		if row.UUID == "" {
			e.IDOrigin = "ordinal"
		}
		if !user {
			e.Type = action.Assistant
			e.Model = row.Message.Model
		}
		if cursor && e.Time.IsZero() {
			if row.Millis != nil {
				e.Time = time.UnixMilli(*row.Millis).UTC()
			} else if user {
				e.TimeOrigin = "request_clock"
				e.Time = cursorTime(row.Message.Content)
			} else {
				e.TimeOrigin = "inherited"
				e.Time = requestTime
			}
		}
		if cursor && user {
			requestTime = e.Time
		}
		if cursor && e.Time.IsZero() {
			e.Time = modified
			e.FileTime = true
			e.TimeOrigin = "file_mtime"
		}
		if e.Time.IsZero() {
			return fmt.Errorf("missing %s timestamp at record %d", source, n)
		}
		if err := emit(e); err != nil {
			return err
		}
	}
}

func (r transcriptRow) unknownContent() bool {
	raw := r.Message.Content
	if len(raw) == 0 || string(raw) == "null" {
		return true
	}
	if raw[0] == '"' {
		return false
	}
	var parts []struct {
		Type string
		Text *string
	}
	if json.Unmarshal(raw, &parts) != nil || len(parts) == 0 {
		return true
	}
	for _, p := range parts {
		switch p.Type {
		case "text":
			if p.Text == nil {
				return true
			}
		case "thinking", "redacted_thinking", "tool_use", "tool_result", "image", "document", "server_tool_use", "web_search_tool_result":
		default:
			return true
		}
	}
	return false
}
