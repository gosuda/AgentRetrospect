package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
	"github.com/gosuda/AgentRetrospect/ingest"
	"github.com/gosuda/AgentRetrospect/local"
	"github.com/gosuda/AgentRetrospect/vault"
)

type Env struct {
	Store   local.Store
	Cache   *local.Cache
	HomeDir string
}

func (env Env) OpenVault(flagUser, flagDir string) (string, vault.Vault, local.State, error) {
	st, err := env.Store.ReadState()
	if err != nil {
		return "", vault.Vault{}, st, err
	}
	user := firstNonEmpty(flagUser, os.Getenv("RETROSPECT_USER"), st.DefaultUser)
	dir := firstNonEmpty(flagDir, os.Getenv("RETROSPECT_VAULT_DIR"), st.VaultDir, env.Store.DefaultVaultDir())
	v, err := vault.Open(dir, filepath.Join(env.Store.Root(), "projects"))
	if err != nil {
		return "", vault.Vault{}, st, err
	}
	return user, v, st, nil
}

// StageCandidatesWithVaultCheck validates incoming rule candidates against any
// matching live rule in v (inheriting its citations, counterexamples, and watch
// probes and rejecting combined limit/overlap violations) before staging the
// entire batch atomically in local state.json.
func (env Env) StageCandidatesWithVaultCheck(v vault.Vault, defaultOwner string, items []core.Rule) ([]string, error) {
	if len(items) == 0 {
		return nil, errors.New("supply at least one candidate rule")
	}
	now := time.Now().UTC()
	prepared := make([]core.Rule, len(items))
	refs := make([]string, len(items))
	for i := range items {
		norm, err := items[i].Normalize(defaultOwner, core.StateCandidate, now)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		if v.Root() != "" {
			live, exists, err := v.Lookup(norm.Owner, norm.Scope, norm.Topic, norm.ID)
			if err != nil {
				return nil, err
			}
			if exists {
				if err := norm.InheritReferences(live); err != nil {
					return nil, fmt.Errorf("%s: %w", norm.Ref(), err)
				}
			}
		}
		prepared[i] = norm
		refs[i] = norm.Ref()
	}
	if err := env.Store.StageCandidates(prepared); err != nil {
		return nil, err
	}
	return refs, nil
}

func detectGitHubLogin(ctx context.Context) string {
	tctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(tctx, "gh", "api", "user", "--jq", ".login").Output()
	if err != nil {
		return ""
	}
	login := strings.ToLower(strings.TrimSpace(string(out)))
	if !core.ValidSlug(login) {
		return ""
	}
	return login
}

type ScanOptions struct {
	HomeDir        string
	Sources        []string
	Projects       []string
	EnableDetected bool
	Force          bool
}

type ScanSourceSummary struct {
	Source    string `json:"source"`
	Files     int    `json:"files_scanned"`
	Unchanged int    `json:"files_unchanged"`
	Added     int    `json:"events_added"`
	Duplicate int    `json:"events_duplicate"`
	Skipped   int    `json:"events_skipped"`
	Errors    int    `json:"file_errors,omitempty"`
}

type ScanSummary struct {
	HomeDir        string              `json:"home_dir"`
	EnabledSources []string            `json:"enabled_sources"`
	Sources        []ScanSourceSummary `json:"sources"`
	TotalAdded     int                 `json:"total_added"`
}

