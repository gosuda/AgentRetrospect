// Command retrospect collects multi-agent conversation evidence into a zero-DB
// local store, distills falsifiable engineering rules into a Git vault, renders
// host instructions, and tracks post-delivery recurrence.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
	"github.com/gosuda/AgentRetrospect/ingest"
	"github.com/gosuda/AgentRetrospect/local"
	"github.com/gosuda/AgentRetrospect/vault"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const usageText = `retrospect v3: zero-DB conversation evidence & engineering judgment loop

Commands:
  bind    [PATH] [--project ID] [--trait SLUG...] [--source SRC...] [--user HANDLE] [--vault DIR] [--auto on|off|status]
          Bind a checkout/monorepo path, enable agent sources, save defaults, or configure periodic automation.
  sync    [--workspace DIR] [--file PATH --source SRC] [--stdin --source SRC] [--offline] [--publish] [--propose] [--estimate]
          Ingest agent logs incrementally, pull org rules, render host/checkout configs + skills, and optionally publish aggregates.
  query   [TEXT...] --project ID [--words] [--context] [--sessions] [--sample] [--stats] [--turn ID...] [--delete-session]
          Search history, inspect turn neighborhoods, read unabridged turns, view token/steering stats, or delete a session.
  rule    <list | stage | accept | drop | promote | candidates | mechanize | personal> [flags]
          Manage locally staged candidates and Git-backed active/mechanized engineering rules.
  observe <candidates | record | health | reflect | benchmark | telemetry | org-report> [flags]
          Inspect post-delivery candidates, record reviewed outcomes, reflect privately, benchmark offline heuristics, or build org reports.
  verify  <PR_URL | BASE..HEAD> [--project ID] [--user HANDLE] [--vault DIR]
          Run an intent-blind, context-isolated diff/PR check mounting active falsification probes and counterexamples.
  mcp     --project ID [--user HANDLE] [--vault DIR]
          Serve the 5-tool project evidence & judgment MCP server on stdio.

Data directory: RETROSPECT_HOME (default: user config/AgentRetrospect).
`

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func splitCSV(vals []string) []string {
	var out []string
	for _, raw := range vals {
		for _, p := range strings.Split(raw, ",") {
			if t := strings.TrimSpace(p); t != "" && !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, s := range vals {
		if t := strings.TrimSpace(s); t != "" {
			return t
		}
	}
	return ""
}

func parseOptionalTime(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil && !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999 {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil && !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999 {
		return t.UTC(), nil
	}
	return time.Time{}, errors.New("expected YYYY-MM-DD or RFC 3339 timestamp")
}

func newFlagSet(name string, diag io.Writer) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(diag)
	return f
}

// parseFlags allows flags and positional arguments in any order before "--".
func parseFlags(f *flag.FlagSet, args []string) error {
	var flagsPart, posPart []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posPart = append(posPart, args[i+1:]...)
			break
		}
		if len(a) > 1 && a[0] == '-' {
			flagsPart = append(flagsPart, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(name, "=") && name != "h" && name != "help" {
				fl := f.Lookup(name)
				isBool := false
				if fl != nil {
					if bf, ok := fl.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
						isBool = true
					}
				}
				if fl != nil && !isBool && i+1 < len(args) {
					i++
					flagsPart = append(flagsPart, args[i])
				}
			}
			continue
		}
		posPart = append(posPart, a)
	}
	if len(posPart) > 0 {
		flagsPart = append(flagsPart, "--")
		flagsPart = append(flagsPart, posPart...)
	}
	return f.Parse(flagsPart)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "retrospect:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, in io.Reader, out, diag io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := io.WriteString(out, usageText)
		return err
	}

	home := os.Getenv("RETROSPECT_HOME")
	// Allow --home override on sync --auto-tick for scheduled tasks.
	for i := 1; i+1 < len(args); i++ {
		if args[i] == "--home" {
			home = args[i+1]
			break
		}
	}
	store, err := local.Open(home)
	if err != nil {
		return err
	}
	env := Env{Store: store, Cache: local.NewCache(store)}

	cmd, sub := args[0], args[1:]
	switch cmd {
	case "bind":
		return env.cmdBind(ctx, sub, out, diag)
	case "sync":
		return env.cmdSync(ctx, sub, in, out, diag)
	case "query":
		return env.cmdQuery(sub, out, diag)
	case "rule":
		return env.cmdRule(ctx, sub, in, out, diag)
	case "observe":
		return env.cmdObserve(ctx, sub, out, diag)
	case "verify":
		return env.cmdVerify(ctx, sub, out, diag)
	case "mcp":
		return env.cmdMCP(ctx, sub, diag)
	default:
		return fmt.Errorf("unknown command %q; run 'retrospect --help'", cmd)
	}
}

