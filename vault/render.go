package vault

import (
	"bufio"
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
	"regexp"
	"strings"

	"github.com/gosuda/AgentRetrospect/core"
)

const (
	managedHeaderPrefix = "<!-- retrospect-sha256: "
	FencedBeginMarker   = "<!-- BEGIN RETROSPECT INSIGHTS -->"
	FencedEndMarker     = "<!-- END RETROSPECT INSIGHTS -->"
)

// Markdown renders active rules one-way for agent prompt mounting.
func (b MountBundle) Markdown() string {
	if len(b.Rules) == 0 {
		return ""
	}
	var out strings.Builder
	if b.Role == core.RoleVerifier {
		out.WriteString("# Context-Isolated Verification Probes\n")
		var lastOwner, lastScope string
		for _, r := range b.Rules {
			if r.Owner != lastOwner || r.Scope != lastScope {
				fmt.Fprintf(&out, "\n## %s / %s\n", r.Owner, r.Scope)
				lastOwner, lastScope = r.Owner, r.Scope
			}
			fmt.Fprintf(&out, "\n### [%s] %s\n", r.Ref(), r.Title)
			out.WriteString("- **Trigger**: " + r.Trigger + "\n")
			out.WriteString("- **Falsify**: " + r.Verify + "\n")
			out.WriteString("- **Invariant**: " + r.Rule + "\n")
			if len(r.Counterexamples) > 0 {
				fmt.Fprintf(&out, "- **False-Positive Guard**: %d recorded counterexample(s); require a concrete failing reproduction path.\n", len(r.Counterexamples))
			}
		}
		return out.String()
	}

	out.WriteString("# Active Engineering Judgment\n")
	var lastOwner, lastScope string
	for _, r := range b.Rules {
		if r.Owner != lastOwner || r.Scope != lastScope {
			fmt.Fprintf(&out, "\n## %s / %s\n", r.Owner, r.Scope)
			lastOwner, lastScope = r.Owner, r.Scope
		}
		fmt.Fprintf(&out, "\n### [%s] %s\n", r.Ref(), r.Title)
		out.WriteString("- **Rule**: " + r.Rule + "\n")
		out.WriteString("- **Rejected**: " + r.Rejected + "\n")
		out.WriteString("- **Trigger**: " + r.Trigger + "\n")
	}
	return out.String()
}

func FormatRulesMarkdown(rules []core.Rule) string {
	if len(rules) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Engineering Rules\n")
	for _, r := range rules {
		fmt.Fprintf(&b, "\n## [%s/%s] %s (%s)\n", r.Owner, r.Ref(), r.Title, r.State)
		b.WriteString("- **Impact**: " + r.Impact + "\n")
		b.WriteString("- **Rule**: " + r.Rule + "\n")
		b.WriteString("- **Rejected**: " + r.Rejected + "\n")
		b.WriteString("- **Trigger**: " + r.Trigger + "\n")
		b.WriteString("- **Verify**: " + r.Verify + "\n")
		if r.EnforcedBy != "" {
			b.WriteString("- **Enforced-By**: " + r.EnforcedBy + "\n")
		}
	}
	return b.String()
}

