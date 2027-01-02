package core

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var (
	slugPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	sourcePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

	secretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`),
		regexp.MustCompile(`(?i)\b(?:https?|postgres(?:ql)?|mysql|redis|mongodb(?:\+srv)?)://[^\s/@]+:[^\s/@]+@`),
		regexp.MustCompile(`(?i)\b(?:proxy-)?authorization["']?[ \t]*[:=][ \t]*[^\r\n]*`),
		regexp.MustCompile(`(?i)\bbearer[ \t]+[a-z0-9._~+/=-]+`),
		regexp.MustCompile(`(?i)(?:[\w.-]*(?:api[_-]?key|password|passwd|secret|token|authorization|access[_-]?key|private[_-]?key)|pwd)["']?\s*[:=]\s*(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,;&]+)`),
		regexp.MustCompile(`\b(?:sk-[\w-]{8,}|gh[pousr]_[\w-]{8,}|github_pat_[\w-]{8,}|AIza[\w-]{20,}|(?:AKIA|ASIA)[A-Z0-9]{16}|xox[baprs]-[\w-]+|eyJ[\w-]+\.[\w-]+\.[\w-]+)`),
	}

	pathOrUUIDPattern = regexp.MustCompile(`\x60[^\x60\n]*[/\\][^\x60\n]*\x60|"[^"\n]*[/\\][^"\n]*"|'[^'\n]*[/\\][^'\n]*'|\S*[/\\]\S*|(?i)\b[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\b`)
	wordTokenPattern  = regexp.MustCompile(`[\pL\pN_-]+`)

	chatStylePattern = regexp.MustCompile(`(?i)(?:^|[.!?;:]\s+)(?:please\s+|always\s+|only\s+|항상\s*|반드시\s*)*(?:` +
		`(?:reply|respond|answer)\s+(?:(?:in|using)\s+(?:korean|english|japanese|markdown)\b|briefly|concisely)|` +
		`keep (?:your |all )?(?:answers|replies|responses) (?:short|brief|concise)|` +
		`use (?:a \w+ tone|markdown for (?:answers|replies|responses))|` +
		`(?:[가-힣]+어|한글|국문|영문|마크다운|존댓말|반말)(?:만)?(?:으)?로\s*(?:답변|대답|응답)|` +
		`(?:답변|대답|응답)(?:은|는|을|를)?\s*(?:항상\s*)?(?:[가-힣]+어로|한글로|간결하게|짧게|마크다운으로))`)
)

var syntheticPromptPrefixes = []string{
	"fix:",
	"<!-- coderabbit",
	"@coderabbitai",
	"greptile review",
	"copilot review",
	"<system-reminder>",
	"<instructions>",
	"<environment_context>",
	"<user_instructions>",
	"<turn_aborted>",
	"<subagent_notification>",
	"<user_shell_command>",
	"<local-command-",
	"<command-",
	"<task-notification>",
	"<teammate-message",
	"<environment_details>",
	"<user_info>",
	"<attached_files>",
	"<open_and_recently_viewed_files>",
	"# agents.md instructions",
	"# context from my ide",
	"[request interrupted by user",
	"this session is being continued from a previous conversation",
}

// IsSyntheticPrompt identifies automated review dumps, IDE injections, and
// continuation boilerplate so they never count as genuine human steering.
func IsSyntheticPrompt(content string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(content))
	for _, p := range syntheticPromptPrefixes {
		if strings.HasPrefix(trimmed, p) {
			return true
		}
	}
	return false
}

func IsChatStylePreference(text string) bool {
	return chatStylePattern.MatchString(strings.TrimSpace(text))
}

func Redact(s string) string {
	for _, pattern := range secretPatterns {
		if pattern.MatchString(s) {
			s = pattern.ReplaceAllString(s, "[REDACTED]")
		}
	}
	return s
}

// ScrubForEvaluator strips secrets, file paths, UUIDs, and supplied local/session
// identifiers before text crosses into an external Zone-X evaluator prompt.
func ScrubForEvaluator(text string, ids ...string) string {
	text = Redact(text)
	for _, id := range ids {
		if len(id) > 3 && strings.Contains(text, id) {
			text = strings.ReplaceAll(text, id, "[REDACTED]")
		}
	}
	if pathOrUUIDPattern.MatchString(text) {
		text = pathOrUUIDPattern.ReplaceAllString(text, "[REDACTED]")
	}
	for _, id := range ids {
		if id != "" && len(id) <= 3 && strings.Contains(text, id) {
			return wordTokenPattern.ReplaceAllStringFunc(text, func(word string) string {
				if slices.Contains(ids, word) {
					return "[REDACTED]"
				}
				return word
			})
		}
	}
	return text
}

func ValidID(s string) bool {
	return len(s) > 0 &&
		len(s) <= 4096 &&
		strings.TrimSpace(s) == s &&
		strings.IndexFunc(s, unicode.IsControl) < 0 &&
		Redact(s) == s
}

func ValidSlug(s string) bool {
	return slugPattern.MatchString(s) &&
		!strings.Contains(s, "..") &&
		!strings.HasSuffix(s, ".") &&
		ValidID(s)
}

func ValidSource(s string) bool {
	return sourcePattern.MatchString(s) && ValidSlug(s)
}

func cleanLine(s string, maxBytes int, field string) (string, error) {
	s = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\t", " ").Replace(s)
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%s contains control characters", field)
		}
	}
	s = Redact(strings.Join(strings.Fields(s), " "))
	if s == "" || len(s) > maxBytes {
		return "", fmt.Errorf("%s must be 1-%d bytes", field, maxBytes)
	}
	return s, nil
}
