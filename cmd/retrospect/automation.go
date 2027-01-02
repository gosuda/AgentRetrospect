package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cockroachdb/pebble/v2/vfs"
	"github.com/gosuda/AgentRetrospect/insight"
	"github.com/gosuda/AgentRetrospect/store"
)

// One private enrollment per store. Approval applies only to these exact origins.
type enrollment struct {
	User          string            `json:"user"`
	Workspaces    map[string]string `json:"workspaces"`
	Sources       []string          `json:"sources"`
	EnabledByJoin []string          `json:"enabled_by_join,omitempty"`
	Traits        []string          `json:"traits,omitempty"`
	Share         bool              `json:"share_aggregates"`
	Manual        bool              `json:"manual"`
	Vault         string            `json:"vault"`
	LastRun       time.Time         `json:"last_run"`
	Refreshed     time.Time         `json:"refreshed"`
	Published     time.Time         `json:"published"`
	Pending       bool              `json:"pending_analysis"`
	Dirty         bool              `json:"pending_telemetry"`
	Staged        int               `json:"staged"`
	Estimate      bool              `json:"estimate_feedback"`
	Estimated     int               `json:"estimated"`
	Reports       int               `json:"reports"`
	Failed        []string          `json:"failed_steps,omitempty"`
}

func saveEnrollment(path string, e enrollment) error {
	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(path, data)
}

func automationCommand(ctx context.Context, args []string, in io.Reader, out, diag io.Writer) error {
	if len(args) < 2 {
		return errors.New("use join gosuda, leave gosuda, automation status or automation tick")
	}
	op := args[0] + " " + args[1]
	home := os.Getenv("RETROSPECT_HOME")
	switch op {
	case "automation tick":
		f := newSubFlagSet(op, "run one enrolled cycle", "  retrospect automation tick", diag)
		f.StringVar(&home, "home", home, "private store directory")
		if err := f.Parse(args[2:]); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected tick arguments")
		}
	case "leave gosuda", "automation status":
		if len(args) != 2 {
			return errors.New("unexpected arguments")
		}
	case "join gosuda":
	default:
		return errors.New("use join gosuda, leave gosuda, automation status or automation tick")
	}
	db, err := store.Open(home)
	if err != nil {
		return err
	}
	home = filepath.Dir(db.DatabasePath())
	path := filepath.Join(home, "automation.json")
	if op != "automation status" {
		lock, err := vfs.Default.Lock(filepath.Join(home, "automation.lock"))
		if err != nil {
			return fmt.Errorf("automation busy: %w", err)
		}
		defer lock.Close()
	}
	var e enrollment
	data, err := os.ReadFile(path)
	if op == "join gosuda" {
		if err == nil {
			return errors.New("already joined; run leave gosuda before changing consent")
		}
		if !os.IsNotExist(err) {
			return err
		}
		return joinGosuda(ctx, db, path, args[2:], in, out, diag)
	}
	if os.IsNotExist(err) {
		return errors.New("not joined; run retrospect join gosuda")
	}
	if err != nil {
		return err
	}
	if err = json.Unmarshal(data, &e); err != nil {
		return err
	}
	switch op {
	case "leave gosuda":
		if !e.Manual {
			if err := removeSchedule(ctx, home); err != nil {
				return err
			}
		}
		for _, s := range e.EnabledByJoin {
			if err := db.Configure("disable", s); err != nil {
				return err
			}
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, "Automation stopped. Local evidence, reports and installed instructions retained.")
		return err
	case "automation tick":
		ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
		defer cancel()
		err = e.tick(ctx, db, home, time.Now().UTC())
		if saveErr := saveEnrollment(path, e); saveErr != nil {
			return errors.Join(err, saveErr)
		}
	}
	return errors.Join(err, json.NewEncoder(out).Encode(e))
}

