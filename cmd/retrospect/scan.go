package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/adapter"
	"github.com/gosuda/AgentRetrospect/insight"
	"github.com/gosuda/AgentRetrospect/store"
)

type scanFileStamp struct {
	Size        int64 `json:"size"`
	ModUnixNano int64 `json:"mod_unix_nano"`
}

type scanState struct {
	Files map[string]scanFileStamp `json:"files"`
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

type ScanResult struct {
	HomeDir        string              `json:"home_dir"`
	EnabledSources []string            `json:"enabled_sources"`
	Sources        []ScanSourceSummary `json:"sources"`
	TotalAdded     int                 `json:"total_added"`
}

type scanOptions struct {
	HomeDir        string
	ConfigDir      string
	Sources        []string
	Projects       []string
	EnableDetected bool
	Force          bool
}

func scanStatePath(db store.Store) string {
	return filepath.Join(filepath.Dir(db.DatabasePath()), "scan_state.json")
}

func loadScanState(path string) scanState {
	raw, err := os.ReadFile(path)
	if err != nil {
		return scanState{Files: map[string]scanFileStamp{}}
	}
	var st scanState
	if json.Unmarshal(raw, &st) != nil || st.Files == nil {
		return scanState{Files: map[string]scanFileStamp{}}
	}
	return st
}

func saveScanState(path string, st scanState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func discoverLocalAgentFiles(homeDir, userCfgDir, codexRoot, ompRoot string) map[string][]string {
	found := map[string][]string{}
	add := func(src, p string) {
		clean := filepath.Clean(p)
		if !slices.Contains(found[src], clean) {
			found[src] = append(found[src], clean)
		}
	}

	// 1. Codex: $CODEX_HOME/sessions or ~/.codex/sessions/**/*.jsonl (excluding history.jsonl).
	if codexRoot == "" && homeDir != "" {
		codexRoot = filepath.Join(homeDir, ".codex")
	}
	if codexRoot != "" {
		sessDir := filepath.Join(codexRoot, "sessions")
		_ = filepath.WalkDir(sessDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			base := strings.ToLower(d.Name())
			if strings.HasSuffix(base, ".jsonl") && base != "history.jsonl" {
				add("codex", p)
			}
			return nil
		})
	}

	// 2. Claude Code: ~/.claude/projects/<project>/<session>.jsonl (skip subagents/ sidechains).
	if homeDir != "" {
		claudeProjects := filepath.Join(homeDir, ".claude", "projects")
		projEntries, _ := os.ReadDir(claudeProjects)
		for _, pe := range projEntries {
			if !pe.IsDir() {
				continue
			}
			pDir := filepath.Join(claudeProjects, pe.Name())
			files, _ := os.ReadDir(pDir)
			for _, fe := range files {
				if !fe.IsDir() && strings.HasSuffix(strings.ToLower(fe.Name()), ".jsonl") {
					add("claude", filepath.Join(pDir, fe.Name()))
				}
			}
		}
	}

	// 3. Antigravity CLI: ~/.gemini/antigravity-cli/brain/<uuid>/.system_generated/logs/transcript_full.jsonl
	if homeDir != "" {
		brainDir := filepath.Join(homeDir, ".gemini", "antigravity-cli", "brain")
		convEntries, _ := os.ReadDir(brainDir)
		for _, ce := range convEntries {
			if !ce.IsDir() {
				continue
			}
			logsDir := filepath.Join(brainDir, ce.Name(), ".system_generated", "logs")
			fullPath := filepath.Join(logsDir, "transcript_full.jsonl")
			if info, err := os.Stat(fullPath); err == nil && !info.IsDir() {
				add("agy", fullPath)
				continue
			}
			shortPath := filepath.Join(logsDir, "transcript.jsonl")
			if info, err := os.Stat(shortPath); err == nil && !info.IsDir() {
				add("agy", shortPath)
			}
		}
	}

	// 4. Oh My Pi (OMP): $PI_CODING_AGENT_DIR/sessions or ~/.omp/agent/sessions/<cwd>/*.jsonl
	if ompRoot == "" && homeDir != "" {
		ompRoot = filepath.Join(homeDir, ".omp", "agent")
	}
	if ompRoot != "" {
		_ = filepath.WalkDir(filepath.Join(ompRoot, "sessions"), func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(strings.ToLower(d.Name()), ".jsonl") {
				add("omp", p)
			}
			return nil
		})
	}

	// 5. Cursor: ~/.cursor/projects/<ws>/agent-transcripts/**/*.jsonl
	if homeDir != "" {
		cursorProjects := filepath.Join(homeDir, ".cursor", "projects")
		wsEntries, _ := os.ReadDir(cursorProjects)
		for _, we := range wsEntries {
			if !we.IsDir() {
				continue
			}
			atDir := filepath.Join(cursorProjects, we.Name(), "agent-transcripts")
			_ = filepath.WalkDir(atDir, func(p string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() && strings.HasSuffix(strings.ToLower(d.Name()), ".jsonl") {
					add("cursor", p)
				}
				return nil
			})
		}
	}

	// 6. WebJjonku: <userConfigDir>/webjjonku/**/audit.jsonl and ~/.config/webjjonku/**/audit.jsonl
	var wjRoots []string
	if userCfgDir != "" {
		wjRoots = append(wjRoots, filepath.Join(userCfgDir, "webjjonku"))
	}
	if homeDir != "" {
		wjRoots = append(wjRoots,
			filepath.Join(homeDir, ".config", "webjjonku"),
			filepath.Join(homeDir, ".webjjonku"),
		)
	}
	for _, root := range wjRoots {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.EqualFold(d.Name(), "audit.jsonl") {
				add("webjjonku", p)
			}
			return nil
		})
	}

	for src := range found {
		slices.Sort(found[src])
	}
	return found
}

