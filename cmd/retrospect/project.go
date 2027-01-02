package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/insight"
	"github.com/gosuda/AgentRetrospect/store"
)

// parseRemoteURL retains only host and repository path, never credentials or query strings.
func parseRemoteURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		host, repo, ok := strings.Cut(raw, ":")
		if !ok || !strings.Contains(host, "@") {
			return ""
		}
		raw = "ssh://" + host + "/" + repo
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Path == "" {
		return ""
	}
	repo := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	if repo == "" {
		return ""
	}
	id := strings.ToLower(u.Hostname()) + "/" + repo
	if !action.ValidID(id) {
		return ""
	}
	return id
}

// inspectGitCheckout resolves topLevel and origin remote URL directly from .git metadata
// (including linked git worktrees) without spawning git subprocesses on every path.
func inspectGitCheckout(path string) (topLevel, commonDir string, found bool) {
	cur := filepath.Clean(path)
	for {
		dotGit := filepath.Join(cur, ".git")
		info, err := os.Stat(dotGit)
		if err == nil {
			if info.IsDir() {
				return cur, dotGit, true
			}
			raw, err := os.ReadFile(dotGit)
			if err != nil {
				return "", "", false
			}
			line := strings.TrimSpace(string(raw))
			gitDir, ok := strings.CutPrefix(line, "gitdir:")
			if !ok {
				return "", "", false
			}
			gitDir = strings.TrimSpace(gitDir)
			if !filepath.IsAbs(gitDir) {
				gitDir = filepath.Join(cur, gitDir)
			}
			gitDir = filepath.Clean(gitDir)
			common := gitDir
			if cdRaw, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
				rel := strings.TrimSpace(string(cdRaw))
				if rel != "" {
					if filepath.IsAbs(rel) {
						common = filepath.Clean(rel)
					} else {
						common = filepath.Clean(filepath.Join(gitDir, rel))
					}
				}
			}
			return cur, common, true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", "", false
		}
		cur = parent
	}
}

func readOriginFromGitConfig(configPath string) string {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return ""
	}
	inOrigin := false
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			sec := strings.ToLower(strings.TrimSpace(trimmed[1 : len(trimmed)-1]))
			inOrigin = sec == `remote "origin"`
			continue
		}
		if !inOrigin {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "url") {
			continue
		}
		val := strings.TrimSpace(v)
		val = strings.Trim(val, `"`)
		if id := parseRemoteURL(val); id != "" {
			return id
		}
	}
	return ""
}

// Only retain the repository host and path, never credentials or query strings.
func remoteIdentity(ctx context.Context, path string) string {
	_, commonDir, found := inspectGitCheckout(path)
	if !found {
		return ""
	}
	if id := readOriginFromGitConfig(filepath.Join(commonDir, "config")); id != "" {
		return id
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "git", "-C", path, "config", "--get", "remote.origin.url").Output()
	if err != nil {
		return ""
	}
	return parseRemoteURL(string(data))
}

func gitTopLevel(ctx context.Context, path string) string {
	if top, _, found := inspectGitCheckout(path); found {
		return top
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "git", "-C", path, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return ""
	}
	return filepath.Clean(strings.TrimSpace(string(data)))
}

func isGosudaMonorepoRemote(remote string) bool {
	r := strings.ToLower(strings.TrimSpace(remote))
	return strings.HasSuffix(r, "/gosuda/0")
}