func (env Env) cmdBind(ctx context.Context, args []string, out, diag io.Writer) error {
	f := newFlagSet("bind", diag)
	project := f.String("project", "", "explicit canonical project ID")
	var traits, enableSrc, disableSrc multiFlag
	f.Var(&traits, "trait", "technology trait slug (repeatable)")
	f.Var(&enableSrc, "source", "enable collection for agent source(s)")
	f.Var(&disableSrc, "disable-source", "disable collection for agent source(s)")
	exclude := f.Bool("exclude", false, "exclude bound workspace from collection")
	user := f.String("user", "", "default member handle")
	vaultDir := f.String("vault", "", "default Git vault directory")
	autoMode := f.String("auto", "", "periodic automation: on, off, or status")
	org := f.String("org", "gosuda", "organization handle for --auto on")
	publish := f.Bool("publish", false, "opt in to daily aggregate telemetry publish under --auto on")
	estimate := f.Bool("estimate", false, "opt in to post-delivery outcome estimates under --auto on")
	manualTimer := f.Bool("manual-timer", false, "skip OS scheduler installation under --auto on")
	if err := parseFlags(f, args); err != nil {
		return err
	}
	if f.NArg() > 1 {
		return errors.New("bind accepts at most one optional PATH argument")
	}

	if *user != "" || *vaultDir != "" {
		if err := env.Store.SetDefaults(*user, *vaultDir); err != nil {
			return err
		}
	}
	if len(enableSrc) > 0 && len(splitCSV(enableSrc)) == 0 {
		return errors.New("--source requires at least one source name")
	}
	if len(disableSrc) > 0 && len(splitCSV(disableSrc)) == 0 {
		return errors.New("--disable-source requires at least one source name")
	}
	enList, disList := splitCSV(enableSrc), splitCSV(disableSrc)
	manual := enList
	if *autoMode == "on" {
		// Apply these grants only when the enrollment itself is committed.
		manual = nil
		for _, src := range enList {
			if !core.ValidSource(src) || slices.Contains(disList, src) {
				return fmt.Errorf("invalid or disabled automation source %q", src)
			}
		}
	}
	if len(manual) > 0 || len(disList) > 0 {
		if err := env.Store.SetSources(manual, disList); err != nil {
			return err
		}
	}

	var bound *core.ProjectBinding
	if f.NArg() == 1 || *project != "" || *exclude || len(traits) > 0 {
		targetPath := "."
		if f.NArg() == 1 {
			targetPath = f.Arg(0)
		}
		canonPath, err := core.CanonicalPath(targetPath)
		if err != nil {
			return err
		}
		st, err := env.Store.ReadState()
		if err != nil {
			return err
		}
		pid, remote := ingest.DetectProject(ctx, canonPath, st.Bindings)
		if *project != "" {
			pid = core.CanonicalProjectID(*project)
		}
		b, err := env.Store.UpsertBinding(core.ProjectBinding{
			Path:    canonPath,
			Project: pid,
			Remote:  remote,
			Traits:  splitCSV(traits),
			Exclude: *exclude,
		})
		if err != nil {
			return err
		}
		bound = &b
	}

	switch *autoMode {
	case "":
	case "status":
		st, err := env.Store.ReadState()
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(st.Auto)
	case "off":
		st, err := env.Store.ReadState()
		if err != nil {
			return err
		}
		if st.Auto != nil && st.Auto.Scheduled {
			if err := removeSchedule(ctx, env.Store.Root()); err != nil {
				return err
			}
		}
		if err := env.Store.SetAutomation(nil); err != nil {
			return err
		}
	case "on":
		st, err := env.Store.ReadState()
		if err != nil {
			return err
		}
		u := firstNonEmpty(*user, st.DefaultUser)
		if u == "" {
			u = detectGitHubLogin(ctx)
		}
		if !core.ValidSlug(u) || u == *org {
			return errors.New("--auto on requires a valid member --user distinct from --org")
		}
		srcs := enList
		if len(srcs) == 0 {
			srcs = st.EnabledSources
		}
		if len(srcs) == 0 {
			return errors.New("--auto on requires at least one enabled --source")
		}
		var wsPaths []string
		for _, b := range st.Bindings {
			if !b.Exclude && core.IsOrgProject(b.Project, *org) {
				wsPaths = append(wsPaths, b.Path)
			}
		}
		if len(wsPaths) == 0 {
			return fmt.Errorf("--auto on requires at least one bound %s checkout", *org)
		}
		vDir := firstNonEmpty(*vaultDir, st.VaultDir, env.Store.DefaultVaultDir())
		scheduled := false
		if !*manualTimer {
			for _, tool := range []string{"git", "gh", "codex"} {
				if _, err := exec.LookPath(tool); err != nil {
					return err
				}
			}
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			exeCanon, err := core.CanonicalPath(exe)
			if err != nil {
				return err
			}
			if err := installSchedule(ctx, exeCanon, env.Store.Root()); err != nil {
				return err
			}
			scheduled = true
		}
		policy := &local.AutoPolicy{
			Org: *org, User: u, VaultDir: vDir, Sources: srcs,
			Traits: splitCSV(traits), Workspaces: wsPaths,
			Publish: *publish, Estimate: *estimate, Scheduled: scheduled,
			PendingIdle: true, DirtyPublish: *publish,
		}
		if err := env.Store.SetAutomation(policy); err != nil {
			if scheduled && (st.Auto == nil || !st.Auto.Scheduled) {
				return errors.Join(err, removeSchedule(ctx, env.Store.Root()))
			}
			return err
		}
	default:
		return errors.New("--auto must be on, off, or status")
	}

	st, err := env.Store.ReadState()
	if err != nil {
		return err
	}
	sessions, err := env.Store.AllSessions()
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]any{
		"home":            env.Store.Root(),
		"default_user":    st.DefaultUser,
		"vault_dir":       firstNonEmpty(st.VaultDir, env.Store.DefaultVaultDir()),
		"enabled_sources": st.EnabledSources,
		"bound":           bound,
		"bindings":        st.Bindings,
		"sessions":        len(sessions),
		"auto":            st.Auto,
	})
}