func runLocalScan(ctx context.Context, db store.Store, opts scanOptions) (ScanResult, error) {
	homeDir := strings.TrimSpace(opts.HomeDir)
	if homeDir == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return ScanResult{}, err
		}
		homeDir = h
	}
	cfgDir := strings.TrimSpace(opts.ConfigDir)
	if cfgDir == "" {
		if opts.HomeDir != "" {
			cfgDir = filepath.Join(homeDir, ".config")
		} else {
			cfgDir, _ = os.UserConfigDir()
		}
	}

	var codexRoot, ompRoot string
	if opts.HomeDir == "" {
		codexRoot, ompRoot = os.Getenv("CODEX_HOME"), os.Getenv("PI_CODING_AGENT_DIR")
	}
	discovered := discoverLocalAgentFiles(homeDir, cfgDir, codexRoot, ompRoot)
	st, err := db.Status()
	if err != nil {
		return ScanResult{}, err
	}
	enabledSet := map[string]bool{}
	for _, s := range st.Enabled {
		enabledSet[s] = true
	}

	var wantedSources []string
	if len(opts.Sources) > 0 {
		for _, s := range opts.Sources {
			if !action.ValidSource(s) {
				return ScanResult{}, fmt.Errorf("invalid --source %q", s)
			}
			if !slices.Contains(wantedSources, s) {
				wantedSources = append(wantedSources, s)
			}
		}
	} else {
		for _, s := range []string{"codex", "claude", "agy", "omp", "cursor", "webjjonku"} {
			if len(discovered[s]) > 0 || enabledSet[s] {
				wantedSources = append(wantedSources, s)
			}
		}
	}

	if opts.EnableDetected {
		for _, src := range wantedSources {
			if len(discovered[src]) > 0 && !enabledSet[src] {
				if err := db.Configure("enable", src); err != nil {
					return ScanResult{}, err
				}
				enabledSet[src] = true
			}
		}
	}

	stateFile := scanStatePath(db)
	if len(opts.Projects) > 0 {
		// A scoped scan must never mark other projects imported for a manual scan.
		stateFile = filepath.Join(filepath.Dir(db.DatabasePath()), "joined_scan.json")
	}
	cache := loadScanState(stateFile)
	canonCache := map[string]string{}
	resolveWS := func(ws string) string {
		if ws == "" {
			return ""
		}
		if cp, ok := canonCache[ws]; ok {
			return cp
		}
		cp := resolveCanonicalProject(ctx, db, ws)
		canonCache[ws] = cp
		return cp
	}

	var enabledList []string
	for s := range enabledSet {
		enabledList = append(enabledList, s)
	}
	slices.Sort(enabledList)

	res := ScanResult{
		HomeDir:        homeDir,
		EnabledSources: enabledList,
		Sources:        []ScanSourceSummary{},
	}

	for _, src := range wantedSources {
		if !enabledSet[src] {
			continue
		}
		files := discovered[src]
		if len(files) == 0 {
			continue
		}
		sum := ScanSourceSummary{Source: src}
		for _, path := range files {
			info, err := os.Stat(path)
			if err != nil || info.IsDir() {
				continue
			}
			curStamp := scanFileStamp{Size: info.Size(), ModUnixNano: info.ModTime().UnixNano()}
			if !opts.Force {
				if prev, ok := cache.Files[path]; ok && prev == curStamp {
					sum.Unchanged++
					continue
				}
			}
			sum.Files++
			counts, ok := importDiscoveredFile(db, src, path, resolveWS, opts.Projects)
			if !ok {
				sum.Errors++
				continue
			}
			// A later "include" must reconsider files skipped by collection policy.
			if counts.Skipped == 0 {
				cache.Files[path] = curStamp
			}
			sum.Added += counts.Added
			sum.Duplicate += counts.Duplicate
			sum.Skipped += counts.Skipped
			res.TotalAdded += counts.Added
		}
		res.Sources = append(res.Sources, sum)
	}

	if err := saveScanState(stateFile, cache); err != nil {
		return ScanResult{}, err
	}
	return res, nil
}

