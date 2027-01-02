// Package skill embeds and installs portable AgentRetrospect host skills.
package skill

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

//go:embed agent-retrospect/SKILL.md
var rawRetrospectSkill string

//go:embed agent-retrospect-career/SKILL.md
var rawCareerSkill string

const (
	skillFile    = "SKILL.md"
	baselineFile = ".retrospect-skill.json"
)

type bundledSkill struct {
	name string
	text string
}

type baselineRecord struct {
	SHA256 string `json:"sha256"`
}

var renameInRoot = func(root *os.Root, oldName, newName string) error {
	return root.Rename(oldName, newName)
}

var catalog = []bundledSkill{
	{name: "agent-retrospect", text: rawRetrospectSkill},
	{name: "agent-retrospect-career", text: rawCareerSkill},
	{name: "agent-retrospect-pr", text: assessment},
}

// Names returns the bundled skill directory names in installation order.
func Names() []string {
	names := make([]string, len(catalog))
	for i, item := range catalog {
		names[i] = item.name
	}
	return names
}

// Bundled returns the LF-normalized embedded SKILL.md contents for name.
func Bundled(name string) (string, bool) {
	for _, item := range catalog {
		if item.name == name {
			return normalizeLF(item.text), true
		}
	}
	return "", false
}

// Install writes or updates selected bundled skills ("all" or a skill name)
// inside dir without overwriting unconfirmed local edits.
func Install(dir, selection string, in io.Reader, out io.Writer) error {
	return installCatalog(catalog, dir, selection, in, out)
}

func installCatalog(catalog []bundledSkill, dir, selection string, in io.Reader, out io.Writer) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("supply --dir DIR")
	}
	if out == nil {
		out = io.Discard
	}
	selected, err := selectSkills(catalog, selection)
	if err != nil {
		return err
	}
	var reader *bufio.Reader
	if canPrompt(in) {
		reader = bufio.NewReader(in)
	}
	for _, item := range selected {
		if err := installOne(dir, item, reader, out); err != nil {
			return err
		}
	}
	return nil
}

func selectSkills(catalog []bundledSkill, selection string) ([]bundledSkill, error) {
	if selection == "" || selection == "all" {
		return catalog, nil
	}
	for i, item := range catalog {
		if item.name == selection {
			return catalog[i : i+1], nil
		}
	}
	return nil, fmt.Errorf("unknown skill %q; use agent-retrospect, agent-retrospect-career, agent-retrospect-pr or all", selection)
}

func canPrompt(in io.Reader) bool {
	if in == nil {
		return false
	}
	if f, ok := in.(*os.File); ok {
		info, err := f.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return false
		}
	}
	return true
}

func installOne(baseDir string, item bundledSkill, reader *bufio.Reader, out io.Writer) error {
	targetDir := filepath.Join(baseDir, item.name)
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return err
	}
	root, err := os.OpenRoot(targetDir)
	if err != nil {
		return err
	}
	defer root.Close()

	bundled := normalizeLF(item.text)
	bundledSum := sha256Hex(bundled)
	bundledBase := formatBaseline(bundledSum)

	info, err := root.Lstat(skillFile)
	if errors.Is(err, os.ErrNotExist) {
		if err := writeAtomic(root, skillFile, []byte(bundled), 0644, nil); err != nil {
			return err
		}
		return writeAtomic(root, baselineFile, bundledBase, 0644, nil)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s/%s must be a regular file", item.name, skillFile)
	}
	perm := info.Mode().Perm()
	if perm&0200 == 0 {
		return fmt.Errorf("%s/%s is read-only", item.name, skillFile)
	}

	raw, err := root.ReadFile(skillFile)
	if err != nil {
		return err
	}
	currentText := normalizeLF(string(raw))
	currentSum := sha256Hex(currentText)
	baseSum, baseRaw, err := readBaseline(root, item.name)
	if err != nil {
		return err
	}
	if currentSum == bundledSum {
		if bytes.Equal(baseRaw, bundledBase) {
			return nil
		}
		return writeAtomic(root, baselineFile, bundledBase, 0644, nil)
	}
	if currentSum != baseSum {
		if err := writeDiff(out, item.name, currentText, bundled); err != nil {
			return err
		}
		if reader == nil {
			_, err := fmt.Fprintf(out, "Kept locally edited %s/%s (noninteractive).\n", item.name, skillFile)
			return err
		}
		if _, err := fmt.Fprintf(out, "Replace locally edited %s/%s? [yes/no] ", item.name, skillFile); err != nil {
			return err
		}
		answer, readErr := reader.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		if !strings.EqualFold(strings.TrimSpace(answer), "yes") {
			_, err := fmt.Fprintf(out, "Kept locally edited %s/%s.\n", item.name, skillFile)
			return err
		}
	}

	unchangedOnDisk := func() error {
		curInfo, err := root.Lstat(skillFile)
		if err != nil {
			return err
		}
		if !curInfo.Mode().IsRegular() {
			return fmt.Errorf("%s/%s changed during update", item.name, skillFile)
		}
		latest, err := root.ReadFile(skillFile)
		if err != nil {
			return err
		}
		if !bytes.Equal(raw, latest) {
			return fmt.Errorf("%s/%s changed during confirmation", item.name, skillFile)
		}
		return nil
	}

	if err := writeAtomic(root, skillFile, []byte(bundled), perm, unchangedOnDisk); err != nil {
		return err
	}
	return writeAtomic(root, baselineFile, bundledBase, 0644, nil)
}

