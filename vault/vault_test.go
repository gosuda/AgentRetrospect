package vault

import (
	"bytes"
	"os"
	"path/filepath"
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
