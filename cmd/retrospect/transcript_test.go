package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/store"
)

func TestNativeTranscriptFlows(t *testing.T) {
	for _, name := range []string{"claude", "cursor-ide", "cursor-cli"} {
		t.Run(name, func(t *testing.T) {
			source := strings.Split(name, "-")[0]
			home := t.TempDir()
			t.Setenv("RETROSPECT_HOME", home)
			data, err := os.ReadFile("../../adapter/testdata/" + name + ".jsonl")
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(t.TempDir(), "agent-transcripts", "local")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "local.jsonl")
			save := func(data []byte) {
				t.Helper()
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			save(data)
			db, err := store.Open(home)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			c := collector{db: db, source: source, project: "app", format: "auto", out: &out}
			if err := c.file(path); err == nil {
				t.Fatal("disabled source imported")
			}
			invoke(t, "", "enable", source)
			invoke(t, "", "exclude", "app")
			invoke(t, "", "import", "--source", source, "--project", "app", path)
			if _, err := db.Events("app"); !errors.Is(err, store.ErrNoEvents) {
				t.Fatal("excluded project", err)
			}
			invoke(t, "", "include", "app")
			lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
			prefix := bytes.Join(lines[:len(lines)-2], []byte("\n"))
			save(prefix)
			invoke(t, "", "collect", "--source", source, "--project", "app", path)
			seen := map[string]stamp{}
			scan := func() {
				t.Helper()
				if err := c.scan([]string{filepath.Join(dir, "*.jsonl")}, seen, &out); err != nil {
					t.Fatal(err)
				}
			}
			scan()
			save(data[:len(data)-4])
			scan()
			before, err := db.Events("app")
			if err != nil || !strings.Contains(out.String(), "will retry") {
				t.Fatal(err, out.String())
			}
			save(data)
			scan()
			after, err := db.Events("app")
			if err != nil || len(after) != len(before)+2 || after[0].ID != before[0].ID || after[0].Turn != after[1].Turn || after[0].Turn == after[len(after)-1].Turn {
				t.Fatal(err, after)
			}
			if name == "cursor-ide" && after[0].Time.Format("2006-01-02T15:04:05Z") != "2026-07-23T21:20:00Z" {
				t.Fatal(after)
			}
			if got := invoke(t, "", "import", "--source", source, "--project", "app", path); !strings.Contains(got, "added=0 duplicate=") {
				t.Fatal(got)
			}
			raw, _ := json.Marshal(after)
			if bytes.Contains(raw, []byte("private")) || bytes.Contains(raw, []byte("fixtureCanary")) || !bytes.Contains(raw, []byte("[REDACTED]")) {
				t.Fatal(string(raw))
			}
			var report action.Report
			if err := json.Unmarshal([]byte(invoke(t, "", "report", "--project", "app", "--format", "json")), &report); err != nil {
				t.Fatal(err)
			}
			for _, p := range report.Patterns {
				if p.Kind == "correction" && p.Current.Count == 2 {
					got := invoke(t, "", "context", "--project", "app", "--pattern", p.ID)
					if !strings.Contains(got, "pnpm") || !strings.Contains(got, "last_reply") {
						t.Fatal(got)
					}
					return
				}
			}
			t.Fatal(report)
		})
	}
}

func TestCursorUndatedAppend(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RETROSPECT_HOME", home)
	path := filepath.Join(t.TempDir(), "flat.jsonl")
	invoke(t, "", "enable", "cursor")
	first := `{"role":"user","message":{"content":[{"type":"text","text":"hello"}]}}`
	for i, data := range []string{first, first + "\n" + `{"role":"assistant","message":{"content":"world"}}`} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(100+int64(i), 0)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if got := invoke(t, "", "import", "--source", "cursor", "--project", "app", path); !strings.Contains(got, "added=1") {
			t.Fatal(got)
		}
	}
	if got := invoke(t, "", "report", "--project", "app", "--format", "json"); !strings.Contains(got, `"file_mtime":2`) {
		t.Fatal(got)
	}
	if got := invoke(t, "", "show", "--project", "app", "--source", "cursor", "--session", "flat"); !strings.Contains(got, "1970-01-01T00:01:40Z") {
		t.Fatal(got)
	}
}
