package vault

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
)

func TestVaultLifecycleMountPromoteMechanizeAndRender(t *testing.T) {
	v, err := Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	r := core.Rule{
		Scope:     core.ScopeProject,
		ProjectID: "github.com/gosuda/portal-tunnel",
		ID:        "no-wrappers",
		Title:     "Delete stateless wrappers",
		Impact:    "maintainability",
		Rule:      "Call owning package directly.",
		Rejected:  "Pass-through wrapper functions.",
		Trigger:   "Adding helpers.",
		Verify:    "Check callers without wrapper.",
		Watch:     []string{"wrapper*"},
		Citations: []core.Citation{
			{Project: "github.com/gosuda/portal-tunnel", Source: "codex", Session: "s1", Turn: "t1", EventID: "e1"},
			{Project: "github.com/gosuda/portal-tunnel", Source: "codex", Session: "s2", Turn: "t1", EventID: "e1"},
			{Project: "github.com/gosuda/portal-tunnel", Source: "codex", Session: "s3", Turn: "t1", EventID: "e1"},
		},
		Counterexamples: []core.Citation{
			{Project: "github.com/gosuda/portal-tunnel", Source: "claude", Session: "s4", Turn: "t1", EventID: "e1", Proof: "BoundAddr hides OS ephemeral port"},
		},
	}
	changes, err := v.Upsert("alice", []core.Rule{r}, UpsertOptions{Now: now})
	if err != nil || len(changes) != 1 || changes[0].Action != "added" {
		t.Fatalf("unexpected upsert: %+v, %v", changes, err)
	}

	// Exact project scoping prevents slug collision with another repo sharing "portal-tunnel".
	otherMount, err := v.Mount(MountOptions{Owners: []string{"alice"}, Project: "github.com/other/portal-tunnel"})
	if err != nil || len(otherMount.Rules) != 0 {
		t.Fatalf("project rule leaked across repo owners: %+v, %v", otherMount, err)
	}

	verMount, err := v.Mount(MountOptions{Owners: []string{"alice"}, Project: "github.com/gosuda/portal-tunnel", Role: core.RoleVerifier})
	if err != nil || len(verMount.Rules) != 1 || !strings.Contains(verMount.Markdown(), "False-Positive Guard") {
		t.Fatalf("unexpected verifier mount: %s, %v", verMount.Markdown(), err)
	}

	// Promotion candidate across 3 sessions -> promote to trait:go -> mechanize -> retired from sync.
	cands, err := v.PromotionCandidates([]string{"alice"}, "gosuda")
	if err != nil || len(cands) < 1 {
		t.Fatalf("expected promotion candidate: %+v, %v", cands, err)
	}
	prom, err := v.Promote(PromoteOptions{FromOwner: "alice", FromRef: "project:portal-tunnel#no-wrappers", ToDest: "trait:go", Now: now})
	if err != nil || prom.To != "trait:go#no-wrappers" {
		t.Fatalf("unexpected promote: %+v, %v", prom, err)
	}

	targetFile := filepath.Join(t.TempDir(), "rules.md")
	implMount, err := v.Mount(MountOptions{Owners: []string{"alice"}, Traits: []string{"go"}})
	if err != nil || len(implMount.Rules) != 1 {
		t.Fatalf("trait mount failed: %+v, %v", implMount, err)
	}
	act, err := SyncManagedFile(targetFile, implMount, false, false)
	if err != nil || act != "written" {
		t.Fatalf("sync managed failed: %s, %v", act, err)
	}
	if err := os.WriteFile(targetFile, []byte("manual edit"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncManagedFile(targetFile, implMount, false, false); err == nil {
		t.Fatal("overwrote unmanaged manual edits without --force")
	}

	if _, _, err := v.Mechanize("alice", "trait:go#no-wrappers", "layer_dag_test.go", false); err != nil {
		t.Fatal(err)
	}
	afterMech, err := v.Mount(MountOptions{Owners: []string{"alice"}, Traits: []string{"go"}})
	if err != nil || len(afterMech.Rules) != 0 || afterMech.MechanizedCount != 1 {
		t.Fatalf("mechanized rule still mounted: %+v, %v", afterMech, err)
	}
	if act, err := SyncManagedFile(targetFile, afterMech, true, false); err != nil || act != "removed" {
		t.Fatalf("expected empty managed file removal: %s, %v", act, err)
	}

	// Skill installer baseline protection.
	skillsDir := t.TempDir()
	if err := InstallSkills(skillsDir, "agent-retrospect", nil, nil); err != nil {
		t.Fatal(err)
	}
	skillPath := filepath.Join(skillsDir, "agent-retrospect", "SKILL.md")
	if err := os.WriteFile(skillPath, []byte("custom skill edit\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := InstallSkills(skillsDir, "agent-retrospect", nil, &out); err != nil {
		t.Fatal(err)
	}
	kept, _ := os.ReadFile(skillPath)
	if string(kept) != "custom skill edit\n" {
		t.Fatalf("local skill edit overwritten without confirmation: %q", kept)
	}
}

func globalRule(id string) core.Rule {
	return core.Rule{
		Scope: core.ScopeGlobal, Topic: "io", ID: id, Title: "Check write errors",
		Impact: "correctness", Rule: "Return write errors.", Rejected: "Ignore errors.",
		Trigger: "Writing data.", Verify: "Use a failing writer.",
		Citations: []core.Citation{{Project: "github.com/gosuda/app", Source: "codex", Session: "s1", Turn: "t1", EventID: "e1"}},
	}
}

func TestPullOrgTrunkReconcilesOnlySyncedRules(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	work, cache := t.TempDir(), t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{
			"-C", work, "-c", "user.name=Test", "-c", "user.email=test@example.org", "-c", "commit.gpgsign=false",
		}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
		return string(out)
	}
	git("init", "--quiet", "-b", "trunk")
	trunk, err := Open(filepath.Join(work, "rules"), "")
	if err != nil {
		t.Fatal(err)
	}
	local, err := Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	commit := func(msg string) {
		t.Helper()
		git("add", "-A")
		git("commit", "--quiet", "-m", msg)
	}
	pull := func() (bool, error) {
		pulled, _, _, err := local.PullOrgTrunk(t.Context(), cache, work, "refs/heads/trunk", "rules", "team")
		return pulled, err
	}
	add := func(v Vault, owner string, rules ...core.Rule) {
		t.Helper()
		if _, err := v.Upsert(owner, rules, UpsertOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(id string) {
		t.Helper()
		if err := os.Remove(filepath.Join(trunk.Root(), "team", "global", "io", id+".json")); err != nil {
			t.Fatal(err)
		}
	}
	assertIDs := func(owner, want string) {
		t.Helper()
		rules, err := local.List(ListFilter{Owners: []string{owner}})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, rule := range rules {
			ids = append(ids, rule.ID)
		}
		if got := strings.Join(ids, ","); got != want {
			t.Fatalf("rules for %s: got %q, want %q", owner, got, want)
		}
	}

	add(local, "team", globalRule("local"))
	add(local, "alice", globalRule("old"))
	telemetry := filepath.Join(local.Root(), "team", "telemetry", "latest.json")
	if err := core.WriteAtomic(telemetry, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	add(trunk, "team", globalRule("deleted"), globalRule("old"), globalRule("edited"))
	commit("initial rules")
	if pulled, err := pull(); err != nil || !pulled {
		t.Fatalf("initial pull: %t, %v", pulled, err)
	}
	if pulled, _, _, err := local.PullOrgTrunk(t.Context(), cache, work, "refs/heads/trunk", "missing", "team"); err != nil || pulled {
		t.Fatalf("missing prefix: %t, %v", pulled, err)
	}
	assertIDs("team", "deleted,edited,local,old")
	if _, _, err := local.Mechanize("team", "global:io#edited", "io_test.go", false); err != nil {
		t.Fatal(err)
	}

	remove("deleted")
	remove("edited")
	if _, err := trunk.Promote(PromoteOptions{FromOwner: "team", FromRef: "global:io#old", ToDest: "global:io#renamed"}); err != nil {
		t.Fatal(err)
	}
	commit("delete and rename")
	if pulled, err := pull(); err != nil || !pulled {
		t.Fatalf("second pull: %t, %v", pulled, err)
	}
	assertIDs("team", "edited,local,renamed")

	remove("renamed")
	add(trunk, "team", globalRule("added"))
	bad := filepath.Join(trunk.Root(), "team", "global", "io", "zzz.json")
	if err := os.WriteFile(bad, []byte(`{"owner":"wrong"}`), 0644); err != nil {
		t.Fatal(err)
	}
	commit("invalid replacement")
	if pulled, err := pull(); err == nil || pulled {
		t.Fatalf("invalid refresh accepted: %t, %v", pulled, err)
	}
	assertIDs("team", "edited,local,renamed")

	remove("zzz")
	commit("valid replacement")
	blocked := filepath.Join(local.Root(), "team", "global", "io", "added.json")
	if err := os.Mkdir(blocked, 0755); err != nil {
		t.Fatal(err)
	}
	if pulled, err := pull(); err == nil || pulled {
		t.Fatalf("blocked write accepted: %t, %v", pulled, err)
	}
	assertIDs("team", "edited,local,renamed")
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}

	remove("added")
	commit("remove last org rule")
	if extra := git("ls-files"); extra != "" {
		t.Fatalf("vault writes left extra files in the checkout: %s", extra)
	}
	if _, err := pull(); err != nil {
		t.Fatal(err)
	}
	assertIDs("team", "edited,local")
	assertIDs("alice", "old")
	if data, err := os.ReadFile(telemetry); err != nil || string(data) != "{}" {
		t.Fatalf("unrelated telemetry changed: %q, %v", data, err)
	}
}

func TestConcurrentUpsertsKeepAllCitations(t *testing.T) {
	dir := t.TempDir()
	const writers = 8
	start := make(chan struct{})
	done := make(chan error, writers)
	for i := range writers {
		go func() {
			v, err := Open(dir, "")
			if err == nil {
				rule := globalRule("writes")
				rule.Citations[0].Session = strconv.Itoa(i)
				<-start
				_, err = v.Upsert("alice", []core.Rule{rule}, UpsertOptions{})
			}
			done <- err
		}()
	}
	close(start)
	for range writers {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	v, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	rules, err := v.List(ListFilter{Owners: []string{"alice"}})
	if err != nil || len(rules) != 1 || len(rules[0].Citations) != writers {
		t.Fatalf("concurrent merges lost citations: %+v, %v", rules, err)
	}
}

func TestGlobalBudgetCountsFinalActiveRules(t *testing.T) {
	v, err := Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	var initial []core.Rule
	for i := range core.MaxActiveGlobalRules {
		initial = append(initial, globalRule("rule-"+strconv.Itoa(i)))
	}
	if _, err := v.Upsert("alice", initial, UpsertOptions{}); err != nil {
		t.Fatal(err)
	}

	replacement := globalRule("replacement")
	replacement.Topic = "batch"
	retired := initial[0]
	retired.State, retired.EnforcedBy = core.StateMechanized, "TestAtomicBatch"
	if _, err := v.Upsert("alice", []core.Rule{replacement, replacement, retired}, UpsertOptions{}); err != nil {
		t.Fatalf("replacement with repeated ID and retirement within budget failed: %v", err)
	}

	// Same-owner active global -> global rename at capacity must succeed.
	if _, err := v.Promote(PromoteOptions{FromOwner: "alice", FromRef: "global:batch#replacement", ToDest: "global:io#replacement"}); err != nil {
		t.Fatalf("same-owner global move at budget capacity failed: %v", err)
	}

	// Promoting an active project rule onto a mechanized global destination above budget must fail cleanly.
	localRule := globalRule("local")
	localRule.Scope = core.ScopeProject
	localRule.ProjectID = "github.com/gosuda/app"
	localRule.Topic = "app"
	if _, err := v.Upsert("alice", []core.Rule{localRule}, UpsertOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Promote(PromoteOptions{FromOwner: "alice", FromRef: "project:app#local", ToDest: "global:io#rule-0"}); err == nil {
		t.Fatal("promotion reactivated a mechanized global destination above budget")
	}
	if projRules, err := v.List(ListFilter{Owners: []string{"alice"}, Scopes: []string{core.ScopeProject}}); err != nil || len(projRules) != 1 || projRules[0].ID != "local" {
		t.Fatalf("refused promotion lost source project rule: %+v, %v", projRules, err)
	}
	if activeGlobal, err := v.List(ListFilter{Owners: []string{"alice"}, Scopes: []string{core.ScopeGlobal}, States: []string{core.StateActive}}); err != nil || len(activeGlobal) != core.MaxActiveGlobalRules {
		t.Fatalf("unexpected final active global count: %d, %v", len(activeGlobal), err)
	}
}