func (r OrgReport) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s Engineering Feedback Loop Report\n\n", r.Org)
	fmt.Fprintf(&b, "- **Vault owners**: %d (%s active: %d, mechanized: %d; member active: %d, mechanized: %d)\n",
		len(r.VaultOwners), r.Org, r.OrgActiveRules, r.OrgMechanizedRules, r.MemberActiveRules, r.MemberMechanized)
	fmt.Fprintf(&b, "- **Telemetry contributors**: %d (%s)\n", len(r.TelemetryMembers), strings.Join(r.TelemetryMembers, ", "))
	fmt.Fprintf(&b, "- **Steering KPI**: %d sessions, %d human requests (**%.2f requests/session**, 1-2 requests: **%.1f%%**, 6+ requests: **%.1f%%**)\n",
		r.Totals.Sessions, r.Totals.HumanRequests, r.Totals.RequestsPerSession,
		r.Totals.ShortSessionRate*100, r.Totals.LongSessionRate*100)

	if len(r.HotspotProjects) > 0 {
		b.WriteString("\n## 1. Steering Hotspot Projects\n\n")
		b.WriteString("| Project | Members | Sessions | Requests/Session | 1-2 Requests | 6+ Requests |\n")
		b.WriteString("| :--- | ---: | ---: | ---: | ---: | ---: |\n")
		for _, p := range r.HotspotProjects {
			fmt.Fprintf(&b, "| `%s` | %d | %d | %.2f | %d (%.0f%%) | %d (%.0f%%) |\n",
				p.Project, p.Members, p.Sessions, p.RequestsPerSession,
				p.ShortSessions1To2, p.ShortSessionRate*100, p.LongSessions6Plus, p.LongSessionRate*100)
		}
	}
	if len(r.RuleHealth) > 0 {
		b.WriteString("\n## 2. Rule Outcome Health\n\n")
		b.WriteString("| Owner / Rule | Confirmed | Estimated | Verdict |\n| :--- | :--- | :--- | :--- |\n")
		for _, rh := range r.RuleHealth {
			fmt.Fprintf(&b, "| `%s/%s` | %s | %s | %s |\n", rh.Owner, rh.Ref, rh.Confirmed.Summary(), rh.Estimated.Summary(), rh.Verdict)
		}
	}
	if len(r.MechanizeBacklog) > 0 {
		b.WriteString("\n## 3. Mechanization Backlog (Recurring Rules)\n\n")
		for _, m := range r.MechanizeBacklog {
			fmt.Fprintf(&b, "- **`[%s/%s]` %s** — confirmed violations: %s -> codify into a test or linter and retire via `retrospect rule mechanize`.\n",
				m.Owner, m.Ref, m.Title, m.Confirmed.Summary())
		}
	}
	if len(r.PromotionCandidates) > 0 {
		b.WriteString("\n## 4. Promotion Candidates\n\n")
		for _, c := range r.PromotionCandidates {
			target := c.SuggestedScope
			if c.SuggestedOwner != "" && c.SuggestedOwner != c.Owner {
				target = c.SuggestedOwner + "/" + c.SuggestedScope
			}
			fmt.Fprintf(&b, "- **`%s/%s` -> `%s`**: %s (%d projects, %d sessions)\n",
				c.Owner, c.Ref, target, c.Title, len(c.DistinctProjects), c.DistinctSessions)
		}
	}
	return b.String()
}

// SyncManagedFile compiles a MountBundle into a dedicated rule file protected
// by a SHA-256 digest header so unmanaged local edits are never clobbered.
func SyncManagedFile(targetPath string, bundle MountBundle, force, dryRun bool) (string, error) {
	abs, err := core.CanonicalPath(targetPath)
	if err != nil {
		return "", err
	}
	existing, err := os.ReadFile(abs)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if exists && !force && !verifyManagedDigest(existing) {
		return "", fmt.Errorf("target %s has unmanaged local edits; pass --force to overwrite", abs)
	}
	if len(bundle.Rules) == 0 {
		if !exists {
			return "unchanged", nil
		}
		if !dryRun {
			if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
				return "", err
			}
		}
		return "removed", nil
	}
	normBody := strings.ReplaceAll(bundle.Markdown(), "\r\n", "\n")
	sum := sha256.Sum256([]byte(normBody))
	payload := fmt.Sprintf("%s%s -->\n<!-- Generated by AgentRetrospect; edit rules in the vault and re-run 'retrospect sync'. -->\n\n%s",
		managedHeaderPrefix, hex.EncodeToString(sum[:]), normBody)
	if exists && strings.ReplaceAll(string(existing), "\r\n", "\n") == payload {
		return "unchanged", nil
	}
	if !dryRun {
		if err := core.WriteAtomic(abs, []byte(payload), 0644); err != nil {
			return "", err
		}
	}
	return "written", nil
}

