package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
	"github.com/gosuda/AgentRetrospect/local"
)

func TestScanCheckpointsRespectProjectSelection(t *testing.T) {
	s, err := local.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSources([]string{"codex"}, nil); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	logs := filepath.Join(home, ".codex", "sessions")
	if err := os.MkdirAll(logs, 0700); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"app-a", "app-b"} {
		b, err := s.UpsertBinding(core.ProjectBinding{Path: t.TempDir(), Project: project})
		if err != nil {
			t.Fatal(err)
		}
		cwd, _ := json.Marshal(b.Path)
		data := `{"type":"session_meta","timestamp":"2025-01-01T01:00:00Z","payload":{"id":"session","cwd":` + string(cwd) + `}}
{"type":"event_msg","timestamp":"2025-01-01T01:00:01Z","payload":{"type":"user_message","message":"Keep the wire format stable"}}`
		if err := os.WriteFile(filepath.Join(logs, project+".jsonl"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	env := Env{Store: s, HomeDir: home}
	scan := func(projects ...string) ScanSummary {
		t.Helper()
		summary, err := env.ScanLocalLogs(t.Context(), ScanOptions{Projects: projects})
		if err != nil || len(summary.Sources) != 1 || summary.Sources[0].Errors != 0 {
			t.Fatalf("scan %v: %+v, %v", projects, summary, err)
		}
		return summary
	}
	if first := scan("app-a"); first.TotalAdded != 1 {
		t.Fatal(first)
	}
	if rows, err := s.Events("app-b"); err != nil || len(rows) != 0 {
		t.Fatalf("first selection imported B: %+v, %v", rows, err)
	}
	if second := scan("app-b"); second.TotalAdded != 1 {
		t.Fatalf("B skipped after scanning A: %+v", second)
	}
	scan("app-a", "app-b")
	if reordered := scan("app-b", "app-a", "app-a"); reordered.Sources[0].Unchanged != 2 {
		t.Fatalf("equivalent selection rescanned files: %+v", reordered)
	}
}

func TestSyncRespectsBoundCollectionPolicy(t *testing.T) {
	home, host, repo := t.TempDir(), t.TempDir(), t.TempDir()
	gitExec(t, repo, "init", "--quiet")
	gitExec(t, repo, "remote", "add", "origin", "https://github.com/gosuda/app.git")
	runCLI(t, home, "", "bind", repo, "--user", "alice", "--vault", t.TempDir(), "--source", "codex", "--trait", "go", "--exclude")
	runCLI(t, home, "", "sync", "--offline", "--user-home", host, "--workspace", repo, "--trait", "rust")
	s, err := local.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.ReadState()
	if err != nil {
		t.Fatal(err)
	}
	b, ok := local.ResolveBinding(st.Bindings, repo)
	if !ok || !b.Exclude || b.Remote != "github.com/gosuda/app" || !slices.Equal(b.Traits, []string{"go"}) {
		t.Fatalf("sync overwrote binding: %+v", b)
	}
	counts, err := s.AppendEvents("codex", "", nil, []core.Event{{Workspace: repo, Session: "s", ID: "e", Turn: "t", Time: time.Unix(10, 0), Origin: core.OriginHuman, Content: "Omit this checkout"}})
	if err != nil || counts.Skipped != 1 || counts.Added != 0 {
		t.Fatalf("excluded checkout collected: %+v, %v", counts, err)
	}
}

func TestSyncDryRunCannotMutate(t *testing.T) {
	root := t.TempDir()
	home, host := filepath.Join(root, "store"), filepath.Join(root, "host")
	t.Setenv("RETROSPECT_HOME", home)
	for _, mode := range [][]string{
		{"--skills-dir", filepath.Join(root, "skills")}, {"--auto-tick"},
		{"--file", filepath.Join(root, "missing"), "--source", "codex"}, {"--stdin", "--source", "codex"},
	} {
		args := append([]string{"sync", "--dry-run"}, mode...)
		err := run(t.Context(), args, strings.NewReader(""), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "--dry-run") {
			t.Fatalf("%v did not reject unsupported preview: %v", args, err)
		}
	}
	runCLI(t, home, "", "sync", "--dry-run", "--user", "alice", "--user-home", host, "--vault", filepath.Join(root, "vault"), "--project", "github.com/gosuda/app")
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("preview left files behind: %v, %v", entries, err)
	}
}

func TestAutomationRevocationAndReplacement(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	gitExec(t, repo, "init", "--quiet")
	gitExec(t, repo, "remote", "add", "origin", "https://github.com/gosuda/app.git")
	runCLI(t, home, "", "bind", repo, "--user", "alice", "--source", "claude")
	s, err := local.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	state := func() local.State {
		t.Helper()
		st, err := s.ReadState()
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	runCLI(t, home, "", "bind", "--auto", "on", "--manual-timer", "--source", "claude,codex", "--publish", "--estimate")
	first := state()
	if first.Auto == nil || !slices.Equal(first.EnabledSources, []string{"claude", "codex"}) {
		t.Fatal(first)
	}
	stale := *first.Auto
	stale.PublishedAt = time.Unix(100, 0).UTC()
	runCLI(t, home, "", "bind", "--auto", "off")
	if err := s.FinishAutoTick(stale); err == nil {
		t.Fatal("disabled tick committed progress")
	}
	if st := state(); st.Auto != nil || !slices.Equal(st.EnabledSources, []string{"claude"}) {
		t.Fatalf("revoked policy or grants restored: %+v", st)
	}
	runCLI(t, home, "", "bind", "--auto", "on", "--manual-timer", "--source", "codex,omp")
	if err := s.FinishAutoTick(stale); err == nil {
		t.Fatal("previous enrollment committed progress to new enrollment")
	}
	current := state().Auto
	if current == nil || current.Estimate || current.Publish || !current.PublishedAt.IsZero() {
		t.Fatalf("new policy overwritten: %+v", current)
	}
	runCLI(t, home, "", "bind", "--source", "omp")
	current.PendingIdle = false
	if err := s.FinishAutoTick(*current); err != nil || state().Auto.PendingIdle {
		t.Fatalf("active tick failed to commit: %v", err)
	}
	runCLI(t, home, "", "bind", "--auto", "off")
	if st := state(); !slices.Equal(st.EnabledSources, []string{"claude", "omp"}) {
		t.Fatalf("explicit source grants changed: %v", st.EnabledSources)
	}
}

func TestAutoTickRefusesReplacedCheckout(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	gitExec(t, repo, "init", "--quiet")
	gitExec(t, repo, "remote", "add", "origin", "https://github.com/gosuda/app.git")
	runCLI(t, home, "", "bind", repo, "--user", "alice", "--source", "codex", "--auto", "on", "--manual-timer")
	gitExec(t, repo, "remote", "set-url", "origin", "https://github.com/gosuda/other.git")
	err := run(t.Context(), []string{"sync", "--auto-tick", "--user-home", t.TempDir(), "--trunk-url", t.TempDir()}, strings.NewReader(""), io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "workspace") {
		t.Fatalf("changed origin not rejected: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "suda-cache.git")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refresh attempted before validating workspace: %v", err)
	}
}
