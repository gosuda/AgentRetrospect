// Package core defines pure domain types, secret/path redaction, canonical
// project identifiers, Unicode word matching, and crash-safe atomic file I/O.
package core

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	OriginHuman  = "human"
	OriginAgent  = "agent"
	OriginSystem = "system"
	OriginUsage  = "usage"

	UsageMeasured  = "measured"
	UsageEstimated = "estimated"

	ScopeGlobal  = "global"
	ScopeTrait   = "trait"
	ScopeProject = "project"

	StateCandidate  = "candidate"
	StateActive     = "active"
	StateMechanized = "mechanized"

	RoleImplementer = "implementer"
	RoleVerifier    = "verifier"

	SurfaceHostConfig      = "host_config"
	SurfaceCheckoutShared  = "checkout_shared"
	SurfaceCheckoutPrivate = "checkout_private"
	SurfaceMCP             = "mcp"

	ProvConfirmed = "confirmed"
	ProvEstimated = "estimated"

	OutcomeViolation = "violation"
	OutcomeOK        = "ok"
	OutcomeException = "exception"
	OutcomeUnrelated = "unrelated"
	OutcomeUncertain = "uncertain"

	MaxRulesPerTopic     = 20
	MaxActiveGlobalRules = 12
	MaxCitations         = 50
	MaxWatchProbes       = 8

	TelemetrySchemaVersion = 3
)

type Usage struct {
	Kind   string `json:"kind"`
	Tokens int64  `json:"tokens"`
}

// Event is an immutable, secret-redacted occurrence in a coding-agent session.
// Origin is classified once during normalization so downstream readers never
// re-guess whether a user row was synthetic noise.
type Event struct {
	FileTime  bool      `json:"-"`
	Project   string    `json:"project_id"`
	Workspace string    `json:"workspace,omitempty"`
	Source    string    `json:"source"`
	Session   string    `json:"session_id"`
	Turn      string    `json:"turn_id"`
	ID        string    `json:"event_id"`
	Time      time.Time `json:"timestamp"`
	Clock     string    `json:"clock,omitempty"`
	Origin    string    `json:"origin"`
	Provider  string    `json:"provider,omitempty"`
	Model     string    `json:"model,omitempty"`
	Content   string    `json:"content,omitempty"`
	Usage     *Usage    `json:"usage,omitempty"`
}

func (e Event) ClockOrigin() string {
	if e.Clock == "" {
		return "unknown"
	}
	return e.Clock
}

func (e *Event) Normalize(source, projectOverride string) error {
	if !ValidSource(source) {
		return errors.New("invalid event source")
	}
	e.Source = source
	if projectOverride != "" {
		e.Project = projectOverride
	}
	if e.Project == "" && e.Workspace != "" {
		e.Project = CanonicalProjectID(e.Workspace)
	}
	if !ValidID(e.Project) {
		return errors.New("missing or invalid project_id")
	}
	if !ValidID(e.Session) || !ValidID(e.Turn) || !ValidID(e.ID) || e.Time.IsZero() {
		return errors.New("missing timestamp or invalid session, turn, or event ID")
	}
	switch e.Clock {
	case "", "native", "request_clock", "inherited", "file_mtime", "provided":
	default:
		return errors.New("invalid clock origin")
	}
	e.Time = e.Time.UTC()
	if e.Usage != nil && (e.Usage.Tokens < 0 || (e.Usage.Kind != UsageMeasured && e.Usage.Kind != UsageEstimated)) {
		return errors.New("usage requires nonnegative measured or estimated tokens")
	}
	switch e.Origin {
	case OriginHuman, OriginSystem:
		if strings.TrimSpace(e.Content) == "" {
			return errors.New("missing message content")
		}
		if e.Usage != nil {
			return errors.New("human/system messages cannot carry token usage")
		}
		if e.Origin == OriginHuman && IsSyntheticPrompt(e.Content) {
			e.Origin = OriginSystem
		}
	case OriginAgent:
		if strings.TrimSpace(e.Content) == "" {
			if e.Usage == nil {
				return errors.New("empty agent message without usage")
			}
			e.Origin = OriginUsage
			e.Content = ""
		}
	case OriginUsage:
		if e.Usage == nil || e.Content != "" {
			return errors.New("usage event requires usage and empty content")
		}
	default:
		return fmt.Errorf("unsupported event origin %q", e.Origin)
	}
	e.Content = Redact(e.Content)
	e.Workspace = Redact(e.Workspace)
	e.Provider = Redact(e.Provider)
	e.Model = Redact(e.Model)
	return nil
}