func joinGosuda(ctx context.Context, db store.Store, path string, args []string, in io.Reader, out, diag io.Writer) error {
	f := newSubFlagSet("join gosuda", "enroll this device for personal automation", "  retrospect join gosuda\n  retrospect join gosuda --source codex --workspace . --accept-codex", diag)
	var dirs, src, traits multiFlag
	f.Var(&dirs, "workspace", "gosuda checkout root (repeatable, default current checkout)")
	f.Var(&src, "source", "source to collect (repeatable)")
	f.Var(&traits, "trait", "workspace technology (repeatable)")
	user := f.String("user", "", "GitHub member login")
	share := f.Bool("publish", false, "submit changed aggregate snapshots daily for these repositories")
	estimate := f.Bool("estimate", false, "also send bounded pairs of assistant replies and human follow-ups to Codex for separate recurrence estimates")
	manual := f.Bool("manual", false, "run via automation tick instead of installing a timer")
	accept := f.Bool("accept-codex", false, "allow Codex processing of selected human messages and PR artifacts, and host rule sync")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected join arguments")
	}
	if len(dirs) == 0 {
		dirs = append(dirs, ".")
	}
	e := enrollment{User: *user, Workspaces: map[string]string{}, Sources: splitCSV(src), Traits: splitCSV(traits), Share: *share, Manual: *manual, Pending: true, Dirty: *share}
	e.Estimate = *estimate
	for _, tr := range e.Traits {
		if !insight.ValidSlug(tr) {
			return fmt.Errorf("invalid trait %q", tr)
		}
	}
	for _, dir := range dirs {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return err
		}
		root := gitTopLevel(ctx, abs)
		if root == "" {
			return fmt.Errorf("not a Git checkout: %s", dir)
		}
		id := remoteIdentity(ctx, root)
		if !orgProject(id, "gosuda") {
			return fmt.Errorf("%s must have a github.com/gosuda origin", root)
		}
		e.Workspaces[root] = id
	}
	if e.User == "" {
		e.User = detectGitHubLogin(ctx)
	}
	if !insight.ValidSlug(e.User) || e.User == "gosuda" {
		return errors.New("supply a member --user or authenticate gh")
	}
	host, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	e.Vault = filepath.Join(host, ".agents", "insights")
	reader := bufio.NewScanner(in)
	if len(e.Sources) == 0 {
		fmt.Fprintf(diag, "Sources to collect (comma-separated: %s): ", strings.Join(localSources, ","))
		if !reader.Scan() {
			return errors.New("source selection required")
		}
		e.Sources = splitCSV([]string{reader.Text()})
	}
	if len(e.Sources) == 0 {
		return errors.New("choose at least one source")
	}
	for _, s := range e.Sources {
		if !slices.Contains(localSources, s) {
			return fmt.Errorf("unsupported source %q", s)
		}
	}
	if !*accept {
		fmt.Fprintf(diag, "Member: %s; checkouts: %v; sources: %v. Sync home and checkout instructions. Codex may send recent human messages and PR code to its provider. Allow? [y/N] ", e.User, e.Workspaces, e.Sources)
		if !reader.Scan() || !strings.EqualFold(strings.TrimSpace(reader.Text()), "y") {
			return errors.New("enrollment cancelled")
		}
		if !e.Estimate {
			fmt.Fprint(diag, "Also send paired assistant replies and human feedback to Codex for separate estimates? [y/N] ")
			e.Estimate = reader.Scan() && strings.EqualFold(strings.TrimSpace(reader.Text()), "y")
		}
		if !e.Share {
			fmt.Fprint(diag, "Publish daily project aggregates (all recorded sources, no raw messages) to gosuda/1? [y/N] ")
			e.Share = reader.Scan() && strings.EqualFold(strings.TrimSpace(reader.Text()), "y")
		}
	}
	if !e.Manual {
		for _, tool := range []string{"codex", "gh", "git"} {
			if _, err := exec.LookPath(tool); err != nil {
				return err
			}
		}
	}
	home := filepath.Dir(path)
	if err := os.Remove(filepath.Join(home, "joined_scan.json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	enabled, err := db.EnabledSources()
	if err != nil {
		return err
	}
	for _, s := range e.Sources {
		if !slices.Contains(enabled, s) && !slices.Contains(e.EnabledByJoin, s) {
			e.EnabledByJoin = append(e.EnabledByJoin, s)
		}
	}
	if err := saveEnrollment(path, e); err != nil {
		return err
	}
	for _, s := range e.EnabledByJoin {
		if err = db.Configure("enable", s); err != nil {
			break
		}
	}
	if err == nil && !e.Manual {
		var exe string
		exe, err = os.Executable()
		if err == nil {
			if err = installSchedule(ctx, exe, home); err != nil {
				err = errors.Join(err, removeSchedule(ctx, home))
			}
		}
	}
	if err != nil {
		rollback := os.Remove(path)
		for _, s := range e.EnabledByJoin {
			rollback = errors.Join(rollback, db.Configure("disable", s))
		}
		return errors.Join(err, rollback)
	}
	return json.NewEncoder(out).Encode(e)
}

func (e *enrollment) tick(ctx context.Context, db store.Store, home string, now time.Time) error {
	e.LastRun = now
	e.Failed = nil
	var failures []error
	record := func(step string, err error) {
		if err != nil {
			e.Failed = append(e.Failed, step)
			failures = append(failures, fmt.Errorf("%s: %w", step, err))
		}
	}
	var projects, sources []string
	for dir, id := range e.Workspaces {
		if !orgProject(id, "gosuda") || remoteIdentity(ctx, dir) != id {
			record("workspace", fmt.Errorf("checkout origin changed: %s", dir))
			return errors.Join(failures...)
		}
		if !slices.Contains(projects, id) {
			projects = append(projects, id)
		}
	}
	if len(projects) == 0 || len(e.Sources) == 0 {
		return errors.New("empty enrollment scope")
	}
	slices.Sort(projects)
	v, err := insight.Open(e.Vault, db.DatabasePath())
	if err != nil {
		return err
	}
	scan, err := runLocalScan(ctx, db, scanOptions{Sources: e.Sources, Projects: projects})
	record("scan", err)
	for _, s := range e.Sources {
		if slices.Contains(scan.EnabledSources, s) {
			sources = append(sources, s)
		}
	}
	for _, s := range scan.Sources {
		if s.Errors > 0 {
			record("import", fmt.Errorf("%s: %d file errors", s.Source, s.Errors))
		}
	}
	if scan.TotalAdded > 0 {
		e.Pending = true
		e.Dirty = e.Share
	}
	if now.Sub(e.Refreshed) >= 24*time.Hour {
		refreshErr := e.refresh(ctx, db, v, projects, now)
		record("refresh", refreshErr)
		if refreshErr == nil {
			e.Refreshed = now
		}
	}
	if e.Pending && err == nil && scan.TotalAdded == 0 && len(sources) > 0 {
		n, err := proposeRepeated(ctx, db, v, e.User, projects, sources, now.AddDate(0, 0, -30))
		e.Staged += n
		record("proposals", err)
		e.Pending = err != nil
		if e.Estimate {
			count, estimateErr := estimateFeedback(ctx, db, v, e.User, projects, sources, e.Traits, now.AddDate(0, 0, -30))
			e.Estimated += count
			record("estimates", estimateErr)
			e.Pending = e.Pending || estimateErr != nil
		}
	}
	n, err := verifyOpenPRs(ctx, v, "gosuda", e.Workspaces, home)
	e.Reports += n
	record("verification", err)
	return errors.Join(failures...)
}

func (e *enrollment) refresh(ctx context.Context, db store.Store, v insight.Vault, projects []string, now time.Time) error {
	host, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if _, err = v.Init(e.User); err != nil {
		return err
	}
	cache := sudaBareCacheDir(db)
	ok, base, reason, err := pullVaultFromSudaTrunk(ctx, cache, defaultSudaTrunkURL, defaultSudaTrunkRef, defaultVaultPrefix, v, "gosuda")
	if err != nil {
		return err
	}
	if !ok {
		return errors.New(reason)
	}
	for dir, id := range e.Workspaces {
		if _, _, err = syncLocalAgentHosts(db, host, v, e.User, "gosuda", dir, id, orgSyncOptions{Traits: e.Traits}); err != nil {
			return err
		}
	}
	if !e.Share || now.Sub(e.Published) < 24*time.Hour {
		return nil
	}
	last, err := db.LatestObservation()
	if err != nil {
		return err
	}
	if !e.Dirty && !last.After(e.Published) {
		return nil
	}
	snap, err := insight.CollectTelemetry(db, v, insight.TelemetryOptions{User: e.User, Projects: projects, EvalUsers: []string{"gosuda"}, SnapshotID: "latest"})
	if err != nil {
		return err
	}
	if snap.Totals.Sessions > 0 {
		if _, err = v.WriteTelemetry(snap, false); err != nil {
			return err
		}
		if _, _, _, err = pushSnapshot(ctx, cache, defaultSudaUserURL, base, defaultVaultPrefix, snap); err != nil {
			return err
		}
		e.Published = now
	}
	e.Dirty = false
	return nil
}

func runLocalCodex(ctx context.Context, dir, prompt string) (string, error) {
	scratch, err := os.MkdirTemp("", "retrospect-codex-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(scratch)
	if dir == "" {
		dir = scratch
	}
	result := filepath.Join(scratch, "answer")
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "codex", "exec", "--ephemeral", "--ignore-user-config", "--ignore-rules", "--skip-git-repo-check", "--sandbox", "read-only", "-c", "features.shell_tool=false", "-c", "project_doc_max_bytes=0", "--output-last-message", result, "-")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(prompt)
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("codex exec (check version and login): %w", err)
	}
	data, err := os.ReadFile(result)
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "", errors.New("empty Codex response")
	}
	return text, nil
}
