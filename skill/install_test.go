package skill

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSkillInstallFirstRepeatAndUntouchedUpgrade(t *testing.T) {
	dir := t.TempDir()
	v1 := []bundledSkill{
		{name: "agent-retrospect", text: "# Retrospect v1\nLine two.\n"},
		{name: "agent-retrospect-career", text: "# Career v1\nLine two.\n"},
	}
	var out bytes.Buffer
	if err := installCatalog(v1, dir, "all", strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("unexpected prompt on clean install: %s", out.String())
	}

	skillPath := filepath.Join(dir, "agent-retrospect", skillFile)
	basePath := filepath.Join(dir, "agent-retrospect", baselineFile)
	gotSkill, err := os.ReadFile(skillPath)
	if err != nil || string(gotSkill) != v1[0].text {
		t.Fatalf("first install skill mismatch: %q %v", gotSkill, err)
	}
	gotBase, err := os.ReadFile(basePath)
	if err != nil || string(gotBase) != string(formatBaseline(sha256Hex(v1[0].text))) {
		t.Fatalf("first install baseline mismatch: %q %v", gotBase, err)
	}

	// Set a distinct past mtime and verify repeat install does not rewrite either file.
	past := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(skillPath, past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(basePath, past, past); err != nil {
		t.Fatal(err)
	}
	if err := installCatalog(v1, dir, "agent-retrospect", strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	sInfo, err := os.Stat(skillPath)
	if err != nil || !sInfo.ModTime().Equal(past) {
		t.Fatalf("repeat install rewrote SKILL.md: %v (want %v)", sInfo.ModTime(), past)
	}
	bInfo, err := os.Stat(basePath)
	if err != nil || !bInfo.ModTime().Equal(past) {
		t.Fatalf("repeat install rewrote baseline: %v (want %v)", bInfo.ModTime(), past)
	}

	// Untouched v1 upgrades automatically to v2 and records v2 baseline.
	v2 := []bundledSkill{
		{name: "agent-retrospect", text: "# Retrospect v2\nUpdated guidance.\n"},
		{name: "agent-retrospect-career", text: "# Career v1\nLine two.\n"},
	}
	if err := installCatalog(v2, dir, "all", strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("unexpected output on untouched upgrade: %s", out.String())
	}
	gotV2, err := os.ReadFile(skillPath)
	if err != nil || string(gotV2) != v2[0].text {
		t.Fatalf("upgrade skill mismatch: %q %v", gotV2, err)
	}
	gotV2Base, err := os.ReadFile(basePath)
	if err != nil || string(gotV2Base) != string(formatBaseline(sha256Hex(v2[0].text))) {
		t.Fatalf("upgrade baseline mismatch: %q %v", gotV2Base, err)
	}
}

func TestSkillInstallLegacyAdoptionIncludingCRLF(t *testing.T) {
	dir := t.TempDir()
	bundled, ok := Bundled("agent-retrospect")
	if !ok || strings.Contains(bundled, "\r\n") {
		t.Fatalf("missing or non-LF bundled skill: ok=%v", ok)
	}
	skillDir := filepath.Join(dir, "agent-retrospect")
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatal(err)
	}
	skillPath := filepath.Join(skillDir, skillFile)
	crlfCopy := strings.ReplaceAll(bundled, "\n", "\r\n")
	if err := os.WriteFile(skillPath, []byte(crlfCopy), 0644); err != nil {
		t.Fatal(err)
	}
	past := time.Date(2025, 5, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(skillPath, past, past); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Install(dir, "agent-retrospect", strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("expected silent legacy adoption, got: %s", out.String())
	}
	info, err := os.Stat(skillPath)
	if err != nil || !info.ModTime().Equal(past) {
		t.Fatalf("legacy adoption rewrote SKILL.md: %v", info.ModTime())
	}
	base, err := os.ReadFile(filepath.Join(skillDir, baselineFile))
	if err != nil || string(base) != string(formatBaseline(sha256Hex(bundled))) {
		t.Fatalf("legacy adoption baseline mismatch: %q %v", base, err)
	}
}

func TestSkillInstallLocalEditsSharedPromptAndNonInteractive(t *testing.T) {
	dir := t.TempDir()
	v1 := []bundledSkill{
		{name: "agent-retrospect", text: "# Retrospect\nOriginal line.\n"},
		{name: "agent-retrospect-career", text: "# Career\nOriginal career line.\n"},
	}
	if err := installCatalog(v1, dir, "all", nil, io.Discard); err != nil {
		t.Fatal(err)
	}

	rSkill := filepath.Join(dir, "agent-retrospect", skillFile)
	rBase := filepath.Join(dir, "agent-retrospect", baselineFile)
	cSkill := filepath.Join(dir, "agent-retrospect-career", skillFile)
	cBase := filepath.Join(dir, "agent-retrospect-career", baselineFile)

	editedR := "# Retrospect\nCustom local rule.\n"
	editedC := "# Career\nCustom career note.\n"
	if err := os.WriteFile(rSkill, []byte(editedR), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cSkill, []byte(editedC), 0644); err != nil {
		t.Fatal(err)
	}
	origRBase, _ := os.ReadFile(rBase)
	origCBase, _ := os.ReadFile(cBase)

	v2 := []bundledSkill{
		{name: "agent-retrospect", text: "# Retrospect\nBundled v2 line.\n"},
		{name: "agent-retrospect-career", text: "# Career\nBundled v2 career line.\n"},
	}

	// 1. Non-interactive *os.File (regular temp file, not a char device) declines without blocking.
	nonTTY, err := os.CreateTemp(t.TempDir(), "stdin-*")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nonTTY.WriteString("yes\nyes\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := nonTTY.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	defer nonTTY.Close()

	var nonTTYOut bytes.Buffer
	if err := installCatalog(v2, dir, "agent-retrospect", nonTTY, &nonTTYOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(nonTTYOut.String(), "-Custom local rule.") || !strings.Contains(nonTTYOut.String(), "+Bundled v2 line.") || strings.Contains(nonTTYOut.String(), "[yes/no]") {
		t.Fatalf("unexpected non-TTY output: %s", nonTTYOut.String())
	}
	if got, _ := os.ReadFile(rSkill); string(got) != editedR {
		t.Fatalf("non-TTY overwrote local edits: %q", got)
	}
	if got, _ := os.ReadFile(rBase); !bytes.Equal(got, origRBase) {
		t.Fatalf("non-TTY modified baseline: %q", got)
	}

	// 2. EOF preserves file and baseline.
	var eofOut bytes.Buffer
	if err := installCatalog(v2, dir, "agent-retrospect", strings.NewReader(""), &eofOut); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(rSkill); string(got) != editedR {
		t.Fatalf("EOF overwrote local edits: %q", got)
	}
	if got, _ := os.ReadFile(rBase); !bytes.Equal(got, origRBase) {
		t.Fatalf("EOF modified baseline: %q", got)
	}

	// 3. Shared *bufio.Reader across --skill all: decline first ("no"), accept second ("yes").
	var promptOut bytes.Buffer
	if err := installCatalog(v2, dir, "all", strings.NewReader("no\nyes\n"), &promptOut); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(rSkill); string(got) != editedR {
		t.Fatalf("declined skill was overwritten: %q", got)
	}
	if got, _ := os.ReadFile(rBase); !bytes.Equal(got, origRBase) {
		t.Fatalf("declined baseline changed: %q", got)
	}
	if got, _ := os.ReadFile(cSkill); string(got) != v2[1].text {
		t.Fatalf("accepted skill was not updated: %q (orig base %q)", got, origCBase)
	}
	if got, _ := os.ReadFile(cBase); string(got) != string(formatBaseline(sha256Hex(v2[1].text))) {
		t.Fatalf("accepted baseline was not updated: %q", got)
	}
}

type mutatingConfirmReader struct {
	target string
	edit   string
	sent   bool
}

func (m *mutatingConfirmReader) Read(p []byte) (int, error) {
	if m.sent {
		return 0, io.EOF
	}
	if err := os.WriteFile(m.target, []byte(m.edit), 0644); err != nil {
		return 0, err
	}
	m.sent = true
	return copy(p, "yes\n"), nil
}

func TestSkillInstallConcurrentEditAndInterruptedWrites(t *testing.T) {
	dir := t.TempDir()
	v1 := []bundledSkill{{name: "agent-retrospect", text: "# v1\n"}}
	v2 := []bundledSkill{{name: "agent-retrospect", text: "# v2\n"}}
	if err := installCatalog(v1, dir, "agent-retrospect", nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(dir, "agent-retrospect")
	skillPath := filepath.Join(skillDir, skillFile)
	basePath := filepath.Join(skillDir, baselineFile)
	v1Base, _ := os.ReadFile(basePath)

	// Edit locally, then mutate again while answering "yes" at the confirmation prompt.
	if err := os.WriteFile(skillPath, []byte("# local edit 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	raceReader := &mutatingConfirmReader{target: skillPath, edit: "# concurrent edit 2\n"}
	err := installCatalog(v2, dir, "agent-retrospect", raceReader, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "changed during confirmation") {
		t.Fatalf("expected concurrent edit abort, got: %v", err)
	}
	if got, _ := os.ReadFile(skillPath); string(got) != "# concurrent edit 2\n" {
		t.Fatalf("concurrent edit was clobbered: %q", got)
	}
	if got, _ := os.ReadFile(basePath); !bytes.Equal(got, v1Base) {
		t.Fatalf("baseline changed after aborted confirmation: %q", got)
	}
	assertNoTempFiles(t, skillDir)

	// Restore clean v1 and simulate a failed rename of SKILL.md during upgrade:
	// SKILL.md must stay v1 (never truncated), baseline must stay v1, and temp files must be cleaned up.
	if err := os.WriteFile(skillPath, []byte(v1[0].text), 0644); err != nil {
		t.Fatal(err)
	}
	origRename := renameInRoot
	t.Cleanup(func() { renameInRoot = origRename })

	renameInRoot = func(_ *os.Root, _, dst string) error {
		if dst == skillFile {
			return errors.New("simulated disk failure on SKILL.md")
		}
		return errors.New("unexpected baseline write after SKILL.md failure")
	}
	if err := installCatalog(v2, dir, "agent-retrospect", nil, io.Discard); err == nil {
		t.Fatal("expected failed SKILL.md rename error")
	}
	if got, _ := os.ReadFile(skillPath); string(got) != v1[0].text {
		t.Fatalf("failed write altered SKILL.md: %q", got)
	}
	if got, _ := os.ReadFile(basePath); !bytes.Equal(got, v1Base) {
		t.Fatalf("failed write marked uninstalled version in baseline: %q", got)
	}
	assertNoTempFiles(t, skillDir)

	// Simulate an interrupted upgrade after SKILL.md was atomically replaced but before baseline updated.
	renameInRoot = func(root *os.Root, src, dst string) error {
		if dst == baselineFile {
			return errors.New("simulated crash before baseline update")
		}
		return origRename(root, src, dst)
	}
	if err := installCatalog(v2, dir, "agent-retrospect", nil, io.Discard); err == nil {
		t.Fatal("expected failed baseline rename error")
	}
	if got, _ := os.ReadFile(skillPath); string(got) != v2[0].text {
		t.Fatalf("expected v2 SKILL.md on disk after interrupted baseline write: %q", got)
	}
	if got, _ := os.ReadFile(basePath); !bytes.Equal(got, v1Base) {
		t.Fatalf("expected v1 baseline after interrupted baseline write: %q", got)
	}
	assertNoTempFiles(t, skillDir)

	// Re-running Install recovers cleanly without prompting or treating v2 SKILL.md as locally edited.
	renameInRoot = origRename
	var recoverOut bytes.Buffer
	if err := installCatalog(v2, dir, "agent-retrospect", nil, &recoverOut); err != nil {
		t.Fatalf("recovery install failed: %v", err)
	}
	if recoverOut.Len() != 0 {
		t.Fatalf("expected silent recovery without diff prompt, got: %s", recoverOut.String())
	}
	if got, _ := os.ReadFile(basePath); string(got) != string(formatBaseline(sha256Hex(v2[0].text))) {
		t.Fatalf("recovery did not update baseline: %q", got)
	}
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".retrospect-tmp-") {
			t.Fatalf("leaked temp file: %s", entry.Name())
		}
	}
}
