package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gosuda/AgentRetrospect/action"
)

func fixture(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), filename)
	if err := os.WriteFile(path, []byte(text), 0640); err != nil {
		t.Fatal(err)
	}
	return path
}

func contents(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestApplyOnlyTheConfirmedEntry(t *testing.T) {
	const original = "---\r\nname: test\r\ndescription: Test skill\r\n---\r\n\r\n# Existing skill\r\n"
	path := fixture(t, original)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(project, id, choice, plan string) string {
		t.Helper()
		target, err := OpenTarget(path)
		if err != nil {
			t.Fatal(err)
		}
		defer target.Close()
		if err := target.Apply(project, action.Decision{Pattern: id, Action: choice, Plan: plan, Reason: "personal rationale"}); err != nil {
			t.Fatal(err)
		}
		return contents(t, path)
	}

	first := apply("private project", "same", "try", "Run tests with password=exampleHidden")
	if !strings.HasPrefix(first, original) || !strings.Contains(first, "Run tests with [REDACTED]") || strings.Contains(strings.ReplaceAll(first, "\r\n", ""), "\n") {
		t.Fatal(first)
	}
	for _, s := range []string{"private project", "same", "personal rationale", "exampleHidden"} {
		if strings.Contains(first, s) {
			t.Fatal("unexpected private data", first)
		}
	}
	written, err := os.Stat(path)
	if err != nil || written.Mode() != before.Mode() {
		t.Fatal("changed permissions", err)
	}
	if got := apply("private project", "same", "keep", "Run tests with [REDACTED]"); got != first {
		t.Fatal("duplicated entry", got)
	}
	kept, err := os.Stat(path)
	if err != nil || !os.SameFile(written, kept) {
		t.Fatal("rewrote unchanged file", err)
	}

	apply("other", "same", "try", "Other project")
	entries := apply("private project", "another", "try", "Other plan")
	const tail = "\r\n## Manual notes\r\nLeave this alone."
	if err := os.WriteFile(path, []byte(entries+tail), 0600); err != nil {
		t.Fatal(err)
	}
	revised := apply("private project", "same", "revise", "테스트를 먼저 실행")
	wantSuffix := strings.TrimPrefix(entries, first) + tail
	if !strings.HasPrefix(revised, original) || !strings.HasSuffix(revised, wantSuffix) || strings.Contains(revised, "Run tests") || strings.Count(revised, "테스트") != 1 {
		t.Fatal(revised)
	}
	for range 2 {
		if got := apply("private project", "same", "stop", ""); got != original+wantSuffix {
			t.Fatal("withdrawal affected unrelated text", got)
		}
	}
}

func TestManagedEntryValidation(t *testing.T) {
	key := digest("p", "x")
	for _, original := range []string{"# Title", "# Title\n", "---\nname: example\n---\n# Title\n\n"} {
		target, err := OpenTarget(fixture(t, original))
		if err != nil {
			t.Fatal(err)
		}
		defer target.Close()
		if err := target.Apply("p", action.Decision{Pattern: "x", Action: "try", Plan: "Test first"}); err != nil {
			t.Fatal(err)
		}
		if err := target.Apply("p", action.Decision{Pattern: "x", Action: "stop"}); err != nil || contents(t, target.Path()) != original {
			t.Fatalf("round trip: %q %v", target.text, err)
		}
	}
	good := (&Target{text: "# Skill\n"}).update(key, "Test first")
	for _, malformed := range []string{
		"---\n", "---\nname: example\n", "---\n" + good + "---\n",
		good + good, strings.Replace(good, "Test first", "User edit", 1),
		strings.Replace(good, "Test first", "Test first\n- Manual note", 1),
		strings.Replace(good, "begin", "end", 1),
		good[:strings.Index(good, marker+"end")], good[strings.Index(good, marker+"end"):],
	} {
		if target, err := OpenTarget(fixture(t, malformed)); err == nil {
			target.Close()
			t.Fatalf("accepted malformed skill %q", malformed)
		}
	}
}

func TestTargetRejectsUnsafeFilesAndEdits(t *testing.T) {
	reject := func(path string) {
		t.Helper()
		if target, err := OpenTarget(path); err == nil {
			target.Close()
			t.Fatal("opened", path)
		}
	}
	missing := filepath.Join(t.TempDir(), filename)
	reject(missing)
	if err := os.Mkdir(missing, 0700); err != nil {
		t.Fatal("created missing target", err)
	}
	reject(missing)
	reject(fixture(t, "binary\x00"))
	path := fixture(t, "Original")
	other := filepath.Join(filepath.Dir(path), "NOTES.md")
	if err := os.WriteFile(other, []byte("notes"), 0600); err != nil {
		t.Fatal(err)
	}
	reject(other)
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	reject(path)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	target, err := OpenTarget(path)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	for _, plan := range []string{"", "one\ntwo", marker + "begin fake -->"} {
		if err := target.Apply("app", action.Decision{Pattern: "x", Action: "try", Plan: plan}); err == nil {
			t.Fatal("unsafe plan", plan)
		}
	}
	if err := os.WriteFile(path, []byte("Changed by user"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := target.Apply("app", action.Decision{Pattern: "x", Action: "try", Plan: "Test"}); err == nil || contents(t, path) != "Changed by user" {
		t.Fatal("lost concurrent edit", err)
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 2 {
		t.Fatal("left temporary files", files, err)
	}
}

func TestTargetRejectsSymlinks(t *testing.T) {
	path := fixture(t, "Original")
	link := filepath.Join(t.TempDir(), filename)
	if err := os.Symlink(path, link); err != nil {
		t.Skip("symlinks unavailable", err)
	}
	parent := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(filepath.Dir(path), parent); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{link, filepath.Join(parent, filename)} {
		if target, err := OpenTarget(name); err == nil {
			target.Close()
			t.Fatal("followed", name)
		}
	}
}

func TestTargetRejectsMovedDirectory(t *testing.T) {
	path := fixture(t, "Original")
	target, err := OpenTarget(path)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(filepath.Dir(path), moved); err != nil {
		t.Skip("cannot move an open directory", err)
	}
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("Replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := target.Apply("app", action.Decision{Pattern: "x", Action: "try", Plan: "Test"}); err == nil {
		t.Fatal("reported success for moved directory")
	}
	if contents(t, filepath.Join(moved, filename)) != "Original" || contents(t, path) != "Replacement" {
		t.Fatal("updated a skill outside the approved path")
	}
}

func TestWithdrawalPreservesMixedLineEndings(t *testing.T) {
	for _, original := range []string{"# Skill\n", "# Skill\r", "# Skill\r\n"} {
		path := fixture(t, original)
		target, err := OpenTarget(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := target.Apply("app", action.Decision{Pattern: "x", Action: "try", Plan: "Check"}); err != nil {
			t.Fatal(err)
		}
		target.Close()
		const notes = "\r\nManual notes\r\n"
		if err := os.WriteFile(path, []byte(contents(t, path)+notes), 0600); err != nil {
			t.Fatal(err)
		}
		target, err = OpenTarget(path)
		if err != nil {
			t.Fatal(err)
		}
		defer target.Close()
		if err := target.Apply("app", action.Decision{Pattern: "x", Action: "stop"}); err != nil {
			t.Fatal(err)
		}
		if got := contents(t, path); got != original+notes {
			t.Errorf("got %q, want %q", got, original+notes)
		}
	}
}
