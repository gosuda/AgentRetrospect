// Package ingest discovers local coding-agent transcripts, resolves Git and
// monorepo project identities, and normalizes multi-agent logs into core.Event.
package ingest

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
)

var LocalSources = []string{"codex", "claude", "agy", "omp", "cursor"}

// InspectCheckout locates the working-tree root and git common directory
// (supporting linked git worktrees) without spawning git subprocesses.
func InspectCheckout(rawPath string) (topLevel, commonDir string, found bool) {
	cur, err := core.CanonicalPath(rawPath)
	if err != nil {
		cur = filepath.Clean(rawPath)
	}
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
			gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir:")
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
				if rel := strings.TrimSpace(string(cdRaw)); rel != "" {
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

func readOriginFromConfig(configPath string) string {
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
		if ok && strings.EqualFold(strings.TrimSpace(k), "url") {
			if id := core.ParseRemoteURL(strings.Trim(strings.TrimSpace(v), `"`)); id != "" {
				return id
			}
		}
	}
	return ""
}

func RemoteIdentity(ctx context.Context, path string) string {
	_, commonDir, found := InspectCheckout(path)
	if !found {
		return ""
	}
	if id := readOriginFromConfig(filepath.Join(commonDir, "config")); id != "" {
		return id
	}
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(tctx, "git", "-C", path, "config", "--get", "remote.origin.url").Output()
	if err != nil {
		return ""
	}
	return core.ParseRemoteURL(string(out))
}

func NearestMonorepoUnit(top, target string) string {
	rel, err := filepath.Rel(top, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	normRel := strings.ReplaceAll(rel, `\`, "/")
	first, _, _ := strings.Cut(normRel, "/")
	if !core.IsMonorepoDomain(first) {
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
					if core.ValidID(cand) {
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
	return core.MonorepoPrefix(normRel)
}

// DetectProject maps a local path or raw workspace identifier to a canonical
// ProjectID, honoring explicit bindings first, then monorepo sub-units, then Git origin.
func DetectProject(ctx context.Context, raw string, bindings []core.ProjectBinding) (projectID, remote string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	info, statErr := os.Stat(s)
	if statErr == nil || core.IsLocalPath(s) {
		if canon, err := core.CanonicalPath(s); err == nil {
			var best core.ProjectBinding
			matched := false
			for _, b := range bindings {
				if core.SameOrWithinPath(b.Path, canon) && (!matched || len(b.Path) > len(best.Path)) {
					best = b
					matched = true
				}
			}
			if matched {
				return best.Project, best.Remote
			}
			if statErr == nil && info.IsDir() {
				remote = RemoteIdentity(ctx, canon)
				if core.IsGosudaMonorepoRemote(remote) {
					if top, _, ok := InspectCheckout(canon); ok {
						if mp := NearestMonorepoUnit(top, canon); mp != "" {
							return mp, remote
						}
					}
				}
				if remote != "" {
					return remote, remote
				}
			}
		}
	}
	return core.CanonicalProjectID(s), ""
}

// DiscoverLogs enumerates regular local transcript files for source without
// following symlinks or opening named pipes.
func DiscoverLogs(homeOverride, source string) ([]string, error) {
	home := strings.TrimSpace(homeOverride)
	var codexHome, ompHome string
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		codexHome = os.Getenv("CODEX_HOME")
		ompHome = os.Getenv("PI_CODING_AGENT_DIR")
	}
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	if ompHome == "" {
		ompHome = filepath.Join(home, ".omp", "agent")
	}

	var files []string
	walk := func(root string) {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return nil
			}
			if !strings.EqualFold(filepath.Ext(d.Name()), ".jsonl") {
				return nil
			}
			if source == "codex" && strings.EqualFold(d.Name(), "history.jsonl") {
				return nil
			}
			files = append(files, p)
			return nil
		})
	}

	switch source {
	case "codex":
		walk(filepath.Join(codexHome, "sessions"))
	case "omp":
		walk(filepath.Join(ompHome, "sessions"))
	case "claude", "cursor":
		projects := filepath.Join(home, "."+source, "projects")
		entries, _ := os.ReadDir(projects)
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			dir := filepath.Join(projects, entry.Name())
			if source == "cursor" {
				walk(filepath.Join(dir, "agent-transcripts"))
				continue
			}
			logs, _ := os.ReadDir(dir)
			for _, l := range logs {
				if l.Type().IsRegular() && strings.EqualFold(filepath.Ext(l.Name()), ".jsonl") {
					files = append(files, filepath.Join(dir, l.Name()))
				}
			}
		}
	case "agy":
		brain := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
		entries, _ := os.ReadDir(brain)
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			dir := filepath.Join(brain, entry.Name(), ".system_generated", "logs")
			for _, name := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
				p := filepath.Join(dir, name)
				if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() {
					files = append(files, p)
					break
				}
			}
		}
	}
	slices.Sort(files)
	return slices.Compact(files), nil
}