func verifyManagedDigest(raw []byte) bool {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if !strings.HasPrefix(text, managedHeaderPrefix) {
		return false
	}
	end := strings.Index(text, " -->\n")
	if end < 0 {
		return false
	}
	recorded := text[len(managedHeaderPrefix):end]
	rest := text[end+len(" -->\n"):]
	if strings.HasPrefix(rest, "<!--") {
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = strings.TrimPrefix(rest[nl+1:], "\n")
		}
	}
	sum := sha256.Sum256([]byte(rest))
	return recorded == hex.EncodeToString(sum[:])
}

// UpsertFencedSection atomically updates a fenced block inside shared instruction
// files such as AGENTS.md or CLAUDE.md using random temp files + Sync + Rename.
func UpsertFencedSection(filePath, markdownBody string, dryRun bool) (string, error) {
	trimmed := strings.TrimSpace(strings.ReplaceAll(markdownBody, "\r\n", "\n"))
	existingRaw, err := os.ReadFile(filePath)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	existing := strings.ReplaceAll(string(existingRaw), "\r\n", "\n")
	startIdx := strings.Index(existing, FencedBeginMarker)
	endIdx := strings.Index(existing, FencedEndMarker)
	hasFence := startIdx >= 0 && endIdx > startIdx

	if trimmed == "" {
		if !exists || !hasFence {
			return "unchanged", nil
		}
		before := strings.TrimRight(existing[:startIdx], "\n")
		after := strings.TrimLeft(existing[endIdx+len(FencedEndMarker):], "\n")
		var next string
		switch {
		case before != "" && after != "":
			next = before + "\n\n" + after + "\n"
		case before != "":
			next = before + "\n"
		case after != "":
			next = after + "\n"
		}
		if next == "" {
			if !dryRun {
				if err := os.Remove(filePath); err != nil && !os.IsNotExist(err) {
					return "", err
				}
			}
			return "removed", nil
		}
		if next == existing {
			return "unchanged", nil
		}
		if !dryRun {
			if err := core.WriteAtomic(filePath, []byte(next), 0644); err != nil {
				return "", err
			}
		}
		return "written", nil
	}

	block := FencedBeginMarker + "\n" + trimmed + "\n" + FencedEndMarker
	var next string
	switch {
	case !exists || strings.TrimSpace(existing) == "":
		next = block + "\n"
	case hasFence:
		next = existing[:startIdx] + block + existing[endIdx+len(FencedEndMarker):]
		if !strings.HasSuffix(next, "\n") {
			next += "\n"
		}
	default:
		next = strings.TrimRight(existing, "\n") + "\n\n" + block + "\n"
	}
	if exists && next == existing {
		return "unchanged", nil
	}
	if !dryRun {
		if err := core.WriteAtomic(filePath, []byte(next), 0644); err != nil {
			return "", err
		}
	}
	return "written", nil
}

//go:embed skills/agent-retrospect/SKILL.md
var skillRetrospect string

//go:embed skills/agent-retrospect-pr/SKILL.md
var skillPR string

//go:embed skills/agent-retrospect-career/SKILL.md
var skillCareer string

var bundledSkills = []struct {
	name string
	text string
}{
	{"agent-retrospect", skillRetrospect},
	{"agent-retrospect-pr", skillPR},
	{"agent-retrospect-career", skillCareer},
}

var pullURLPattern = regexp.MustCompile(`^https://github\.com/[a-zA-Z0-9-]+/[a-zA-Z0-9_.-]+/pull/[1-9][0-9]*/?$`)

func AssessPRPrompt(url string) (string, error) {
	if !pullURLPattern.MatchString(url) || strings.Contains(url, "/../") || strings.Contains(url, "/./") {
		return "", errors.New("expected https://github.com/OWNER/REPO/pull/NUMBER")
	}
	return "Assess " + strings.TrimSuffix(url, "/") + "\n\n" + strings.ReplaceAll(skillPR, "\r\n", "\n"), nil
}