// Missing and malformed baselines have no digest and cannot authorize an upgrade.
func readBaseline(root *os.Root, skillName string) (sum string, raw []byte, err error) {
	info, err := root.Lstat(baselineFile)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("%s/%s must be a regular file", skillName, baselineFile)
	}
	data, err := root.ReadFile(baselineFile)
	if err != nil {
		return "", nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var rec baselineRecord
	if dec.Decode(&rec) != nil || dec.Decode(new(any)) != io.EOF || !validHexSHA256(rec.SHA256) {
		return "", data, nil
	}
	return rec.SHA256, data, nil
}

func validHexSHA256(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func formatBaseline(sum string) []byte {
	return []byte(fmt.Sprintf("{\"sha256\":%q}\n", sum))
}

func normalizeLF(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func writeAtomic(root *os.Root, dst string, data []byte, perm os.FileMode, beforeRename func() error) error {
	tmp := ".retrospect-tmp-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(tmp)
		}
	}()
	_, writeErr := f.Write(data)
	var syncErr error
	if writeErr == nil {
		syncErr = f.Sync()
	}
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			return err
		}
	}
	if err := renameInRoot(root, tmp, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

type diffOp struct {
	kind byte
	line string
}

func splitLinesKeepNL(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.SplitAfter(s, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

func diffLines(oldText, newText string) []diffOp {
	a := splitLinesKeepNL(oldText)
	b := splitLinesKeepNL(newText)
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for prefix+suffix < len(a) && prefix+suffix < len(b) && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	ops := make([]diffOp, 0, len(a)+len(b))
	for i := range prefix {
		ops = append(ops, diffOp{' ', a[i]})
	}
	aMid := a[prefix : len(a)-suffix]
	bMid := b[prefix : len(b)-suffix]
	cols := len(bMid) + 1
	if len(aMid)+1 <= 250_000/cols {
		dp := make([]int32, (len(aMid)+1)*cols)
		for i := len(aMid) - 1; i >= 0; i-- {
			for j := len(bMid) - 1; j >= 0; j-- {
				if aMid[i] == bMid[j] {
					dp[i*cols+j] = dp[(i+1)*cols+j+1] + 1
				} else {
					dp[i*cols+j] = max(dp[(i+1)*cols+j], dp[i*cols+j+1])
				}
			}
		}
		i, j := 0, 0
		for i < len(aMid) && j < len(bMid) {
			switch {
			case aMid[i] == bMid[j]:
				ops = append(ops, diffOp{' ', aMid[i]})
				i++
				j++
			case dp[(i+1)*cols+j] >= dp[i*cols+j+1]:
				ops = append(ops, diffOp{'-', aMid[i]})
				i++
			default:
				ops = append(ops, diffOp{'+', bMid[j]})
				j++
			}
		}
		for ; i < len(aMid); i++ {
			ops = append(ops, diffOp{'-', aMid[i]})
		}
		for ; j < len(bMid); j++ {
			ops = append(ops, diffOp{'+', bMid[j]})
		}
	} else {
		for _, line := range aMid {
			ops = append(ops, diffOp{'-', line})
		}
		for _, line := range bMid {
			ops = append(ops, diffOp{'+', line})
		}
	}
	for i := len(a) - suffix; i < len(a); i++ {
		ops = append(ops, diffOp{' ', a[i]})
	}
	return ops
}

func writeDiff(out io.Writer, name, oldText, newText string) error {
	if _, err := fmt.Fprintf(out, "--- existing %s/%s\n+++ bundled %s/%s\n", name, skillFile, name, skillFile); err != nil {
		return err
	}
	ops := diffLines(oldText, newText)
	const contextLines = 3
	show := make([]bool, len(ops))
	for i, op := range ops {
		if op.kind == ' ' {
			continue
		}
		start := max(0, i-contextLines)
		end := min(len(ops), i+contextLines+1)
		for k := start; k < end; k++ {
			show[k] = true
		}
	}
	skipped := false
	for i, op := range ops {
		if !show[i] {
			skipped = true
			continue
		}
		if skipped {
			if _, err := io.WriteString(out, "@@ ... @@\n"); err != nil {
				return err
			}
			skipped = false
		}
		if strings.HasSuffix(op.line, "\n") {
			if _, err := fmt.Fprintf(out, "%c%s", op.kind, op.line); err != nil {
				return err
			}
		} else {
			if _, err := fmt.Fprintf(out, "%c%s\n\\ No newline at end of file\n", op.kind, op.line); err != nil {
				return err
			}
		}
	}
	return nil
}
