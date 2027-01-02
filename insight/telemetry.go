package insight

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/store"
)

const TelemetrySchemaVersion = 2

type SteeringTotals struct {
	Sessions           int     `json:"sessions"`
	Requests           int     `json:"requests"`
	AssistantTurns     int     `json:"assistant_turns"`
	RequestsPerSession float64 `json:"requests_per_session"`
	ShortSessions1To2  int     `json:"short_sessions_1_2"`
	MediumSessions3To5 int     `json:"medium_sessions_3_5"`
	LongSessions6Plus  int     `json:"long_sessions_6_plus"`
	ShortSessionRate   float64 `json:"short_session_rate"`
	LongSessionRate    float64 `json:"long_session_rate"`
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
	Recurrence     []RuleRecurrence  `json:"recurrence,omitempty"`
}

type TelemetryOptions struct {
	User         string
	SnapshotID   string
	EvalUsers    []string
	Projects     []string
	From, Until  time.Time
	Now          time.Time
	CanonicalMap map[string]string
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func finalizeTotals(t *SteeringTotals) {
	if t.Sessions > 0 {
		t.RequestsPerSession = round4(float64(t.Requests) / float64(t.Sessions))
		t.ShortSessionRate = round4(float64(t.ShortSessions1To2) / float64(t.Sessions))
		t.LongSessionRate = round4(float64(t.LongSessions6Plus) / float64(t.Sessions))
	} else {
		t.RequestsPerSession = 0
		t.ShortSessionRate = 0
		t.LongSessionRate = 0
	}
}

func addTotals(dst *SteeringTotals, src SteeringTotals) {
	dst.Sessions += src.Sessions
	dst.Requests += src.Requests
	dst.AssistantTurns += src.AssistantTurns
	dst.ShortSessions1To2 += src.ShortSessions1To2
	dst.MediumSessions3To5 += src.MediumSessions3To5
	dst.LongSessions6Plus += src.LongSessions6Plus
	finalizeTotals(dst)
}

// CollectTelemetry aggregates privacy-safe session steering counts and active-rule recurrence
// rates from local Pebble without exporting any raw transcript text, session IDs, or workstation paths.
func CollectTelemetry(db store.Store, v Vault, opts TelemetryOptions) (TelemetrySnapshot, error) {
	user := strings.TrimSpace(opts.User)
	if !ValidSlug(user) {
		return TelemetrySnapshot{}, errors.New("supply a valid --user handle")
	}
	snapID := strings.TrimSpace(opts.SnapshotID)
	if snapID == "" {
		snapID = "latest"
	}
	if !ValidSlug(snapID) {
		return TelemetrySnapshot{}, errors.New("invalid --snapshot slug (example: latest or 2027-w01)")
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	localProjects, slugs, canon, err := discoverStoreProjects(db, opts.CanonicalMap)
	if err != nil {
		return TelemetrySnapshot{}, err
	}

	if len(opts.Projects) == 0 {
		return TelemetrySnapshot{}, errors.New("telemetry requires at least one explicit --project ID")
	}
	selectedLocal := selectProjects(localProjects, canon, opts.Projects)

	type sessionAcc struct {
		requests       int
		assistantTurns map[string]bool
	}
	sessionsByLocal := map[string]map[[2]string]*sessionAcc{}
	if err := db.ScanProjectsEvents(selectedLocal, opts.From, opts.Until, func(lp string, e action.Event) error {
		projSessions := sessionsByLocal[lp]
		if projSessions == nil {
			projSessions = map[[2]string]*sessionAcc{}
			sessionsByLocal[lp] = projSessions
		}
		sk := [2]string{e.Source, e.Session}
		acc := projSessions[sk]
		if acc == nil {
			acc = &sessionAcc{assistantTurns: map[string]bool{}}
			projSessions[sk] = acc
		}
		switch e.Type {
		case action.User:
			if store.HumanRequest(e) {
				acc.requests++
			}
		case action.Assistant, action.UsageOnly:
			acc.assistantTurns[e.Turn] = true
		}
		return nil
	}); err != nil {
		return TelemetrySnapshot{}, err
	}

	byCanon := map[string]*ProjectSteering{}
	for _, lp := range selectedLocal {
		sessions := sessionsByLocal[lp]
		if len(sessions) == 0 {
			continue
		}
		cp := canon[lp]
		if cp == "" {
			cp = CanonicalProject(lp)
		}
		if cp == "" {
			continue
		}
		ps := byCanon[cp]
		if ps == nil {
			ps = &ProjectSteering{
				Project:     cp,
				ProjectSlug: ProjectSlug(cp),
			}
			byCanon[cp] = ps
		}
		for _, acc := range sessions {
			if acc.requests == 0 {
				continue
			}
			ps.Sessions++
			ps.Requests += acc.requests
			ps.AssistantTurns += len(acc.assistantTurns)
			switch {
			case acc.requests >= 1 && acc.requests <= 2:
				ps.ShortSessions1To2++
			case acc.requests >= 3 && acc.requests <= 5:
				ps.MediumSessions3To5++
			case acc.requests >= 6:
				ps.LongSessions6Plus++
			}
		}
	}

	var projects []ProjectSteering
	var totals SteeringTotals
	for _, ps := range byCanon {
		if ps.Sessions == 0 {
			continue
		}
		finalizeTotals(&ps.SteeringTotals)
		projects = append(projects, *ps)
		addTotals(&totals, ps.SteeringTotals)
	}
	sortProjectHotspots(projects)

	evalUsers := slices.Clone(opts.EvalUsers)
	if len(evalUsers) == 0 {
		allVaultUsers, _ := v.resolveUsers(nil)
		if slices.Contains(allVaultUsers, "gosuda") && user != "gosuda" {
			evalUsers = append(evalUsers, "gosuda")
		}
		evalUsers = append(evalUsers, user)
	}
	cleanEval := make([]string, 0, len(evalUsers))
	for _, eu := range evalUsers {
		eu = strings.TrimSpace(eu)
		if !ValidSlug(eu) {
			return TelemetrySnapshot{}, fmt.Errorf("invalid evaluated user handle %q", eu)
		}
		if !slices.Contains(cleanEval, eu) {
			cleanEval = append(cleanEval, eu)
		}
	}

	recur, err := v.checkRecurrence(db, cleanEval, selectedLocal, slugs, canon, opts.From, opts.Until)
	if err != nil {
		return TelemetrySnapshot{}, err
	}

	// Snapshots carry counters and references, not card text.
	for i := range recur {
		recur[i].Title = ""
		recur[i].Watch = nil
	}

	snap := TelemetrySnapshot{
		SchemaVersion:  TelemetrySchemaVersion,
		User:           user,
		SnapshotID:     snapID,
		GeneratedAt:    now.UTC().Format(time.RFC3339),
		EvaluatedUsers: cleanEval,
		Totals:         totals,
		Projects:       projects,
		Recurrence:     recur,
	}
	if !opts.From.IsZero() {
		snap.From = opts.From.UTC().Format(time.RFC3339)
	}
	if !opts.Until.IsZero() {
		snap.Until = opts.Until.UTC().Format(time.RFC3339)
	}
	return snap, nil
}

func sortProjectHotspots(projects []ProjectSteering) {
	slices.SortFunc(projects, func(a, b ProjectSteering) int {
		return cmp.Or(
			cmp.Compare(b.LongSessions6Plus, a.LongSessions6Plus),
			cmp.Compare(b.RequestsPerSession, a.RequestsPerSession),
			cmp.Compare(b.Requests, a.Requests),
			cmp.Compare(a.Project, b.Project),
		)
	})
}

func (v Vault) WriteTelemetry(snap TelemetrySnapshot, dryRun bool) (string, error) {
	if !ValidSlug(snap.User) {
		return "", errors.New("invalid telemetry user handle")
	}
	if !ValidSlug(snap.SnapshotID) {
		return "", errors.New("invalid telemetry snapshot_id")
	}
	if snap.SchemaVersion == 0 {
		snap.SchemaVersion = TelemetrySchemaVersion
	}
	for _, ps := range snap.Projects {
		if IsLocalPath(ps.Project) {
			return "", fmt.Errorf("telemetry project %q contains an uncanonicalized local path", ps.Project)
		}
	}
	target, err := v.confine(snap.User, "telemetry", snap.SnapshotID+".json")
	if err != nil {
		return "", err
	}
	if !dryRun {
		if _, err := v.Init(snap.User); err != nil {
			return "", err
		}
		raw, err := json.MarshalIndent(snap, "", "  ")
		if err != nil {
			return "", err
		}
		raw = append(raw, '\n')
		if err := writeAtomic(target, raw); err != nil {
			return "", err
		}
	}
	return target, nil
}

func (v Vault) ReadTelemetry(users []string, snapshotID string) ([]TelemetrySnapshot, error) {
	if snapshotID != "" && !ValidSlug(snapshotID) {
		return nil, errors.New("invalid --snapshot slug")
	}
	resolvedUsers, err := v.resolveUsers(users)
	if err != nil {
		return nil, err
	}
	var out []TelemetrySnapshot
	for _, u := range resolvedUsers {
		dir, err := v.confine(u, "telemetry")
		if err != nil {
			return nil, err
		}
		var chosen string
		if snapshotID != "" {
			p, err := v.confine(u, "telemetry", snapshotID+".json")
			if err != nil {
				return nil, err
			}
			if _, err := os.Stat(p); err == nil {
				chosen = p
			} else if !os.IsNotExist(err) {
				return nil, err
			}
		} else {
			entries, err := os.ReadDir(dir)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			var names []string
			hasLatest := false
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
					if e.Name() == "latest.json" {
						hasLatest = true
					} else {
						names = append(names, e.Name())
					}
				}
			}
			if hasLatest {
				chosen = filepath.Join(dir, "latest.json")
			} else if len(names) > 0 {
				slices.Sort(names)
				chosen = filepath.Join(dir, names[len(names)-1])
			}
		}
		if chosen == "" {
			continue
		}
		rel, err := filepath.Rel(v.root, chosen)
		if err != nil {
			return nil, err
		}
		if _, err := v.confine(rel); err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(chosen)
		if err != nil {
			return nil, err
		}
		var snap TelemetrySnapshot
		if err := json.Unmarshal(raw, &snap); err != nil {
			return nil, fmt.Errorf("parse %s: %w", chosen, err)
		}
		if snap.User != u || snap.SnapshotID+".json" != filepath.Base(chosen) {
			return nil, fmt.Errorf("unexpected snapshot identity in %s", chosen)
		}
		switch snap.SchemaVersion {
		case 1:
			// Legacy watch hits are not observations. Preserve steering totals only.
			snap.Recurrence = nil
		case TelemetrySchemaVersion:
		default:
			return nil, fmt.Errorf("unsupported telemetry schema in %s", chosen)
		}
		out = append(out, snap)
	}
	return out, nil
}