// InstallSkills writes bundled host skills with SHA-256 baseline protection so
// local customizations are never overwritten without interactive confirmation.
func InstallSkills(baseDir, selection string, in io.Reader, out io.Writer) error {
	if strings.TrimSpace(baseDir) == "" {
		return errors.New("supply skills directory")
	}
	if out == nil {
		out = io.Discard
	}
	var targets []struct{ name, text string }
	if selection == "" || selection == "all" {
		targets = bundledSkills
	} else {
		for _, item := range bundledSkills {
			if item.name == selection {
				targets = append(targets, item)
			}
		}
		if len(targets) == 0 {
			return fmt.Errorf("unknown skill %q", selection)
		}
	}
	var reader *bufio.Reader
	if canPromptInteractive(in) {
		reader = bufio.NewReader(in)
	}
	for _, item := range targets {
		if err := installOneSkill(baseDir, item.name, item.text, reader, out); err != nil {
			return err
		}
	}
	return nil
}

func canPromptInteractive(in io.Reader) bool {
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

func installOneSkill(baseDir, name, rawBundled string, reader *bufio.Reader, out io.Writer) error {
	const skillFile = "SKILL.md"
	const baselineFile = ".retrospect-skill.json"

	targetDir := filepath.Join(baseDir, name)
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return err
	}
	root, err := os.OpenRoot(targetDir)
	if err != nil {
		return err
	}
	defer root.Close()

	bundled := strings.ReplaceAll(rawBundled, "\r\n", "\n")
	bSum := sha256.Sum256([]byte(bundled))
	bundledHex := hex.EncodeToString(bSum[:])
	basePayload := []byte(fmt.Sprintf("{\"sha256\":%q}\n", bundledHex))

	writeInRoot := func(dst string, data []byte, perm os.FileMode) error {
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
		_, wErr := f.Write(data)
		var sErr error
		if wErr == nil {
			sErr = f.Sync()
		}
		cErr := f.Close()
		if err := errors.Join(wErr, sErr, cErr); err != nil {
			return err
		}
		if err := root.Rename(tmp, dst); err != nil {
			return err
		}
		cleanup = false
		return nil
	}

	info, err := root.Lstat(skillFile)
	if errors.Is(err, os.ErrNotExist) {
		if err := writeInRoot(skillFile, []byte(bundled), 0644); err != nil {
			return err
		}
		return writeInRoot(baselineFile, basePayload, 0644)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s/%s must be a regular file", name, skillFile)
	}

	curRaw, err := root.ReadFile(skillFile)
	if err != nil {
		return err
	}
	curNorm := strings.ReplaceAll(string(curRaw), "\r\n", "\n")
	cSum := sha256.Sum256([]byte(curNorm))
	curHex := hex.EncodeToString(cSum[:])
	if curHex == bundledHex {
		return writeInRoot(baselineFile, basePayload, 0644)
	}

	var baseRec struct {
		SHA256 string `json:"sha256"`
	}
	if bRaw, bErr := root.ReadFile(baselineFile); bErr == nil {
		_ = json.Unmarshal(bRaw, &baseRec)
	}
	if curHex != baseRec.SHA256 {
		if reader == nil {
			_, err := fmt.Fprintf(out, "Kept locally edited %s/%s (noninteractive).\n", name, skillFile)
			return err
		}
		if _, err := fmt.Fprintf(out, "Replace locally edited %s/%s? [yes/no] ", name, skillFile); err != nil {
			return err
		}
		ans, readErr := reader.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		if !strings.EqualFold(strings.TrimSpace(ans), "yes") {
			_, err := fmt.Fprintf(out, "Kept locally edited %s/%s.\n", name, skillFile)
			return err
		}
	}
	if err := writeInRoot(skillFile, []byte(bundled), info.Mode().Perm()); err != nil {
		return err
	}
	return writeInRoot(baselineFile, basePayload, 0644)
}