func SameEvent(a, b Event) bool {
	if a.Usage != nil && b.Usage != nil && *a.Usage == *b.Usage {
		a.Usage = b.Usage
	}
	if a.Clock == "" || b.Clock == "" {
		a.Clock, b.Clock = "", ""
	}
	if a.FileTime || b.FileTime {
		a.Time = b.Time
	}
	a.FileTime, b.FileTime = false, false
	return a == b
}

// ProjectBinding is the single mapping between a canonical local directory and
// a portable ProjectID, replacing separate workspace, private-mount, and enrollment maps.
type ProjectBinding struct {
	Path    string   `json:"path"`
	Project string   `json:"project_id"`
	Remote  string   `json:"remote,omitempty"`
	Traits  []string `json:"traits,omitempty"`
	Exclude bool     `json:"exclude,omitempty"`
}

// Citation references an exact message without copying transcript prose.
type Citation struct {
	Project string `json:"project_id,omitempty"`
	Source  string `json:"source"`
	Session string `json:"session_id"`
	Turn    string `json:"turn_id"`
	EventID string `json:"event_id"`
	Proof   string `json:"proof,omitempty"`
}

func (c Citation) SameEvent(other Citation) bool {
	return c.Project == other.Project &&
		c.Source == other.Source &&
		c.Session == other.Session &&
		c.Turn == other.Turn &&
		c.EventID == other.EventID
}

// Rule is a falsifiable engineering judgment owned by a member or organization.
type Rule struct {
	Owner           string     `json:"owner"`
	Scope           string     `json:"scope"`
	Topic           string     `json:"topic"`
	ProjectID       string     `json:"project_id,omitempty"`
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	Impact          string     `json:"impact"`
	State           string     `json:"state"`
	AppliedAt       string     `json:"applied_at"`
	Rule            string     `json:"rule"`
	Rejected        string     `json:"rejected"`
	Trigger         string     `json:"trigger"`
	Verify          string     `json:"verify"`
	Watch           []string   `json:"watch,omitempty"`
	EnforcedBy      string     `json:"enforced_by,omitempty"`
	Citations       []Citation `json:"citations"`
	Counterexamples []Citation `json:"counterexamples,omitempty"`
}

func (r Rule) Ref() string {
	return r.Scope + ":" + r.Topic + "#" + r.ID
}