// nearestProjectRootInMonorepo walks upward from target toward top to find a module root
// (go.mod, Cargo.toml, package.json) inside a gosuda/0 domain directory, falling back to
// MonorepoPrefix.
func nearestProjectRootInMonorepo(top, target string) string {
	rel, err := filepath.Rel(top, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	normRel := strings.ReplaceAll(rel, `\`, "/")
	first, _, _ := strings.Cut(normRel, "/")
	if !insight.IsMonorepoDomain(first) {
		return ""
	}
	cur := filepath.Clean(target)
	for {
		curRel, err := filepath.Rel(top, cur)
		if err != nil || curRel == "." || strings.HasPrefix(curRel, "..") {
			break
		}
		normCur := strings.ReplaceAll(curRel, `\`, "/")
		if strings.Contains(normCur, "/") {
			for _, manifest := range []string{"go.mod", "Cargo.toml", "package.json"} {
				if info, err := os.Stat(filepath.Join(cur, manifest)); err == nil && !info.IsDir() {
					cand := "//" + normCur
					if action.ValidID(cand) {
						return cand
					}
				}
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur || parent == top {
			break
		}
		cur = parent
	}
	return insight.MonorepoPrefix(normRel)
}

// resolveCanonicalProject maps a workspace path or raw project ID to a machine-independent
// project identifier using registered workspaces, Git remote/worktree metadata, and gosuda/0 domain prefixes.
func resolveCanonicalProject(ctx context.Context, db store.Store, raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if entries, err := db.Workspaces(); err == nil {
		cleanRaw := filepath.Clean(s)
		for _, w := range entries {
			if strings.EqualFold(filepath.Clean(w.Path), cleanRaw) || w.Project == s {
				if !insight.IsLocalPath(w.Project) && w.Project != "" {
					return insight.CanonicalProject(w.Project)
				}
				if w.Remote != "" {
					return insight.CanonicalProject(w.Remote)
				}
			}
		}
	}
	if info, err := os.Stat(s); err == nil && info.IsDir() {
		if abs, err := filepath.Abs(s); err == nil {
			remote := remoteIdentity(ctx, abs)
			if isGosudaMonorepoRemote(remote) {
				if top := gitTopLevel(ctx, abs); top != "" {
					if mp := nearestProjectRootInMonorepo(top, abs); mp != "" {
						return mp
					}
				}
			}
			if remote != "" {
				return remote
			}
		}
	}
	return insight.CanonicalProject(s)
}

func projectIdentity(ctx context.Context, db store.Store, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 1 && args[0] == "list" {
		entries, err := db.Workspaces()
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(entries)
	}
	if len(args) >= 1 && args[0] == "resolve" {
		if len(args) > 2 {
			return errors.New("use project resolve [PATH]")
		}
		target := "."
		if len(args) == 2 {
			target = args[1]
		}
		abs := target
		if resolved, err := filepath.Abs(target); err == nil {
			abs = resolved
		}
		var remote string
		if info, err := os.Stat(abs); err == nil && info.IsDir() {
			remote = remoteIdentity(ctx, abs)
		}
		canon := resolveCanonicalProject(ctx, db, abs)
		return json.NewEncoder(out).Encode(struct {
			Path        string `json:"path"`
			ProjectID   string `json:"project_id"`
			ProjectSlug string `json:"project_slug"`
			Remote      string `json:"remote,omitempty"`
		}{
			Path:        abs,
			ProjectID:   canon,
			ProjectSlug: insight.ProjectSlug(canon),
			Remote:      remote,
		})
	}
	if len(args) != 3 || (args[0] != "register" && args[0] != "alias") || !action.ValidID(args[1]) {
		return errors.New("use project list, project resolve [PATH], or project register|alias ID PATH")
	}
	path, err := filepath.Abs(args[2])
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		// A foreign workspace may only exist in the imported transcript.
		if args[0] != "alias" || !os.IsNotExist(err) || !absoluteWorkspace(args[2]) {
			return err
		}
		path = args[2]
	}
	if args[0] == "alias" && absoluteWorkspace(args[2]) && !filepath.IsAbs(args[2]) {
		path = args[2]
		info = nil
	}
	if (info != nil && !info.IsDir()) || !action.ValidID(path) {
		return errors.New("expected a workspace directory")
	}
	w := store.Workspace{Project: args[1], Path: path}
	if info != nil {
		w.Remote = remoteIdentity(ctx, path)
	}
	entries, err := db.Workspaces()
	if err != nil {
		return err
	}
	if ids := w.Candidates(entries); len(ids) > 0 {
		fmt.Fprintf(out, "Projects with the same Git remote: %q\n", ids)
	}
	if _, err := fmt.Fprintf(out, "Map %q to %q for future imports without --project? [yes/no] ", path, w.Project); err != nil {
		return err
	}
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && err != io.EOF {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(answer), "yes") {
		return nil
	}
	return db.Register(w, args[0] == "alias")
}

func absoluteWorkspace(path string) bool {
	return strings.HasPrefix(path, "/") || strings.HasPrefix(path, "\\\\") || len(path) >= 3 && path[1] == ':' && (path[2] == '/' || path[2] == '\\')
}