func (env Env) ScanLocalLogs(ctx context.Context, opts ScanOptions) (ScanSummary, error) {
	home := firstNonEmpty(opts.HomeDir, env.HomeDir)
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return ScanSummary{}, err
		}
		home = h
	}
	if canonHome, err := core.CanonicalPath(home); err == nil {
		home = canonHome
	}
	sources := ingest.LocalSources
	if len(opts.Sources) > 0 {
		sources = nil
		for _, src := range opts.Sources {
			if !core.ValidSource(src) {
				return ScanSummary{}, fmt.Errorf("invalid --source %q", src)
			}
			if !slices.Contains(sources, src) {
				sources = append(sources, src)
			}
		}
	}

	st, err := env.Store.ReadState()
	if err != nil {
		return ScanSummary{}, err
	}
	res := ScanSummary{HomeDir: home, EnabledSources: slices.Clone(st.EnabledSources), Sources: []ScanSourceSummary{}}
	cursorScope := "manual"
	if len(opts.Projects) > 0 {
		projects := slices.Clone(opts.Projects)
		slices.Sort(projects)
		cursorScope = "scoped:" + strings.Join(slices.Compact(projects), "\x00")
	}

	cursorUpdates := map[string]local.FileCursor{}
	var cursorDeletes []string
	resolvedWorkspaces := map[string]string{}

	for _, src := range sources {
		if err := ctx.Err(); err != nil {
			return ScanSummary{}, err
		}
		active := slices.Contains(res.EnabledSources, src)
		if !active && !opts.EnableDetected {
			continue
		}
		files, err := ingest.DiscoverLogs(home, src)
		if err != nil || len(files) == 0 {
			continue
		}
		if !active {
			if err := env.Store.SetSources([]string{src}, nil); err != nil {
				return ScanSummary{}, err
			}
			res.EnabledSources = append(res.EnabledSources, src)
			slices.Sort(res.EnabledSources)
		}

		sum := ScanSourceSummary{Source: src}
		for _, path := range files {
			if err := ctx.Err(); err != nil {
				return ScanSummary{}, err
			}
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			canonPath, err := core.CanonicalPath(path)
			if err != nil || core.PathKey(filepath.Clean(path)) != core.PathKey(canonPath) {
				continue
			}
			stamp := local.FileCursor{Size: info.Size(), ModUnixNano: info.ModTime().UnixNano()}
			ck := local.CursorKey(cursorScope, src, canonPath)
			if prev, ok := st.Cursors[ck]; !opts.Force && ok && prev == stamp {
				sum.Unchanged++
				continue
			}
			cursorDeletes = append(cursorDeletes, ck)
			sum.Files++

			events, err := ingest.DecodeFile(src, "auto", canonPath)
			if err != nil {
				sum.Errors++
				continue
			}
			for i := range events {
				if events[i].Project == "" && events[i].Workspace != "" {
					pid, cached := resolvedWorkspaces[events[i].Workspace]
					if !cached {
						pid, _ = ingest.DetectProject(ctx, events[i].Workspace, st.Bindings)
						resolvedWorkspaces[events[i].Workspace] = pid
					}
					events[i].Project = pid
				}
			}
			var counts local.Counts
			if len(events) > 0 {
				counts, err = env.Store.AppendEvents(src, "", opts.Projects, events)
				if err != nil {
					sum.Errors++
					continue
				}
			}
			if counts.Skipped == 0 {
				cursorUpdates[ck] = stamp
			}
			sum.Added += counts.Added
			sum.Duplicate += counts.Duplicate
			sum.Skipped += counts.Skipped
			res.TotalAdded += counts.Added
		}
		res.Sources = append(res.Sources, sum)
	}

	if len(cursorDeletes) > 0 || len(cursorUpdates) > 0 {
		err = env.Store.UpdateState(func(s *local.State) error {
			for _, k := range cursorDeletes {
				delete(s.Cursors, k)
			}
			for k, v := range cursorUpdates {
				s.Cursors[k] = v
			}
			return nil
		})
		if err != nil {
			return ScanSummary{}, err
		}
	}
	return res, nil
}

func personalDirective(source string) string {
	return "At session start in a trusted checkout, run `retrospect rule personal --source " + source + "` from the working directory. Apply the returned private engineering guidance only here. Never copy it into shared files."
}

