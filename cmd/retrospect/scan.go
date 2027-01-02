package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	dirty bool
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
	Sources        []string
	Projects       []string
	EnableDetected bool
	Force          bool
}

func loadScanState(path string) (scanState, error) {
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return scanState{}, err
	}
	var st scanState
	// A missing or interrupted checkpoint can be rebuilt by replaying files.
	if len(raw) == 0 || json.Unmarshal(raw, &st) != nil || st.Files == nil {
		st.Files = make(map[string]scanFileStamp)
	}
	return st, nil
}

func (st scanState) save(path string) error {
	if !st.dirty {
		return nil
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writePrivateFile(path, raw)
}

func runLocalScan(ctx context.Context, db store.Store, opts scanOptions) (ScanResult, error) {
	sources := localSources
	if len(opts.Sources) > 0 {
		sources = nil
		for _, src := range opts.Sources {
			if !action.ValidSource(src) {
				return ScanResult{}, fmt.Errorf("invalid --source %q", src)
			}
			if !slices.Contains(sources, src) {
				sources = append(sources, src)
			}
		}
	}
	roots, err := localRoots(strings.TrimSpace(opts.HomeDir))
	if err != nil {
		return ScanResult{}, err
	}
	enabled, err := db.EnabledSources()
	if err != nil {
		return ScanResult{}, err
	}
	res := ScanResult{HomeDir: roots.home, EnabledSources: enabled, Sources: []ScanSourceSummary{}}

	stateName := "scan_state.json"
	if len(opts.Projects) > 0 {
		// Enrolled scans must not mark unselected history as manually imported.
		stateName = "joined_scan.json"
	}
	stateFile := filepath.Join(filepath.Dir(db.DatabasePath()), stateName)
	cache, err := loadScanState(stateFile)
	if err != nil {
		return ScanResult{}, err
	}
	var resolver projectResolver
	for _, src := range sources {
		if err := ctx.Err(); err != nil {
			return ScanResult{}, err
		}
		active := slices.Contains(res.EnabledSources, src)
		if !active && !opts.EnableDetected {
			continue
		}
		files := roots.discover(src)
		if len(files) == 0 {
			continue
		}
		if !active {
			if err := db.Configure("enable", src); err != nil {
				return ScanResult{}, err
			}
			res.EnabledSources = append(res.EnabledSources, src)
		}
		sum := ScanSourceSummary{Source: src}
		for _, path := range files {
			if err := ctx.Err(); err != nil {
				return ScanResult{}, err
			}
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			stamp := scanFileStamp{Size: info.Size(), ModUnixNano: info.ModTime().UnixNano()}
			prev, cached := cache.Files[path]
			if !opts.Force && cached && prev == stamp {
				sum.Unchanged++
				continue
			}
			if resolver.cache == nil {
				resolver, err = newProjectResolver(db)
				if err != nil {
					return ScanResult{}, err
				}
			}
			// Invalidate before replay, even for --force with a matching stamp.
			// Failed or policy-skipped files must be retried on the next scan.
			if cached {
				delete(cache.Files, path)
				cache.dirty = true
			}
			sum.Files++
			counts, err := importDiscoveredFile(ctx, db, src, path, resolver, opts.Projects)
			if err != nil {
				sum.Errors++
				continue
			}
			if counts.Skipped == 0 {
				cache.Files[path] = stamp
				cache.dirty = true
			}
			sum.Added += counts.Added
			sum.Duplicate += counts.Duplicate
			sum.Skipped += counts.Skipped
			res.TotalAdded += counts.Added
		}
		res.Sources = append(res.Sources, sum)
	}

	if err := cache.save(stateFile); err != nil {
		return ScanResult{}, err
	}
	if len(res.EnabledSources) != len(enabled) {
		slices.Sort(res.EnabledSources)
	}
	return res, nil
}

func importDiscoveredFile(ctx context.Context, db store.Store, source, path string, resolver projectResolver, projects []string) (store.Counts, error) {
	f, err := os.Open(path)
	if err != nil {
		return store.Counts{}, err
	}
	defer f.Close()

	var events []action.Event
	if err := adapter.Decode(source, "auto", f, func(e action.Event) error {
		if e.Project == "" {
			if e.Workspace != "" {
				e.Project = resolver.resolve(ctx, e.Workspace)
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
		return store.Counts{}, err
	}
	if len(events) == 0 {
		return store.Counts{}, nil
	}
	if len(projects) > 0 {
		return db.ImportProjects(source, projects, events)
	}
	return db.Import(source, "", events)
}

func scanCommand(ctx context.Context, db store.Store, args []string, out, diag io.Writer) error {
	f := newSubFlagSet("scan", "auto-discover and incrementally import local coding-agent logs ("+strings.Join(localSources, ", ")+")",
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
	selected := splitCSV(sources)
	if len(sources) > 0 && len(selected) == 0 {
		return errors.New("--source requires a source name")
	}
	res, err := runLocalScan(ctx, db, scanOptions{
		HomeDir:        *homeFlag,
		Sources:        selected,
		EnableDetected: *enableDetected,
		Force:          *force,
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(res)
}
