package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/store"
)

func TestEnrollmentConsentAndRevocation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RETROSPECT_HOME", home)
	repo := t.TempDir()
	runGit(t, repo, "init", "--quiet")
	runGit(t, repo, "remote", "add", "origin", "https://github.com/gosuda/app.git")
	args := []string{"join", "gosuda", "--user", "alice", "--workspace", repo, "--manual"}
	invoke(t, "", "enable", "claude")
	if err := run(t.Context(), args, strings.NewReader("codex\nn\n"), io.Discard, io.Discard); err == nil {
		t.Fatal("joined after consent denied")
	}
	db, err := store.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if db.Enabled("codex") == nil {
		t.Fatal("declined enrollment enabled collection")
	}
	var e enrollment
	var stdout bytes.Buffer
	if err := run(t.Context(), args, strings.NewReader("codex,claude\ny\nn\n"), &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stdout.Bytes(), &e); err != nil || e.Share || len(e.Workspaces) != 1 || !slices.Equal(e.EnabledByJoin, []string{"codex"}) {
		t.Fatalf("bad enrollment: %+v %v", e, err)
	}
	if db.Enabled("codex") != nil {
		t.Fatal("source not enabled")
	}
	if err := run(t.Context(), append(args, "--publish", "--accept-codex", "--source", "agy"), strings.NewReader(""), io.Discard, io.Discard); err == nil {
		t.Fatal("silently expanded enrollment")
	}
	runGit(t, repo, "remote", "set-url", "origin", "https://github.com/other/app.git")
	var result bytes.Buffer
	if err := run(t.Context(), []string{"automation", "tick", "--home", home}, strings.NewReader(""), &result, io.Discard); err == nil || !strings.Contains(err.Error(), "origin changed") {
		t.Fatalf("did not refuse changed checkout: %v", err)
	}
	if err := json.Unmarshal([]byte(invoke(t, "", "automation", "status")), &e); err != nil || !slices.Equal(e.Failed, []string{"workspace"}) || e.Share {
		t.Fatalf("failure not visible: %+v %v", e, err)
	}
	invoke(t, "", "leave", "gosuda")
	if db.Enabled("codex") == nil || db.Enabled("claude") != nil {
		t.Fatal("leave did not restore prior source policy")
	}
	if err := run(t.Context(), args, strings.NewReader("codex\ny\ny\n"), io.Discard, io.Discard); err == nil {
		t.Fatal("joined unrelated checkout")
	}
}

func TestEnrolledScanIsIndependentOfManualScan(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Configure("enable", "codex"); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	logs := filepath.Join(home, ".codex", "sessions")
	if err := os.MkdirAll(logs, 0700); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{"gosuda", "other"} {
		dir := t.TempDir()
		runGit(t, dir, "init", "--quiet")
		runGit(t, dir, "remote", "add", "origin", "https://github.com/"+owner+"/app.git")
		cwd, _ := json.Marshal(dir)
		raw := `{"type":"session_meta","payload":{"id":"` + owner + `","cwd":` + string(cwd) + `}}
{"type":"event_msg","timestamp":"2027-01-02T01:00:00Z","payload":{"type":"user_message","message":"preserve explicit config"}}`
		if err := os.WriteFile(filepath.Join(logs, owner+".jsonl"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	opts := scanOptions{HomeDir: home, Sources: []string{"codex"}, Projects: []string{"github.com/gosuda/app"}}
	if r, err := runLocalScan(t.Context(), db, opts); err != nil || r.TotalAdded != 1 {
		t.Fatalf("scoped scan: %+v %v", r, err)
	}
	st, err := db.Status()
	if err != nil || len(st.Sessions) != 1 || st.Sessions[0].Project != opts.Projects[0] {
		t.Fatalf("foreign session: %+v %v", st, err)
	}
	opts.Projects = nil
	if r, err := runLocalScan(t.Context(), db, opts); err != nil || r.TotalAdded != 1 {
		t.Fatalf("manual import lost unselected history: %+v %v", r, err)
	}
}
