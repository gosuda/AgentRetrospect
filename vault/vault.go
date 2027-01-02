// Package vault manages an owner-scoped Git directory of structured JSON
// engineering rules (1 file per rule) and privacy-safe aggregate snapshots,
// rendering Markdown views one-way for coding-agent hosts.
package vault

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
)

type Vault struct {
	root string
}

// Open validates a vault root directory ensuring it never overlaps local event storage.
func Open(dir, localProjectsDir string) (Vault, error) {
	if strings.TrimSpace(dir) == "" {
		return Vault{}, errors.New("supply a vault --dir PATH")
	}
	canon, err := core.CanonicalPath(dir)
	if err != nil {
		return Vault{}, err
	}
	if strings.TrimSpace(localProjectsDir) != "" {
		pCanon, err := core.CanonicalPath(localProjectsDir)
		if err != nil {
			return Vault{}, err
		}
		if core.SameOrWithinPath(canon, pCanon) || core.SameOrWithinPath(pCanon, canon) {
			return Vault{}, errors.New("vault directory must not overlap local event storage")
		}
	}
	return Vault{root: canon}, nil
}

func (v Vault) Root() string { return v.root }

func (v Vault) storageKey() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(core.PathKey(v.root))))
}

// Keep the stable lock inode outside the checkout, even for a vault nested in a monorepo.
func (v Vault) withWriteLock(dryRun bool, fn func() error) error {
	if dryRun {
		return fn()
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	return core.WithFileLock(filepath.Join(cache, "agent-retrospect", v.storageKey()+".lock"), 5*time.Second, fn)
}

func scopeFolder(scope string) (string, error) {
	switch scope {
	case core.ScopeGlobal:
		return "global", nil
	case core.ScopeTrait:
		return "traits", nil
	case core.ScopeProject:
		return "projects", nil
	default:
		return "", errors.New("scope must be global, trait, or project")
	}
}

func (v Vault) rulePath(owner, scope, topic, id string) (string, error) {
	if !core.ValidSlug(owner) || !core.ValidSlug(topic) || !core.ValidSlug(id) {
		return "", errors.New("invalid owner, topic, or rule id slug")
	}
	dir, err := scopeFolder(scope)
	if err != nil {
		return "", err
	}
	return core.ConfinePath(v.root, owner, dir, topic, id+".json")
}

func (v Vault) topicDir(owner, scope, topic string) (string, error) {
	if !core.ValidSlug(owner) || !core.ValidSlug(topic) {
		return "", errors.New("invalid owner or topic slug")
	}
	dir, err := scopeFolder(scope)
	if err != nil {
		return "", err
	}
	return core.ConfinePath(v.root, owner, dir, topic)
}

func readRuleFile(path, owner, scope, topic, id string) (core.Rule, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return core.Rule{}, err
	}
	return decodeRule(raw, path, owner, scope, topic, id)
}

