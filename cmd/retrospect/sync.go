package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/insight"
	"github.com/gosuda/AgentRetrospect/skill"
	"github.com/gosuda/AgentRetrospect/store"
)

const (
	defaultSudaTrunkURL = "https://github.com/gosuda/0.git"
	defaultSudaTrunkRef = "refs/suda/main"
	defaultSudaUserURL  = "https://github.com/gosuda/1.git"
	defaultVaultPrefix  = "corp/retrospect-insights"

	fencedBeginMarker = "<!-- BEGIN RETROSPECT INSIGHTS -->"
	fencedEndMarker   = "<!-- END RETROSPECT INSIGHTS -->"
)

type AgentHostTargetResult struct {
	Agent      string `json:"agent"`
	RulePath   string `json:"rule_path"`
	RuleAction string `json:"rule_action"`
	SkillsDir  string `json:"skills_dir,omitempty"`
}

type OrgSyncResult struct {
	DryRun       bool                    `json:"dry_run,omitempty"`
	Offline      bool                    `json:"offline,omitempty"`
	Org          string                  `json:"org"`
	User         string                  `json:"user"`
	VaultDir     string                  `json:"vault_dir"`
	RemotePulled bool                    `json:"remote_pulled"`
	PullNote     string                  `json:"pull_note,omitempty"`
	Scan         ScanResult              `json:"scan"`
	SnapshotPath string                  `json:"snapshot_path"`
	SnapshotID   string                  `json:"snapshot_id"`
	ActiveRules  int                     `json:"active_rules"`
	HostTargets  []AgentHostTargetResult `json:"host_targets"`
	PushStatus   string                  `json:"push_status"` // skipped, up_to_date, landed_requested
	LandRef      string                  `json:"land_ref,omitempty"`
	PushedCommit string                  `json:"pushed_commit,omitempty"`
}

type orgSyncOptions struct {
	User        string
	Org         string
	VaultDir    string
	HomeDir     string
	TrunkURL    string
	TrunkRef    string
	VaultPrefix string
	UserURL     string
	SnapshotID  string
	Offline     bool
	Publish     bool
	Projects    []string
	Workspace   string
	Traits      []string
	DryRun      bool
}

func detectGitHubLogin(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "api", "user", "--jq", ".login").Output()
	if err != nil {
		return ""
	}
	login := strings.TrimSpace(string(out))
	if !insight.ValidSlug(strings.ToLower(login)) {
		return ""
	}
	return strings.ToLower(login)
}

func orgProject(id, org string) bool {
	if org == "gosuda" && strings.HasPrefix(id, "//") {
		return insight.MonorepoPrefix(strings.TrimPrefix(id, "//")) == id
	}
	repo, ok := strings.CutPrefix(id, "github.com/"+org+"/")
	return ok && insight.ValidSlug(strings.ToLower(repo))
}

func sudaBareCacheDir(db store.Store) string {
	return filepath.Join(filepath.Dir(db.DatabasePath()), "suda-cache.git")
}

