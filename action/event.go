// Package action normalizes events, analyzes patterns and conducts workflow reviews.
package action

import "time"

const (
	User      = "user_message"
	Assistant = "assistant_message"
	UsageOnly = "usage"
)

// Event identifies one source item, not a delivery attempt. IDs are scoped
// to (project, source, session). Time is the original occurrence time.
type Event struct {
	// FileTime marks a transient fallback during native import only.
	FileTime   bool      `json:"-"`
	TimeOrigin string    `json:"time_origin,omitempty"`
	IDOrigin   string    `json:"id_origin,omitempty"`
	Version    int       `json:"schema_version"`
	Source     string    `json:"source"`
	Project    string    `json:"project_id"`
	Workspace  string    `json:"workspace,omitempty"`
	Session    string    `json:"session_id"`
	Turn       string    `json:"turn_id"`
	ID         string    `json:"event_id"`
	Time       time.Time `json:"timestamp"`
	Type       string    `json:"type"`
	Content    string    `json:"content,omitempty"`
	Provider   string    `json:"provider,omitempty"`
	Model      string    `json:"model,omitempty"`
	Usage      *Usage    `json:"usage,omitempty"`
}

// Usage is an incremental total, never a cumulative session counter.
type Usage struct {
	Kind   string `json:"kind"` // measured or estimated
	Tokens int64  `json:"tokens"`
}

func (e Event) Clock() string {
	if e.TimeOrigin == "" {
		return "unknown"
	}
	return e.TimeOrigin
}
