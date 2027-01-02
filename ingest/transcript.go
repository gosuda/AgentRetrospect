package ingest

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

	"github.com/gosuda/AgentRetrospect/core"
)

type textBlock struct {
	Type               string  `json:"type"`
	Text               *string `json:"text"`
	Synthetic, Ignored bool
}

func (b *textBlock) visibleText() string {
	if b.Type != "text" || b.Text == nil || b.Synthetic || b.Ignored {
		return ""
	}
	return *b.Text
}

type messageContent struct {
	plain  *string
	blocks []textBlock
}

func (c *messageContent) decode(raw json.RawMessage) error {
	if len(raw) > 0 && raw[0] == '"' {
		return json.Unmarshal(raw, &c.plain)
	}
	return json.Unmarshal(raw, &c.blocks)
}

func appendLine(dst *strings.Builder, s string) {
	if s == "" {
		return
	}
	if dst.Len() > 0 {
		dst.WriteByte('\n')
	}
	dst.WriteString(s)
}

func displayTranscriptText(text string, isUser, isCursor bool) (visible string, isQuery bool) {
	text = strings.TrimSpace(text)
	if !isUser || text == "" {
		return text, false
	}
	if isCursor {
		if _, tail, ok := strings.Cut(text, "<user_query>"); ok {
			body, _, closed := strings.Cut(tail, "</user_query>")
			if !closed {
				return "", true
			}
			return strings.TrimSpace(body), true
		}
	}
	if strings.HasPrefix(text, "<timestamp>") || core.IsSyntheticPrompt(text) {
		return "", false
	}
	return text, false
}

func (c *messageContent) visible(isUser, isCursor bool) string {
	if c.plain != nil {
		text, _ := displayTranscriptText(*c.plain, isUser, isCursor)
		return text
	}
	var out strings.Builder
	for i := range c.blocks {
		text, query := displayTranscriptText(c.blocks[i].visibleText(), isUser, isCursor)
		if query {
			return text
		}
		appendLine(&out, text)
	}
	return out.String()
}

var cursorClockPattern = regexp.MustCompile(`^<timestamp>([^<]+) [(]UTC([+-])([0-9]{1,2})(?::([0-9]{2}))?[)]</timestamp>`)