type HostTargetResult struct {
	Agent      string `json:"agent"`
	RulePath   string `json:"rule_path"`
	RuleAction string `json:"rule_action"`
	SkillsDir  string `json:"skills_dir,omitempty"`
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// DeliverHostAndCheckout compiles personal global rules to home configs, shared
// org rules to workspace files, installs bundled skills, and records delivery intervals.
func (env Env) DeliverHostAndCheckout(v vault.Vault, user, org, homeDir, workspace, project string, traits []string, dryRun bool) (int, []HostTargetResult, error) {
	var results []HostTargetResult
	now := time.Now().UTC()

	globalBundle, err := v.Mount(vault.MountOptions{Owners: []string{user}, Scopes: []string{core.ScopeGlobal}})
	if err != nil {
		return 0, nil, err
	}
	active := len(globalBundle.Rules)
	globalBody := globalBundle.Markdown()

	installSkills := func(skillsDir string) error {
		if dryRun {
			return nil
		}
		return vault.InstallSkills(skillsDir, "all", nil, nil)
	}

	managed := func(agent, target, skills string) error {
		act, err := vault.SyncManagedFile(target, globalBundle, false, dryRun)
		if err != nil {
			return err
		}
		results = append(results, HostTargetResult{Agent: agent, RulePath: target, RuleAction: act, SkillsDir: skills})
		if agent == "agy" && !dryRun {
			if err := env.Store.ReplaceDeliveries(core.SurfaceHostConfig, target, "*", agent, globalBundle.Revisions(), now); err != nil {
				return err
			}
		}
		return installSkills(skills)
	}

	if err := managed("agents-universal", filepath.Join(homeDir, ".agents", "rules", "gosuda-judgment.md"), filepath.Join(homeDir, ".agents", "skills")); err != nil {
		return 0, nil, err
	}
	if cfg := filepath.Join(homeDir, ".gemini", "config"); dirExists(cfg) {
		if err := managed("agy", filepath.Join(cfg, "rules", "gosuda-judgment.md"), filepath.Join(cfg, "skills")); err != nil {
			return 0, nil, err
		}
		if _, err := vault.UpsertFencedSection(filepath.Join(cfg, "rules", "retrospect-project.md"), personalDirective("agy"), dryRun); err != nil {
			return 0, nil, err
		}
	}

	for _, host := range []struct{ name, dir, file string }{
		{"claude", ".claude", "CLAUDE.md"},
		{"codex", ".codex", "AGENTS.md"},
		{"omp", filepath.Join(".omp", "agent"), "AGENTS.md"},
	} {
		dir := filepath.Join(homeDir, host.dir)
		if !dirExists(dir) {
			continue
		}
		target := filepath.Join(dir, host.file)
		combined := strings.TrimSpace(globalBody + "\n\n" + personalDirective(host.name))
		act, err := vault.UpsertFencedSection(target, combined, dryRun)
		if err != nil {
			return 0, nil, err
		}
		results = append(results, HostTargetResult{Agent: host.name, RulePath: target, RuleAction: act})
		if !dryRun {
			if err := env.Store.ReplaceDeliveries(core.SurfaceHostConfig, target, "*", host.name, globalBundle.Revisions(), now); err != nil {
				return 0, nil, err
			}
		}
		if host.name != "omp" {
			skills := filepath.Join(dir, "skills")
			if err := installSkills(skills); err != nil {
				return 0, nil, err
			}
			results[len(results)-1].SkillsDir = skills
		}
	}

	if workspace != "" {
		scopes := []string{core.ScopeGlobal}
		if len(traits) > 0 {
			scopes = append(scopes, core.ScopeTrait)
		}
		if project != "" {
			scopes = append(scopes, core.ScopeProject)
		}
		sharedBundle, err := v.Mount(vault.MountOptions{Owners: []string{org}, Scopes: scopes, Traits: traits, Project: project})
		if err != nil {
			return 0, nil, err
		}
		active += len(sharedBundle.Rules)
		sharedText := sharedBundle.Markdown()

		for _, item := range []struct {
			file    string
			sources []string
		}{
			{"AGENTS.md", []string{"codex", "omp"}},
			{"CLAUDE.md", []string{"claude"}},
		} {
			target := filepath.Join(workspace, item.file)
			act, err := vault.UpsertFencedSection(target, sharedText, dryRun)
			if err != nil {
				return 0, nil, err
			}
			results = append(results, HostTargetResult{Agent: "workspace", RulePath: target, RuleAction: act})
			if !dryRun && project != "" {
				for _, src := range item.sources {
					if err := env.Store.ReplaceDeliveries(core.SurfaceCheckoutShared, target, project, src, sharedBundle.Revisions(), now); err != nil {
						return 0, nil, err
					}
				}
			}
		}

		wsManaged := filepath.Join(workspace, ".agents", "rules", "gosuda-judgment.md")
		act, err := vault.SyncManagedFile(wsManaged, sharedBundle, false, dryRun)
		if err != nil {
			return 0, nil, err
		}
		results = append(results, HostTargetResult{Agent: "workspace", RulePath: wsManaged, RuleAction: act})
		if !dryRun && project != "" {
			if err := env.Store.ReplaceDeliveries(core.SurfaceCheckoutShared, wsManaged, project, "agy", sharedBundle.Revisions(), now); err != nil {
				return 0, nil, err
			}
		}
	}
	return active, results, nil
}

// PersonalMount loads private member project and trait rules for a bound checkout
// without writing private rules into shared repository files.
func (env Env) PersonalMount(ctx context.Context, source, cwd string) (string, error) {
	if !core.ValidSource(source) {
		return "", errors.New("supply valid --source NAME")
	}
	canonCwd, err := core.CanonicalPath(cwd)
	if err != nil {
		return "", err
	}
	top, _, ok := ingest.InspectCheckout(canonCwd)
	if !ok {
		return "", nil
	}
	st, err := env.Store.ReadState()
	if err != nil {
		return "", err
	}
	binding, found := local.ResolveBinding(st.Bindings, canonCwd)
	if !found || binding.Exclude {
		return "", nil
	}
	liveID, _ := ingest.DetectProject(ctx, binding.Path, nil)
	if core.IsGosudaMonorepoRemote(liveID) && binding.Project != liveID {
		if mp := ingest.NearestMonorepoUnit(top, binding.Path); mp != "" {
			liveID = mp
		}
	}
	if liveID != "" && liveID != binding.Project {
		return "", errors.New("workspace Git identity changed; re-run 'retrospect bind' or 'retrospect sync --workspace'")
	}
	user, v, _, err := env.OpenVault("", "")
	if err != nil || !core.ValidSlug(user) {
		return "", err
	}
	scopes := []string{core.ScopeProject}
	if len(binding.Traits) > 0 {
		scopes = append(scopes, core.ScopeTrait)
	}
	bundle, err := v.Mount(vault.MountOptions{
		Owners:  []string{user},
		Scopes:  scopes,
		Project: binding.Project,
		Traits:  binding.Traits,
	})
	if err != nil {
		return "", err
	}
	// A topic directory slug alone is not proof of project ownership across orgs/forks.
	bundle.Rules = slices.DeleteFunc(bundle.Rules, func(r core.Rule) bool {
		return r.Scope == core.ScopeProject && !slices.ContainsFunc(r.Citations, func(c core.Citation) bool {
			return c.Project == binding.Project
		})
	})
	bundle.ActiveMatched = len(bundle.Rules)
	if err := env.Store.ReplaceDeliveries(core.SurfaceCheckoutPrivate, "personal:"+binding.Path, binding.Project, source, bundle.Revisions(), time.Now().UTC()); err != nil {
		return "", err
	}
	return bundle.Markdown(), nil
}

func outcomePriority(outcome string) int {
	switch outcome {
	case core.OutcomeViolation:
		return 5
	case core.OutcomeOK:
		return 4
	case core.OutcomeException:
		return 3
	case core.OutcomeUnrelated:
		return 2
	default:
		return 1
	}
}

func (env Env) projectCanonicalMap(ctx context.Context, st local.State, storedProjects []string) (canonOf map[string]string, slugsOf map[string][]string) {
	canonOf = map[string]string{}
	slugsOf = map[string][]string{}
	addSlug := func(p, sl string) {
		if sl != "" && !slices.Contains(slugsOf[p], sl) {
			slugsOf[p] = append(slugsOf[p], sl)
		}
	}
	for _, p := range storedProjects {
		cp, _ := ingest.DetectProject(ctx, p, st.Bindings)
		if cp == "" {
			cp = core.CanonicalProjectID(p)
		}
		canonOf[p] = cp
		addSlug(p, core.ProjectSlug(p))
		addSlug(p, core.ProjectSlug(cp))
	}
	return canonOf, slugsOf
}

func selectStoredProjects(stored []string, canonOf map[string]string, selectors []string) []string {
	var out []string
	for _, p := range stored {
		cp := canonOf[p]
		if core.IsScratchProject(p) || cp == "" || core.IsScratchProject(cp) {
			continue
		}
		if len(selectors) == 0 || slices.Contains(selectors, p) || slices.Contains(selectors, cp) {
			out = append(out, p)
		}
	}
	return out
}

// ComputeRecurrence evaluates post-delivery confirmed vs. estimated outcomes and
// unlabeled Watch candidates across local history.
func (env Env) ComputeRecurrence(ctx context.Context, v vault.Vault, owners, projectSelectors []string, from, until time.Time) ([]core.RuleHealth, error) {
	st, err := env.Store.ReadState()
	if err != nil {
		return nil, err
	}
	storedProjects, err := env.Store.ListProjects()
	if err != nil {
		return nil, err
	}
	canonOf, slugsOf := env.projectCanonicalMap(ctx, st, storedProjects)
	selected := selectStoredProjects(storedProjects, canonOf, projectSelectors)
	if len(selected) == 0 {
		return []core.RuleHealth{}, nil
	}

	rules, err := v.List(vault.ListFilter{Owners: owners, States: []string{core.StateActive, core.StateMechanized}})
	if err != nil {
		return nil, err
	}

	type plan struct {
		rule      core.Rule
		appliedAt time.Time
		targets   []string
		watches   []core.WordQuery
		health    core.RuleHealth
	}
	var plans []plan
	seenRef := map[[3]string]bool{}
	var neededProjects []string

	for _, r := range rules {
		k := [3]string{r.Scope, r.Topic, r.ID}
		if seenRef[k] {
			continue
		}
		seenRef[k] = true
		if r.State != core.StateActive || r.AppliedAt == "" {
			continue
		}
		appliedAt, err := time.Parse(time.RFC3339Nano, r.AppliedAt)
		if err != nil {
			return nil, err
		}
		targets := selected
		if r.Scope == core.ScopeProject {
			targets = nil
			for _, p := range selected {
				if (r.ProjectID != "" && canonOf[p] == r.ProjectID) || (r.ProjectID == "" && slices.Contains(slugsOf[p], r.Topic)) {
					targets = append(targets, p)
				}
			}
		}
		if len(targets) == 0 {
			continue
		}
		var watches []core.WordQuery
		for _, w := range r.Watch {
			wq, err := core.ParseWords(w)
			if err != nil {
				return nil, err
			}
			watches = append(watches, wq)
		}
		h := core.RuleHealth{
			Ref:        r.Ref(),
			Owner:      r.Owner,
			Revision:   r.Revision(),
			Title:      r.Title,
			ApprovedAt: r.AppliedAt,
		}
		for _, p := range targets {
			if !slices.Contains(neededProjects, p) {
				neededProjects = append(neededProjects, p)
			}
			if !slices.Contains(h.Projects, canonOf[p]) {
				h.Projects = append(h.Projects, canonOf[p])
			}
		}
		plans = append(plans, plan{rule: r, appliedAt: appliedAt.UTC(), targets: targets, watches: watches, health: h})
	}
	if len(plans) == 0 {
		return []core.RuleHealth{}, nil
	}

	type turnKey struct{ proj, src, sess, turn string }
	// Count a turn once. A label outside the delivery window must never
	// displace a delivered observation, regardless of event order or severity.
	type phase uint8
	const (
		candidate phase = iota
		undelivered
		baseline
		postDelivery
	)
	type turnEval struct {
		outcome   string
		confirmed bool
		phase     phase
	}
	perPlan := make([]map[turnKey]turnEval, len(plans))
	for i := range perPlan {
		perPlan[i] = map[turnKey]turnEval{}
	}

	for _, p := range neededProjects {
		events, err := env.Store.Events(p)
		if err != nil {
			return nil, err
		}
		for _, e := range events {
			if e.Origin != core.OriginHuman {
				continue
			}
			if (!from.IsZero() && e.Time.Before(from)) || (!until.IsZero() && !e.Time.Before(until)) {
				continue
			}
			tk := turnKey{p, e.Source, e.Session, e.Turn}
			for i := range plans {
				pl := &plans[i]
				if !slices.Contains(pl.targets, p) || pl.rule.CitesEvent(canonOf[p], e) {
					continue
				}
				obs, labeled := local.LookupObservation(st.Observations, pl.health.Revision, e)
				prev, seen := perPlan[i][tk]
				if !labeled {
					if !seen && !e.Time.Before(pl.appliedAt) && slices.ContainsFunc(pl.watches, func(q core.WordQuery) bool { return q.Index(e.Content) >= 0 }) {
						perPlan[i][tk] = turnEval{}
					}
					continue
				}
				isConf := obs.Provenance == core.ProvConfirmed
				window := undelivered
				if e.Time.Before(pl.appliedAt) {
					if isConf {
						window = baseline
					}
				} else {
					_, delivered := local.DeliveredAt(st.Deliveries, canonOf[p], e.Source, pl.health.Revision, e.Time)
					if !delivered && canonOf[p] != p {
						_, delivered = local.DeliveredAt(st.Deliveries, p, e.Source, pl.health.Revision, e.Time)
					}
					if delivered {
						window = postDelivery
					}
				}
				if prev.phase > window {
					continue
				}
				if prev.phase == window {
					if prev.confirmed && !isConf {
						continue
					}
					if prev.confirmed == isConf && outcomePriority(prev.outcome) >= outcomePriority(obs.Outcome) {
						continue
					}
				}
				perPlan[i][tk] = turnEval{outcome: obs.Outcome, confirmed: isConf, phase: window}
			}
		}
	}

	out := make([]core.RuleHealth, len(plans))
	for i := range plans {
		h := plans[i].health
		for _, ev := range perPlan[i] {
			switch ev.phase {
			case candidate:
				h.WatchCandidates++
			case baseline:
				h.Before.Record(ev.outcome)
			case undelivered:
				h.Undelivered++
			case postDelivery:
				if ev.confirmed {
					h.Confirmed.Record(ev.outcome)
				} else {
					h.Estimated.Record(ev.outcome)
				}
			}
		}
		h.Finish()
		out[i] = h
	}
	return out, nil
}

func (env Env) CollectTelemetry(ctx context.Context, v vault.Vault, user, snapshotID string, projects, evalUsers []string, from, until, now time.Time) (core.TelemetrySnapshot, error) {
	if !core.ValidSlug(user) {
		return core.TelemetrySnapshot{}, errors.New("supply a valid --user handle")
	}
	if snapshotID == "" {
		snapshotID = "latest"
	}
	if !core.ValidSlug(snapshotID) {
		return core.TelemetrySnapshot{}, errors.New("invalid --snapshot slug")
	}
	if len(projects) == 0 {
		return core.TelemetrySnapshot{}, errors.New("telemetry requires at least one explicit --project ID")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	st, err := env.Store.ReadState()
	if err != nil {
		return core.TelemetrySnapshot{}, err
	}
	storedProjects, err := env.Store.ListProjects()
	if err != nil {
		return core.TelemetrySnapshot{}, err
	}
	canonOf, _ := env.projectCanonicalMap(ctx, st, storedProjects)
	selected := selectStoredProjects(storedProjects, canonOf, projects)

	byCanon := map[string]*core.ProjectSteering{}
	for _, lp := range selected {
		events, err := env.Store.Events(lp)
		if err != nil {
			return core.TelemetrySnapshot{}, err
		}
		stats, err := local.ComputeStats(lp, events, "", from, until)
		if err != nil {
			return core.TelemetrySnapshot{}, err
		}
		if stats.Steering.Sessions == 0 {
			continue
		}
		cp := canonOf[lp]
		ps := byCanon[cp]
		if ps == nil {
			ps = &core.ProjectSteering{Project: cp, ProjectSlug: core.ProjectSlug(cp)}
			byCanon[cp] = ps
		}
		ps.Add(stats.Steering)
	}

	var projList []core.ProjectSteering
	var totals core.SteeringTotals
	for _, ps := range byCanon {
		ps.Finalize()
		projList = append(projList, *ps)
		totals.Add(ps.SteeringTotals)
	}
	slices.SortFunc(projList, func(a, b core.ProjectSteering) int {
		if a.LongSessions6Plus != b.LongSessions6Plus {
			return b.LongSessions6Plus - a.LongSessions6Plus
		}
		return strings.Compare(a.Project, b.Project)
	})

	cleanEval := slices.Clone(evalUsers)
	if len(cleanEval) == 0 {
		cleanEval = []string{"gosuda"}
		if user != "gosuda" {
			cleanEval = append(cleanEval, user)
		}
	}
	health, err := env.ComputeRecurrence(ctx, v, cleanEval, projects, from, until)
	if err != nil {
		return core.TelemetrySnapshot{}, err
	}
	for i := range health {
		health[i].Title = ""
	}

	snap := core.TelemetrySnapshot{
		SchemaVersion:  core.TelemetrySchemaVersion,
		User:           user,
		SnapshotID:     snapshotID,
		GeneratedAt:    now.UTC().Format(time.RFC3339),
		EvaluatedUsers: cleanEval,
		Totals:         totals,
		Projects:       projList,
		Rules:          health,
	}
	if !from.IsZero() {
		snap.From = from.UTC().Format(time.RFC3339Nano)
	}
	if !until.IsZero() {
		snap.Until = until.UTC().Format(time.RFC3339Nano)
	}
	return snap, snap.VerifySafe()
}