func decodeRule(raw []byte, path, owner, scope, topic, id string) (core.Rule, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var r core.Rule
	if err := dec.Decode(&r); err != nil {
		return core.Rule{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return core.Rule{}, fmt.Errorf("trailing data in %s", path)
	}
	if r.Owner != owner || r.Scope != scope || r.Topic != topic || r.ID != id {
		return core.Rule{}, fmt.Errorf("rule identity (%s/%s:%s#%s) does not match path %s", r.Owner, r.Scope, r.Topic, r.ID, path)
	}
	if r.State != core.StateActive && r.State != core.StateMechanized {
		return core.Rule{}, fmt.Errorf("vault file %s must have active or mechanized state", path)
	}
	norm, err := r.Normalize(owner, r.State, time.Time{})
	if err != nil {
		return core.Rule{}, fmt.Errorf("%s: %w", path, err)
	}
	return norm, nil
}

func encodeRule(r core.Rule) ([]byte, error) {
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

type RuleChange struct {
	Owner  string `json:"owner"`
	Ref    string `json:"ref"`
	State  string `json:"state"`
	Action string `json:"action"` // added, updated, merged_citations, unchanged
	Path   string `json:"path"`
}

type UpsertOptions struct {
	DryRun         bool
	Now            time.Time
	globalReleased map[string]int
}

func mergeRules(cur, inc core.Rule, nowRFC3339 string) (core.Rule, string, error) {
	if err := inc.InheritReferences(cur); err != nil {
		return core.Rule{}, "", err
	}
	normSame := cur.Title == inc.Title &&
		cur.Impact == inc.Impact &&
		cur.ProjectID == inc.ProjectID &&
		cur.Rule == inc.Rule &&
		cur.Rejected == inc.Rejected &&
		cur.Trigger == inc.Trigger &&
		cur.Verify == inc.Verify &&
		cur.State == inc.State &&
		cur.EnforcedBy == inc.EnforcedBy
	citSame := slices.Equal(cur.Citations, inc.Citations) && slices.Equal(cur.Counterexamples, inc.Counterexamples) && slices.Equal(cur.Watch, inc.Watch)
	if normSame && citSame {
		return cur, "unchanged", nil
	}
	if normSame {
		inc.AppliedAt = cur.AppliedAt
		return inc, "merged_citations", nil
	}
	if inc.AppliedAt == cur.AppliedAt {
		inc.AppliedAt = nowRFC3339
	}
	return inc, "updated", nil
}

// Lookup reads one active or mechanized rule by exact (owner, scope, topic, id)
// if it exists in the vault.
func (v Vault) Lookup(owner, scope, topic, id string) (core.Rule, bool, error) {
	p, err := v.rulePath(owner, scope, topic, id)
	if err != nil {
		return core.Rule{}, false, err
	}
	r, err := readRuleFile(p, owner, scope, topic, id)
	if errors.Is(err, os.ErrNotExist) {
		return core.Rule{}, false, nil
	}
	if err != nil {
		return core.Rule{}, false, err
	}
	return r, true, nil
}

// Upsert writes or merges active/mechanized rules into the Git vault as 1-file-per-rule JSON.
func (v Vault) Upsert(defaultOwner string, input []core.Rule, opts UpsertOptions) ([]RuleChange, error) {
	var changes []RuleChange
	err := v.withWriteLock(opts.DryRun, func() error {
		var err error
		changes, err = v.upsert(defaultOwner, input, opts)
		return err
	})
	return changes, err
}

// The caller holds the vault write lock unless this is a read-only preview.
func (v Vault) upsert(defaultOwner string, input []core.Rule, opts UpsertOptions) ([]RuleChange, error) {
	if len(input) == 0 || len(input) > 100 {
		return nil, errors.New("supply 1-100 rules")
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := now.UTC().Format(time.RFC3339)

	type writePlan struct {
		path string
		rule core.Rule
		act  string
	}
	var plans []writePlan
	planIndex := map[string]int{}
	topicCounts := map[[3]string]int{}
	globalAdded := map[string]int{}

	for i, raw := range input {
		targetState := raw.State
		if targetState == "" || targetState == core.StateCandidate {
			targetState = core.StateActive
		}
		norm, err := raw.Normalize(defaultOwner, targetState, now)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		p, err := v.rulePath(norm.Owner, norm.Scope, norm.Topic, norm.ID)
		if err != nil {
			return nil, err
		}
		tk := [3]string{norm.Owner, norm.Scope, norm.Topic}
		if _, loaded := topicCounts[tk]; !loaded {
			existingTopic, err := v.List(ListFilter{Owners: []string{norm.Owner}, Scopes: []string{norm.Scope}, Topics: []string{norm.Topic}})
			if err != nil {
				return nil, err
			}
			topicCounts[tk] = len(existingTopic)
		}

		var cur core.Rule
		var readErr error
		prevIdx, seenInBatch := planIndex[p]
		if seenInBatch {
			cur = plans[prevIdx].rule
		} else {
			cur, readErr = readRuleFile(p, norm.Owner, norm.Scope, norm.Topic, norm.ID)
		}
		switch {
		case !seenInBatch && errors.Is(readErr, os.ErrNotExist):
			if topicCounts[tk] >= core.MaxRulesPerTopic {
				return nil, fmt.Errorf("%s:%s already has %d rules (max %d)", norm.Scope, norm.Topic, topicCounts[tk], core.MaxRulesPerTopic)
			}
			topicCounts[tk]++
			if norm.Scope == core.ScopeGlobal && norm.State == core.StateActive {
				globalAdded[norm.Owner]++
			}
			planIndex[p] = len(plans)
			plans = append(plans, writePlan{path: p, rule: norm, act: "added"})
		case readErr != nil:
			return nil, readErr
		default:
			merged, act, err := mergeRules(cur, norm, nowStr)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", norm.Ref(), err)
			}
			if norm.Scope == core.ScopeGlobal {
				if cur.State != core.StateActive && merged.State == core.StateActive {
					globalAdded[norm.Owner]++
				} else if cur.State == core.StateActive && merged.State != core.StateActive {
					globalAdded[norm.Owner]--
				}
			}
			if seenInBatch {
				if plans[prevIdx].act == "added" {
					act = "added"
				} else if act == "unchanged" {
					act = plans[prevIdx].act
				}
				plans[prevIdx] = writePlan{path: p, rule: merged, act: act}
			} else {
				planIndex[p] = len(plans)
				plans = append(plans, writePlan{path: p, rule: merged, act: act})
			}
		}
	}

	for owner, delta := range globalAdded {
		effective := delta - opts.globalReleased[owner]
		if effective <= 0 {
			continue
		}
		activeGlobal, err := v.List(ListFilter{Owners: []string{owner}, Scopes: []string{core.ScopeGlobal}, States: []string{core.StateActive}})
		if err != nil {
			return nil, err
		}
		if len(activeGlobal)+effective > core.MaxActiveGlobalRules {
			return nil, fmt.Errorf("owner %q would have %d active global rules (max %d); mechanize or merge existing global rules first",
				owner, len(activeGlobal)+effective, core.MaxActiveGlobalRules)
		}
	}

	changes := make([]RuleChange, 0, len(plans))
	for _, pl := range plans {
		if !opts.DryRun && pl.act != "unchanged" {
			data, err := encodeRule(pl.rule)
			if err != nil {
				return nil, err
			}
			if err := core.WriteAtomic(pl.path, data, 0644); err != nil {
				return nil, err
			}
		}
		changes = append(changes, RuleChange{
			Owner:  pl.rule.Owner,
			Ref:    pl.rule.Ref(),
			State:  pl.rule.State,
			Action: pl.act,
			Path:   pl.path,
		})
	}
	return changes, nil
}

type ListFilter struct {
	Owners    []string
	Scopes    []string
	Topics    []string
	States    []string
	ProjectID string
	Query     string
}

func (v Vault) resolveOwners(requested []string) ([]string, error) {
	if len(requested) > 0 && !(len(requested) == 1 && requested[0] == "*") {
		var out []string
		for _, u := range requested {
			u = strings.TrimSpace(u)
			if !core.ValidSlug(u) {
				return nil, fmt.Errorf("invalid owner slug %q", u)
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
	var owners []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && core.ValidSlug(e.Name()) {
			owners = append(owners, e.Name())
		}
	}
	slices.Sort(owners)
	return owners, nil
}

func (v Vault) List(f ListFilter) ([]core.Rule, error) {
	owners, err := v.resolveOwners(f.Owners)
	if err != nil {
		return nil, err
	}
	scopes := f.Scopes
	if len(scopes) == 0 {
		scopes = []string{core.ScopeGlobal, core.ScopeTrait, core.ScopeProject}
	}
	needle := strings.ToLower(strings.TrimSpace(f.Query))
	canonProj := core.CanonicalProjectID(f.ProjectID)
	projSlug := ""
	if canonProj != "" {
		projSlug = core.ProjectSlug(canonProj)
	}

	out := []core.Rule{}
	for _, owner := range owners {
		for _, sc := range scopes {
			folder, err := scopeFolder(sc)
			if err != nil {
				return nil, err
			}
			scDir, err := core.ConfinePath(v.root, owner, folder)
			if err != nil {
				return nil, err
			}
			topicEntries, err := os.ReadDir(scDir)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			var topics []string
			for _, te := range topicEntries {
				if te.IsDir() && core.ValidSlug(te.Name()) {
					topics = append(topics, te.Name())
				}
			}
			slices.Sort(topics)
			for _, topic := range topics {
				if len(f.Topics) > 0 && !matchTopicFilter(sc, topic, f.Topics) {
					continue
				}
				tDir, err := core.ConfinePath(v.root, owner, folder, topic)
				if err != nil {
					return nil, err
				}
				files, err := os.ReadDir(tDir)
				if err != nil {
					return nil, err
				}
				var ids []string
				for _, fe := range files {
					if !fe.IsDir() && strings.HasSuffix(fe.Name(), ".json") {
						id := strings.TrimSuffix(fe.Name(), ".json")
						if core.ValidSlug(id) {
							ids = append(ids, id)
						}
					}
				}
				slices.Sort(ids)
				for _, id := range ids {
					p, err := core.ConfinePath(v.root, owner, folder, topic, id+".json")
					if err != nil {
						return nil, err
					}
					r, err := readRuleFile(p, owner, sc, topic, id)
					if err != nil {
						return nil, err
					}
					if len(f.States) > 0 && !slices.Contains(f.States, r.State) {
						continue
					}
					if sc == core.ScopeProject && canonProj != "" {
						if r.ProjectID != "" && r.ProjectID != canonProj {
							continue
						}
						if r.ProjectID == "" && r.Topic != projSlug {
							continue
						}
					}
					if needle != "" && !ruleMatchesText(r, needle) {
						continue
					}
					out = append(out, r)
				}
			}
		}
	}
	return out, nil
}

func matchTopicFilter(scope, topic string, wanted []string) bool {
	for _, w := range wanted {
		if w == topic || (scope == core.ScopeProject && core.ProjectSlug(w) == topic) {
			return true
		}
	}
	return false
}

func ruleMatchesText(r core.Rule, needle string) bool {
	for _, s := range []string{r.Topic, r.ProjectID, r.ID, r.Title, r.Rule, r.Rejected, r.Trigger, r.Verify, r.EnforcedBy} {
		if strings.Contains(strings.ToLower(s), needle) {
			return true
		}
	}
	return false
}

type MountOptions struct {
	Owners   []string
	Scopes   []string
	Traits   []string
	Project  string
	Role     string
	MaxRules int
}

type MountBundle struct {
	Owners          []string    `json:"owners"`
	Role            string      `json:"role,omitempty"`
	Project         string      `json:"project_id,omitempty"`
	ActiveMatched   int         `json:"active_matched"`
	MechanizedCount int         `json:"mechanized_excluded"`
	Truncated       int         `json:"truncated,omitempty"`
	Rules           []core.Rule `json:"rules"`
}

func (b MountBundle) Revisions() []string {
	revs := make([]string, 0, len(b.Rules))
	for _, r := range b.Rules {
		revs = append(revs, r.Revision())
	}
	return revs
}

// Mount collects active (non-mechanized) rules ordered global -> traits -> project.
func (v Vault) Mount(opts MountOptions) (MountBundle, error) {
	if len(opts.Owners) == 0 {
		return MountBundle{}, errors.New("supply at least one owner")
	}
	role := strings.TrimSpace(opts.Role)
	if !core.ValidRole(role) {
		return MountBundle{}, errors.New("role must be implementer or verifier")
	}
	if opts.MaxRules < 0 || opts.MaxRules > 200 {
		return MountBundle{}, errors.New("max-rules must be 0-200")
	}
	owners, err := v.resolveOwners(opts.Owners)
	if err != nil {
		return MountBundle{}, err
	}
	for _, tr := range opts.Traits {
		if !core.ValidSlug(tr) {
			return MountBundle{}, fmt.Errorf("invalid trait slug %q", tr)
		}
	}

	var active []core.Rule
	mechanized := 0
	seen := map[[3]string]bool{}
	collect := func(sc string, topics []string, proj string) error {
		for _, u := range owners {
			rules, err := v.List(ListFilter{Owners: []string{u}, Scopes: []string{sc}, Topics: topics, ProjectID: proj})
			if err != nil {
				return err
			}
			for _, r := range rules {
				k := [3]string{r.Scope, r.Topic, r.ID}
				if seen[k] {
					continue
				}
				seen[k] = true
				switch r.State {
				case core.StateActive:
					active = append(active, r)
				case core.StateMechanized:
					mechanized++
				}
			}
		}
		return nil
	}

	wantScope := func(sc string) bool {
		return len(opts.Scopes) == 0 || slices.Contains(opts.Scopes, sc)
	}
	if wantScope(core.ScopeGlobal) {
		if err := collect(core.ScopeGlobal, nil, ""); err != nil {
			return MountBundle{}, err
		}
	}
	if wantScope(core.ScopeTrait) {
		if err := collect(core.ScopeTrait, opts.Traits, ""); err != nil {
			return MountBundle{}, err
		}
	}
	canonProj := core.CanonicalProjectID(opts.Project)
	if wantScope(core.ScopeProject) && canonProj != "" {
		if err := collect(core.ScopeProject, []string{core.ProjectSlug(canonProj)}, canonProj); err != nil {
			return MountBundle{}, err
		}
	}

	truncated := 0
	if opts.MaxRules > 0 && len(active) > opts.MaxRules {
		truncated = len(active) - opts.MaxRules
		active = active[:opts.MaxRules]
	}
	return MountBundle{
		Owners:          owners,
		Role:            role,
		Project:         canonProj,
		ActiveMatched:   len(active),
		MechanizedCount: mechanized,
		Truncated:       truncated,
		Rules:           active,
	}, nil
}

type PromotionCandidate struct {
	Owner            string   `json:"owner"`
	Ref              string   `json:"ref"`
	Title            string   `json:"title"`
	DistinctOwners   []string `json:"distinct_owners,omitempty"`
	DistinctProjects []string `json:"distinct_projects"`
	DistinctSessions int      `json:"distinct_sessions"`
	SuggestedOwner   string   `json:"suggested_owner"`
	SuggestedScope   string   `json:"suggested_scope"`
}

func citationBreadth(rules []core.Rule) (projects []string, sessions int) {
	sessSet := map[[3]string]bool{}
	for _, r := range rules {
		for _, c := range r.Citations {
			cp := core.CanonicalProjectID(c.Project)
			if cp != "" && !slices.Contains(projects, cp) {
				projects = append(projects, cp)
			}
			sessSet[[3]string{cp, c.Source, c.Session}] = true
		}
	}
	slices.Sort(projects)
	return projects, len(sessSet)
}

func (v Vault) PromotionCandidates(requestedOwners []string, org string) ([]PromotionCandidate, error) {
	if org != "" && !core.ValidSlug(org) {
		return nil, errors.New("invalid --org slug")
	}
	owners, err := v.resolveOwners(requestedOwners)
	if err != nil {
		return nil, err
	}
	out := []PromotionCandidate{}
	for _, u := range owners {
		if org != "" && u == org {
			continue
		}
		rules, err := v.List(ListFilter{Owners: []string{u}, Scopes: []string{core.ScopeProject, core.ScopeTrait}, States: []string{core.StateActive}})
		if err != nil {
			return nil, err
		}
		for _, r := range rules {
			projs, sess := citationBreadth([]core.Rule{r})
			if r.Scope == core.ScopeProject && (len(projs) >= 2 || sess >= 3) {
				out = append(out, PromotionCandidate{
					Owner: u, Ref: r.Ref(), Title: r.Title,
					DistinctProjects: projs, DistinctSessions: sess,
					SuggestedOwner: u, SuggestedScope: core.ScopeTrait,
				})
			} else if r.Scope == core.ScopeTrait && len(projs) >= 3 {
				out = append(out, PromotionCandidate{
					Owner: u, Ref: r.Ref(), Title: r.Title,
					DistinctProjects: projs, DistinctSessions: sess,
					SuggestedOwner: u, SuggestedScope: core.ScopeGlobal,
				})
			}
		}
	}

	if org != "" {
		orgRules, err := v.List(ListFilter{Owners: []string{org}})
		if err != nil {
			return nil, err
		}
		orgKnown := map[[3]string]bool{}
		for _, r := range orgRules {
			orgKnown[[3]string{r.Scope, r.Topic, r.ID}] = true
		}
		grouped := map[[3]string][]core.Rule{}
		var keys [][3]string
		for _, u := range owners {
			if u == org {
				continue
			}
			rules, err := v.List(ListFilter{Owners: []string{u}, States: []string{core.StateActive}})
			if err != nil {
				return nil, err
			}
			for _, r := range rules {
				k := [3]string{r.Scope, r.Topic, r.ID}
				if orgKnown[k] {
					continue
				}
				if _, ok := grouped[k]; !ok {
					keys = append(keys, k)
				}
				grouped[k] = append(grouped[k], r)
			}
		}
		for _, k := range keys {
			group := grouped[k]
			var distinctOwners []string
			for _, r := range group {
				if !slices.Contains(distinctOwners, r.Owner) {
					distinctOwners = append(distinctOwners, r.Owner)
				}
			}
			slices.Sort(distinctOwners)
			projs, sess := citationBreadth(group)
			if len(distinctOwners) >= 2 || len(projs) >= 2 || sess >= 3 {
				first := group[0]
				out = append(out, PromotionCandidate{
					Owner: first.Owner, Ref: first.Ref(), Title: first.Title,
					DistinctOwners: distinctOwners, DistinctProjects: projs, DistinctSessions: sess,
					SuggestedOwner: org, SuggestedScope: first.Scope,
				})
			}
		}
	}
	return out, nil
}

type PromoteOptions struct {
	FromOwner string
	ToOwner   string
	FromRef   string
	ToDest    string // "<scope>:<topic>[#<id>]"
	DryRun    bool
	Now       time.Time
}

type PromoteResult struct {
	DryRun     bool   `json:"dry_run,omitempty"`
	FromOwner  string `json:"from_owner"`
	ToOwner    string `json:"to_owner"`
	From       string `json:"from"`
	To         string `json:"to"`
	Action     string `json:"action"`
	SourcePath string `json:"source_path"`
	TargetPath string `json:"target_path"`
}

func parseDestination(dest, fallbackID string) (scope, topic, id string, err error) {
	left := strings.TrimSpace(dest)
	id = fallbackID
	if before, after, ok := strings.Cut(left, "#"); ok {
		left, id = before, after
	}
	scope, topic, ok := strings.Cut(left, ":")
	if !ok || !core.ValidScope(scope) {
		return "", "", "", errors.New("expected <scope>:<topic> or <scope>:<topic>#<id>")
	}
	if scope == core.ScopeProject && !core.ValidSlug(topic) && topic != "" {
		topic = core.ProjectSlug(topic)
	}
	if !core.ValidSlug(topic) || !core.ValidSlug(id) {
		return "", "", "", errors.New("invalid destination topic or id slug")
	}
	return scope, topic, id, nil
}

func (v Vault) Promote(opts PromoteOptions) (PromoteResult, error) {
	var result PromoteResult
	err := v.withWriteLock(opts.DryRun, func() error {
		var err error
		result, err = v.promote(opts)
		return err
	})
	return result, err
}

func (v Vault) promote(opts PromoteOptions) (PromoteResult, error) {
	fromOwner := strings.TrimSpace(opts.FromOwner)
	toOwner := strings.TrimSpace(opts.ToOwner)
	if toOwner == "" {
		toOwner = fromOwner
	}
	if !core.ValidSlug(fromOwner) || !core.ValidSlug(toOwner) {
		return PromoteResult{}, errors.New("invalid from/to owner slug")
	}
	fromScope, fromTopic, fromID, err := core.ParseRuleRef(opts.FromRef)
	if err != nil {
		return PromoteResult{}, err
	}
	dest := strings.TrimSpace(opts.ToDest)
	if dest == "" && fromOwner != toOwner {
		dest = fmt.Sprintf("%s:%s#%s", fromScope, fromTopic, fromID)
	}
	toScope, toTopic, toID, err := parseDestination(dest, fromID)
	if err != nil {
		return PromoteResult{}, err
	}
	if core.ScopeRank(toScope) > core.ScopeRank(fromScope) {
		return PromoteResult{}, fmt.Errorf("cannot demote %s to narrower scope %s", fromScope, toScope)
	}
	if fromOwner == toOwner && fromScope == toScope && fromTopic == toTopic && fromID == toID {
		return PromoteResult{}, errors.New("source and destination are identical")
	}

	srcPath, err := v.rulePath(fromOwner, fromScope, fromTopic, fromID)
	if err != nil {
		return PromoteResult{}, err
	}
	moving, err := readRuleFile(srcPath, fromOwner, fromScope, fromTopic, fromID)
	if err != nil {
		return PromoteResult{}, err
	}
	moving.Owner = toOwner
	moving.Scope = toScope
	moving.Topic = toTopic
	moving.ID = toID
	if toScope != core.ScopeProject {
		moving.ProjectID = ""
	}

	var released map[string]int
	if fromOwner == toOwner && fromScope == core.ScopeGlobal && moving.State == core.StateActive {
		released = map[string]int{toOwner: 1}
	}
	changes, err := v.upsert(toOwner, []core.Rule{moving}, UpsertOptions{DryRun: opts.DryRun, Now: opts.Now, globalReleased: released})
	if err != nil {
		return PromoteResult{}, err
	}
	// Remove source rule only when promoting within the same owner across scopes/topics;
	// cross-owner promotion (<member> -> <org>) keeps or retires member rule safely,
	// or removes member duplicate so org takes precedence without double maintenance.
	if !opts.DryRun {
		if err := os.Remove(srcPath); err != nil && !os.IsNotExist(err) {
			return PromoteResult{}, err
		}
		_ = os.Remove(filepath.Dir(srcPath)) // best-effort cleanup if topic folder is empty
	}
	return PromoteResult{
		DryRun:     opts.DryRun,
		FromOwner:  fromOwner,
		ToOwner:    toOwner,
		From:       fmt.Sprintf("%s:%s#%s", fromScope, fromTopic, fromID),
		To:         changes[0].Ref,
		Action:     changes[0].Action,
		SourcePath: srcPath,
		TargetPath: changes[0].Path,
	}, nil
}

// Mechanize graduates an active rule to code/lint enforcement, retiring it from prompt mounts.
func (v Vault) Mechanize(owner, ref, enforcedBy string, dryRun bool) (core.Rule, string, error) {
	var rule core.Rule
	var path string
	err := v.withWriteLock(dryRun, func() error {
		var err error
		rule, path, err = v.mechanize(owner, ref, enforcedBy, dryRun)
		return err
	})
	return rule, path, err
}

func (v Vault) mechanize(owner, ref, enforcedBy string, dryRun bool) (core.Rule, string, error) {
	if !core.ValidSlug(owner) || strings.TrimSpace(enforcedBy) == "" {
		return core.Rule{}, "", errors.New("supply a valid owner and --by <test-or-lint-path>")
	}
	scope, topic, id, err := core.ParseRuleRef(ref)
	if err != nil {
		return core.Rule{}, "", err
	}
	p, err := v.rulePath(owner, scope, topic, id)
	if err != nil {
		return core.Rule{}, "", err
	}
	r, err := readRuleFile(p, owner, scope, topic, id)
	if err != nil {
		return core.Rule{}, "", err
	}
	r.State = core.StateMechanized
	r.EnforcedBy = enforcedBy
	norm, err := r.Normalize(owner, core.StateMechanized, time.Time{})
	if err != nil {
		return core.Rule{}, "", err
	}
	if !dryRun {
		data, err := encodeRule(norm)
		if err != nil {
			return core.Rule{}, "", err
		}
		if err := core.WriteAtomic(p, data, 0644); err != nil {
			return core.Rule{}, "", err
		}
	}
	return norm, p, nil
}