type OrgRuleRecurrence struct {
	Ref      string   `json:"ref"`
	Title    string   `json:"title"`
	Members  []string `json:"members"`
	Projects []string `json:"projects"`
	Owner    string   `json:"owner"`
	Measurement
}

type OrgReportOptions struct {
	Org        string
	Users      []string
	SnapshotID string
}

type OrgVaultCounts struct {
	OrgActiveRules          int `json:"org_active_rules"`
	OrgMechanizedRules      int `json:"org_mechanized_rules"`
	MemberActiveRules       int `json:"member_active_rules"`
	MemberMechanizedRules   int `json:"member_mechanized_rules"`
	ProofCitations          int `json:"proof_citations"`
	FalsePositiveBoundaries int `json:"false_positive_boundaries"`
}

type OrgReport struct {
	Org                 string               `json:"org"`
	From                string               `json:"from,omitempty"`
	Until               string               `json:"until,omitempty"`
	TelemetryMembers    []string             `json:"telemetry_members"`
	VaultUsers          []string             `json:"vault_users"`
	Counts              OrgVaultCounts       `json:"counts"`
	Totals              SteeringTotals       `json:"totals"`
	HotspotProjects     []ProjectSteering    `json:"hotspot_projects"`
	RuleHealth          []OrgRuleRecurrence  `json:"rule_health,omitempty"`
	MechanizeBacklog    []OrgRuleRecurrence  `json:"mechanize_backlog,omitempty"`
	PromotionCandidates []PromotionCandidate `json:"promotion_candidates,omitempty"`
}

