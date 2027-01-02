package insight

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

func renderTopicFile(user, scope, topic string, cards []Card) []byte {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("user: " + user + "\n")
	b.WriteString("scope: " + scope + "\n")
	b.WriteString("topic: " + topic + "\n")
	b.WriteString("---\n")
	for _, c := range cards {
		b.WriteString("\n## [" + c.ID + "] " + c.Title + "\n\n")
		if c.Impact != "" {
			b.WriteString("- **Impact**: " + c.Impact + "\n")
		}
		b.WriteString("- **Rule**: " + c.Rule + "\n")
		b.WriteString("- **Rejected**: " + c.Rejected + "\n")
		b.WriteString("- **Trigger**: " + c.Trigger + "\n")
		if c.Verify != "" {
			b.WriteString("- **Verify**: " + c.Verify + "\n")
		}
		state := c.State
		if state == "" {
			state = StateActive
		}
		b.WriteString("- **State**: " + state + "\n")
		b.WriteString("- **Applied-At**: " + c.AppliedAt + "\n")
		if len(c.Watch) > 0 {
			b.WriteString("- **Watch**: " + formatWatchList(c.Watch) + "\n")
		}
		if c.EnforcedBy != "" {
			b.WriteString("- **Enforced-By**: " + c.EnforcedBy + "\n")
		}
		b.WriteString("- **Evidence**:\n")
		for _, ev := range c.Evidence {
			b.WriteString("  - `" + formatEvidence(ev) + "`\n")
		}
		if len(c.Counterexamples) > 0 {
			b.WriteString("- **Counterexamples**:\n")
			for _, ce := range c.Counterexamples {
				b.WriteString("  - `" + formatEvidence(ce) + "`\n")
			}
		}
	}
	return []byte(b.String())
}

// Markdown renders only active (non-mechanized, non-candidate) cards for agent prompt mounting.
// When m.Role == RoleVerifier, it emits context-isolated falsification probes (without implementer
// framing) and false-positive counterexample counts so independent reviewers break shared assumptions.
func (m MountBundle) Markdown() string {
	if len(m.Cards) == 0 {
		return ""
	}
	var b strings.Builder
	if m.Role == RoleVerifier {
		b.WriteString("# Context-Isolated Verification Probes\n")
		var lastUser, lastScope string
		for _, c := range m.Cards {
			if c.User != lastUser || c.Scope != lastScope {
				b.WriteString(fmt.Sprintf("\n## %s / %s\n", c.User, c.Scope))
				lastUser, lastScope = c.User, c.Scope
			}
			b.WriteString(fmt.Sprintf("\n### [%s:%s#%s] %s\n", c.Scope, c.Topic, c.ID, c.Title))
			b.WriteString("- **Trigger**: " + c.Trigger + "\n")
			b.WriteString("- **Falsify**: " + c.Verify + "\n")
			b.WriteString("- **Invariant**: " + c.Rule + "\n")
			if len(c.Counterexamples) > 0 {
				b.WriteString(fmt.Sprintf("- **False-Positive Guard**: %d recorded boundary counterexample(s); require a concrete failing reproduction path before flagging.\n", len(c.Counterexamples)))
			}
		}
		return b.String()
	}

	b.WriteString("# Active Engineering Judgment\n")
	var lastUser, lastScope string
	for _, c := range m.Cards {
		if c.User != lastUser || c.Scope != lastScope {
			b.WriteString(fmt.Sprintf("\n## %s / %s\n", c.User, c.Scope))
			lastUser, lastScope = c.User, c.Scope
		}
		b.WriteString(fmt.Sprintf("\n### [%s:%s#%s] %s\n", c.Scope, c.Topic, c.ID, c.Title))
		b.WriteString("- **Rule**: " + c.Rule + "\n")
		b.WriteString("- **Rejected**: " + c.Rejected + "\n")
		b.WriteString("- **Trigger**: " + c.Trigger + "\n")
	}
	return b.String()
}

func FormatCardsMarkdown(cards []Card) string {
	if len(cards) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Distilled Insights\n")
	for _, c := range cards {
		b.WriteString(fmt.Sprintf("\n## [%s/%s:%s#%s] %s (%s)\n", c.User, c.Scope, c.Topic, c.ID, c.Title, c.State))
		b.WriteString("- **Impact**: " + c.Impact + "\n")
		b.WriteString("- **Rule**: " + c.Rule + "\n")
		b.WriteString("- **Rejected**: " + c.Rejected + "\n")
		b.WriteString("- **Trigger**: " + c.Trigger + "\n")
		if c.Verify != "" {
			b.WriteString("- **Verify**: " + c.Verify + "\n")
		}
		if c.EnforcedBy != "" {
			b.WriteString("- **Enforced-By**: " + c.EnforcedBy + "\n")
		}
	}
	return b.String()
}

