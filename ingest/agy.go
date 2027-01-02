package ingest

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
)

var agyUUIDPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func decodeAgy(r io.Reader, filePath string, emit func(core.Event) error) error {
	if filePath == "" {
		if f, ok := r.(interface{ Name() string }); ok {
			filePath = f.Name()
		}
	}
	logs := filepath.Dir(filePath)
	generated := filepath.Dir(logs)
	session := filepath.Base(filepath.Dir(generated))
	base := filepath.Base(filePath)
	if (base != "transcript.jsonl" && base != "transcript_full.jsonl") ||
		filepath.Base(logs) != "logs" || filepath.Base(generated) != ".system_generated" ||
		!agyUUIDPattern.MatchString(session) {
		return errors.New("agy requires <conversation-uuid>/.system_generated/logs/transcript[_full].jsonl")
	}
	return decodeAgySteps(r, session, emit)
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

func decodeAgySteps(r io.Reader, session string, emit func(core.Event) error) error {
	dec := newJSONDecoder(r)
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
		isUser := step.Type == "USER_INPUT" && step.Source == "USER_EXPLICIT"
		if step.Status != "DONE" || (!isUser && (turn == "" || step.Type != "PLANNER_RESPONSE" || step.Source != "MODEL")) {
			continue
		}
		if slices.Contains(step.Truncated, "content") {
			if isUser {
				turn = ""
			}
			continue
		}
		id := fmt.Sprintf("step-%012d-%d-%09d", *step.Index, step.Time.Unix(), step.Time.Nanosecond())
		e := core.Event{
			Source: "agy", Workspace: workspace, Session: session,
			ID: id, Time: step.Time, Clock: "native", Turn: turn, Origin: core.OriginAgent,
		}
		if e.Workspace == "" {
			e.Project = "agy:" + session
		}
		if isUser {
			turn = ""
			body, ok := strings.CutPrefix(strings.TrimSpace(step.Content), "<USER_REQUEST>")
			prompt, _, closed := strings.Cut(body, "</USER_REQUEST>")
			if !ok || !closed || strings.TrimSpace(prompt) == "" {
				continue
			}
			turn = id
			e.Turn, e.Origin, e.Content = turn, core.OriginHuman, strings.TrimSpace(prompt)
		} else {
			e.Model, e.Content = step.Model, step.Content
			if step.Input != nil && step.Output != nil {
				total := int64(*step.Input) + int64(step.Cached) + int64(*step.Output)
				e.Usage = &core.Usage{Kind: core.UsageMeasured, Tokens: total}
			}
			if strings.TrimSpace(e.Content) == "" {
				if e.Usage == nil {
					continue
				}
				e.Origin, e.Content = core.OriginUsage, ""
			}
		}
		if err := emit(e); err != nil {
			return err
		}
	}
}