// Revision hashes normative rule content so edits to probes, invariants, or
// approval timestamps produce a distinct revision key for observations.
func (r Rule) Revision() string {
	h := sha256.New()
	for _, s := range []string{r.Owner, r.Scope, r.Topic, r.ProjectID, r.ID, r.AppliedAt, r.Impact, r.Rule, r.Rejected, r.Trigger, r.Verify} {
		fmt.Fprintf(h, "%d:%s|", len(s), s)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (r Rule) CitesEvent(project string, e Event) bool {
	for _, list := range [][]Citation{r.Citations, r.Counterexamples} {
		for _, c := range list {
			if (c.Project == project || c.Project == e.Project) && c.Source == e.Source && c.Session == e.Session && c.EventID == e.ID {
				return true
			}
		}
	}
	return false
}

// InheritReferences unions base's citations, counterexamples, and watch probes
// into r (preserving non-empty Proof notes) and validates combined limits and
// disjointness so neither staging nor live activation can silently drop or conflict.
func (r *Rule) InheritReferences(base Rule) error {
	mergeCits := func(dst, extra []Citation) []Citation {
		if len(dst)+len(extra) == 0 {
			return nil
		}
		out := make([]Citation, 0, len(dst)+len(extra))
		for _, list := range [][]Citation{dst, extra} {
			for _, c := range list {
				if idx := slices.IndexFunc(out, c.SameEvent); idx >= 0 {
					if out[idx].Proof == "" && c.Proof != "" {
						out[idx].Proof = c.Proof
					}
					continue
				}
				out = append(out, c)
			}
		}
		return out
	}
	citations := mergeCits(base.Citations, r.Citations)
	counters := mergeCits(base.Counterexamples, r.Counterexamples)
	if len(citations) == 0 || len(citations)+len(counters) > MaxCitations {
		return fmt.Errorf("merged citations and counterexamples exceed %d", MaxCitations)
	}
	for _, ce := range counters {
		if slices.ContainsFunc(citations, ce.SameEvent) {
			return errors.New("citations and counterexamples must not reference the same event")
		}
	}
	var watches []string
	for _, list := range [][]string{base.Watch, r.Watch} {
		for _, w := range list {
			if !slices.ContainsFunc(watches, func(x string) bool { return strings.EqualFold(x, w) }) {
				watches = append(watches, w)
			}
		}
	}
	if len(watches) > MaxWatchProbes {
		return fmt.Errorf("merged watch queries exceed %d", MaxWatchProbes)
	}
	r.Citations = citations
	r.Counterexamples = counters
	r.Watch = watches
	return nil
}

func ValidRole(role string) bool {
	return role == "" || role == RoleImplementer || role == RoleVerifier
}

func ValidScope(scope string) bool {
	return scope == ScopeGlobal || scope == ScopeTrait || scope == ScopeProject
}

func ScopeRank(scope string) int {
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

func ParseRuleRef(ref string) (scope, topic, id string, err error) {
	left, id, ok := strings.Cut(strings.TrimSpace(ref), "#")
	if !ok {
		return "", "", "", errors.New("expected <scope>:<topic>#<id>")
	}
	scope, topic, ok = strings.Cut(left, ":")
	if !ok || !ValidScope(scope) {
		return "", "", "", errors.New("expected <scope>:<topic>#<id> with scope global, trait, or project")
	}
	if scope == ScopeProject && !ValidSlug(topic) && topic != "" {
		topic = ProjectSlug(topic)
	}
	if !ValidSlug(topic) || !ValidSlug(id) {
		return "", "", "", errors.New("invalid topic or id slug in rule reference")
	}
	return scope, topic, id, nil
}

func (r Rule) Normalize(defaultOwner string, targetState string, now time.Time) (Rule, error) {
	if r.Owner == "" {
		r.Owner = defaultOwner
	}
	if !ValidSlug(r.Owner) {
		return Rule{}, errors.New("invalid rule owner slug")
	}
	if !ValidScope(r.Scope) {
		return Rule{}, errors.New("scope must be global, trait, or project")
	}
	if r.Scope == ScopeProject {
		if r.ProjectID != "" {
			r.ProjectID = CanonicalProjectID(r.ProjectID)
			if !ValidID(r.ProjectID) || IsLocalPath(r.ProjectID) {
				return Rule{}, errors.New("project rule requires canonical non-path project_id")
			}
			if r.Topic == "" {
				r.Topic = ProjectSlug(r.ProjectID)
			}
		} else if r.Topic != "" && !ValidSlug(r.Topic) {
			r.ProjectID = CanonicalProjectID(r.Topic)
			r.Topic = ProjectSlug(r.Topic)
		}
	} else {
		r.ProjectID = ""
	}
	if !ValidSlug(r.Topic) {
		return Rule{}, errors.New("invalid rule topic slug")
	}
	if !ValidSlug(r.ID) {
		return Rule{}, errors.New("invalid rule id slug")
	}
	var err error
	if r.Title, err = cleanLine(r.Title, 200, "title"); err != nil {
		return Rule{}, err
	}
	if r.Rule, err = cleanLine(r.Rule, 2048, "rule"); err != nil {
		return Rule{}, err
	}
	if r.Rejected, err = cleanLine(r.Rejected, 2048, "rejected"); err != nil {
		return Rule{}, err
	}
	if r.Trigger, err = cleanLine(r.Trigger, 2048, "trigger"); err != nil {
		return Rule{}, err
	}
	if r.Verify, err = cleanLine(r.Verify, 2048, "verify"); err != nil {
		return Rule{}, err
	}
	switch r.Impact {
	case "correctness", "reliability", "security", "performance", "maintainability", "verification":
	default:
		return Rule{}, errors.New("impact must be correctness, reliability, security, performance, maintainability, or verification")
	}
	for _, field := range []string{r.Title, r.Rule, r.Rejected, r.Trigger, r.Verify} {
		if IsChatStylePreference(field) {
			return Rule{}, errors.New("conversation style/language preferences are not engineering rules")
		}
	}
	state := targetState
	if state == "" {
		state = r.State
	}
	if state == "" {
		state = StateActive
	}
	switch state {
	case StateCandidate, StateActive, StateMechanized:
		r.State = state
	default:
		return Rule{}, errors.New("state must be candidate, active, or mechanized")
	}
	if r.State == StateMechanized {
		if r.EnforcedBy, err = cleanLine(r.EnforcedBy, 512, "enforced_by"); err != nil {
			return Rule{}, errors.New("mechanized rule requires enforced_by path or check")
		}
	} else if strings.TrimSpace(r.EnforcedBy) != "" {
		if r.EnforcedBy, err = cleanLine(r.EnforcedBy, 512, "enforced_by"); err != nil {
			return Rule{}, err
		}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if strings.TrimSpace(r.AppliedAt) == "" {
		r.AppliedAt = now.UTC().Format(time.RFC3339)
	} else {
		t, err := time.Parse(time.RFC3339Nano, r.AppliedAt)
		if err != nil || t.IsZero() || t.Year() < 1 || t.Year() > 9999 {
			return Rule{}, errors.New("applied_at must be a valid RFC 3339 timestamp")
		}
		r.AppliedAt = t.UTC().Format(time.RFC3339Nano)
	}
	if len(r.Watch) > MaxWatchProbes {
		return Rule{}, fmt.Errorf("watch supports at most %d queries", MaxWatchProbes)
	}
	if len(r.Watch) > 0 {
		watches := make([]string, 0, len(r.Watch))
		for _, w := range r.Watch {
			cw, err := cleanLine(w, 128, "watch")
			if err != nil {
				return Rule{}, err
			}
			if _, err := ParseWords(cw); err != nil {
				return Rule{}, fmt.Errorf("invalid watch query %q: %w", cw, err)
			}
			if !slices.ContainsFunc(watches, func(existing string) bool { return strings.EqualFold(existing, cw) }) {
				watches = append(watches, cw)
			}
		}
		r.Watch = watches
	} else {
		r.Watch = nil
	}
	if len(r.Citations) == 0 || len(r.Citations) > MaxCitations {
		return Rule{}, fmt.Errorf("supply 1-%d supporting citations", MaxCitations)
	}
	if len(r.Citations)+len(r.Counterexamples) > MaxCitations {
		return Rule{}, fmt.Errorf("total citations and counterexamples must not exceed %d", MaxCitations)
	}
	if r.Citations, err = normalizeCitations(r.Citations); err != nil {
		return Rule{}, fmt.Errorf("citations: %w", err)
	}
	if r.Counterexamples, err = normalizeCitations(r.Counterexamples); err != nil {
		return Rule{}, fmt.Errorf("counterexamples: %w", err)
	}
	for _, ce := range r.Counterexamples {
		if slices.ContainsFunc(r.Citations, ce.SameEvent) {
			return Rule{}, errors.New("citations and counterexamples must not reference the same event")
		}
	}
	if r.Scope == ScopeProject && r.ProjectID == "" && len(r.Citations) > 0 {
		r.ProjectID = r.Citations[0].Project
	}
	return r, nil
}

func normalizeCitations(in []Citation) ([]Citation, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]Citation, 0, len(in))
	for _, c := range in {
		c.Project = CanonicalProjectID(c.Project)
		if !ValidID(c.Project) || IsLocalPath(c.Project) || !ValidSource(c.Source) || !ValidID(c.Session) || !ValidID(c.Turn) || !ValidID(c.EventID) {
			return nil, errors.New("citation requires portable project_id, source, session_id, turn_id, and event_id")
		}
		if strings.TrimSpace(c.Proof) == "" {
			c.Proof = ""
		} else {
			p, err := cleanLine(c.Proof, 512, "proof")
			if err != nil {
				return nil, err
			}
			c.Proof = p
		}
		idx := slices.IndexFunc(out, c.SameEvent)
		if idx >= 0 {
			if out[idx].Proof == "" && c.Proof != "" {
				out[idx].Proof = c.Proof
			}
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// DeliveryInterval records a half-open period [Start, End) where a rule revision
// was delivered to a specific agent source and project (or "*" for global).
type DeliveryInterval struct {
	Surface  string    `json:"surface"`
	Target   string    `json:"target"`
	Project  string    `json:"project_id"`
	Source   string    `json:"source"`
	Revision string    `json:"revision"`
	Start    time.Time `json:"start_at"`
	End      time.Time `json:"end_at,omitzero"`
}

func (d DeliveryInterval) Covers(t time.Time) bool {
	return !t.Before(d.Start) && (d.End.IsZero() || t.Before(d.End))
}

func ValidOutcome(outcome string) bool {
	switch outcome {
	case OutcomeViolation, OutcomeOK, OutcomeException, OutcomeUnrelated, OutcomeUncertain:
		return true
	}
	return false
}

func ValidProvenance(prov string) bool {
	return prov == ProvConfirmed || prov == ProvEstimated
}

// Observation records a reviewed or estimated outcome for one human request against one Rule Revision.
type Observation struct {
	Project    string    `json:"project_id"`
	Source     string    `json:"source"`
	Session    string    `json:"session_id"`
	Turn       string    `json:"turn_id"`
	EventID    string    `json:"event_id"`
	Revision   string    `json:"revision"`
	Provenance string    `json:"provenance"`
	Outcome    string    `json:"outcome"`
	ObservedAt time.Time `json:"observed_at"`
}

type OutcomeCounts struct {
	Violations int      `json:"violations"`
	OK         int      `json:"ok"`
	Exceptions int      `json:"exceptions"`
	Unrelated  int      `json:"unrelated"`
	Uncertain  int      `json:"uncertain"`
	Relevant   int      `json:"relevant"`
	Rate       *float64 `json:"violation_rate"`
}

func (c *OutcomeCounts) Record(outcome string) {
	switch outcome {
	case OutcomeViolation:
		c.Violations++
	case OutcomeOK:
		c.OK++
	case OutcomeException:
		c.Exceptions++
	case OutcomeUnrelated:
		c.Unrelated++
	case OutcomeUncertain:
		c.Uncertain++
	}
}

func (c *OutcomeCounts) Add(other OutcomeCounts) {
	c.Violations += other.Violations
	c.OK += other.OK
	c.Exceptions += other.Exceptions
	c.Unrelated += other.Unrelated
	c.Uncertain += other.Uncertain
	c.Finish()
}

func (c *OutcomeCounts) Finish() {
	c.Relevant = c.Violations + c.OK
	if c.Relevant > 0 {
		r := math.Round((float64(c.Violations)/float64(c.Relevant))*10000) / 10000
		c.Rate = &r
	} else {
		c.Rate = nil
	}
}

func (c OutcomeCounts) Summary() string {
	if c.Rate == nil {
		return "no sample"
	}
	return fmt.Sprintf("%d/%d (%.1f%%)", c.Violations, c.Relevant, *c.Rate*100)
}

type RuleHealth struct {
	Ref             string        `json:"ref"`
	Owner           string        `json:"owner"`
	Revision        string        `json:"revision"`
	Title           string        `json:"title,omitempty"`
	ApprovedAt      string        `json:"approved_at"`
	Projects        []string      `json:"projects"`
	Members         []string      `json:"members,omitempty"`
	Before          OutcomeCounts `json:"before"`
	Confirmed       OutcomeCounts `json:"confirmed"`
	Estimated       OutcomeCounts `json:"estimated"`
	WatchCandidates int           `json:"watch_candidates"`
	Undelivered     int           `json:"undelivered"`
	Verdict         string        `json:"verdict"`
}

func (h *RuleHealth) Finish() {
	h.Before.Finish()
	h.Confirmed.Finish()
	h.Estimated.Finish()
	switch {
	case h.Confirmed.Relevant == 0:
		h.Verdict = "insufficient_data"
	case h.Confirmed.Violations == 0:
		h.Verdict = "holding"
	case h.Before.Rate != nil && *h.Confirmed.Rate < *h.Before.Rate:
		h.Verdict = "improved"
	default:
		h.Verdict = "recurring"
	}
}

type SteeringTotals struct {
	Sessions           int     `json:"sessions"`
	HumanRequests      int     `json:"human_requests"`
	AgentTurns         int     `json:"agent_turns"`
	RequestsPerSession float64 `json:"requests_per_session"`
	ShortSessions1To2  int     `json:"short_sessions_1_2"`
	MediumSessions3To5 int     `json:"medium_sessions_3_5"`
	LongSessions6Plus  int     `json:"long_sessions_6_plus"`
	ShortSessionRate   float64 `json:"short_session_rate"`
	LongSessionRate    float64 `json:"long_session_rate"`
}

func (t *SteeringTotals) Finalize() {
	if t.Sessions <= 0 {
		t.RequestsPerSession, t.ShortSessionRate, t.LongSessionRate = 0, 0, 0
		return
	}
	round4 := func(v float64) float64 { return math.Round(v*10000) / 10000 }
	t.RequestsPerSession = round4(float64(t.HumanRequests) / float64(t.Sessions))
	t.ShortSessionRate = round4(float64(t.ShortSessions1To2) / float64(t.Sessions))
	t.LongSessionRate = round4(float64(t.LongSessions6Plus) / float64(t.Sessions))
}

func (t *SteeringTotals) Add(other SteeringTotals) {
	t.Sessions += other.Sessions
	t.HumanRequests += other.HumanRequests
	t.AgentTurns += other.AgentTurns
	t.ShortSessions1To2 += other.ShortSessions1To2
	t.MediumSessions3To5 += other.MediumSessions3To5
	t.LongSessions6Plus += other.LongSessions6Plus
	t.Finalize()
}

type ProjectSteering struct {
	Project     string `json:"project"`
	ProjectSlug string `json:"project_slug"`
	Members     int    `json:"members,omitempty"`
	SteeringTotals
}

type TelemetrySnapshot struct {
	SchemaVersion  int               `json:"schema_version"`
	User           string            `json:"user"`
	SnapshotID     string            `json:"snapshot_id"`
	GeneratedAt    string            `json:"generated_at"`
	From           string            `json:"from,omitempty"`
	Until          string            `json:"until,omitempty"`
	EvaluatedUsers []string          `json:"evaluated_users"`
	Totals         SteeringTotals    `json:"totals"`
	Projects       []ProjectSteering `json:"projects"`
	Rules          []RuleHealth      `json:"rules,omitempty"`
}

// VerifySafe enforces the Zone V privacy gate on aggregate snapshots: zero
// workstation paths, zero secret tokens, and zero rule prose titles.
func (s TelemetrySnapshot) VerifySafe() error {
	if !ValidSlug(s.User) || !ValidSlug(s.SnapshotID) {
		return errors.New("invalid telemetry user or snapshot_id")
	}
	for _, p := range s.Projects {
		if p.Project == "" || IsLocalPath(p.Project) || IsScratchProject(p.Project) {
			return fmt.Errorf("unsafe project identifier %q in telemetry", p.Project)
		}
	}
	for _, r := range s.Rules {
		if r.Title != "" {
			return errors.New("telemetry snapshot must strip rule titles")
		}
		for _, p := range r.Projects {
			if IsLocalPath(p) || IsScratchProject(p) {
				return fmt.Errorf("unsafe rule project %q in telemetry", p)
			}
		}
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if Redact(string(raw)) != string(raw) {
		return errors.New("secret detected in telemetry snapshot")
	}
	return nil
}