func (env Env) cmdSync(ctx context.Context, args []string, in io.Reader, out, diag io.Writer) error {
	f := newFlagSet("sync", diag)
	_ = f.String("home", "", "override RETROSPECT_HOME")
	userFlag := f.String("user", "", "member handle")
	orgFlag := f.String("org", "gosuda", "organization handle")
	vaultFlag := f.String("vault", "", "vault root directory")
	userHomeFlag := f.String("user-home", "", "override OS user home directory for log discovery and host config sync")
	workspaceFlag := f.String("workspace", "", "checkout directory for shared org rule sync")
	fileFlag := f.String("file", "", "explicit transcript/JSONL file to import")
	stdinFlag := f.Bool("stdin", false, "import JSONL events from stdin")
	formatFlag := f.String("format", "auto", "decoder format for --file/--stdin: auto or jsonl")
	var sources, projects, traits multiFlag
	f.Var(&sources, "source", "source name(s)")
	f.Var(&projects, "project", "canonical project ID(s)")
	f.Var(&traits, "trait", "trait slug(s) for --workspace")
	enableDetected := f.Bool("enable-detected", false, "enable detected local agent log sources")
	forceScan := f.Bool("force-scan", false, "rescan unchanged transcript files")
	offline := f.Bool("offline", false, "skip remote Git pull/publish")
	publish := f.Bool("publish", false, "publish privacy-safe aggregate telemetry to gosuda/1")
	snapshot := f.String("snapshot", "latest", "telemetry snapshot slug")
	trunkURL := f.String("trunk-url", vault.DefaultTrunkURL, "organization trunk Git URL")
	trunkRef := f.String("trunk-ref", vault.DefaultTrunkRef, "organization trunk Git ref")
	publishURL := f.String("publish-url", vault.DefaultPublishURL, "telemetry landing Git URL")
	vaultPrefix := f.String("vault-prefix", vault.DefaultVaultPrefix, "monorepo vault subtree prefix")
	propose := f.Bool("propose", false, "stage repeated-correction rules via isolated Codex")
	estimate := f.Bool("estimate", false, "estimate post-delivery outcomes via isolated Codex")
	verifyPRs := f.Bool("verify-prs", false, "verify open @me PRs via isolated Codex")
	skillsDir := f.String("skills-dir", "", "install bundled skills into DIR and exit")
	autoTick := f.Bool("auto-tick", false, "run one scheduled automation cycle")
	dryRun := f.Bool("dry-run", false, "preview changes without writing files or pushing")
	if err := parseFlags(f, args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments; run 'retrospect sync --help'")
	}

	if *dryRun && (*skillsDir != "" || *autoTick || *fileFlag != "" || *stdinFlag) {
		return errors.New("--dry-run cannot be combined with --skills-dir, --auto-tick, --file or --stdin")
	}
	if *skillsDir != "" {
		return vault.InstallSkills(*skillsDir, "all", in, out)
	}
	if *autoTick {
		return env.runAutoTick(ctx, *userHomeFlag, *trunkURL, *trunkRef, *publishURL, *vaultPrefix, out)
	}

	srcList := splitCSV(sources)
	if len(sources) > 0 && len(srcList) == 0 {
		return errors.New("--source requires at least one source name")
	}
	projList := splitCSV(projects)

	// Direct single-file or stdin ingestion mode.
	if *fileFlag != "" || *stdinFlag {
		if len(srcList) != 1 {
			return errors.New("--file / --stdin requires exactly one --source NAME")
		}
		var evs []core.Event
		var err error
		if *stdinFlag {
			evs, err = ingest.Decode(srcList[0], *formatFlag, "", in)
		} else {
			evs, err = ingest.DecodeFile(srcList[0], *formatFlag, *fileFlag)
		}
		if err != nil {
			return err
		}
		override := ""
		if len(projList) == 1 {
			override = projList[0]
		}
		counts, err := env.Store.AppendEvents(srcList[0], override, nil, evs)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(counts)
	}

	userHome := strings.TrimSpace(*userHomeFlag)
	if userHome == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		userHome = h
	}

	user, v, st, err := env.OpenVault(*userFlag, *vaultFlag)
	if err != nil {
		return err
	}
	if user == "" && !*offline && !*dryRun {
		user = detectGitHubLogin(ctx)
	}
	var scanRes ScanSummary
	if !*dryRun {
		scanRes, err = env.ScanLocalLogs(ctx, ScanOptions{
			HomeDir:        userHome,
			Sources:        srcList,
			Projects:       projList,
			EnableDetected: *enableDetected,
			Force:          *forceScan,
		})
		if err != nil {
			return err
		}
	}

	// If no user/vault sync was requested and only local log scanning ran, return scan summary.
	if user == "" && !*publish && *workspaceFlag == "" && len(projList) == 0 {
		return json.NewEncoder(out).Encode(scanRes)
	}
	if !core.ValidSlug(user) || user == *orgFlag {
		return errors.New("supply --user <member-handle> distinct from --org")
	}
	if *publish && (*offline || len(projList) == 0) {
		return errors.New("--publish requires online sync and explicit --project IDs")
	}

	workspace, wsProject := "", ""
	if *workspaceFlag != "" {
		workspace, err = core.CanonicalPath(*workspaceFlag)
		if err != nil || !dirExists(workspace) {
			return errors.New("supply an existing --workspace directory")
		}
		origin := ingest.RemoteIdentity(ctx, workspace)
		if !core.IsOrgProject(origin, *orgFlag) {
			return fmt.Errorf("workspace origin %q must belong to github.com/%s", origin, *orgFlag)
		}
		wsProject = origin
		if core.IsGosudaMonorepoRemote(origin) {
			if top, _, ok := ingest.InspectCheckout(workspace); ok {
				if mp := ingest.NearestMonorepoUnit(top, workspace); mp != "" {
					wsProject = mp
				}
			}
		}
	}

	var pulled bool
	var trunkCommit, pullNote string
	if !*dryRun {
		if err := env.Store.SetDefaults(user, v.Root()); err != nil {
			return err
		}
		if !*offline {
			pulled, trunkCommit, pullNote, err = v.PullOrgTrunk(ctx, env.Store.GitCacheDir(), *trunkURL, *trunkRef, *vaultPrefix, *orgFlag)
			if err != nil {
				return err
			}
			if *publish && !pulled {
				return errors.New("cannot publish telemetry before organization vault lands on trunk")
			}
		}
	}

	selectedTraits := splitCSV(traits)
	if workspace != "" && len(selectedTraits) == 0 {
		if b, ok := local.ResolveBinding(st.Bindings, workspace); ok && b.Project == wsProject {
			selectedTraits = b.Traits
		}
	}
	activeRules, hostTargets, err := env.DeliverHostAndCheckout(v, user, *orgFlag, userHome, workspace, wsProject, selectedTraits, *dryRun)
	if err != nil {
		return err
	}

	var snapPath, pushStatus, landRef, commitSHA string
	pushStatus = "skipped"
	if len(projList) > 0 {
		for _, pid := range projList {
			if !core.IsOrgProject(pid, *orgFlag) {
				return fmt.Errorf("project %q is not a canonical %s repository or monorepo unit", pid, *orgFlag)
			}
		}
		snap, err := env.CollectTelemetry(ctx, v, user, *snapshot, projList, []string{*orgFlag}, time.Time{}, time.Time{}, time.Now().UTC())
		if err != nil {
			return err
		}
		if *publish && snap.Totals.Sessions == 0 {
			return errors.New("no human sessions for selected projects; refusing empty publication")
		}
		snapPath, err = v.WriteTelemetry(snap, *dryRun)
		if err != nil {
			return err
		}
		if *publish && !*dryRun {
			pushStatus, landRef, commitSHA, err = vault.PublishTelemetry(ctx, env.Store.GitCacheDir(), *publishURL, trunkCommit, *vaultPrefix, snap)
			if err != nil {
				return err
			}
		}
	}

	stagedCount, estCount, prCount := 0, 0, 0
	evalProjects := projList
	if len(evalProjects) == 0 && wsProject != "" {
		evalProjects = []string{wsProject}
	}
	if !*dryRun && len(evalProjects) > 0 {
		since := time.Now().UTC().AddDate(0, 0, -30)
		if *propose {
			if stagedCount, err = env.ProposeRepeatedRules(ctx, user, evalProjects, srcList, since, nil); err != nil {
				return err
			}
		}
		if *estimate {
			if estCount, err = env.EstimateOutcomes(ctx, v, user, evalProjects, srcList, selectedTraits, since, nil); err != nil {
				return err
			}
		}
		if *verifyPRs {
			if prCount, err = VerifyOpenOrgPRs(ctx, v, *orgFlag, evalProjects, env.Store.ReviewsDir(), nil, nil); err != nil {
				return err
			}
		}
	}

	return json.NewEncoder(out).Encode(map[string]any{
		"dry_run":       *dryRun,
		"offline":       *offline,
		"org":           *orgFlag,
		"user":          user,
		"vault_dir":     v.Root(),
		"remote_pulled": pulled,
		"pull_note":     pullNote,
		"scan":          scanRes,
		"active_rules":  activeRules,
		"host_targets":  hostTargets,
		"snapshot_path": snapPath,
		"push_status":   pushStatus,
		"land_ref":      landRef,
		"pushed_commit": commitSHA,
		"staged_rules":  stagedCount,
		"estimated":     estCount,
		"verified_prs":  prCount,
	})
}