func ensureBareGitCache(ctx context.Context, cacheDir string) error {
	if _, err := os.Stat(filepath.Join(cacheDir, "HEAD")); err == nil {
		return nil
	}
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "git", "init", "--bare", "--quiet", cacheDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("init bare git cache: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func gitInBare(ctx context.Context, cacheDir string, extraEnv []string, args ...string) ([]byte, error) {
	fullArgs := append([]string{"--git-dir=" + cacheDir}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("git %s: %w (%s)", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// pullVaultFromSudaTrunk fetches only the trunk commit + corp/retrospect-insights subtree
// using a blobless bare cache, requiring zero local gosuda/0 monorepo checkout.
func pullVaultFromSudaTrunk(ctx context.Context, cacheDir, trunkURL, trunkRef, vaultPrefix string, v insight.Vault, org string) (pulled bool, trunkCommit string, note string, err error) {
	if err := ensureBareGitCache(ctx, cacheDir); err != nil {
		return false, "", "", err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	refspec := fmt.Sprintf("+%s:refs/remotes/trunk/target", trunkRef)
	// A named promisor remote lets Git hydrate the selected archive after a blobless fetch.
	for _, kv := range [][2]string{{"remote.trunk.url", trunkURL}, {"remote.trunk.promisor", "true"}, {"remote.trunk.partialclonefilter", "blob:none"}} {
		if _, err := gitInBare(fetchCtx, cacheDir, nil, "config", kv[0], kv[1]); err != nil {
			return false, "", "", err
		}
	}
	if _, err := gitInBare(fetchCtx, cacheDir, nil, "fetch", "--quiet", "--no-tags", "--filter=blob:none", "trunk", refspec); err != nil {
		return false, "", "", fmt.Errorf("fetch %s (%s): %w", trunkURL, trunkRef, err)
	}
	shaBytes, err := gitInBare(fetchCtx, cacheDir, nil, "rev-parse", "--verify", "refs/remotes/trunk/target^{commit}")
	if err != nil {
		return false, "", "", err
	}
	trunkCommit = strings.TrimSpace(string(shaBytes))

	cleanPrefix := strings.Trim(path.Clean(strings.ReplaceAll(vaultPrefix, `\`, "/")), "/")
	treeSpec := trunkCommit + ":" + cleanPrefix + "/" + org
	if _, err := gitInBare(fetchCtx, cacheDir, nil, "rev-parse", "--verify", "-q", treeSpec); err != nil {
		return false, trunkCommit, fmt.Sprintf("%s is not yet landed on %s; keeping local vault", cleanPrefix, trunkRef), nil
	}

	tarBytes, err := gitInBare(fetchCtx, cacheDir, nil, "archive", "--format=tar", treeSpec)
	if err != nil {
		return false, trunkCommit, "", err
	}
	if err := extractVaultTar(tarBytes, v, org); err != nil {
		return false, trunkCommit, "", err
	}
	return true, trunkCommit, "", nil
}

func extractVaultTar(tarBytes []byte, v insight.Vault, org string) error {
	root, err := os.OpenRoot(v.Root())
	if err != nil {
		return err
	}
	defer root.Close()
	tr := tar.NewReader(bytes.NewReader(tarBytes))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		if hdr.Size < 0 || hdr.Size > 8<<20 {
			return fmt.Errorf("remote vault entry %q exceeds 8 MiB limit", hdr.Name)
		}
		cleanRel := path.Clean(strings.TrimPrefix(strings.ReplaceAll(hdr.Name, `\`, "/"), "/"))
		if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") || strings.Contains(cleanRel, "/.staging/") {
			continue
		}
		dir, file, ok := strings.Cut(cleanRel, "/")
		if !ok || (dir != "global" && dir != "traits" && dir != "projects") ||
			!strings.HasSuffix(file, ".md") || !insight.ValidSlug(strings.TrimSuffix(file, ".md")) {
			continue
		}
		dest := filepath.Join(org, dir, file)
		data, err := io.ReadAll(io.LimitReader(tr, hdr.Size+1))
		if err != nil {
			return err
		}
		if int64(len(data)) > hdr.Size {
			return fmt.Errorf("remote vault entry %q size mismatch", hdr.Name)
		}

		if err := root.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		tmp := dest + ".sync-tmp"
		if err := root.WriteFile(tmp, data, 0644); err != nil {
			return err
		}
		if err := root.Rename(tmp, dest); err != nil {
			_ = root.Remove(tmp)
			return err
		}
	}
}

// Publish only the in-memory aggregate. Never mirror local member files or
// delete remote cards, OWNERS, or snapshots created on another machine.
func pushSnapshot(ctx context.Context, cacheDir, userURL, trunkCommit, vaultPrefix string, snap insight.TelemetrySnapshot) (status, landRef, commitSHA string, err error) {
	user := snap.User
	pushCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	baseTreeOut, err := gitInBare(pushCtx, cacheDir, nil, "rev-parse", trunkCommit+"^{tree}")
	if err != nil {
		return "", "", "", err
	}
	baseTree := strings.TrimSpace(string(baseTreeOut))

	tmpIndex := filepath.Join(cacheDir, fmt.Sprintf("index.%s.%d.tmp", user, time.Now().UnixNano()))
	defer func() { _ = os.Remove(tmpIndex) }()
	idxEnv := []string{"GIT_INDEX_FILE=" + tmpIndex}

	if _, err := gitInBare(pushCtx, cacheDir, idxEnv, "read-tree", trunkCommit); err != nil {
		return "", "", "", err
	}

	cleanPrefix := strings.Trim(path.Clean(strings.ReplaceAll(vaultPrefix, `\`, "/")), "/")
	userPrefix := cleanPrefix + "/" + user
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return "", "", "", err
	}
	hash := exec.CommandContext(pushCtx, "git", "--git-dir="+cacheDir, "hash-object", "-w", "--stdin")
	hash.Stdin = bytes.NewReader(append(raw, '\n'))
	blob, err := hash.Output()
	if err != nil {
		return "", "", "", fmt.Errorf("hash telemetry: %w", err)
	}
	repoPath := userPrefix + "/telemetry/" + snap.SnapshotID + ".json"
	if _, err := gitInBare(pushCtx, cacheDir, idxEnv, "update-index", "--add", "--cacheinfo", "100644", strings.TrimSpace(string(blob)), repoPath); err != nil {
		return "", "", "", err
	}

	newTreeOut, err := gitInBare(pushCtx, cacheDir, idxEnv, "write-tree")
	if err != nil {
		return "", "", "", err
	}
	newTree := strings.TrimSpace(string(newTreeOut))
	if newTree == baseTree {
		return "up_to_date", "", "", nil
	}

	h := sha1.Sum([]byte(fmt.Sprintf("%s:%s:%s", user, trunkCommit, newTree)))
	changeID := "I" + hex.EncodeToString(h[:])
	msg := fmt.Sprintf("%s: sync selected project telemetry\n\nChange-Id: %s\n", userPrefix, changeID)

	authorEnv := append(slices.Clone(idxEnv),
		"GIT_AUTHOR_NAME="+user,
		"GIT_AUTHOR_EMAIL="+user+"@users.noreply.github.com",
		"GIT_COMMITTER_NAME="+user,
		"GIT_COMMITTER_EMAIL="+user+"@users.noreply.github.com",
	)
	cmd := exec.CommandContext(pushCtx, "git", "--git-dir="+cacheDir, "commit-tree", newTree, "-p", trunkCommit)
	cmd.Env = append(os.Environ(), authorEnv...)
	cmd.Stdin = strings.NewReader(msg)
	commitOut, err := cmd.CombinedOutput()
	if err != nil {
		return "", "", "", fmt.Errorf("commit-tree: %w (%s)", err, strings.TrimSpace(string(commitOut)))
	}
	commitSHA = strings.TrimSpace(string(commitOut))

	wsRef := fmt.Sprintf("refs/ws/%s/retrospect-sync", user)
	landRef = fmt.Sprintf("refs/heads/land/retrospect-sync-%s", user)
	lsOut, err := gitInBare(pushCtx, cacheDir, nil, "ls-remote", userURL, wsRef, landRef)
	if err != nil {
		return "", "", "", fmt.Errorf("ls-remote %s: %w", userURL, err)
	}
	remoteTips := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(lsOut)), "\n") {
		sha, ref, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok {
			remoteTips[ref] = sha
		}
	}
	pushArgs := []string{
		"push", "--quiet", "--atomic",
		fmt.Sprintf("--force-with-lease=%s:%s", wsRef, remoteTips[wsRef]),
		"--force-with-lease=" + landRef + ":",
		userURL,
		commitSHA + ":" + wsRef,
		commitSHA + ":" + landRef,
	}
	if _, err := gitInBare(pushCtx, cacheDir, nil, pushArgs...); err != nil {
		return "", "", "", err
	}
	return "land_requested", landRef, commitSHA, nil
}

func upsertFencedSection(filePath, markdownBody string, dryRun bool) (string, error) {
	trimmedBody := strings.TrimSpace(strings.ReplaceAll(markdownBody, "\r\n", "\n"))
	existingRaw, err := os.ReadFile(filePath)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	existing := strings.ReplaceAll(string(existingRaw), "\r\n", "\n")

	startIdx := strings.Index(existing, fencedBeginMarker)
	endIdx := strings.Index(existing, fencedEndMarker)
	hasFence := startIdx >= 0 && endIdx > startIdx

	if trimmedBody == "" {
		if !exists {
			return "unchanged", nil
		}
		if !hasFence {
			return "unchanged", nil
		}
		before := strings.TrimRight(existing[:startIdx], "\n")
		after := strings.TrimLeft(existing[endIdx+len(fencedEndMarker):], "\n")
		var next string
		switch {
		case before != "" && after != "":
			next = before + "\n\n" + after + "\n"
		case before != "":
			next = before + "\n"
		case after != "":
			next = after + "\n"
		}
		if next == "" {
			if !dryRun {
				if err := os.Remove(filePath); err != nil && !os.IsNotExist(err) {
					return "", err
				}
			}
			return "removed", nil
		}
		if next == existing {
			return "unchanged", nil
		}
		if !dryRun {
			if err := os.WriteFile(filePath, []byte(next), 0644); err != nil {
				return "", err
			}
		}
		return "written", nil
	}

	block := fencedBeginMarker + "\n" + trimmedBody + "\n" + fencedEndMarker
	var next string
	switch {
	case !exists || strings.TrimSpace(existing) == "":
		next = block + "\n"
	case hasFence:
		before := existing[:startIdx]
		after := existing[endIdx+len(fencedEndMarker):]
		next = before + block + after
		if !strings.HasSuffix(next, "\n") {
			next += "\n"
		}
	default:
		next = strings.TrimRight(existing, "\n") + "\n\n" + block + "\n"
	}

	if exists && next == existing {
		return "unchanged", nil
	}
	if !dryRun {
		if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
			return "", err
		}
		tmp := filePath + ".retrospect-tmp"
		if err := os.WriteFile(tmp, []byte(next), 0644); err != nil {
			return "", err
		}
		if err := os.Rename(tmp, filePath); err != nil {
			_ = os.Remove(tmp)
			return "", err
		}
	}
	return "written", nil
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// Home files carry the member's global judgments only. Organization rules
// and selected traits belong inside an explicitly selected checkout.
func syncLocalAgentHosts(db store.Store, home string, v insight.Vault, user, org, workspace, project string, opts orgSyncOptions) (int, []AgentHostTargetResult, error) {
	var results []AgentHostTargetResult
	users := []string{user}
	global := []string{insight.ScopeGlobal}
	bundle, err := v.Mount(insight.MountOptions{Users: users, Scopes: global})
	if err != nil {
		return 0, nil, err
	}
	active := len(bundle.Cards)
	body := bundle.Markdown()
	install := func(dir string) error {
		if opts.DryRun {
			return nil
		}
		return skill.Install(dir, "all", nil, io.Discard)
	}
	managed := func(agent, target, skills string) error {
		r, err := v.Sync(insight.SyncOptions{Users: users, Scopes: global, Targets: []string{target}, DryRun: opts.DryRun})
		if err != nil {
			return err
		}
		results = append(results, AgentHostTargetResult{Agent: agent, RulePath: target, RuleAction: r.Targets[0].Action, SkillsDir: skills})
		if agent == "agy" && !opts.DryRun {
			if err := db.ReplaceDeliveries(target, "*", agent, r.Revisions, time.Now().UTC()); err != nil {
				return err
			}
		}
		return install(skills)
	}
	if err := managed("agents-universal", filepath.Join(home, ".agents", "rules", "gosuda-judgment.md"), filepath.Join(home, ".agents", "skills")); err != nil {
		return 0, nil, err
	}
	if dirExists(filepath.Join(home, ".gemini")) {
		cfg := filepath.Join(home, ".gemini", "config")
		if err := managed("agy", filepath.Join(cfg, "rules", "gosuda-judgment.md"), filepath.Join(cfg, "skills")); err != nil {
			return 0, nil, err
		}
		if _, err := upsertFencedSection(filepath.Join(cfg, "rules", "retrospect-project.md"), personalDirective("agy"), opts.DryRun); err != nil {
			return 0, nil, err
		}
	}
	fence := func(agent, target, text string) error {
		act, err := upsertFencedSection(target, text, opts.DryRun)
		if err == nil {
			results = append(results, AgentHostTargetResult{Agent: agent, RulePath: target, RuleAction: act})
		}
		return err
	}
	for _, host := range []struct{ name, dir, file string }{
		{"codex", ".codex", "AGENTS.md"}, {"claude", ".claude", "CLAUDE.md"}, {"omp", ".omp", "agent/AGENTS.md"},
	} {
		dir := filepath.Join(home, host.dir)
		if !dirExists(dir) {
			continue
		}
		target := filepath.Join(dir, host.file)
		if err := fence(host.name, target, body+"\n\n"+personalDirective(host.name)); err != nil {
			return 0, nil, err
		}
		if !opts.DryRun {
			if err := db.ReplaceDeliveries(target, "*", host.name, bundle.Revisions(), time.Now().UTC()); err != nil {
				return 0, nil, err
			}
		}
		if host.name != "omp" {
			skills := filepath.Join(dir, "skills")
			if err := install(skills); err != nil {
				return 0, nil, err
			}
			results[len(results)-1].SkillsDir = skills
		}
	}
	if workspace != "" {
		scopes := []string{insight.ScopeGlobal, insight.ScopeProject}
		if len(opts.Traits) > 0 {
			scopes = append(scopes, insight.ScopeTrait)
		}
		selection := insight.MountOptions{Users: []string{org}, Scopes: scopes, Project: project, Traits: opts.Traits}
		rules, err := v.Mount(selection)
		if err != nil {
			return 0, nil, err
		}
		active += len(rules.Cards)
		text := rules.Markdown()
		for _, host := range []struct {
			file    string
			sources []string
		}{
			{"AGENTS.md", []string{"codex", "omp"}}, {"CLAUDE.md", []string{"claude"}},
		} {
			target := filepath.Join(workspace, host.file)
			if err := fence("workspace", target, text); err != nil {
				return 0, nil, err
			}
			if !opts.DryRun && project != "" {
				for _, source := range host.sources {
					if err := db.ReplaceDeliveries(target, project, source, rules.Revisions(), time.Now().UTC()); err != nil {
						return 0, nil, err
					}
				}
			}
		}
		target := filepath.Join(workspace, ".agents", "rules", "gosuda-judgment.md")
		r, err := v.Sync(insight.SyncOptions{Users: selection.Users, Scopes: scopes, Traits: opts.Traits, Project: project, Targets: []string{target}, DryRun: opts.DryRun})
		if err != nil {
			return 0, nil, err
		}
		results = append(results, AgentHostTargetResult{Agent: "workspace", RulePath: target, RuleAction: r.Targets[0].Action})
		if !opts.DryRun && project != "" {
			if err := db.ReplaceDeliveries(target, project, "agy", r.Revisions, time.Now().UTC()); err != nil {
				return 0, nil, err
			}
			if err := db.SetPrivateMount(workspace, store.PrivateMount{Project: project, User: user, Vault: v.Root(), Traits: opts.Traits}); err != nil {
				return 0, nil, err
			}
		}
	}
	return active, results, nil
}

func runOrgSync(ctx context.Context, db store.Store, opts orgSyncOptions) (OrgSyncResult, error) {
	homeDir := strings.TrimSpace(opts.HomeDir)
	if homeDir == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return OrgSyncResult{}, err
		}
		homeDir = h
	}
	org := strings.TrimSpace(opts.Org)
	if org == "" {
		org = "gosuda"
	}
	if !insight.ValidSlug(org) {
		return OrgSyncResult{}, errors.New("invalid --org handle")
	}

	defaults, err := db.GetInsightDefaults()
	if err != nil {
		return OrgSyncResult{}, err
	}
	user := firstNonEmpty(opts.User, os.Getenv("RETROSPECT_USER"), defaults.User)
	if user == "" && !opts.Offline && !opts.DryRun {
		user = detectGitHubLogin(ctx)
	}
	if !insight.ValidSlug(user) {
		return OrgSyncResult{}, errors.New("supply --user <github-login> (or authenticate 'gh auth login')")
	}

	vaultDir := firstNonEmpty(opts.VaultDir, os.Getenv("RETROSPECT_INSIGHTS_DIR"), defaults.Dir, filepath.Join(homeDir, ".agents", "insights"))
	v, err := insight.Open(vaultDir, db.DatabasePath())
	if err != nil {
		return OrgSyncResult{}, err
	}

	if user == org {
		return OrgSyncResult{}, errors.New("member and organization handles must differ")
	}
	if opts.Publish && (opts.Offline || len(opts.Projects) == 0) {
		return OrgSyncResult{}, errors.New("--publish requires online sync and explicit --project IDs")
	}
	if opts.SnapshotID != "" && (!insight.ValidSlug(opts.SnapshotID) || len(opts.Projects) == 0) {
		return OrgSyncResult{}, errors.New("--snapshot requires a valid slug and explicit --project IDs")
	}
	for _, id := range opts.Projects {
		if !orgProject(id, org) {
			return OrgSyncResult{}, fmt.Errorf("project %q is not a canonical %s repository or monorepo prefix", id, org)
		}
	}
	workspace, project := "", ""
	if opts.Workspace != "" {
		workspace, err = filepath.Abs(opts.Workspace)
		if err != nil || !dirExists(workspace) {
			return OrgSyncResult{}, errors.New("supply an existing workspace directory")
		}
		origin := remoteIdentity(ctx, workspace)
		if !orgProject(origin, org) {
			return OrgSyncResult{}, fmt.Errorf("workspace origin must belong to github.com/%s", org)
		}
		project = origin
		if origin == "github.com/gosuda/0" {
			project = nearestProjectRootInMonorepo(gitTopLevel(ctx, workspace), workspace)
		}
	} else if len(opts.Traits) > 0 {
		return OrgSyncResult{}, errors.New("--trait requires --workspace")
	}

	cacheDir := sudaBareCacheDir(db)
	var pulled bool
	var trunkCommit, pullNote string
	var scanRes ScanResult
	if !opts.DryRun {
		if _, err := v.Init(user); err != nil {
			return OrgSyncResult{}, err
		}
		if !opts.Offline {
			pulled, trunkCommit, pullNote, err = pullVaultFromSudaTrunk(ctx, cacheDir, opts.TrunkURL, opts.TrunkRef, opts.VaultPrefix, v, org)
			if err != nil {
				return OrgSyncResult{}, err
			}
			if !pulled && opts.Publish {
				return OrgSyncResult{}, errors.New("cannot publish before the organization vault lands")
			}
		}
		if err := db.SetInsightDefaults(store.InsightDefaults{User: user, Dir: v.Root(), SyncTargets: defaults.SyncTargets}); err != nil {
			return OrgSyncResult{}, err
		}
		// Collection is separately authorized with enable or scan --enable-detected.
		scanRes, err = runLocalScan(ctx, db, scanOptions{HomeDir: opts.HomeDir})
		if err != nil {
			return OrgSyncResult{}, err
		}
	}

	var snap insight.TelemetrySnapshot
	var snapID, snapPath string
	if len(opts.Projects) > 0 {
		canonical, err := buildStoreCanonicalMap(ctx, db)
		if err != nil {
			return OrgSyncResult{}, err
		}
		snapID = firstNonEmpty(opts.SnapshotID, "latest")
		snap, err = insight.CollectTelemetry(db, v, insight.TelemetryOptions{
			User: user, SnapshotID: snapID, Projects: opts.Projects,
			EvalUsers: []string{org}, CanonicalMap: canonical,
		})
		if err != nil {
			return OrgSyncResult{}, err
		}
		if opts.Publish && snap.Totals.Sessions == 0 {
			return OrgSyncResult{}, errors.New("no human sessions for selected projects; refusing empty publication")
		}
		snapPath, err = v.WriteTelemetry(snap, opts.DryRun)
		if err != nil {
			return OrgSyncResult{}, err
		}
	}
	activeRules, hostResults, err := syncLocalAgentHosts(db, homeDir, v, user, org, workspace, project, opts)
	if err != nil {
		return OrgSyncResult{}, err
	}

	pushStatus := "skipped"
	var landRef, pushedCommit string
	if opts.Publish && !opts.DryRun {
		pushStatus, landRef, pushedCommit, err = pushSnapshot(ctx, cacheDir, opts.UserURL, trunkCommit, opts.VaultPrefix, snap)
		if err != nil {
			return OrgSyncResult{}, err
		}
	}

	return OrgSyncResult{
		DryRun:       opts.DryRun,
		Offline:      opts.Offline,
		Org:          org,
		User:         user,
		VaultDir:     v.Root(),
		RemotePulled: pulled,
		PullNote:     pullNote,
		Scan:         scanRes,
		SnapshotPath: snapPath,
		SnapshotID:   snapID,
		ActiveRules:  activeRules,
		HostTargets:  hostResults,
		PushStatus:   pushStatus,
		LandRef:      landRef,
		PushedCommit: pushedCommit,
	}, nil
}

func syncCommand(ctx context.Context, db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("sync", "refresh organization judgments and sync enabled sources; publication requires explicit projects and --publish",
		"  retrospect sync --user gosunuts --workspace . --trait go\n  retrospect sync --offline\n  retrospect sync --project github.com/gosuda/portal-tunnel --publish --dry-run", diag)
	userFlag := f.String("user", "", "member GitHub handle (defaults to saved user or 'gh api user')")
	orgFlag := f.String("org", "gosuda", "shared organization handle in the vault")
	dirFlag := f.String("dir", "", "local insights vault directory (default: ~/.agents/insights)")
	homeFlag := f.String("home", "", "override user home directory")
	trunkURL := f.String("trunk-url", defaultSudaTrunkURL, "gosuda/0 trunk Git URL")
	trunkRef := f.String("trunk-ref", defaultSudaTrunkRef, "gosuda/0 trunk Git ref")
	vaultPrefix := f.String("vault-prefix", defaultVaultPrefix, "monorepo path of the insight vault")
	userURL := f.String("user-url", defaultSudaUserURL, "gosuda/1 workspace/landing Git URL")
	snapshotFlag := f.String("snapshot", "", "snapshot slug for selected projects (default: latest)")
	var projects, traits multiFlag
	f.Var(&projects, "project", "exact organization project ID to include in telemetry (repeatable)")
	f.Var(&traits, "trait", "technology to apply in the selected workspace (repeatable)")
	workspace := f.String("workspace", "", "apply organization rules only inside this organization checkout")
	offline := f.Bool("offline", false, "run local scan, telemetry, and multi-agent rule deployment without remote Git fetch/push")
	publish := f.Bool("publish", false, "submit only the selected aggregate snapshot to gosuda/1")
	dryRun := f.Bool("dry-run", false, "preview sync actions without writing host configs or pushing")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments; run 'retrospect sync --help'")
	}
	res, err := runOrgSync(ctx, db, orgSyncOptions{
		User:        *userFlag,
		Org:         *orgFlag,
		VaultDir:    *dirFlag,
		HomeDir:     *homeFlag,
		TrunkURL:    *trunkURL,
		TrunkRef:    *trunkRef,
		VaultPrefix: *vaultPrefix,
		UserURL:     *userURL,
		SnapshotID:  *snapshotFlag,
		Offline:     *offline,
		Publish:     *publish,
		Projects:    splitCSV(projects),
		Workspace:   *workspace,
		Traits:      splitCSV(traits),
		DryRun:      *dryRun,
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(res)
}
