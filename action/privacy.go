package action

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
)

var sourceName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

var secrets = []*regexp.Regexp{
	regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`(?i)\b(?:https?|postgres(?:ql)?|mysql|redis|mongodb(?:\+srv)?)://[^\s/@]+:[^\s/@]+@`),
	regexp.MustCompile(`(?i)\b(?:proxy-)?authorization["']?[ \t]*[:=][ \t]*[^\r\n]*`),
	regexp.MustCompile(`(?i)\bbearer[ \t]+[a-z0-9._~+/=-]+`),
	regexp.MustCompile(`(?i)(?:[\w.-]*(?:api[_-]?key|password|passwd|secret|token|authorization|access[_-]?key|private[_-]?key)|pwd)["']?\s*[:=]\s*(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,;&]+)`),
	regexp.MustCompile(`\b(?:sk-[\w-]{8,}|gh[pousr]_[\w-]{8,}|github_pat_[\w-]{8,}|AIza[\w-]{20,}|(?:AKIA|ASIA)[A-Z0-9]{16}|xox[baprs]-[\w-]+|eyJ[\w-]+\.[\w-]+\.[\w-]+)`),
}

func Redact(s string) string {
	for _, pattern := range secrets {
		if pattern.MatchString(s) {
			s = pattern.ReplaceAllString(s, "[REDACTED]")
		}
	}
	return s
}

// Reject rather than rewrite sensitive identifiers: masking two keys to the
// same string could silently merge unrelated conversations.
func ValidID(s string) bool {
	return len(s) > 0 && len(s) <= 4096 && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0 && Redact(s) == s
}

func ValidSource(s string) bool { return sourceName.MatchString(s) && ValidID(s) }

// Prepare is the sole transition from an adapter to the persistent store.
func (e *Event) Prepare(source, project string) error {
	if e.Version != 1 || e.Source != source || !ValidSource(source) {
		return errors.New("expected schema_version 1 and the selected source")
	}
	if project != "" {
		e.Project = project
	}
	if e.Project == "" {
		e.Project = e.Workspace
	}
	if !ValidID(e.Project) {
		return errors.New("missing or unsafe project_id; specify --project")
	}
	if !ValidID(e.Session) || !ValidID(e.Turn) || !ValidID(e.ID) || e.Time.IsZero() {
		return errors.New("missing timestamp or invalid session, turn or event ID")
	}
	switch e.TimeOrigin {
	case "", "native", "file_mtime", "request_clock", "inherited", "provided":
	default:
		return errors.New("invalid time origin")
	}
	switch e.IDOrigin {
	case "", "native", "ordinal", "derived", "provided":
	default:
		return errors.New("invalid ID origin")
	}
	e.Time = e.Time.UTC()
	if e.Usage != nil && (e.Usage.Tokens < 0 || (e.Usage.Kind != "measured" && e.Usage.Kind != "estimated")) {
		return errors.New("expected nonnegative measured or estimated usage")
	}
	switch e.Type {
	case User, Assistant:
		if strings.TrimSpace(e.Content) == "" {
			return errors.New("missing message content")
		}
		if e.Type == User && e.Usage != nil {
			return errors.New("attach usage to an assistant message or a usage event")
		}
	case UsageOnly:
		if e.Usage == nil || e.Content != "" {
			return errors.New("usage event requires usage and no content")
		}
	default:
		return errors.New("unsupported event type")
	}
	e.Content = Redact(e.Content)
	e.Workspace = Redact(e.Workspace)
	e.Provider = Redact(e.Provider)
	e.Model = Redact(e.Model)
	return nil
}
