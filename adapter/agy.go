package adapter

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
)

var agyID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func agyTranscript(name string) bool {
	return name == "transcript.jsonl" || name == "transcript_full.jsonl"
}

// Agy imports a named transcript. The steps themselves contain neither the
// conversation ID nor the project, so retain the native directory layout.
func Agy(r io.Reader, emit func(action.Event) error) error {
	return decodeAgy(r, emit, &Diagnostics{})
}
func decodeAgy(r io.Reader, emit func(action.Event) error, d *Diagnostics) error {
	var path string
	if f, ok := r.(interface{ Name() string }); ok {
		path = f.Name()
	}
	logs := filepath.Dir(path)
	generated := filepath.Dir(logs)
	id := filepath.Base(filepath.Dir(generated))
	if !agyTranscript(filepath.Base(path)) || filepath.Base(logs) != "logs" || filepath.Base(generated) != ".system_generated" || !agyID.MatchString(id) {
		return errors.New("agy requires a file named <conversation-uuid>/.system_generated/logs/transcript.jsonl or transcript_full.jsonl")
	}
	return inspectAgy(r, id, emit, d)
}

func extractAgyWorkspace(content string) string {
	_, body, ok := strings.Cut(content, "<user_information>")
	if !ok {
		return ""
	}
	info, _, ok := strings.Cut(body, "</user_information>")
	if !ok {
		return ""
	}
	var fallback string
	inWorkspaces := false
	for _, rawLine := range strings.Split(strings.ReplaceAll(info, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if dir, ok := strings.CutPrefix(line, "Command Working Directory:"); ok {
			if trimmed := strings.TrimSpace(dir); trimmed != "" {
				return trimmed
			}
		}
		if line == "Active Workspaces:" {
			inWorkspaces = true
			continue
		}
		if inWorkspaces {
			if ws, ok := strings.CutPrefix(line, "- "); ok {
				if trimmed := strings.TrimSpace(ws); trimmed != "" && fallback == "" {
					fallback = trimmed
				}
			} else if line != "" {
				inWorkspaces = false
			}
		}
	}
	return fallback
}

func agySteps(r io.Reader, session string, emit func(action.Event) error) error {
	return inspectAgy(r, session, emit, &Diagnostics{})
}
func inspectAgy(r io.Reader, session string, emit func(action.Event) error, d *Diagnostics) error {
	dec := decoder(r)
	var turn, workspace string
	for n := 1; ; n++ {
		var step struct {
			Source, Type, Status, Content, Model string
			Truncated                            []string  `json:"truncated_fields"`
			Index                                *uint64   `json:"step_index"`
			Time                                 time.Time `json:"created_at"`
			Input                                *uint32   `json:"input_tokens"`
			Output                               *uint32   `json:"output_tokens"`
			Cached                               uint32    `json:"cache_read_tokens"`
		}
		err := dec.Decode(&step)
		if err == io.EOF && n > 1 {
			return nil
		}
		if err != nil || step.Index == nil || step.Time.IsZero() || step.Type == "" {
			return fmt.Errorf("invalid agy transcript record %d", n)
		}
		if step.Source == "SYSTEM" && step.Status == "DONE" && strings.Contains(step.Content, "<user_information>") {
			if ws := extractAgyWorkspace(step.Content); ws != "" {
				workspace = ws
			}
		}
		d.record(step.Type != "GENERIC" && step.Type != "USER_INPUT" && step.Type != "PLANNER_RESPONSE" && step.Source != "TOOL" && step.Source != "SYSTEM")
		user := step.Type == "USER_INPUT" && step.Source == "USER_EXPLICIT"
		if step.Status != "DONE" || (!user && (turn == "" || step.Type != "PLANNER_RESPONSE" || step.Source != "MODEL")) {
			continue
		}
		// A rewind can reuse an earlier index. Use the original creation
		// time as well, never the import time or the message text.
		if slices.Contains(step.Truncated, "content") {
			if user {
				turn = ""
			}
			continue
		}
		id := fmt.Sprintf("step-%012d-%d-%09d", *step.Index, step.Time.Unix(), step.Time.Nanosecond())
		e := action.Event{Version: 1, Source: "agy", Workspace: workspace, Session: session,
			ID: id, Time: step.Time, Turn: turn, Type: action.Assistant}
		if user {
			turn = ""
			// The rest of content can include editor state, settings, skills
			// and other injected context. Never fall back to the whole field.
			body, ok := strings.CutPrefix(strings.TrimSpace(step.Content), "<USER_REQUEST>")
			prompt, _, closed := strings.Cut(body, "</USER_REQUEST>")
			if !ok || !closed || strings.TrimSpace(prompt) == "" {
				continue
			}
			turn = id
			e.Turn, e.Type, e.Content = turn, action.User, strings.TrimSpace(prompt)
		} else {
			e.Model, e.Content = step.Model, step.Content
			if step.Input != nil && step.Output != nil {
				// Transcript (unlike print-mode JSON) separates cached and
				// uncached input on each individual model call.
				total := int64(*step.Input) + int64(step.Cached) + int64(*step.Output)
				e.Usage = &action.Usage{Kind: "measured", Tokens: total}
			}
			if strings.TrimSpace(e.Content) == "" {
				if e.Usage == nil {
					continue
				}
				e.Type, e.Content = action.UsageOnly, ""
			}
		}
		e.IDOrigin = "derived"
		if err := emit(e); err != nil {
			return err
		}
	}
}
