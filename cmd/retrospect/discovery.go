package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Keep the scan order stable and offer only file-backed sources at enrollment.
var localSources = []string{"codex", "claude", "agy", "omp", "cursor", "webjjonku"}

type scanRoots struct {
	home, config, codex, omp string
}

func localRoots(home string) (scanRoots, error) {
	var roots scanRoots
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return scanRoots{}, err
		}
		roots.config, _ = os.UserConfigDir()
		roots.codex = os.Getenv("CODEX_HOME")
		roots.omp = os.Getenv("PI_CODING_AGENT_DIR")
	}
	roots.home = home
	if roots.codex == "" {
		roots.codex = filepath.Join(home, ".codex")
	}
	if roots.omp == "" {
		roots.omp = filepath.Join(home, ".omp", "agent")
	}
	return roots, nil
}

// Missing agent directories are normal. Never follow transcript symlinks or
// open named pipes when scanning a directory without explicit file arguments.
func (r scanRoots) discover(source string) []string {
	var files []string
	walk := func(root string) {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return nil
			}
			name := d.Name()
			if source == "webjjonku" {
				if !strings.EqualFold(name, "audit.jsonl") {
					return nil
				}
			} else if !strings.EqualFold(filepath.Ext(name), ".jsonl") || source == "codex" && strings.EqualFold(name, "history.jsonl") {
				return nil
			}
			files = append(files, path)
			return nil
		})
	}
	switch source {
	case "codex":
		walk(filepath.Join(r.codex, "sessions"))
	case "omp":
		walk(filepath.Join(r.omp, "sessions"))
	case "claude", "cursor":
		projects := filepath.Join(r.home, "."+source, "projects")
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
			// Claude subagent directories are not main sessions.
			logs, _ := os.ReadDir(dir)
			for _, log := range logs {
				if log.Type().IsRegular() && strings.EqualFold(filepath.Ext(log.Name()), ".jsonl") {
					files = append(files, filepath.Join(dir, log.Name()))
				}
			}
		}
	case "agy":
		brain := filepath.Join(r.home, ".gemini", "antigravity-cli", "brain")
		entries, _ := os.ReadDir(brain)
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			dir := filepath.Join(brain, entry.Name(), ".system_generated", "logs")
			for _, name := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
				path := filepath.Join(dir, name)
				if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
					files = append(files, path)
					break
				}
			}
		}
	case "webjjonku":
		config := filepath.Join(r.home, ".config", "webjjonku")
		if r.config != "" {
			if custom := filepath.Join(r.config, "webjjonku"); custom != config {
				walk(custom)
			}
		}
		walk(config)
		walk(filepath.Join(r.home, ".webjjonku"))
	}
	slices.Sort(files)
	return slices.Compact(files)
}
