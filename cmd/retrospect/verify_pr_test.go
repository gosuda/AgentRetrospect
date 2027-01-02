package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/insight"
)

func TestVerifyPRPinnedPrivateReports(t *testing.T) {
	root := t.TempDir()
	v, err := insight.Open(filepath.Join(root, "vault"), filepath.Join(root, "db"))
	if err != nil {
		t.Fatal(err)
	}
	const project = "github.com/team/widget"
	const base = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const head = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const blob = "cccccccccccccccccccccccccccccccccccccccc"
	const revision = `{"number":7,"baseRefOid":"` + base + `","headRefOid":"` + head + `","isCrossRepository":false,"state":"OPEN"}`
	const compare = "repos/team/widget/compare/" + base + "..." + head
	current := strings.Replace(revision, head, base, 1)
	calls := 0
	gh := func(_ context.Context, _ int, args ...string) ([]byte, error) {
		cmd := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(cmd, "pr list --repo github.com/team/widget --author @me --state open "):
			return []byte(`[{"number":2,"isCrossRepository":true,"state":"OPEN"},{"number":3,"state":"CLOSED"},` + revision + `]`), nil
		case strings.HasPrefix(cmd, "pr view https://github.com/team/widget/pull/7 --json "):
			return []byte(current), nil
		case cmd == "api --hostname github.com "+compare+" -H Accept: application/vnd.github.diff":
			return []byte("diff --git a/file b/file\n+changed-line"), nil
		case strings.HasPrefix(cmd, "api --hostname github.com "+compare+" --jq "):
			return []byte(`[{"filename":"../../.codex/config.toml?ref=main","sha":"` + blob + `"}]`), nil
		case cmd == "api --hostname github.com repos/team/widget/git/blobs/"+blob+" -H Accept: application/vnd.github.raw+json":
			return []byte("head-only-context"), nil
		default:
			t.Fatalf("unexpected GitHub request: %s", cmd)
			return nil, nil
		}
	}
	review := func(_ context.Context, dir, prompt string) (string, error) {
		calls++
		if dir != "" || !strings.Contains(prompt, "changed-line") || !strings.Contains(prompt, "head-only-context") {
			t.Fatal("review must use an isolated workspace and pinned artifacts")
		}
		return "private verdict", nil
	}
	run := func() (int, error) {
		return verifyProjectPRs(t.Context(), v, "team", project, root, gh, review)
	}
	file := filepath.Join(root, "reviews", "team", "widget", "7-"+head+".md")
	if n, err := run(); n != 0 || err == nil {
		t.Fatalf("accepted moved head: %d, %v", n, err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("moved revision left a report: %v", err)
	}
	current = revision
	if n, err := run(); n != 1 || err != nil {
		t.Fatalf("stable review: %d, %v", n, err)
	}
	if n, err := run(); n != 0 || err != nil || calls != 2 {
		t.Fatalf("unexpected repeated review: %d, %v, calls=%d", n, err, calls)
	}
	if err := publishPRReport(file, "competing result"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("publication overwrote existing report: %v", err)
	}
	data, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(data), "private verdict") || !strings.Contains(string(data), head) {
		t.Fatalf("wrong report: %s, %v", data, err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		t.Fatalf("report visible to other users: %v", info.Mode())
	}
}

func TestPRArtifactLimitAcrossWrites(t *testing.T) {
	out := prBuffer{limit: 5}
	for _, part := range []string{"ab", "cde"} {
		if _, err := out.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := out.Write([]byte("f")); n != 0 || !errors.Is(err, errPRSize) || out.buf.String() != "abcde" {
		t.Fatalf("accepted oversized artifact: %d, %v, %q", n, err, out.buf.String())
	}
}