func (env Env) runAutoTick(ctx context.Context, homeOverride, trunkURL, trunkRef, publishURL, vaultPrefix string, out io.Writer) error {
	st, err := env.Store.ReadState()
	if err != nil {
		return err
	}
	if st.Auto == nil {
		return errors.New("periodic automation is not enabled; run 'retrospect bind --auto on'")
	}
	auto := *st.Auto
	userHome := strings.TrimSpace(homeOverride)
	if userHome == "" {
		userHome, err = os.UserHomeDir()
		if err != nil {
			return err
		}
	}
	v, err := vault.Open(auto.VaultDir, filepath.Join(env.Store.Root(), "projects"))
	if err != nil {
		return err
	}

	var failed []string
	var stepErrs []error
	recordErr := func(step string, e error) {
		if e != nil {
			failed = append(failed, step)
			stepErrs = append(stepErrs, fmt.Errorf("%s: %w", step, e))
		}
	}

	var projects []string
	var checkouts []core.ProjectBinding
	for _, ws := range auto.Workspaces {
		b, ok := local.ResolveBinding(st.Bindings, ws)
		if !ok || b.Exclude || core.PathKey(b.Path) != core.PathKey(ws) || !core.IsOrgProject(b.Project, auto.Org) ||
			(b.Remote != "" && ingest.RemoteIdentity(ctx, ws) != b.Remote) {
			recordErr("workspace", fmt.Errorf("checkout %s is no longer bound to the enrolled organization", ws))
			break
		}
		checkouts = append(checkouts, b)
		if !slices.Contains(projects, b.Project) {
			projects = append(projects, b.Project)
		}
	}

	now := time.Now().UTC()
	var scanRes ScanSummary
	if len(failed) == 0 {
		scanRes, err = env.ScanLocalLogs(ctx, ScanOptions{HomeDir: userHome, Sources: auto.Sources, Projects: projects})
		recordErr("scan", err)
		if scanRes.TotalAdded > 0 {
			auto.PendingIdle = true
			auto.DirtyPublish = auto.Publish
		}
	}

	if len(failed) == 0 && now.Sub(auto.RefreshedAt) >= 24*time.Hour {
		pulled, trunkCommit, _, pullErr := v.PullOrgTrunk(ctx, env.Store.GitCacheDir(), trunkURL, trunkRef, vaultPrefix, auto.Org)
		recordErr("pull", pullErr)
		if pullErr == nil {
			for _, b := range checkouts {
				traits := auto.Traits
				if len(traits) == 0 {
					traits = b.Traits
				}
				_, _, dErr := env.DeliverHostAndCheckout(v, auto.User, auto.Org, userHome, b.Path, b.Project, traits, false)
				if dErr != nil {
					recordErr("deliver", dErr)
					break
				}
			}
			if len(failed) == 0 {
				auto.RefreshedAt = now
			}
			stLatest, err := env.Store.ReadState()
			if err != nil {
				return err
			}
			if stLatest.Auto == nil || stLatest.Auto.Generation != auto.Generation {
				return errors.New("automation was disabled or reconfigured during tick")
			}
			needPub := auto.Publish && pulled && now.Sub(auto.PublishedAt) >= 24*time.Hour && (auto.DirtyPublish || stLatest.LastObservedAt.After(auto.PublishedAt))
			if needPub {
				snap, sErr := env.CollectTelemetry(ctx, v, auto.User, "latest", projects, []string{auto.Org}, time.Time{}, time.Time{}, now)
				if sErr == nil && snap.Totals.Sessions > 0 {
					_, _ = v.WriteTelemetry(snap, false)
					_, _, _, pubErr := vault.PublishTelemetry(ctx, env.Store.GitCacheDir(), publishURL, trunkCommit, vaultPrefix, snap)
					recordErr("publish", pubErr)
					if pubErr == nil {
						auto.PublishedAt = now
						auto.DirtyPublish = false
					}
				} else if sErr == nil {
					auto.DirtyPublish = false
				} else {
					recordErr("telemetry", sErr)
				}
			}
		}
	}

	if len(failed) == 0 && scanRes.TotalAdded == 0 && auto.PendingIdle {
		_, pErr := env.ProposeRepeatedRules(ctx, auto.User, projects, auto.Sources, now.AddDate(0, 0, -30), nil)
		recordErr("propose", pErr)
		auto.PendingIdle = pErr != nil
		if auto.Estimate {
			_, eErr := env.EstimateOutcomes(ctx, v, auto.User, projects, auto.Sources, auto.Traits, now.AddDate(0, 0, -30), nil)
			recordErr("estimate", eErr)
			auto.PendingIdle = auto.PendingIdle || eErr != nil
		}
	}

	if len(failed) == 0 {
		_, vErr := VerifyOpenOrgPRs(ctx, v, auto.Org, projects, env.Store.ReviewsDir(), nil, nil)
		recordErr("verify_prs", vErr)
	}

	auto.FailedSteps = failed
	err = env.Store.FinishAutoTick(auto)
	if err == nil {
		err = json.NewEncoder(out).Encode(auto)
	}
	return errors.Join(append(stepErrs, err)...)
}

