package adapter

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
)

const webJjonkuTurnGap = 90 * time.Second

// WebJjonku groups audit calls into agent activity turns. The audit stream
// does not contain the user's messages, even at a session boundary.
func WebJjonku(r io.Reader, emit func(action.Event) error) error {
	return decodeWebJjonku(r, emit, &Diagnostics{})
}

func decodeWebJjonku(r io.Reader, emit func(action.Event) error, d *Diagnostics) error {
	type chatState struct {
		turn      string
		workspace string
		lastTime  time.Time
		turnSeq   int
	}
	chats := map[string]*chatState{}
	dec := decoder(r)
	for n := 1; ; n++ {
		var rec struct {
			Timestamp  time.Time `json:"timestamp"`
			CallID     string    `json:"callId"`
			ChatID     string    `json:"chatId"`
			Category   string    `json:"category"`
			Tool       string    `json:"tool"`
			Action     string    `json:"action"`
			Status     string    `json:"status"`
			Workspace  string    `json:"workspace"`
			Summary    string    `json:"summary"`
			Error      string    `json:"error"`
			DurationMs int64     `json:"durationMs"`
		}
		err := dec.Decode(&rec)
		if err == io.EOF && n > 1 {
			return nil
		}
		if err != nil || rec.Timestamp.IsZero() {
			return fmt.Errorf("invalid webjjonku audit record %d", n)
		}
		d.record(rec.Tool == "" && rec.Category == "")
		if strings.TrimSpace(rec.Tool) == "" {
			continue
		}

		session := strings.TrimSpace(rec.ChatID)
		if session == "" || session == "default" {
			session = "default-" + rec.Timestamp.UTC().Format("2006-01-02")
		}
		st := chats[session]
		if st == nil {
			st = &chatState{}
			chats[session] = st
		}
		if ws := strings.TrimSpace(rec.Workspace); ws != "" {
			st.workspace = ws
		}
		if st.workspace == "" {
			continue
		}

		baseID := strings.TrimSpace(rec.CallID)
		if baseID == "" {
			baseID = fmt.Sprintf("audit-%d-%09d", rec.Timestamp.Unix(), rec.Timestamp.Nanosecond())
		}

		newTurn := st.turn == "" ||
			rec.Tool == "get_agent_brief" ||
			rec.Tool == "update_plan" ||
			rec.Tool == "session_handoff" ||
			(!st.lastTime.IsZero() && rec.Timestamp.Sub(st.lastTime) >= webJjonkuTurnGap)

		if newTurn {
			st.turnSeq++
			st.turn = fmt.Sprintf("turn-%04d-%s", st.turnSeq, baseID)
		}
		st.lastTime = rec.Timestamp

		status := strings.TrimSpace(rec.Status)
		if status == "" {
			status = "ok"
		}
		var body strings.Builder
		body.WriteString(rec.Tool)
		if rec.Action != "" {
			body.WriteString("(" + strings.TrimSpace(rec.Action) + ")")
		}
		body.WriteString(" [" + status + "]")
		if s := strings.TrimSpace(rec.Summary); s != "" {
			body.WriteString(" " + s)
		}
		if eText := strings.TrimSpace(rec.Error); eText != "" {
			body.WriteString(" error=" + eText)
		}

		aEvent := action.Event{
			Version:    1,
			Source:     "webjjonku",
			Workspace:  st.workspace,
			Session:    session,
			Turn:       st.turn,
			ID:         "a-" + baseID,
			IDOrigin:   "derived",
			Time:       rec.Timestamp,
			TimeOrigin: "native",
			Type:       action.Assistant,
			Content:    body.String(),
		}
		if err := emit(aEvent); err != nil {
			return err
		}
	}
}
