package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/store"
)

func writeScanLog(t *testing.T, home, name, data string) string {
	t.Helper()
	path := filepath.Join(home, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

const scanRollout = `{"type":"session_meta","payload":{"id":"first","cwd":"/work/app"}}
{"type":"event_msg","timestamp":"2027-01-02T01:00:00Z","payload":{"type":"user_message","message":"keep explicit config"}}`

func TestScanExplicitSourceCannotExpandConsent(t *testing.T) {
	t.Setenv("RETROSPECT_HOME", t.TempDir())
	home := t.TempDir()
	writeScanLog(t, home, ".codex/sessions/rollout.jsonl", scanRollout)
	writeScanLog(t, home, ".codex/sessions/history.jsonl", "not a rollout")
	writeScanLog(t, home, ".claude/projects/app/session.jsonl", `{"type":"user","sessionId":"s","uuid":"u","cwd":"/work/app","timestamp":"2027-01-01T00:00:00Z","message":{"content":"private"}}`)
	args := []string{"scan", "--home", home, "--enable-detected", "--source"}
	for _, value := range []string{"", " , ", "codex,INVALID"} {
		if err := run(t.Context(), append(args, value), strings.NewReader(""), io.Discard, io.Discard); err == nil {
			t.Fatalf("accepted --source %q", value)
		}
	}
	var result ScanResult
	if err := json.Unmarshal([]byte(invoke(t, "", append(args, "codex,codex")...)), &result); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.EnabledSources, []string{"codex"}) || len(result.Sources) != 1 || result.TotalAdded != 1 || result.Sources[0].Errors != 0 {
		t.Fatalf("unexpected source selection or replay: %+v", result)
	}
}

func TestScanIgnoresLinkedTranscripts(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	target := writeScanLog(t, t.TempDir(), "private.jsonl", scanRollout)
	dir := filepath.Join(home, ".codex", "sessions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "linked.jsonl")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if r, err := runLocalScan(t.Context(), db, scanOptions{HomeDir: home, EnableDetected: true}); err != nil || len(r.EnabledSources) != 0 || r.TotalAdded != 0 {
		t.Fatalf("linked file authorized collection: %+v %v", r, err)
	}
}

func TestScanRetriesFailedForcedReplayWithSameStamp(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	opts := scanOptions{HomeDir: t.TempDir(), EnableDetected: true}
	const name = ".codex/sessions/rollout.jsonl"
	path := writeScanLog(t, opts.HomeDir, name, scanRollout)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := runLocalScan(t.Context(), db, opts); err != nil || r.TotalAdded != 1 {
		t.Fatalf("initial scan: %+v %v", r, err)
	}
	replace := func(data string) {
		t.Helper()
		writeScanLog(t, opts.HomeDir, name, data)
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	replace(strings.Repeat("!", len(scanRollout)))
	opts.Force = true
	if r, err := runLocalScan(t.Context(), db, opts); err != nil || len(r.Sources) != 1 || r.Sources[0].Errors != 1 {
		t.Fatalf("invalid snapshot: %+v %v", r, err)
	}
	replace(strings.Replace(scanRollout, "first", "other", 1))
	opts.Force = false
	if r, err := runLocalScan(t.Context(), db, opts); err != nil || r.TotalAdded != 1 {
		t.Fatalf("stale checkpoint hid replacement: %+v %v", r, err)
	}
}

func TestEnrolledScanChecksFinalWorkspaceMapping(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The canonical remote matches enrollment, but the registered storage ID does not.
	w := store.Workspace{Path: "/work/app", Project: "/private/local-app", Remote: "github.com/gosuda/app"}
	if err := db.Register(w, false); err != nil {
		t.Fatal(err)
	}
	opts := scanOptions{HomeDir: t.TempDir(), EnableDetected: true, Projects: []string{w.Remote}}
	writeScanLog(t, opts.HomeDir, ".codex/sessions/rollout.jsonl", scanRollout)
	if r, err := runLocalScan(t.Context(), db, opts); err != nil || len(r.Sources) != 1 || r.Sources[0].Skipped != 1 {
		t.Fatalf("mapped session was not rejected: %+v %v", r, err)
	}
	if st, err := db.Status(); err != nil || len(st.Sessions) != 0 {
		t.Fatalf("stored outside enrollment: %+v %v", st.Sessions, err)
	}
	opts.Projects = nil
	if r, err := runLocalScan(t.Context(), db, opts); err != nil || r.TotalAdded != 1 {
		t.Fatalf("manual import lost mapped session: %+v %v", r, err)
	}
	if st, err := db.Status(); err != nil || len(st.Sessions) != 1 || st.Sessions[0].Project != w.Project {
		t.Fatalf("manual mapping changed: %+v %v", st.Sessions, err)
	}
}