// OrgReport aggregates privacy-safe member telemetry snapshots and vault cards into a single
// organization improvement backlog: high-steering hotspot projects, rules ready for mechanization,
// and cross-member insight cards ready for promotion to the shared org namespace.
func (v Vault) OrgReport(opts OrgReportOptions) (OrgReport, error) {
	org := strings.TrimSpace(opts.Org)
	if org == "" {
		org = "gosuda"
	}
	if !ValidSlug(org) {
		return OrgReport{}, errors.New("invalid --org handle")
	}
	users, err := v.resolveUsers(opts.Users)
	if err != nil {
		return OrgReport{}, err
	}
	snaps, err := v.ReadTelemetry(opts.Users, opts.SnapshotID)
	if err != nil {
		return OrgReport{}, err
	}

	var counts OrgVaultCounts
	allCards, err := v.List(ListFilter{Users: users})
	if err != nil {
		return OrgReport{}, err
	}
	// Snapshots may outlive a removed or reclassified rule. Resolve their
	// references against current engineering judgments, not snapshot prose.
	active := make(map[string]Card)
	for _, c := range allCards {
		isOrg := c.User == org
		switch c.State {
		case StateActive:
			active[c.Revision()] = c
			if isOrg {
				counts.OrgActiveRules++
			} else {
				counts.MemberActiveRules++
			}
		case StateMechanized:
			if isOrg {
				counts.OrgMechanizedRules++
			} else {
				counts.MemberMechanizedRules++
			}
		}
		if c.State == StateActive || c.State == StateMechanized {
			for _, ev := range c.Evidence {
				if ev.Proof != "" {
					counts.ProofCitations++
				}
			}
			counts.FalsePositiveBoundaries += len(c.Counterexamples)
		}
	}

	if !slices.Contains(users, org) {
		cards, err := v.List(ListFilter{Users: []string{org}, States: []string{StateActive}})
		if err != nil {
			return OrgReport{}, err
		}
		for _, c := range cards {
			active[c.Revision()] = c
		}
	}
	var from, until string
	if len(snaps) > 0 {
		from, until = snaps[0].From, snaps[0].Until
	}
	var telemetryMembers []string
	var totals SteeringTotals
	type projAgg struct {
		ps      ProjectSteering
		members map[string]bool
	}
	byProject := map[string]*projAgg{}

	type ruleAgg struct {
		rec      OrgRuleRecurrence
		members  map[string]bool
		projects map[string]bool
	}
	byRule := map[string]*ruleAgg{}
	var ruleOrder []string

	for _, snap := range snaps {
		if snap.From != from || snap.Until != until {
			return OrgReport{}, errors.New("cannot aggregate differing telemetry windows; select matching --from and --until bounds")
		}
		if !slices.Contains(telemetryMembers, snap.User) {
			telemetryMembers = append(telemetryMembers, snap.User)
		}
		addTotals(&totals, snap.Totals)

		for _, ps := range snap.Projects {
			id := CanonicalProject(ps.Project)
			agg := byProject[id]
			if agg == nil {
				agg = &projAgg{
					ps:      ProjectSteering{Project: id, ProjectSlug: ProjectSlug(id)},
					members: map[string]bool{},
				}
				byProject[id] = agg
			}
			agg.members[snap.User] = true
			addTotals(&agg.ps.SteeringTotals, ps.SteeringTotals)
		}

		for _, r := range snap.Recurrence {
			c, ok := active[r.Revision]
			if !ok || c.User != r.Owner || (r.Owner != org && r.Owner != snap.User) || c.Scope+":"+c.Topic+"#"+c.ID != r.Ref {
				continue
			}
			ra := byRule[r.Revision]
			if ra == nil {
				ra = &ruleAgg{
					rec:      OrgRuleRecurrence{Ref: r.Ref, Owner: r.Owner, Title: c.Title},
					members:  map[string]bool{},
					projects: map[string]bool{},
				}
				byRule[r.Revision] = ra
				ruleOrder = append(ruleOrder, r.Revision)
			}
			if ra.members[snap.User] {
				return OrgReport{}, fmt.Errorf("duplicate rule measurement for %s", snap.User)
			}
			ra.members[snap.User] = true
			for _, p := range r.Projects {
				cp := CanonicalProject(p)
				if cp != "" {
					ra.projects[cp] = true
				}
			}
			ra.rec.Before.add(r.Before)
			ra.rec.Confirmed.add(r.Confirmed)
			ra.rec.Estimated.add(r.Estimated)
			ra.rec.Candidates += r.Candidates
			ra.rec.Undelivered += r.Undelivered
		}
	}
	slices.Sort(telemetryMembers)

	var hotspots []ProjectSteering
	for _, agg := range byProject {
		agg.ps.Members = len(agg.members)
		finalizeTotals(&agg.ps.SteeringTotals)
		hotspots = append(hotspots, agg.ps)
	}
	sortProjectHotspots(hotspots)

	var ruleHealth, mechBacklog []OrgRuleRecurrence
	for _, ref := range ruleOrder {
		ra := byRule[ref]
		for m := range ra.members {
			ra.rec.Members = append(ra.rec.Members, m)
		}
		slices.Sort(ra.rec.Members)
		for p := range ra.projects {
			ra.rec.Projects = append(ra.rec.Projects, p)
		}
		slices.Sort(ra.rec.Projects)
		ra.rec.finish()
		ruleHealth = append(ruleHealth, ra.rec)
		if ra.rec.Verdict == "recurring" {
			mechBacklog = append(mechBacklog, ra.rec)
		}
	}
	slices.SortFunc(mechBacklog, func(a, b OrgRuleRecurrence) int {
		return cmp.Or(
			cmp.Compare(b.Confirmed.Corrections, a.Confirmed.Corrections),
			cmp.Compare(a.Ref, b.Ref),
		)
	})

	cands, err := v.PromotionCandidates(CandidateOptions{Users: opts.Users, Org: org})
	if err != nil {
		return OrgReport{}, err
	}

	return OrgReport{
		Org:  org,
		From: from, Until: until,
		TelemetryMembers:    telemetryMembers,
		VaultUsers:          users,
		Counts:              counts,
		Totals:              totals,
		HotspotProjects:     hotspots,
		RuleHealth:          ruleHealth,
		MechanizeBacklog:    mechBacklog,
		PromotionCandidates: cands,
	}, nil
}