func (env Env) cmdQuery(args []string, out, diag io.Writer) error {
	f := newFlagSet("query", diag)
	project := f.String("project", "", "project ID (required)")
	source := f.String("source", "", "filter by source")
	session := f.String("session", "", "filter by session ID")
	var turns, terms multiFlag
	f.Var(&turns, "turn", "read unabridged turn ID(s)")
	f.Var(&terms, "text", "search text (repeatable; or pass positional terms)")
	words := f.Bool("words", false, "unordered Unicode word and stem* prefix search")
	contextMode := f.Bool("context", false, "return turn-neighborhood exchanges")
	sessionsMode := f.Bool("sessions", false, "list sessions in window")
	sampleMode := f.Bool("sample", false, "draw random human request sample")
	statsMode := f.Bool("stats", false, "compute token usage and steering turn-length stats")
	deleteSess := f.Bool("delete-session", false, "physically delete --source and --session from --project")
	role := f.String("role", "", "user or assistant")
	model := f.String("model", "", "exact model ID")
	fromStr := f.String("from", "", "inclusive UTC date or RFC 3339")
	untilStr := f.String("until", "", "exclusive UTC date or RFC 3339")
	offset := f.Int("offset", 0, "pagination offset")
	limit := f.Int("limit", 0, "page size (1-50)")
	if err := parseFlags(f, args); err != nil {
		return err
	}
	if !core.ValidID(*project) {
		return errors.New("supply --project ID")
	}
	if *deleteSess {
		if f.NArg() != 0 || !core.ValidSource(*source) || !core.ValidID(*session) {
			return errors.New("--delete-session requires --project, --source, and --session")
		}
		return env.Store.DeleteSession(*project, *source, *session)
	}

	from, err := parseOptionalTime(*fromStr)
	if err != nil {
		return err
	}
	until, err := parseOptionalTime(*untilStr)
	if err != nil {
		return err
	}
	events, err := env.Store.Events(*project)
	if err != nil {
		return err
	}

	allTerms := append(slices.Clone([]string(terms)), f.Args()...)
	qf := local.QueryFilter{
		Project: *project, Source: *source, Session: *session,
		Turns: splitCSV(turns), Terms: allTerms, Words: *words,
		Role: *role, Model: *model, From: from, Until: until,
		Offset: *offset, Limit: *limit,
	}

	var res any
	switch {
	case *statsMode:
		res, err = local.ComputeStats(*project, events, *source, from, until)
	case *sessionsMode:
		res, err = local.ListSessions(*project, events, qf)
	case *sampleMode:
		res, err = local.SampleRequests(events, qf)
	case *contextMode:
		res, err = local.QueryContext(events, qf)
	default:
		res, err = local.QueryMessages(events, qf)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(res)
}

func (env Env) cmdVerify(ctx context.Context, args []string, out, diag io.Writer) error {
	f := newFlagSet("verify", diag)
	userFlag := f.String("user", "", "rule owner handle")
	orgFlag := f.String("org", "gosuda", "organization handle")
	vaultDir := f.String("vault", "", "vault root directory")
	project := f.String("project", "", "project ID for local revision range verification")
	repoDir := f.String("repo", ".", "local repository path for BASE..HEAD verification")
	if err := parseFlags(f, args); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return errors.New("supply one PR URL (https://github.com/OWNER/REPO/pull/N) or git revision range (BASE..HEAD)")
	}
	target := f.Arg(0)
	user, v, st, err := env.OpenVault(*userFlag, *vaultDir)
	if err != nil {
		return err
	}
	owners := []string{*orgFlag}
	if user != "" && user != *orgFlag {
		owners = append(owners, user)
	}
	if strings.HasPrefix(target, "https://github.com/") {
		path, body, err := VerifyGitHubPR(ctx, v, owners, target, env.Store.ReviewsDir(), nil, nil)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{"report_path": path, "markdown": body})
	}
	pid := *project
	if pid == "" {
		pid, _ = ingest.DetectProject(ctx, *repoDir, st.Bindings)
	}
	report, err := VerifyLocalRange(ctx, v, owners, *repoDir, pid, target, nil)
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, report+"\n")
	return err
}

func (env Env) cmdMCP(ctx context.Context, args []string, diag io.Writer) error {
	f := newFlagSet("mcp", diag)
	project := f.String("project", "", "project ID (required)")
	userFlag := f.String("user", "", "default user handle")
	vaultDir := f.String("vault", "", "vault root directory")
	if err := parseFlags(f, args); err != nil {
		return err
	}
	if f.NArg() != 0 || !core.ValidID(*project) {
		return errors.New("supply --project ID")
	}
	user, v, _, err := env.OpenVault(*userFlag, *vaultDir)
	if err != nil {
		return err
	}
	return buildMCPServer(env, *project, user, v).Run(ctx, &mcp.StdioTransport{})
}