func formatWatchList(items []string) string {
	quoted := make([]string, len(items))
	for i, w := range items {
		quoted[i] = strconv.Quote(w)
	}
	return strings.Join(quoted, ", ")
}

func parseWatchList(line string) ([]string, error) {
	s := strings.TrimSpace(line)
	if s == "" {
		return nil, errors.New("empty watch line")
	}
	var out []string
	for len(s) > 0 {
		if !strings.HasPrefix(s, `"`) {
			return nil, errors.New("watch items must be double-quoted strings")
		}
		end := 1
		escaped := false
		for end < len(s) {
			ch := s[end]
			end++
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				break
			}
		}
		val, err := strconv.Unquote(s[:end])
		if err != nil || strings.TrimSpace(val) == "" {
			return nil, errors.New("invalid quoted watch query")
		}
		out = append(out, val)
		s = strings.TrimSpace(s[end:])
		if strings.HasPrefix(s, ",") {
			s = strings.TrimSpace(s[1:])
			if s == "" {
				return nil, errors.New("trailing comma in watch list")
			}
		} else if s != "" {
			return nil, errors.New("expected comma between watch queries")
		}
	}
	return out, nil
}

func formatEvidence(ev Evidence) string {
	parts := []string{
		"project=" + quoteToken(ev.Project),
		"source=" + quoteToken(ev.Source),
		"session=" + quoteToken(ev.Session),
		"turn=" + quoteToken(ev.Turn),
		"event=" + quoteToken(ev.ID),
	}
	if ev.Proof != "" {
		parts = append(parts, "proof="+quoteToken(ev.Proof))
	}
	return strings.Join(parts, " ")
}

func quoteToken(s string) string {
	needsQuote := s == ""
	for _, r := range s {
		if r <= ' ' || r == '=' || r == '"' || r == '\\' || r == '`' {
			needsQuote = true
			break
		}
	}
	if !needsQuote {
		return s
	}
	q := strconv.Quote(s)
	return strings.ReplaceAll(q, "`", `\x60`)
}

func parseEvidence(line string) (Evidence, error) {
	var ev Evidence
	s := strings.TrimSpace(line)
	for len(s) > 0 {
		eq := strings.IndexByte(s, '=')
		if eq <= 0 {
			return Evidence{}, errors.New("malformed evidence key=value pair")
		}
		key := s[:eq]
		s = s[eq+1:]
		var val string
		if strings.HasPrefix(s, `"`) {
			end := 1
			escaped := false
			for end < len(s) {
				ch := s[end]
				end++
				if escaped {
					escaped = false
					continue
				}
				if ch == '\\' {
					escaped = true
					continue
				}
				if ch == '"' {
					break
				}
			}
			unq, err := strconv.Unquote(s[:end])
			if err != nil {
				return Evidence{}, errors.New("invalid quoted evidence value")
			}
			val = unq
			s = strings.TrimLeft(s[end:], " ")
		} else {
			sp := strings.IndexByte(s, ' ')
			if sp < 0 {
				val = s
				s = ""
			} else {
				val = s[:sp]
				s = strings.TrimLeft(s[sp+1:], " ")
			}
		}
		switch key {
		case "project":
			ev.Project = val
		case "source":
			ev.Source = val
		case "session":
			ev.Session = val
		case "turn":
			ev.Turn = val
		case "event":
			ev.ID = val
		case "proof":
			ev.Proof = val
		default:
			return Evidence{}, fmt.Errorf("unknown evidence field %q", key)
		}
	}
	if ev.Project == "" || ev.Source == "" || ev.Session == "" || ev.Turn == "" || ev.ID == "" {
		return Evidence{}, errors.New("evidence requires project, source, session, turn and event")
	}
	return ev, nil
}

func readTopicFile(path, expectedUser, expectedScope, expectedTopic string) ([]Card, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseTopicMarkdown(string(raw), expectedUser, expectedScope, expectedTopic)
}