func importDiscoveredFile(db store.Store, source, path string, resolveWS func(string) string, projects []string) (store.Counts, bool) {
	f, err := os.Open(path)
	if err != nil {
		return store.Counts{}, false
	}
	defer f.Close()

	var events []action.Event
	if _, err := adapter.Inspect(source, "auto", f, func(e action.Event) error {
		if e.Project == "" {
			if e.Workspace != "" {
				e.Project = resolveWS(e.Workspace)
			} else if source == "agy" && e.Session != "" {
				e.Project = "agy:" + e.Session
			} else if source == "cursor" {
				// ~/.cursor/projects/<ws-slug>/agent-transcripts/...
				dir := filepath.ToSlash(path)
				if _, after, ok := strings.Cut(dir, "/.cursor/projects/"); ok {
					wsSlug, _, _ := strings.Cut(after, "/")
					if wsSlug != "" {
						e.Project = insight.ProjectSlug(wsSlug)
					}
				}
			}
		}
		if len(projects) > 0 && !slices.Contains(projects, e.Project) {
			return nil
		}
		events = append(events, e)
		return nil
	}); err != nil {
		return store.Counts{}, false
	}
	if len(events) == 0 {
		return store.Counts{}, true
	}
	counts, err := db.Import(source, "", events)
	if err != nil {
		return store.Counts{}, false
	}
	return counts, true
}

func scanCommand(ctx context.Context, db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("scan", "auto-discover and incrementally import local coding-agent logs (codex, claude, agy, omp, cursor, webjjonku)",
		"  retrospect scan --enable-detected\n  retrospect scan --source codex --source agy", diag)
	homeFlag := f.String("home", "", "override user home directory for agent log discovery")
	var sources multiFlag
	f.Var(&sources, "source", "restrict scan to named source(s)")
	enableDetected := f.Bool("enable-detected", false, "automatically enable sources whose local session directories exist")
	force := f.Bool("force", false, "rescan files even when size and mtime match the last scan")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments; run 'retrospect scan --help'")
	}
	res, err := runLocalScan(ctx, db, scanOptions{
		HomeDir:        *homeFlag,
		Sources:        splitCSV(sources),
		EnableDetected: *enableDetected,
		Force:          *force,
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(res)
}
