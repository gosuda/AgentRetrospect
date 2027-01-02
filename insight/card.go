// Package insight manages a Git-backed vault of engineering judgments by owner,
// syncs active rules to host configurations, measures post-rule recurrence against Store,
// and retires mechanized rules from prompt budgets.
package insight

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/store"
)

const (
	ScopeGlobal  = "global"
	ScopeTrait   = "trait"
	ScopeProject = "project"

	StateCandidate  = "candidate"
	StateActive     = "active"
	StateMechanized = "mechanized"

	RoleImplementer = "implementer"
	RoleVerifier    = "verifier"

	MaxCardsPerTopic     = 20
	MaxActiveGlobalCards = 12
)

func ValidRole(role string) bool {
	return role == "" || role == RoleImplementer || role == RoleVerifier
}

var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

func ValidSlug(s string) bool {
	return slugPattern.MatchString(s) &&
		!strings.Contains(s, "..") &&
		!strings.HasSuffix(s, ".") &&
		action.ValidID(s)
}

// ProjectSlug maps a workspace path, Git remote, or project identifier to a portable filename slug.
func ProjectSlug(projectID string) string {
	projectID = strings.TrimSpace(projectID)
	if ValidSlug(projectID) {
		return projectID
	}
	norm := strings.ReplaceAll(projectID, `\`, "/")
	norm = strings.TrimRight(norm, "/")
	norm = strings.TrimSuffix(norm, ".git")
	if idx := strings.LastIndexByte(norm, '/'); idx >= 0 && idx+1 < len(norm) {
		norm = norm[idx+1:]
	}
	if idx := strings.LastIndexByte(norm, ':'); idx >= 0 && idx+1 < len(norm) {
		norm = norm[idx+1:]
	}
	norm = strings.ToLower(norm)
	var b strings.Builder
	lastDash := false
	for _, r := range norm {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.'
		if ok {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := b.String()
	for strings.Contains(out, "..") {
		out = strings.ReplaceAll(out, "..", "-")
	}
	out = strings.Trim(out, "._-")
	if len(out) > 64 {
		out = strings.Trim(out[:64], "._-")
	}
	if !ValidSlug(out) {
		return "project"
	}
	return out
}

var monorepoDomains = []string{
	"web", "net", "ipc", "storage", "crypto",
	"ai", "devtools", "corp", "third_party", "experimental",
}

// IsMonorepoDomain reports whether seg names a top-level gosuda/0 domain directory.
func IsMonorepoDomain(seg string) bool {
	return slices.Contains(monorepoDomains, seg)
}

// MonorepoPrefix normalizes a relative path under gosuda/0 to its canonical //<domain>/<project> prefix.
func MonorepoPrefix(rel string) string {
	norm := strings.Trim(strings.ReplaceAll(strings.TrimSpace(rel), `\`, "/"), "/")
	if norm == "" {
		return ""
	}
	cleaned := path.Clean(norm)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return ""
	}
	parts := strings.Split(cleaned, "/")
	if len(parts) < 2 || !IsMonorepoDomain(parts[0]) {
		return ""
	}
	depth := 2
	if (parts[0] == "experimental" || (parts[0] == "ipc" && parts[1] == "hqq")) && len(parts) >= 3 {
		depth = 3
	}
	prefix := "//" + strings.Join(parts[:depth], "/")
	if !action.ValidID(prefix) {
		return ""
	}
	return prefix
}

// IsLocalPath reports whether raw looks like an OS filesystem path rather than a portable repo/project ID.
func IsLocalPath(raw string) bool {
	s := strings.TrimSpace(raw)
	if len(s) >= 3 && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) && s[1] == ':' && (s[2] == '/' || s[2] == '\\') {
		return true
	}
	if strings.HasPrefix(s, `\\`) {
		return true
	}
	if strings.HasPrefix(s, "//") {
		rest := strings.TrimPrefix(s, "//")
		first, _, _ := strings.Cut(rest, "/")
		return !IsMonorepoDomain(first)
	}
	return strings.HasPrefix(s, "/") || strings.Contains(s, `\`)
}

// IsScratchProject reports whether raw points to an OS temporary directory or an unbound
// per-conversation UUID placeholder (such as agy:<uuid>) rather than a real project.
func IsScratchProject(raw string) bool {
	norm := strings.ToLower(strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/"))
	if norm == "tmp" || norm == "temp" || norm == "/tmp" || norm == "/private/tmp" || norm == "/var/tmp" ||
		strings.HasPrefix(norm, "/tmp/") || strings.HasPrefix(norm, "/private/tmp/") ||
		strings.HasPrefix(norm, "/var/tmp/") || strings.HasPrefix(norm, "/var/folders/") ||
		strings.Contains(norm, "/appdata/local/temp") ||
		strings.HasPrefix(norm, "agy:") {
		return true
	}
	return false
}

// CanonicalProject normalizes a Git remote URL, monorepo path, or workstation path into a
// privacy-safe, portable project identifier (never retaining local drive letters or user home paths).
func CanonicalProject(raw string) string {
	s := action.Redact(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "//") {
		if mp := MonorepoPrefix(strings.TrimPrefix(s, "//")); mp != "" {
			return mp
		}
	}
	if strings.Contains(s, "://") || (strings.Contains(s, "@") && strings.Contains(s, ":") && !IsLocalPath(s)) {
		uStr := s
		if !strings.Contains(uStr, "://") {
			if host, repo, ok := strings.Cut(uStr, ":"); ok {
				uStr = "ssh://" + host + "/" + repo
			}
		}
		if u, err := url.Parse(uStr); err == nil && u.Hostname() != "" && u.Path != "" {
			repo := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
			if repo != "" {
				id := strings.ToLower(u.Hostname()) + "/" + repo
				if action.ValidID(id) {
					return id
				}
			}
		}
	}
	if IsLocalPath(s) {
		norm := strings.Trim(strings.ReplaceAll(s, `\`, "/"), "/")
		parts := strings.Split(norm, "/")
		for i := 0; i+2 < len(parts); i++ {
			base := strings.ToLower(parts[i])
			if (base == "gosuda-0" || base == "0") && IsMonorepoDomain(parts[i+1]) {
				if mp := MonorepoPrefix(strings.Join(parts[i+1:], "/")); mp != "" {
					return mp
				}
			}
		}
		return ProjectSlug(s)
	}
	norm := strings.TrimSuffix(strings.Trim(strings.ReplaceAll(s, `\`, "/"), "/"), ".git")
	if !action.ValidID(norm) {
		return ProjectSlug(s)
	}
	return norm
}

func scopeDir(scope string) (string, error) {
	switch scope {
	case ScopeGlobal:
		return "global", nil
	case ScopeTrait:
		return "traits", nil
	case ScopeProject:
		return "projects", nil
	default:
		return "", errors.New("scope must be global, trait or project")
	}
}

func scopeOrder(scope string) int {
	switch scope {
	case ScopeGlobal:
		return 0
	case ScopeTrait:
		return 1
	case ScopeProject:
		return 2
	default:
		return 3
	}
}

// Evidence points back to a 1st-stage Pebble message without copying raw transcript text.
// Proof optionally records the failing reproduction check or test that validated an independent
// verifier finding in a no-human-review workflow.
type Evidence struct {
	Project string `json:"project_id,omitempty"`
	Source  string `json:"source"`
	Session string `json:"session_id"`
	Turn    string `json:"turn_id"`
	ID      string `json:"event_id"`
	Proof   string `json:"proof,omitempty"`
}

func (e Evidence) sameCitation(other Evidence) bool {
	return e.Project == other.Project &&
		e.Source == other.Source &&
		e.Session == other.Session &&
		e.Turn == other.Turn &&
		e.ID == other.ID
}

// Card is one engineering judgment tracked across its closed-loop lifecycle:
// candidate -> active (injected into prompts) -> mechanized (enforced by lint/test, retired from prompts).
// Impact names the engineering concern; Verify describes how to falsify the invariant.
type Card struct {
	User            string     `json:"user,omitempty"`
	Scope           string     `json:"scope"`
	Topic           string     `json:"topic"`
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	Impact          string     `json:"impact"`
	Rule            string     `json:"rule"`
	Rejected        string     `json:"rejected"`
	Trigger         string     `json:"trigger"`
	Verify          string     `json:"verify"`
	State           string     `json:"state,omitempty"`
	AppliedAt       string     `json:"applied_at,omitempty"`
	Watch           []string   `json:"watch,omitempty"`
	EnforcedBy      string     `json:"enforced_by,omitempty"`
	Evidence        []Evidence `json:"evidence"`
	Counterexamples []Evidence `json:"counterexamples,omitempty"`
}

// Scope determines where a judgment applies, never whether it qualifies.
// Reject direct chat instructions even when mislabeled as an engineering concern.
// Do not ban language names, Markdown, or response formats in product contracts.
var chatDirective = regexp.MustCompile(`(?i)(?:^|[.!?;:]\s+)(?:please\s+|always\s+|only\s+|항상\s*|반드시\s*)*(?:` +
	`(?:reply|respond|answer)\s+(?:(?:in|using)\s+(?:korean|english|markdown)\b|briefly|concisely)|` +
	`keep (?:your |all )?(?:answers|replies|responses) (?:short|brief|concise)|` +
	`use (?:a \w+ tone|markdown for (?:answers|replies|responses))|` +
	`(?:[가-힣]+어|한글|국문|영문|마크다운|존댓말|반말)(?:만)?(?:으)?로\s*(?:답변|대답|응답)|` +
	`(?:답변|대답|응답)(?:은|는|을|를)?\s*(?:항상\s*)?(?:[가-힣]+어로|한글로|간결하게|짧게|마크다운으로))`)

func (c *Card) validateJudgment() error {
	switch c.Impact {
	case "correctness", "reliability", "security", "performance", "maintainability", "verification":
	default:
		return errors.New("impact must be correctness, reliability, security, performance, maintainability or verification")
	}
	if strings.TrimSpace(c.Verify) == "" {
		return errors.New("verify must describe an observable engineering check")
	}
	for _, text := range []string{c.Title, c.Rule, c.Trigger, c.Verify, c.Rejected} {
		if chatDirective.MatchString(strings.TrimSpace(text)) {
			return errors.New("conversation preferences are not engineering judgments")
		}
	}
	return nil
}

func cleanLine(s string, maxBytes int, field string) (string, error) {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%s contains control characters", field)
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	s = action.Redact(s)
	if s == "" || len(s) > maxBytes {
		return "", fmt.Errorf("%s must be 1-%d bytes", field, maxBytes)
	}
	return s, nil
}

func normalizeTimestamp(raw string, fallback time.Time) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return fallback.UTC().Format(time.RFC3339), nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return "", errors.New("applied_at must be an RFC 3339 timestamp")
	}
	t = t.UTC()
	if t.IsZero() || t.Year() < 1 || t.Year() > 9999 {
		return "", errors.New("applied_at timestamp out of range")
	}
	return t.Format(time.RFC3339Nano), nil
}

func normalizeCard(defaultUser string, c Card, targetState string, now time.Time) (Card, error) {
	if c.User == "" {
		c.User = defaultUser
	}
	if !ValidSlug(c.User) {
		return Card{}, errors.New("invalid user handle")
	}
	if _, err := scopeDir(c.Scope); err != nil {
		return Card{}, err
	}
	if c.Scope == ScopeProject && !ValidSlug(c.Topic) && strings.TrimSpace(c.Topic) != "" {
		c.Topic = ProjectSlug(c.Topic)
	}
	if !ValidSlug(c.Topic) {
		return Card{}, errors.New("invalid topic slug")
	}
	if !ValidSlug(c.ID) {
		return Card{}, errors.New("invalid card id slug")
	}
	var err error
	if c.Title, err = cleanLine(c.Title, 200, "title"); err != nil {
		return Card{}, err
	}
	if c.Rule, err = cleanLine(c.Rule, 2048, "rule"); err != nil {
		return Card{}, err
	}
	if c.Rejected, err = cleanLine(c.Rejected, 2048, "rejected"); err != nil {
		return Card{}, err
	}
	if c.Trigger, err = cleanLine(c.Trigger, 2048, "trigger"); err != nil {
		return Card{}, err
	}
	if c.Verify, err = cleanLine(c.Verify, 2048, "verify"); err != nil {
		return Card{}, err
	}
	if err := c.validateJudgment(); err != nil {
		return Card{}, err
	}

	state := targetState
	if state == "" {
		state = c.State
	}
	if state == "" {
		state = StateActive
	}
	switch state {
	case StateCandidate, StateActive, StateMechanized:
		c.State = state
	default:
		return Card{}, errors.New("state must be candidate, active or mechanized")
	}

	if c.State == StateMechanized {
		if c.EnforcedBy, err = cleanLine(c.EnforcedBy, 512, "enforced_by"); err != nil {
			return Card{}, errors.New("mechanized card requires enforced_by (test, linter, or check path)")
		}
	} else if strings.TrimSpace(c.EnforcedBy) != "" {
		if c.EnforcedBy, err = cleanLine(c.EnforcedBy, 512, "enforced_by"); err != nil {
			return Card{}, err
		}
	}

	if c.AppliedAt, err = normalizeTimestamp(c.AppliedAt, now); err != nil {
		return Card{}, err
	}

	if len(c.Watch) > 8 {
		return Card{}, errors.New("watch supports at most 8 word-prefix queries")
	}
	if len(c.Watch) > 0 {
		cleanWatch := make([]string, 0, len(c.Watch))
		for _, w := range c.Watch {
			cw, err := cleanLine(w, 128, "watch")
			if err != nil {
				return Card{}, err
			}
			if _, err := store.ParseWords(cw); err != nil {
				return Card{}, fmt.Errorf("invalid watch word query %q: %w", cw, err)
			}
			if !slices.Contains(cleanWatch, cw) {
				cleanWatch = append(cleanWatch, cw)
			}
		}
		c.Watch = cleanWatch
	}

	if len(c.Evidence) == 0 || len(c.Evidence) > 50 {
		return Card{}, errors.New("supply 1-50 evidence references")
	}
	if len(c.Evidence)+len(c.Counterexamples) > 50 {
		return Card{}, errors.New("use at most 50 total evidence and counterexample citations")
	}
	dedup := make([]Evidence, 0, len(c.Evidence))
	for _, ev := range c.Evidence {
		ev.Project = CanonicalProject(ev.Project)
		if strings.TrimSpace(ev.Proof) != "" {
			if ev.Proof, err = cleanLine(ev.Proof, 512, "proof"); err != nil {
				return Card{}, err
			}
		} else {
			ev.Proof = ""
		}
		if !action.ValidID(ev.Project) || !action.ValidSource(ev.Source) || !action.ValidID(ev.Session) || !action.ValidID(ev.Turn) || !action.ValidID(ev.ID) {
			return Card{}, errors.New("evidence requires valid project_id, source, session_id, turn_id and event_id")
		}
		if idx := slices.IndexFunc(dedup, func(prev Evidence) bool { return prev.sameCitation(ev) }); idx >= 0 {
			if dedup[idx].Proof == "" && ev.Proof != "" {
				dedup[idx].Proof = ev.Proof
			}
		} else {
			dedup = append(dedup, ev)
		}
	}
	c.Evidence = dedup

	if len(c.Counterexamples) > 0 {
		dedupCounter := make([]Evidence, 0, len(c.Counterexamples))
		for _, ce := range c.Counterexamples {
			ce.Project = CanonicalProject(ce.Project)
			if strings.TrimSpace(ce.Proof) != "" {
				if ce.Proof, err = cleanLine(ce.Proof, 512, "proof"); err != nil {
					return Card{}, err
				}
			} else {
				ce.Proof = ""
			}
			if !action.ValidID(ce.Project) || !action.ValidSource(ce.Source) || !action.ValidID(ce.Session) || !action.ValidID(ce.Turn) || !action.ValidID(ce.ID) {
				return Card{}, errors.New("counterexamples require valid project_id, source, session_id, turn_id and event_id")
			}
			if slices.ContainsFunc(c.Evidence, func(ev Evidence) bool { return ev.sameCitation(ce) }) {
				return Card{}, errors.New("evidence and counterexamples must not cite the same message")
			}
			if idx := slices.IndexFunc(dedupCounter, func(prev Evidence) bool { return prev.sameCitation(ce) }); idx >= 0 {
				if dedupCounter[idx].Proof == "" && ce.Proof != "" {
					dedupCounter[idx].Proof = ce.Proof
				}
			} else {
				dedupCounter = append(dedupCounter, ce)
			}
		}
		c.Counterexamples = dedupCounter
	} else {
		c.Counterexamples = nil
	}
	return c, nil
}
