package skill

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/gosuda/AgentRetrospect/action"
)

const filename = "SKILL.md"

// Target pins the directory and snapshots the file before asking for consent.
type Target struct {
	dir    *os.Root
	info   os.FileInfo
	text   string
	blocks map[string]string
}

func OpenTarget(path string) (*Target, error) {
	if _, name := filepath.Split(path); name != filename || !action.ValidID(path) {
		return nil, errors.New("--apply-skill requires an existing SKILL.md")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	parent := filepath.Dir(path)
	if err := checkDirectory(parent); err != nil {
		return nil, err
	}
	dir, err := os.OpenRoot(parent)
	if err != nil {
		return nil, err
	}
	t := &Target{dir: dir}
	if err := t.load(); err != nil {
		dir.Close()
		return nil, err
	}
	return t, nil
}

func checkDirectory(parent string) error {
	for p := parent; p != filepath.Dir(p); p = filepath.Dir(p) {
		// macOS exposes its temporary directories through system links.
		if runtime.GOOS == "darwin" && (p == "/tmp" || p == "/var") {
			break
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("use the real skill directory without symlinks")
		}
	}
	return nil
}

func (t *Target) Path() string { return filepath.Join(t.dir.Name(), filename) }
func (t *Target) Close() error { return t.dir.Close() }

func (t *Target) load() error {
	info, err := t.dir.Lstat(filename)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0222 == 0 {
		return errors.New("expected a writable regular SKILL.md without symlinks")
	}
	data, err := t.dir.ReadFile(filename)
	if err != nil {
		return err
	}
	text := string(data)
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return errors.New("expected UTF-8 skill text")
	}
	blocks, err := entries(text)
	if err != nil {
		return err
	}
	t.info, t.text, t.blocks = info, text, blocks
	return nil
}

func (t *Target) unchanged() error {
	// An open Root follows its directory across renames. Consent applies to
	// the displayed path, so it must still name that same directory.
	if err := checkDirectory(t.dir.Name()); err != nil {
		return err
	}
	pinned, err := t.dir.Stat(".")
	if err != nil {
		return err
	}
	parent, err := os.Stat(t.dir.Name())
	if err != nil || !os.SameFile(pinned, parent) {
		return errors.New("skill directory changed during review")
	}
	current := Target{dir: t.dir}
	if err := current.load(); err != nil {
		return err
	}
	if !os.SameFile(t.info, current.info) || t.info.Mode() != current.info.Mode() || t.text != current.text {
		return errors.New("SKILL.md changed during review")
	}
	return nil
}

// Apply changes only this decision's entry, never the rest of the brief.
func (t *Target) Apply(project string, d action.Decision) error {
	p, ok := approved(d)
	if !ok && d.Action != "stop" {
		return errors.New("expected an approved plan or withdrawal")
	}
	if ok && (strings.TrimSpace(p.Plan) == "" || strings.ContainsAny(p.Plan, "\r\n") || strings.Contains(p.Plan, marker)) {
		return errors.New("expected a single-line plan without skill markers")
	}
	next := t.update(digest(project, d.Pattern), p.Plan)
	if next == t.text {
		return t.unchanged()
	}

	// Stage beside the original so a failed write cannot truncate the skill.
	name := ".retrospect-" + rand.Text()
	f, err := t.stage(name)
	if err != nil {
		return err
	}
	defer t.dir.Remove(name)
	_, err = f.WriteString(next)
	if err == nil && runtime.GOOS != "darwin" {
		err = f.Chmod(t.info.Mode().Perm())
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := t.unchanged(); err != nil {
		return err
	}
	if err := t.dir.Rename(name, filename); err != nil {
		return err
	}
	return t.load()
}

const marker = "<!-- agent-retrospect:"

// The opening digest identifies the project and pattern without publishing
// their names. The closing digest detects hand edits inside a managed entry.
func digest(a, b string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(a+"\x00"+b)))
}

var frontMatterEnd = regexp.MustCompile(`(?m)^(---|\.\.\.)[ \t]*\r?$`)
var entry = regexp.MustCompile(`(?m)^<!-- agent-retrospect:begin ([0-9a-f]{64}) -->\r?\n- ([^\r\n]+)\r?\n<!-- agent-retrospect:end ([0-9a-f]{64}) -->\r?$`)

func entries(text string) (map[string]string, error) {
	invalid := errors.New("invalid or edited AgentRetrospect entry in SKILL.md")
	if first, rest, _ := strings.Cut(strings.TrimPrefix(text, "\ufeff"), "\n"); strings.TrimSpace(first) == "---" {
		end := frontMatterEnd.FindStringIndex(rest)
		if end == nil || strings.Contains(rest[:end[0]], marker) {
			return nil, errors.New("invalid SKILL.md front matter")
		}
	}
	matches := entry.FindAllStringSubmatch(text, -1)
	if strings.Count(text, marker) != 2*len(matches) {
		return nil, invalid
	}
	blocks := make(map[string]string)
	for _, m := range matches {
		id, plan, sum := m[1], m[2], m[3]
		if blocks[id] != "" || digest(id, plan) != sum {
			return nil, invalid
		}
		blocks[id] = strings.TrimSuffix(m[0], "\r")
	}
	return blocks, nil
}

func (t *Target) update(key, plan string) string {
	text := t.text
	// Only the entry knows which separator we added. Handwritten notes may
	// use a different newline, or the original text may end in a bare CR.
	old := t.blocks[key]
	nl := "\n"
	if strings.Contains(old, "\r\n") || (old == "" && strings.Contains(text, "\r\n")) {
		nl = "\r\n"
	}
	block := marker + "begin " + key + " -->" + nl + "- " + plan + nl + marker + "end " + digest(key, plan) + " -->"
	if old != "" {
		before, after, _ := strings.Cut(text, old)
		if plan == "" {
			return strings.TrimSuffix(before, nl) + after
		}
		return before + block + after
	}
	if plan == "" {
		return text
	}
	// Insert before any final newline so a withdrawal restores the original.
	before := strings.TrimSuffix(text, nl)
	if before == "" {
		return block + text
	}
	return before + nl + block + text[len(before):]
}