func parseCursorClock(blocks []textBlock) time.Time {
	for i := range blocks {
		b := &blocks[i]
		if b.Type != "text" || b.Text == nil {
			continue
		}
		m := cursorClockPattern.FindStringSubmatch(strings.TrimSpace(*b.Text))
		if m == nil {
			continue
		}
		h, _ := strconv.Atoi(m[3])
		mins, _ := strconv.Atoi(m[4])
		if h > 14 || mins > 59 {
			continue
		}
		offset := (h*60 + mins) * 60
		if m[2] == "-" {
			offset = -offset
		}
		if t, err := time.ParseInLocation("Monday, Jan 2, 2006, 3:04 PM", m[1], time.FixedZone("", offset)); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func decodeClaude(r io.Reader, filePath string, emit func(core.Event) error) error {
	return decodeTranscript(r, filePath, "claude", emit)
}

func decodeCursor(r io.Reader, filePath string, emit func(core.Event) error) error {
	return decodeTranscript(r, filePath, "cursor", emit)
}

func decodeTranscript(r io.Reader, filePath, source string, emit func(core.Event) error) error {
	cursor := source == "cursor"
	if filePath == "" {
		if f, ok := r.(*os.File); ok {
			filePath = f.Name()
		}
	}
	var session, turn, cwd, pathID, cursorProjectSlug string
	var modified, requestTime time.Time
	if filePath != "" {
		clean := filepath.Clean(filePath)
		slash := filepath.ToSlash(clean)
		for _, part := range strings.Split(slash, "/") {
			if strings.EqualFold(part, "subagents") {
				return nil
			}
		}
		if cursor {
			base := filepath.Base(clean)
			if strings.HasSuffix(base, ".jsonl") {
				pathID = strings.TrimSuffix(base, ".jsonl")
			}
			if info, err := os.Stat(clean); err == nil {
				modified = info.ModTime().UTC()
			}
			if _, after, ok := strings.Cut(slash, "/.cursor/projects/"); ok {
				if wsSlug, _, _ := strings.Cut(after, "/"); wsSlug != "" {
					cursorProjectSlug = core.ProjectSlug(wsSlug)
				}
			}
		}
	}

	dec := newJSONDecoder(r)
	parents := map[string]string{}
	recognized := false
	for n := 1; ; n++ {
		var row struct {
			ToolUseResult                                                            json.RawMessage `json:"toolUseResult"`
			Type, Role, UUID, ParentUUID, SessionID, Cwd, AgentID, Subtype           string
			StreamID                                                                 string    `json:"session_id"`
			Timestamp                                                                time.Time `json:"timestamp"`
			Millis                                                                   *int64    `json:"timestamp_ms"`
			IsSidechain, IsMeta, IsCompactSummary, IsSummary, Synthetic, IsSynthetic bool
			Payload                                                                  json.RawMessage `json:"message"`
			Message                                                                  struct {
				Role, Model string
				Content     json.RawMessage
			} `json:"-"`
		}
		err := dec.Decode(&row)
		if err == io.EOF && recognized {
			return nil
		}
		if err != nil {
			return fmt.Errorf("invalid %s transcript at record %d", source, n)
		}
		if row.IsSidechain || row.AgentID != "" {
			recognized = true
			continue
		}
		role := row.Type
		if cursor {
			if row.StreamID != "" {
				if row.SessionID != "" && row.SessionID != row.StreamID {
					return fmt.Errorf("mixed Cursor sessions at record %d", n)
				}
				row.SessionID = row.StreamID
			}
			if role == "" {
				role = row.Role
			}
			if role == "system" && row.Subtype == "init" {
				if session != "" && row.SessionID != session {
					return errors.New("mixed Cursor sessions")
				}
				session, cwd = row.SessionID, row.Cwd
			}
			if row.SessionID == "" {
				row.SessionID = session
			}
		}
		if role != "user" && role != "assistant" {
			continue
		}
		recognized = true
		if json.Unmarshal(row.Payload, &row.Message) != nil {
			return fmt.Errorf("invalid %s message at record %d", source, n)
		}
		if (cursor && row.Role != "" && row.Role != role) || (row.Message.Role != "" && row.Message.Role != role) {
			continue
		}
		if (role == "user" && len(row.ToolUseResult) > 0 && string(row.ToolUseResult) != "null") ||
			row.Subtype == "summary" || row.IsMeta || row.IsCompactSummary || row.IsSummary ||
			row.Synthetic || row.IsSynthetic || row.Message.Model == "<synthetic>" {
			continue
		}
		id := row.SessionID
		if cursor && id == "" {
			id = pathID
		}
		if id == "" || (session != "" && id != session) {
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
		isUser := role == "user"
		var content messageContent
		if raw := row.Message.Content; len(raw) != 0 && content.decode(raw) != nil {
			return fmt.Errorf("invalid %s message blocks at record %d", source, n)
		}
		text := content.visible(isUser, cursor)
		if parent := parents[row.ParentUUID]; parent != "" {
			turn = parent
		}
		if isUser && text != "" {
			turn = eventID
		}
		if !cursor {
			parents[eventID] = turn
		}
		if text == "" || turn == "" {
			continue
		}
		e := core.Event{
			Source: source, Session: session, Workspace: cwd,
			ID: eventID, Turn: turn, Content: text, Time: row.Timestamp, Clock: "native",
			Origin: core.OriginHuman,
		}
		if e.Workspace == "" && cursorProjectSlug != "" {
			e.Project = cursorProjectSlug
		}
		if !isUser {
			e.Origin = core.OriginAgent
			e.Model = row.Message.Model
		}
		if cursor && e.Time.IsZero() {
			if row.Millis != nil {
				e.Time = time.UnixMilli(*row.Millis).UTC()
			} else if isUser {
				e.Clock = "request_clock"
				e.Time = parseCursorClock(content.blocks)
			} else {
				e.Clock = "inherited"
				e.Time = requestTime
			}
		}
		if cursor && isUser {
			requestTime = e.Time
		}
		if cursor && e.Time.IsZero() {
			e.Time = modified
			e.FileTime = true
			e.Clock = "file_mtime"
		}
		if e.Time.IsZero() {
			return fmt.Errorf("missing %s timestamp at record %d", source, n)
		}
		if err := emit(e); err != nil {
			return err
		}
	}
}