func parseTopicMarkdown(content, expectedUser, expectedScope, expectedTopic string) ([]Card, error) {
	text := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	idx := 0
	for idx < len(lines) && strings.TrimSpace(lines[idx]) == "" {
		idx++
	}
	if idx >= len(lines) || lines[idx] != "---" {
		return nil, errors.New("insight file missing YAML frontmatter")
	}
	idx++
	meta := map[string]string{}
	for idx < len(lines) && lines[idx] != "---" {
		line := strings.TrimSpace(lines[idx])
		if line != "" {
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				return nil, errors.New("malformed frontmatter line")
			}
			meta[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
		idx++
	}
	if idx >= len(lines) || lines[idx] != "---" {
		return nil, errors.New("unclosed YAML frontmatter")
	}
	idx++
	if meta["user"] != expectedUser || meta["scope"] != expectedScope || meta["topic"] != expectedTopic {
		return nil, fmt.Errorf("frontmatter (%s/%s/%s) does not match path (%s/%s/%s)",
			meta["user"], meta["scope"], meta["topic"], expectedUser, expectedScope, expectedTopic)
	}

	var cards []Card
	var cur *Card
	listSection := ""

	flush := func() error {
		if cur == nil {
			return nil
		}
		if cur.Rule == "" || cur.Rejected == "" || cur.Trigger == "" || cur.AppliedAt == "" || len(cur.Evidence) == 0 {
			return fmt.Errorf("card %q missing required fields", cur.ID)
		}
		if len(cur.Evidence)+len(cur.Counterexamples) > 50 {
			return fmt.Errorf("card %q exceeds 50 total citations", cur.ID)
		}
		for _, ce := range cur.Counterexamples {
			for _, ev := range cur.Evidence {
				if ev.sameCitation(ce) {
					return fmt.Errorf("card %q cites same message in Evidence and Counterexamples", cur.ID)
				}
			}
		}
		if _, err := time.Parse(time.RFC3339Nano, cur.AppliedAt); err != nil {
			return fmt.Errorf("card %q has invalid Applied-At %q", cur.ID, cur.AppliedAt)
		}
		switch cur.State {
		case StateCandidate, StateActive:
		case StateMechanized:
			if cur.EnforcedBy == "" {
				return fmt.Errorf("mechanized card %q missing Enforced-By", cur.ID)
			}
		default:
			return fmt.Errorf("card %q has invalid state %q", cur.ID, cur.State)
		}
		cards = append(cards, *cur)
		cur = nil
		listSection = ""
		return nil
	}

	for ; idx < len(lines); idx++ {
		line := lines[idx]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(line, "## [") {
			if err := flush(); err != nil {
				return nil, err
			}
			rest := strings.TrimPrefix(line, "## [")
			id, title, ok := strings.Cut(rest, "] ")
			if !ok || !ValidSlug(id) || strings.TrimSpace(title) == "" {
				return nil, errors.New("malformed card heading; expected '## [id] Title'")
			}
			for _, prev := range cards {
				if prev.ID == id {
					return nil, fmt.Errorf("duplicate card id %q", id)
				}
			}
			cur = &Card{
				User:  expectedUser,
				Scope: expectedScope,
				Topic: expectedTopic,
				ID:    id,
				Title: strings.TrimSpace(title),
				State: StateActive,
			}
			continue
		}
		if cur == nil {
			return nil, errors.New("unexpected content before first card heading")
		}
		if listSection != "" && strings.HasPrefix(line, "  - `") && strings.HasSuffix(trimmed, "`") {
			inner := strings.TrimSuffix(strings.TrimPrefix(trimmed, "- `"), "`")
			ev, err := parseEvidence(inner)
			if err != nil {
				return nil, fmt.Errorf("card %q: %w", cur.ID, err)
			}
			if listSection == "evidence" {
				cur.Evidence = append(cur.Evidence, ev)
			} else {
				cur.Counterexamples = append(cur.Counterexamples, ev)
			}
			continue
		}
		listSection = ""
		switch {
		case strings.HasPrefix(line, "- **Impact**: "):
			cur.Impact = strings.TrimSpace(strings.TrimPrefix(line, "- **Impact**: "))
		case strings.HasPrefix(line, "- **Rule**: "):
			cur.Rule = strings.TrimPrefix(line, "- **Rule**: ")
		case strings.HasPrefix(line, "- **Rejected**: "):
			cur.Rejected = strings.TrimPrefix(line, "- **Rejected**: ")
		case strings.HasPrefix(line, "- **Trigger**: "):
			cur.Trigger = strings.TrimPrefix(line, "- **Trigger**: ")
		case strings.HasPrefix(line, "- **Verify**: "):
			cur.Verify = strings.TrimPrefix(line, "- **Verify**: ")
		case strings.HasPrefix(line, "- **State**: "):
			cur.State = strings.TrimSpace(strings.TrimPrefix(line, "- **State**: "))
		case strings.HasPrefix(line, "- **Applied-At**: "):
			cur.AppliedAt = strings.TrimSpace(strings.TrimPrefix(line, "- **Applied-At**: "))
		case strings.HasPrefix(line, "- **Watch**: "):
			w, err := parseWatchList(strings.TrimPrefix(line, "- **Watch**: "))
			if err != nil {
				return nil, fmt.Errorf("card %q: %w", cur.ID, err)
			}
			cur.Watch = w
		case strings.HasPrefix(line, "- **Enforced-By**: "):
			cur.EnforcedBy = strings.TrimSpace(strings.TrimPrefix(line, "- **Enforced-By**: "))
		case line == "- **Evidence**:":
			listSection = "evidence"
		case line == "- **Counterexamples**:":
			listSection = "counterexamples"
		default:
			return nil, fmt.Errorf("card %q: unrecognized line %q", cur.ID, line)
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return cards, nil
}