func (r OrgReport) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s Engineering Feedback Loop Report\n\n", r.Org)
	fmt.Fprintf(&b, "- **Vault users**: %d (%s active: %d, mechanized: %d; member active: %d, mechanized: %d; proof citations: %d, counterexamples: %d)\n",
		len(r.VaultUsers), r.Org, r.Counts.OrgActiveRules, r.Counts.OrgMechanizedRules,
		r.Counts.MemberActiveRules, r.Counts.MemberMechanizedRules,
		r.Counts.ProofCitations, r.Counts.FalsePositiveBoundaries)
	fmt.Fprintf(&b, "- **Telemetry contributors**: %d (%s)\n", len(r.TelemetryMembers), strings.Join(r.TelemetryMembers, ", "))
	fmt.Fprintf(&b, "- **Steering KPI**: %d sessions, %d requests (**%.2f requests/session**, 1-2 requests: **%.1f%%**, 6+ requests: **%.1f%%**)\n",
		r.Totals.Sessions, r.Totals.Requests, r.Totals.RequestsPerSession,
		r.Totals.ShortSessionRate*100, r.Totals.LongSessionRate*100)

	if len(r.HotspotProjects) > 0 {
		b.WriteString("\n## 1. Steering Hotspot Projects\n\n")
		b.WriteString("| Project | Members | Sessions | Requests/Session | 1-2 Requests | 6+ Requests |\n")
		b.WriteString("| :--- | ---: | ---: | ---: | ---: | ---: |\n")
		for _, p := range r.HotspotProjects {
			fmt.Fprintf(&b, "| `%s` | %d | %d | %.2f | %d (%.0f%%) | %d (%.0f%%) |\n",
				p.Project, p.Members, p.Sessions, p.RequestsPerSession,
				p.ShortSessions1To2, p.ShortSessionRate*100,
				p.LongSessions6Plus, p.LongSessionRate*100)
		}
	}

	if r.From != "" || r.Until != "" {
		fmt.Fprintf(&b, "\nObservation window: [%s, %s)\n", r.From, r.Until)
	}
	if len(r.RuleHealth) > 0 {
		b.WriteString("\n## Corrections / relevant feedback turns\n\n| Owner / rule | Confirmed | Estimated only | Verdict |\n|---|---|---|---|\n")
		for _, rule := range r.RuleHealth {
			fmt.Fprintf(&b, "| `%s/%s` | %s | %s | %s |\n", rule.Owner, rule.Ref, rule.Confirmed.summary(), rule.Estimated.summary(), rule.Verdict)
		}
	}
	if len(r.MechanizeBacklog) > 0 {
		b.WriteString("\n## 2. Mechanization Backlog (Recurring Rules)\n\n")
		for _, m := range r.MechanizeBacklog {
			fmt.Fprintf(&b, "- **`[%s/%s]` %s** — review confirmed corrections before codifying a check.\n", m.Owner, m.Ref, m.Title)
		}
	}

	if len(r.PromotionCandidates) > 0 {
		b.WriteString("\n## 3. Promotion Candidates\n\n")
		for _, c := range r.PromotionCandidates {
			target := c.SuggestedScope
			if c.SuggestedUser != "" && c.SuggestedUser != c.User {
				target = c.SuggestedUser + "/" + c.SuggestedScope
			}
			fmt.Fprintf(&b, "- **`%s/%s` -> `%s`**: %s (%d projects, %d sessions)\n",
				c.User, c.Ref, target, c.Title, len(c.DistinctProjects), c.DistinctSessions)
		}
	}
	return b.String()
}
