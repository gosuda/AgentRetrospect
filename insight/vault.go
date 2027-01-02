package insight

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type Vault struct {
	root string
}

// Open validates a vault root path without mutating disk, ensuring it never overlaps
// with the local Pebble database directory.
func Open(dir, pebbleDir string) (Vault, error) {
	if strings.TrimSpace(dir) == "" {
		return Vault{}, errors.New("supply an insights --dir PATH")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Vault{}, err
	}
	canon, err := evalExistingAncestors(abs)
	if err != nil {
		return Vault{}, err
	}
	if strings.TrimSpace(pebbleDir) != "" {
		pAbs, err := filepath.Abs(pebbleDir)
		if err != nil {
			return Vault{}, err
		}
		pCanon, err := evalExistingAncestors(pAbs)
		if err != nil {
			return Vault{}, err
		}
		if sameOrWithin(canon, pCanon) || sameOrWithin(pCanon, canon) {
			return Vault{}, errors.New("choose an insights directory separate from the Pebble database")
		}
	}
	return Vault{root: canon}, nil
}

func (v Vault) Root() string { return v.root }

func evalExistingAncestors(path string) (string, error) {
	clean := filepath.Clean(path)
	var suffix []string
	cur := clean
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean, nil
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
	}
}

func sameOrWithin(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func (v Vault) confine(parts ...string) (string, error) {
	joined := filepath.Join(append([]string{v.root}, parts...)...)
	canonRoot, err := evalExistingAncestors(v.root)
	if err != nil {
		return "", err
	}
	canonTarget, err := evalExistingAncestors(joined)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(canonRoot, canonTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("path escapes insights directory")
	}
	return canonTarget, nil
}

func (v Vault) topicPath(user, scope, topic string, staged bool) (string, error) {
	if !ValidSlug(user) {
		return "", errors.New("invalid user handle")
	}
	dir, err := scopeDir(scope)
	if err != nil {
		return "", err
	}
	if scope == ScopeProject && !ValidSlug(topic) && strings.TrimSpace(topic) != "" {
		topic = ProjectSlug(topic)
	}
	if !ValidSlug(topic) {
		return "", errors.New("invalid topic slug")
	}
	if staged {
		return v.confine(user, ".staging", dir, topic+".md")
	}
	return v.confine(user, dir, topic+".md")
}

type InitResult struct {
	User        string `json:"user"`
	InsightsDir string `json:"insights_dir"`
	ProfilePath string `json:"profile_path"`
	Created     bool   `json:"created"`
}

func (v Vault) Init(user string) (InitResult, error) {
	if !ValidSlug(user) {
		return InitResult{}, errors.New("invalid --user handle (example: gosunuts)")
	}
	if err := os.MkdirAll(v.root, 0755); err != nil {
		return InitResult{}, err
	}
	canonRoot, err := evalExistingAncestors(v.root)
	if err != nil {
		return InitResult{}, err
	}
	v.root = canonRoot

	gi, err := v.confine(".gitignore")
	if err != nil {
		return InitResult{}, err
	}
	if err := ensureGitignore(gi); err != nil {
		return InitResult{}, err
	}

	for _, sub := range [][]string{
		{user, "global"},
		{user, "traits"},
		{user, "projects"},
		{user, "telemetry"},
		{user, ".staging"},
	} {
		dir, err := v.confine(sub...)
		if err != nil {
			return InitResult{}, err
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			return InitResult{}, err
		}
	}

	profile, err := v.confine(user, "profile.yaml")
	if err != nil {
		return InitResult{}, err
	}
	created := false
	if _, err := os.Stat(profile); os.IsNotExist(err) {
		body := fmt.Sprintf("user: %s\nschema_version: 2\nscopes:\n  - global\n  - trait\n  - project\n", user)
		if err := writeAtomic(profile, []byte(body)); err != nil {
			return InitResult{}, err
		}
		created = true
	} else if err != nil {
		return InitResult{}, err
	}
	return InitResult{
		User:        user,
		InsightsDir: v.root,
		ProfilePath: profile,
		Created:     created,
	}, nil
}

func ensureGitignore(path string) error {
	const rule = "*/.staging/"
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	text := strings.ReplaceAll(string(existing), "\r\n", "\n")
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == rule {
			return nil
		}
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	text += rule + "\n"
	return writeAtomic(path, []byte(text))
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".insight-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	_, writeErr := tmp.Write(data)
	var syncErr error
	if writeErr == nil {
		syncErr = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	if err := os.Chmod(name, 0644); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

type UpsertOptions struct {
	Stage  bool
	DryRun bool
	Now    time.Time
}

type CardChange struct {
	User   string `json:"user"`
	Scope  string `json:"scope"`
	Topic  string `json:"topic"`
	ID     string `json:"id"`
	State  string `json:"state"`
	Action string `json:"action"` // added, updated, merged_evidence, unchanged
	Path   string `json:"path"`
	Staged bool   `json:"staged,omitempty"`
}

type UpsertResult struct {
	DryRun  bool         `json:"dry_run,omitempty"`
	Changes []CardChange `json:"changes"`
}

func findCard(cards []Card, id string) int {
	return slices.IndexFunc(cards, func(c Card) bool { return c.ID == id })
}

func unionStrings(base, extra []string) []string {
	out := make([]string, 0, len(base)+len(extra))
	for _, s := range base {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, s := range extra {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func unionEvidence(base, extra []Evidence) []Evidence {
	out := make([]Evidence, 0, len(base)+len(extra))
	add := func(ev Evidence) {
		if idx := slices.IndexFunc(out, func(p Evidence) bool { return p.sameCitation(ev) }); idx >= 0 {
			if out[idx].Proof == "" && ev.Proof != "" {
				out[idx].Proof = ev.Proof
			}
			return
		}
		out = append(out, ev)
	}
	for _, ev := range base {
		add(ev)
	}
	for _, ev := range extra {
		add(ev)
	}
	return out
}

func mergeCardInto(cards []Card, incoming Card, nowRFC3339 string) ([]Card, string, error) {
	idx := findCard(cards, incoming.ID)
	if idx < 0 {
		if len(cards) >= MaxCardsPerTopic {
			return nil, "", fmt.Errorf("topic has %d cards (max %d); merge into an existing card or mechanize older rules", len(cards), MaxCardsPerTopic)
		}
		return append(cards, incoming), "added", nil
	}
	cur := cards[idx]
	if cur.validateJudgment() != nil {
		// A reclassified rule must not inherit unreviewed probes or evidence.
		cards[idx] = incoming
		return cards, "updated", nil
	}
	mergedEv := unionEvidence(cur.Evidence, incoming.Evidence)
	mergedCounter := unionEvidence(cur.Counterexamples, incoming.Counterexamples)
	if len(mergedCounter) == 0 {
		mergedCounter = nil
	}
	if len(mergedEv)+len(mergedCounter) > 50 {
		return nil, "", errors.New("merged evidence and counterexamples exceed 50 references")
	}
	for _, ce := range mergedCounter {
		if slices.ContainsFunc(mergedEv, func(ev Evidence) bool { return ev.sameCitation(ce) }) {
			return nil, "", errors.New("evidence and counterexamples must not cite the same message")
		}
	}
	mergedWatch := unionStrings(cur.Watch, incoming.Watch)
	if len(mergedWatch) > 8 {
		return nil, "", errors.New("merged watch queries exceed 8 items")
	}

	ruleSame := cur.Title == incoming.Title &&
		cur.Impact == incoming.Impact &&
		cur.Rule == incoming.Rule &&
		cur.Rejected == incoming.Rejected &&
		cur.Trigger == incoming.Trigger &&
		cur.Verify == incoming.Verify &&
		cur.State == incoming.State &&
		cur.EnforcedBy == incoming.EnforcedBy
	evSame := slices.Equal(cur.Evidence, mergedEv)
	counterSame := slices.Equal(cur.Counterexamples, mergedCounter)
	watchSame := slices.Equal(cur.Watch, mergedWatch)

	if ruleSame && evSame && counterSame && watchSame {
		return cards, "unchanged", nil
	}
	updated := incoming
	updated.Evidence = mergedEv
	updated.Counterexamples = mergedCounter
	updated.Watch = mergedWatch
	if ruleSame {
		// Preserve original AppliedAt so post-rule recurrence window remains honest.
		updated.AppliedAt = cur.AppliedAt
		cards[idx] = updated
		return cards, "merged_evidence", nil
	}
	if incoming.AppliedAt == cur.AppliedAt {
		updated.AppliedAt = nowRFC3339
	}
	cards[idx] = updated
	return cards, "updated", nil
}

func (v Vault) Upsert(defaultUser string, input []Card, opts UpsertOptions) (UpsertResult, error) {
	if len(input) == 0 || len(input) > 100 {
		return UpsertResult{}, errors.New("supply 1-100 cards")
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := now.UTC().Format(time.RFC3339)

	targetState := ""
	if opts.Stage {
		targetState = StateCandidate
	}

	normalized := make([]Card, len(input))
	for i, raw := range input {
		c, err := normalizeCard(defaultUser, raw, targetState, now)
		if err != nil {
			return UpsertResult{}, fmt.Errorf("card %d: %w", i+1, err)
		}
		normalized[i] = c
	}

	type topicKey struct{ user, scope, topic string }
	var order []topicKey
	grouped := map[topicKey][]Card{}
	for _, c := range normalized {
		k := topicKey{c.User, c.Scope, c.Topic}
		if _, ok := grouped[k]; !ok {
			order = append(order, k)
		}
		grouped[k] = append(grouped[k], c)
	}

	if !opts.Stage {
		globalAdditions := map[string]int{}
		for _, k := range order {
			if k.scope != ScopeGlobal {
				continue
			}
			livePath, err := v.topicPath(k.user, k.scope, k.topic, false)
			if err != nil {
				return UpsertResult{}, err
			}
			existing, err := readTopicFile(livePath, k.user, k.scope, k.topic)
			if err != nil {
				return UpsertResult{}, err
			}
			for _, inc := range grouped[k] {
				if inc.State != StateActive {
					continue
				}
				idx := findCard(existing, inc.ID)
				if idx < 0 || existing[idx].State != StateActive || existing[idx].validateJudgment() != nil {
					globalAdditions[k.user]++
				}
			}
		}
		for u, added := range globalAdditions {
			if added == 0 {
				continue
			}
			curGlobal, err := v.List(ListFilter{Users: []string{u}, Scopes: []string{ScopeGlobal}, States: []string{StateActive}})
			if err != nil {
				return UpsertResult{}, err
			}
			if len(curGlobal)+added > MaxActiveGlobalCards {
				return UpsertResult{}, fmt.Errorf("user %q would have %d active global rules (max %d); mechanize or merge existing global rules first",
					u, len(curGlobal)+added, MaxActiveGlobalCards)
			}
		}
	}

	type pendingWrite struct {
		path        string
		body        []byte
		cleanupPath string
		cleanupBody []byte
		removeClean bool
	}
	var writes []pendingWrite
	changes := make([]CardChange, 0, len(normalized))

	for _, k := range order {
		targetPath, err := v.topicPath(k.user, k.scope, k.topic, opts.Stage)
		if err != nil {
			return UpsertResult{}, err
		}
		existing, err := readTopicFile(targetPath, k.user, k.scope, k.topic)
		if err != nil {
			return UpsertResult{}, err
		}
		livePath, err := v.topicPath(k.user, k.scope, k.topic, false)
		if err != nil {
			return UpsertResult{}, err
		}
		var liveCards []Card
		if opts.Stage {
			liveCards, err = readTopicFile(livePath, k.user, k.scope, k.topic)
			if err != nil {
				return UpsertResult{}, err
			}
		}

		cards := slices.Clone(existing)
		dirty := false
		var committedIDs []string

		for _, inc := range grouped[k] {
			if opts.Stage {
				if idx := findCard(liveCards, inc.ID); idx >= 0 && liveCards[idx].validateJudgment() == nil {
					inc.Evidence = unionEvidence(liveCards[idx].Evidence, inc.Evidence)
					inc.Counterexamples = unionEvidence(liveCards[idx].Counterexamples, inc.Counterexamples)
					inc.Watch = unionStrings(liveCards[idx].Watch, inc.Watch)
				}
			}
			var act string
			cards, act, err = mergeCardInto(cards, inc, nowStr)
			if err != nil {
				return UpsertResult{}, fmt.Errorf("%s/%s#%s: %w", k.scope, k.topic, inc.ID, err)
			}
			if act != "unchanged" {
				dirty = true
			}
			if !opts.Stage {
				committedIDs = append(committedIDs, inc.ID)
			}
			finalCard := cards[findCard(cards, inc.ID)]
			changes = append(changes, CardChange{
				User:   k.user,
				Scope:  k.scope,
				Topic:  k.topic,
				ID:     inc.ID,
				State:  finalCard.State,
				Action: act,
				Path:   targetPath,
				Staged: opts.Stage,
			})
		}

		var pw pendingWrite
		if dirty {
			pw.path = targetPath
			pw.body = renderTopicFile(k.user, k.scope, k.topic, cards)
		}
		if !opts.Stage && len(committedIDs) > 0 {
			stagedPath, err := v.topicPath(k.user, k.scope, k.topic, true)
			if err != nil {
				return UpsertResult{}, err
			}
			stagedCards, err := readTopicFile(stagedPath, k.user, k.scope, k.topic)
			if err != nil {
				return UpsertResult{}, err
			}
			if len(stagedCards) > 0 {
				kept := slices.DeleteFunc(stagedCards, func(c Card) bool {
					return slices.Contains(committedIDs, c.ID)
				})
				if len(kept) != len(stagedCards) {
					pw.cleanupPath = stagedPath
					if len(kept) == 0 {
						pw.removeClean = true
					} else {
						pw.cleanupBody = renderTopicFile(k.user, k.scope, k.topic, kept)
					}
				}
			}
		}
		if pw.path != "" || pw.cleanupPath != "" {
			writes = append(writes, pw)
		}
	}

	if !opts.DryRun {
		inited := map[string]bool{}
		for _, k := range order {
			if !inited[k.user] {
				if _, err := v.Init(k.user); err != nil {
					return UpsertResult{}, err
				}
				inited[k.user] = true
			}
		}
		for _, w := range writes {
			if w.path != "" {
				if err := writeAtomic(w.path, w.body); err != nil {
					return UpsertResult{}, err
				}
			}
			if w.cleanupPath != "" {
				if w.removeClean {
					if err := os.Remove(w.cleanupPath); err != nil && !os.IsNotExist(err) {
						return UpsertResult{}, err
					}
				} else if err := writeAtomic(w.cleanupPath, w.cleanupBody); err != nil {
					return UpsertResult{}, err
				}
			}
		}
	}
	return UpsertResult{DryRun: opts.DryRun, Changes: changes}, nil
}

type ListFilter struct {
	Users  []string
	Scopes []string
	Topics []string
	States []string
	Text   string
	Staged bool
}

func (v Vault) List(f ListFilter) ([]Card, error) {
	users, err := v.resolveUsers(f.Users)
	if err != nil {
		return nil, err
	}
	scopes := f.Scopes
	if len(scopes) == 0 {
		scopes = []string{ScopeGlobal, ScopeTrait, ScopeProject}
	} else {
		for _, sc := range scopes {
			if _, err := scopeDir(sc); err != nil {
				return nil, err
			}
		}
	}
	needle := strings.ToLower(strings.TrimSpace(f.Text))
	out := []Card{}
	for _, u := range users {
		for _, sc := range scopes {
			dirName, _ := scopeDir(sc)
			var dirPath string
			if f.Staged {
				dirPath, err = v.confine(u, ".staging", dirName)
			} else {
				dirPath, err = v.confine(u, dirName)
			}
			if err != nil {
				return nil, err
			}
			entries, err := os.ReadDir(dirPath)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
					names = append(names, e.Name())
				}
			}
			slices.Sort(names)
			for _, name := range names {
				topic := strings.TrimSuffix(name, ".md")
				if len(f.Topics) > 0 && !matchTopic(sc, topic, f.Topics) {
					continue
				}
				filePath := filepath.Join(dirPath, name)
				rel, err := filepath.Rel(v.root, filePath)
				if err != nil {
					return nil, err
				}
				if _, err := v.confine(rel); err != nil {
					return nil, err
				}
				cards, err := readTopicFile(filePath, u, sc, topic)
				if err != nil {
					return nil, err
				}
				for _, c := range cards {
					// Keep unclassified records on disk for manual review, never expose them as rules.
					if c.validateJudgment() != nil {
						continue
					}
					if len(f.States) > 0 && !slices.Contains(f.States, c.State) {
						continue
					}
					if needle != "" && !cardContains(c, needle) {
						continue
					}
					out = append(out, c)
				}
			}
		}
	}
	return out, nil
}

func matchTopic(scope, topic string, wanted []string) bool {
	for _, w := range wanted {
		if w == topic || (scope == ScopeProject && ProjectSlug(w) == topic) {
			return true
		}
	}
	return false
}

func cardContains(c Card, needle string) bool {
	for _, s := range []string{c.Topic, c.ID, c.Title, c.Rule, c.Rejected, c.Trigger, c.Verify, c.EnforcedBy} {
		if strings.Contains(strings.ToLower(s), needle) {
			return true
		}
	}
	return false
}

func (v Vault) resolveUsers(requested []string) ([]string, error) {
	if len(requested) > 0 {
		out := make([]string, 0, len(requested))
		for _, u := range requested {
			u = strings.TrimSpace(u)
			if !ValidSlug(u) {
				return nil, fmt.Errorf("invalid user handle %q", u)
			}
			if !slices.Contains(out, u) {
				out = append(out, u)
			}
		}
		return out, nil
	}
	entries, err := os.ReadDir(v.root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var users []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && ValidSlug(e.Name()) {
			users = append(users, e.Name())
		}
	}
	slices.Sort(users)
	return users, nil
}

type MountOptions struct {
	Users    []string
	Scopes   []string
	Traits   []string
	Project  string
	Role     string
	MaxCards int
}

type MountBundle struct {
	Users           []string `json:"users"`
	Role            string   `json:"role,omitempty"`
	ProjectTopic    string   `json:"project_topic,omitempty"`
	ActiveMatched   int      `json:"active_matched"`
	MechanizedCount int      `json:"mechanized_excluded"`
	Truncated       int      `json:"truncated,omitempty"`
	Cards           []Card   `json:"cards"`
}

// Mount returns ONLY StateActive cards (global -> traits -> project), excluding mechanized
// rules so codified invariants spend zero prompt tokens.
func (v Vault) Mount(opts MountOptions) (MountBundle, error) {
	if len(opts.Users) == 0 {
		return MountBundle{}, errors.New("supply at least one --user")
	}
	role := strings.TrimSpace(opts.Role)
	if !ValidRole(role) {
		return MountBundle{}, errors.New("role must be implementer or verifier")
	}
	if opts.MaxCards < 0 || opts.MaxCards > 200 {
		return MountBundle{}, errors.New("max-cards must be 0-200")
	}
	users, err := v.resolveUsers(opts.Users)
	if err != nil {
		return MountBundle{}, err
	}
	for _, sc := range opts.Scopes {
		if _, err := scopeDir(sc); err != nil {
			return MountBundle{}, err
		}
	}
	for _, tr := range opts.Traits {
		if !ValidSlug(tr) {
			return MountBundle{}, fmt.Errorf("invalid trait slug %q", tr)
		}
	}

	var active []Card
	mechanized := 0
	seenRef := map[[3]string]bool{}
	collect := func(sc string, topics []string) error {
		for _, u := range users {
			cards, err := v.List(ListFilter{Users: []string{u}, Scopes: []string{sc}, Topics: topics})
			if err != nil {
				return err
			}
			for _, c := range cards {
				key := [3]string{c.Scope, c.Topic, c.ID}
				switch c.State {
				case StateActive:
					if !seenRef[key] {
						seenRef[key] = true
						active = append(active, c)
					}
				case StateMechanized:
					if !seenRef[key] {
						seenRef[key] = true
						mechanized++
					}
				}
			}
		}
		return nil
	}
	wantScope := func(sc string) bool {
		return len(opts.Scopes) == 0 || slices.Contains(opts.Scopes, sc)
	}
	if wantScope(ScopeGlobal) {
		if err := collect(ScopeGlobal, nil); err != nil {
			return MountBundle{}, err
		}
	}
	if wantScope(ScopeTrait) {
		if err := collect(ScopeTrait, opts.Traits); err != nil {
			return MountBundle{}, err
		}
	}
	var projSlug string
	if wantScope(ScopeProject) && strings.TrimSpace(opts.Project) != "" {
		projSlug = ProjectSlug(opts.Project)
		if err := collect(ScopeProject, []string{projSlug}); err != nil {
			return MountBundle{}, err
		}
	}

	total := len(active)
	truncated := 0
	if opts.MaxCards > 0 && len(active) > opts.MaxCards {
		truncated = len(active) - opts.MaxCards
		active = active[:opts.MaxCards]
	}
	return MountBundle{
		Users:           users,
		Role:            role,
		ProjectTopic:    projSlug,
		ActiveMatched:   total,
		MechanizedCount: mechanized,
		Truncated:       truncated,
		Cards:           active,
	}, nil
}

type ReviewOptions struct {
	Accept    []string
	AcceptAll bool
	Drop      []string
	DryRun    bool
	Now       time.Time
}

type ReviewResult struct {
	DryRun   bool         `json:"dry_run,omitempty"`
	Staged   []Card       `json:"staged"`
	Accepted []CardChange `json:"accepted,omitempty"`
	Dropped  []string     `json:"dropped,omitempty"`
}

func (v Vault) Review(user string, opts ReviewOptions) (ReviewResult, error) {
	if !ValidSlug(user) {
		return ReviewResult{}, errors.New("supply a valid --user handle")
	}
	if opts.AcceptAll && (len(opts.Accept) > 0 || len(opts.Drop) > 0) {
		return ReviewResult{}, errors.New("use --accept-all alone or specify --accept / --drop targets")
	}
	for _, a := range opts.Accept {
		if slices.Contains(opts.Drop, a) {
			return ReviewResult{}, fmt.Errorf("target %q appears in both accept and drop", a)
		}
	}
	staged, err := v.List(ListFilter{Users: []string{user}, Staged: true})
	if err != nil {
		return ReviewResult{}, err
	}
	if !opts.AcceptAll && len(opts.Accept) == 0 && len(opts.Drop) == 0 {
		return ReviewResult{Staged: staged}, nil
	}

	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := now.UTC().Format(time.RFC3339)

	var toAccept, toDrop []Card
	matched := map[string]bool{}
	for _, c := range staged {
		ref := fmt.Sprintf("%s:%s#%s", c.Scope, c.Topic, c.ID)
		if opts.AcceptAll {
			c.State = StateActive
			c.AppliedAt = nowStr
			toAccept = append(toAccept, c)
			continue
		}
		if sel, ok := matchSelector(c, ref, opts.Accept); ok {
			matched[sel] = true
			c.State = StateActive
			c.AppliedAt = nowStr
			toAccept = append(toAccept, c)
			continue
		}
		if sel, ok := matchSelector(c, ref, opts.Drop); ok {
			matched[sel] = true
			toDrop = append(toDrop, c)
		}
	}
	for _, sel := range append(slices.Clone(opts.Accept), opts.Drop...) {
		if !matched[sel] {
			return ReviewResult{}, fmt.Errorf("staged candidate %q not found", sel)
		}
	}

	res := ReviewResult{DryRun: opts.DryRun, Staged: []Card{}}
	if len(toAccept) > 0 {
		up, err := v.Upsert(user, toAccept, UpsertOptions{Stage: false, DryRun: opts.DryRun, Now: now})
		if err != nil {
			return ReviewResult{}, err
		}
		res.Accepted = up.Changes
	}
	if len(toDrop) > 0 {
		for _, c := range toDrop {
			res.Dropped = append(res.Dropped, fmt.Sprintf("%s:%s#%s", c.Scope, c.Topic, c.ID))
		}
		if !opts.DryRun {
			if err := v.deleteStaged(user, toDrop); err != nil {
				return ReviewResult{}, err
			}
		}
	}
	if opts.DryRun {
		for _, c := range staged {
			if !containsRef(toAccept, c) && !containsRef(toDrop, c) {
				res.Staged = append(res.Staged, c)
			}
		}
	} else {
		res.Staged, err = v.List(ListFilter{Users: []string{user}, Staged: true})
		if err != nil {
			return ReviewResult{}, err
		}
	}
	return res, nil
}

func matchSelector(c Card, fullRef string, selectors []string) (string, bool) {
	for _, sel := range selectors {
		if sel == fullRef || sel == c.ID {
			return sel, true
		}
	}
	return "", false
}

func containsRef(list []Card, target Card) bool {
	return slices.ContainsFunc(list, func(c Card) bool {
		return c.Scope == target.Scope && c.Topic == target.Topic && c.ID == target.ID
	})
}

func (v Vault) deleteStaged(user string, targets []Card) error {
	type key struct{ scope, topic string }
	byFile := map[key][]string{}
	for _, c := range targets {
		k := key{c.Scope, c.Topic}
		byFile[k] = append(byFile[k], c.ID)
	}
	for k, ids := range byFile {
		p, err := v.topicPath(user, k.scope, k.topic, true)
		if err != nil {
			return err
		}
		cards, err := readTopicFile(p, user, k.scope, k.topic)
		if err != nil {
			return err
		}
		kept := slices.DeleteFunc(cards, func(c Card) bool {
			return slices.Contains(ids, c.ID)
		})
		if len(kept) == 0 {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return err
			}
		} else if err := writeAtomic(p, renderTopicFile(user, k.scope, k.topic, kept)); err != nil {
			return err
		}
	}
	return nil
}

func ParseCardRef(ref string) (scope, topic, id string, err error) {
	left, id, ok := strings.Cut(ref, "#")
	if !ok {
		return "", "", "", errors.New("expected <scope>:<topic>#<id>")
	}
	scope, topic, ok = strings.Cut(left, ":")
	if !ok {
		return "", "", "", errors.New("expected <scope>:<topic>#<id>")
	}
	if _, err := scopeDir(scope); err != nil {
		return "", "", "", err
	}
	if scope == ScopeProject && !ValidSlug(topic) && topic != "" {
		topic = ProjectSlug(topic)
	}
	if !ValidSlug(topic) || !ValidSlug(id) {
		return "", "", "", errors.New("invalid topic or id slug in reference")
	}
	return scope, topic, id, nil
}

func ParseDestination(dest, fallbackID string) (scope, topic, id string, err error) {
	left := dest
	id = fallbackID
	if before, after, ok := strings.Cut(dest, "#"); ok {
		left = before
		id = after
	}
	scope, topic, ok := strings.Cut(left, ":")
	if !ok {
		return "", "", "", errors.New("expected <scope>:<topic> or <scope>:<topic>#<id>")
	}
	if _, err := scopeDir(scope); err != nil {
		return "", "", "", err
	}
	if scope == ScopeProject && !ValidSlug(topic) && topic != "" {
		topic = ProjectSlug(topic)
	}
	if !ValidSlug(topic) || !ValidSlug(id) {
		return "", "", "", errors.New("invalid destination topic or id slug")
	}
	return scope, topic, id, nil
}

type CandidateOptions struct {
	Users []string
	Org   string
}

type PromotionCandidate struct {
	User             string   `json:"user,omitempty"`
	Ref              string   `json:"ref"`
	Title            string   `json:"title"`
	DistinctUsers    []string `json:"distinct_users,omitempty"`
	DistinctProjects []string `json:"distinct_projects"`
	DistinctSessions int      `json:"distinct_sessions"`
	SuggestedUser    string   `json:"suggested_user,omitempty"`
	SuggestedScope   string   `json:"suggested_scope"`
}

func (v Vault) PromotionCandidates(opts CandidateOptions) ([]PromotionCandidate, error) {
	if opts.Org != "" && !ValidSlug(opts.Org) {
		return nil, errors.New("invalid --org handle")
	}
	users, err := v.resolveUsers(opts.Users)
	if err != nil {
		return nil, err
	}
	out := []PromotionCandidate{}

	// 1. Within-user scope broadening (project -> trait -> global).
	for _, u := range users {
		if opts.Org != "" && u == opts.Org {
			continue
		}
		cards, err := v.List(ListFilter{Users: []string{u}, Scopes: []string{ScopeProject, ScopeTrait}, States: []string{StateActive}})
		if err != nil {
			return nil, err
		}
		for _, c := range cards {
			projects, sessCount := cardEvidenceBreadth([]Card{c})
			if c.Scope == ScopeProject && (len(projects) >= 2 || sessCount >= 3) {
				out = append(out, PromotionCandidate{
					User:             u,
					Ref:              fmt.Sprintf("%s:%s#%s", c.Scope, c.Topic, c.ID),
					Title:            c.Title,
					DistinctProjects: projects,
					DistinctSessions: sessCount,
					SuggestedUser:    u,
					SuggestedScope:   ScopeTrait,
				})
			} else if c.Scope == ScopeTrait && len(projects) >= 3 {
				out = append(out, PromotionCandidate{
					User:             u,
					Ref:              fmt.Sprintf("%s:%s#%s", c.Scope, c.Topic, c.ID),
					Title:            c.Title,
					DistinctProjects: projects,
					DistinctSessions: sessCount,
					SuggestedUser:    u,
					SuggestedScope:   ScopeGlobal,
				})
			}
		}
	}

	// 2. Cross-member promotion into shared org namespace (e.g., <member>/* -> gosuda/*).
	if opts.Org != "" {
		orgCards, err := v.List(ListFilter{Users: []string{opts.Org}})
		if err != nil {
			return nil, err
		}
		orgKnown := map[[3]string]bool{}
		for _, c := range orgCards {
			if c.State == StateActive || c.State == StateMechanized {
				orgKnown[[3]string{c.Scope, c.Topic, c.ID}] = true
			}
		}

		type groupKey struct{ scope, topic, id string }
		grouped := map[groupKey][]Card{}
		var keys []groupKey
		for _, u := range users {
			if u == opts.Org {
				continue
			}
			cards, err := v.List(ListFilter{Users: []string{u}, States: []string{StateActive}})
			if err != nil {
				return nil, err
			}
			for _, c := range cards {
				gk := groupKey{c.Scope, c.Topic, c.ID}
				if orgKnown[[3]string{c.Scope, c.Topic, c.ID}] {
					continue
				}
				if _, ok := grouped[gk]; !ok {
					keys = append(keys, gk)
				}
				grouped[gk] = append(grouped[gk], c)
			}
		}
		for _, gk := range keys {
			membersCards := grouped[gk]
			var distinctUsers []string
			for _, c := range membersCards {
				if !slices.Contains(distinctUsers, c.User) {
					distinctUsers = append(distinctUsers, c.User)
				}
			}
			slices.Sort(distinctUsers)
			projects, sessCount := cardEvidenceBreadth(membersCards)
			if len(distinctUsers) >= 2 || len(projects) >= 2 || sessCount >= 3 {
				first := membersCards[0]
				out = append(out, PromotionCandidate{
					User:             first.User,
					Ref:              fmt.Sprintf("%s:%s#%s", first.Scope, first.Topic, first.ID),
					Title:            first.Title,
					DistinctUsers:    distinctUsers,
					DistinctProjects: projects,
					DistinctSessions: sessCount,
					SuggestedUser:    opts.Org,
					SuggestedScope:   first.Scope,
				})
			}
		}
	}

	return out, nil
}

func cardEvidenceBreadth(cards []Card) (projects []string, sessions int) {
	sessSet := map[[3]string]bool{}
	for _, c := range cards {
		for _, ev := range c.Evidence {
			cp := CanonicalProject(ev.Project)
			if cp != "" && !slices.Contains(projects, cp) {
				projects = append(projects, cp)
			}
			sessSet[[3]string{cp, ev.Source, ev.Session}] = true
		}
	}
	slices.Sort(projects)
	return projects, len(sessSet)
}

type PromoteOptions struct {
	FromUser string
	ToUser   string
	FromRef  string
	ToDest   string
	DryRun   bool
	Now      time.Time
}

type PromoteResult struct {
	DryRun     bool   `json:"dry_run,omitempty"`
	FromUser   string `json:"from_user"`
	ToUser     string `json:"to_user"`
	From       string `json:"from"`
	To         string `json:"to"`
	Action     string `json:"action"`
	SourcePath string `json:"source_path"`
	TargetPath string `json:"target_path"`
}

func (v Vault) Promote(opts PromoteOptions) (PromoteResult, error) {
	fromUser := strings.TrimSpace(opts.FromUser)
	if !ValidSlug(fromUser) {
		return PromoteResult{}, errors.New("supply a valid --user / --from-user handle")
	}
	toUser := strings.TrimSpace(opts.ToUser)
	if toUser == "" {
		toUser = fromUser
	}
	if !ValidSlug(toUser) {
		return PromoteResult{}, errors.New("supply a valid --to-user handle")
	}
	fromScope, fromTopic, fromID, err := ParseCardRef(opts.FromRef)
	if err != nil {
		return PromoteResult{}, fmt.Errorf("--from: %w", err)
	}
	toDest := strings.TrimSpace(opts.ToDest)
	if toDest == "" && fromUser != toUser {
		toDest = fmt.Sprintf("%s:%s#%s", fromScope, fromTopic, fromID)
	}
	toScope, toTopic, toID, err := ParseDestination(toDest, fromID)
	if err != nil {
		return PromoteResult{}, fmt.Errorf("--to: %w", err)
	}
	if scopeOrder(toScope) > scopeOrder(fromScope) {
		return PromoteResult{}, fmt.Errorf("cannot demote %s to narrower scope %s", fromScope, toScope)
	}
	if fromUser == toUser && fromScope == toScope && fromTopic == toTopic && fromID == toID {
		return PromoteResult{}, errors.New("source and destination are identical")
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	srcPath, err := v.topicPath(fromUser, fromScope, fromTopic, false)
	if err != nil {
		return PromoteResult{}, err
	}
	srcCards, err := readTopicFile(srcPath, fromUser, fromScope, fromTopic)
	if err != nil {
		return PromoteResult{}, err
	}
	idx := findCard(srcCards, fromID)
	if idx < 0 {
		return PromoteResult{}, fmt.Errorf("card %s/%s:%s#%s not found", fromUser, fromScope, fromTopic, fromID)
	}
	moving := srcCards[idx]
	if err := moving.validateJudgment(); err != nil {
		return PromoteResult{}, err
	}
	moving.User = toUser
	moving.Scope = toScope
	moving.Topic = toTopic
	moving.ID = toID

	dstPath, err := v.topicPath(toUser, toScope, toTopic, false)
	if err != nil {
		return PromoteResult{}, err
	}

	var dstCards []Card
	sameFile := srcPath == dstPath
	if sameFile {
		dstCards = slices.Delete(slices.Clone(srcCards), idx, idx+1)
	} else {
		dstCards, err = readTopicFile(dstPath, toUser, toScope, toTopic)
		if err != nil {
			return PromoteResult{}, err
		}
	}

	if toScope == ScopeGlobal && moving.State == StateActive && findCard(dstCards, toID) < 0 && (fromUser != toUser || fromScope != ScopeGlobal) {
		curGlobal, err := v.List(ListFilter{Users: []string{toUser}, Scopes: []string{ScopeGlobal}, States: []string{StateActive}})
		if err != nil {
			return PromoteResult{}, err
		}
		if len(curGlobal)+1 > MaxActiveGlobalCards {
			return PromoteResult{}, fmt.Errorf("user %q already has %d active global rules (max %d); mechanize or merge one first",
				toUser, len(curGlobal), MaxActiveGlobalCards)
		}
	}

	dstCards, act, err := mergeCardInto(dstCards, moving, now.UTC().Format(time.RFC3339))
	if err != nil {
		return PromoteResult{}, err
	}
	if !opts.DryRun {
		if fromUser != toUser {
			if _, err := v.Init(toUser); err != nil {
				return PromoteResult{}, err
			}
		}
		if err := writeAtomic(dstPath, renderTopicFile(toUser, toScope, toTopic, dstCards)); err != nil {
			return PromoteResult{}, err
		}
		if !sameFile {
			rem := slices.Delete(srcCards, idx, idx+1)
			if len(rem) == 0 {
				if err := os.Remove(srcPath); err != nil && !os.IsNotExist(err) {
					return PromoteResult{}, err
				}
			} else if err := writeAtomic(srcPath, renderTopicFile(fromUser, fromScope, fromTopic, rem)); err != nil {
				return PromoteResult{}, err
			}
		}
	}
	return PromoteResult{
		DryRun:     opts.DryRun,
		FromUser:   fromUser,
		ToUser:     toUser,
		From:       fmt.Sprintf("%s:%s#%s", fromScope, fromTopic, fromID),
		To:         fmt.Sprintf("%s:%s#%s", toScope, toTopic, toID),
		Action:     act,
		SourcePath: srcPath,
		TargetPath: dstPath,
	}, nil
}

type MechanizeResult struct {
	DryRun     bool   `json:"dry_run,omitempty"`
	Ref        string `json:"ref"`
	State      string `json:"state"`
	EnforcedBy string `json:"enforced_by"`
	Path       string `json:"path"`
}

// Mechanize graduates an active prose rule into code/lint enforcement, retiring it from prompt sync/mount.
func (v Vault) Mechanize(user, ref, enforcedBy string, dryRun bool) (MechanizeResult, error) {
	if !ValidSlug(user) {
		return MechanizeResult{}, errors.New("supply a valid --user handle")
	}
	cleanBy, err := cleanLine(enforcedBy, 512, "enforced_by")
	if err != nil {
		return MechanizeResult{}, errors.New("supply --by <test, lint, or check path>")
	}
	scope, topic, id, err := ParseCardRef(ref)
	if err != nil {
		return MechanizeResult{}, err
	}
	p, err := v.topicPath(user, scope, topic, false)
	if err != nil {
		return MechanizeResult{}, err
	}
	cards, err := readTopicFile(p, user, scope, topic)
	if err != nil {
		return MechanizeResult{}, err
	}
	idx := findCard(cards, id)
	if idx < 0 {
		return MechanizeResult{}, fmt.Errorf("card %s:%s#%s not found", scope, topic, id)
	}
	if err := cards[idx].validateJudgment(); err != nil {
		return MechanizeResult{}, err
	}
	cards[idx].State = StateMechanized
	cards[idx].EnforcedBy = cleanBy
	if !dryRun {
		if err := writeAtomic(p, renderTopicFile(user, scope, topic, cards)); err != nil {
			return MechanizeResult{}, err
		}
	}
	return MechanizeResult{
		DryRun:     dryRun,
		Ref:        fmt.Sprintf("%s:%s#%s", scope, topic, id),
		State:      StateMechanized,
		EnforcedBy: cleanBy,
		Path:       p,
	}, nil
}

const syncHeaderPrefix = "<!-- retrospect-insight-sha256: "

type SyncOptions struct {
	Users   []string
	Scopes  []string
	Targets []string
	Traits  []string
	Project string
	Role    string
	Force   bool
	DryRun  bool
}

type SyncTargetResult struct {
	Path   string `json:"path"`
	Action string `json:"action"` // written, unchanged, removed
	Rules  int    `json:"active_rules"`
}

type SyncResult struct {
	DryRun             bool               `json:"dry_run,omitempty"`
	ActiveRules        int                `json:"active_rules"`
	MechanizedExcluded int                `json:"mechanized_excluded"`
	Targets            []SyncTargetResult `json:"targets"`
}

// Sync compiles active rules into host instruction files (e.g., ~/.gemini/config/rules/gosunuts-global.md),
// refusing to overwrite unmanaged local edits unless Force is set.
func (v Vault) Sync(opts SyncOptions) (SyncResult, error) {
	if len(opts.Targets) == 0 {
		return SyncResult{}, errors.New("supply at least one --target FILE")
	}
	bundle, err := v.Mount(MountOptions{
		Users:   opts.Users,
		Scopes:  opts.Scopes,
		Traits:  opts.Traits,
		Project: opts.Project,
		Role:    opts.Role,
	})
	if err != nil {
		return SyncResult{}, err
	}
	payload := renderSyncedRuleFile(bundle.Markdown())

	res := SyncResult{
		DryRun:             opts.DryRun,
		ActiveRules:        len(bundle.Cards),
		MechanizedExcluded: bundle.MechanizedCount,
		Targets:            make([]SyncTargetResult, 0, len(opts.Targets)),
	}

	for _, rawTarget := range opts.Targets {
		abs, err := filepath.Abs(rawTarget)
		if err != nil {
			return SyncResult{}, err
		}
		existing, err := os.ReadFile(abs)
		exists := err == nil
		if err != nil && !os.IsNotExist(err) {
			return SyncResult{}, err
		}
		if exists && !opts.Force && !verifySyncedDigest(existing) {
			return SyncResult{}, fmt.Errorf("target %s has unmanaged local edits; inspect or pass --force to overwrite", abs)
		}

		if len(bundle.Cards) == 0 {
			act := "unchanged"
			if exists {
				act = "removed"
				if !opts.DryRun {
					if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
						return SyncResult{}, err
					}
				}
			}
			res.Targets = append(res.Targets, SyncTargetResult{Path: abs, Action: act, Rules: 0})
			continue
		}

		if exists && string(existing) == string(payload) {
			res.Targets = append(res.Targets, SyncTargetResult{Path: abs, Action: "unchanged", Rules: len(bundle.Cards)})
			continue
		}
		if !opts.DryRun {
			if err := writeAtomic(abs, payload); err != nil {
				return SyncResult{}, err
			}
		}
		res.Targets = append(res.Targets, SyncTargetResult{Path: abs, Action: "written", Rules: len(bundle.Cards)})
	}
	return res, nil
}

func renderSyncedRuleFile(markdownBody string) []byte {
	norm := strings.ReplaceAll(markdownBody, "\r\n", "\n")
	sum := sha256.Sum256([]byte(norm))
	header := fmt.Sprintf("%s%s -->\n<!-- Generated by AgentRetrospect; edit cards in the vault and re-run 'retrospect insight sync'. -->\n\n",
		syncHeaderPrefix, hex.EncodeToString(sum[:]))
	return []byte(header + norm)
}

func verifySyncedDigest(raw []byte) bool {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if !strings.HasPrefix(text, syncHeaderPrefix) {
		return false
	}
	end := strings.Index(text, " -->\n")
	if end < 0 {
		return false
	}
	recorded := text[len(syncHeaderPrefix):end]
	rest := text[end+len(" -->\n"):]
	if strings.HasPrefix(rest, "<!--") {
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = strings.TrimPrefix(rest[nl+1:], "\n")
		}
	}
	sum := sha256.Sum256([]byte(rest))
	return recorded == hex.EncodeToString(sum[:])
}
