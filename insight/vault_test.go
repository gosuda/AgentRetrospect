package insight_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/AgentRetrospect/insight"
)

func TestVaultLifecycleSyncAndMechanize(t *testing.T) {
	root := filepath.Join(t.TempDir(), "insights")
	pebbleDir := filepath.Join(t.TempDir(), "pebble")

	if _, err := insight.Open(pebbleDir, pebbleDir); err == nil {
		t.Fatal("allowed insights dir to overlap pebble dir")
	}
	if _, err := insight.Open(filepath.Dir(pebbleDir), pebbleDir); err == nil {
		t.Fatal("allowed insights dir to enclose pebble dir")
	}

	v, err := insight.Open(root, pebbleDir)
	if err != nil {
		t.Fatal(err)
	}
	initRes, err := v.Init("gosunuts")
	if err != nil || !initRes.Created {
		t.Fatal(initRes, err)
	}

	t0 := time.Date(2027, 1, 1, 7, 0, 0, 0, time.UTC)
	card := insight.Card{
		Scope:    insight.ScopeProject,
		Topic:    `C:\workspace\portal-tunnel`,
		ID:       "no-pass-through-wrappers",
		Title:    "Delete pass-through wrappers\n## [injected] bad",
		Rule:     "Migrate callers directly and delete pass-through wrappers API_KEY=secretCanary99.",
		Rejected: "Adding forwarding wrappers that own no state.",
		Trigger:  "Refactoring interfaces or helpers.",
		Watch:    []string{"래퍼* 없애*", "wrapper* delete*"},
		Evidence: []insight.Evidence{
			{Project: `C:\workspace\portal-tunnel`, Source: "agy", Session: "s:1", Turn: "t 1", ID: "u`1"},
		},
		Counterexamples: []insight.Evidence{
			{Project: `C:\workspace\portal-tunnel`, Source: "agy", Session: "s:1", Turn: "t 9", ID: "ce=1"},
		},
	}

	// Stage candidate -> invisible to Mount and Sync.
	if _, err := v.Upsert("gosunuts", []insight.Card{card}, insight.UpsertOptions{Stage: true, Now: t0}); err != nil {
		t.Fatal(err)
	}
	mounted, err := v.Mount(insight.MountOptions{Users: []string{"gosunuts"}, Project: `C:\workspace\portal-tunnel`})
	if err != nil || len(mounted.Cards) != 0 {
		t.Fatal("staged candidate leaked into Mount", mounted, err)
	}

	// Accept candidate -> becomes active at t1, redacted and lossless.
	t1 := t0.Add(5 * time.Minute)
	rev, err := v.Review("gosunuts", insight.ReviewOptions{Accept: []string{"no-pass-through-wrappers"}, Now: t1})
	if err != nil || len(rev.Accepted) != 1 || len(rev.Staged) != 0 {
		t.Fatal(rev, err)
	}
	live, err := v.List(insight.ListFilter{Users: []string{"gosunuts"}})
	if err != nil || len(live) != 1 || live[0].State != insight.StateActive || live[0].AppliedAt != t1.Format(time.RFC3339) || strings.Contains(live[0].Rule, "secretCanary") {
		t.Fatalf("unexpected active card: %+v (%v)", live, err)
	}
	if len(live[0].Watch) != 2 || live[0].Evidence[0].ID != "u`1" || len(live[0].Counterexamples) != 1 || live[0].Counterexamples[0].ID != "ce=1" {
		t.Fatalf("watch, evidence, or counterexample round-trip failed: %+v", live[0])
	}

	// Merging 2nd project's evidence + counterexample preserves original AppliedAt clock.
	t2 := t1.Add(2 * time.Hour)
	extraEv := live[0]
	extraEv.Evidence = []insight.Evidence{
		{Project: `C:\workspace\mpc_node`, Source: "codex", Session: "s2", Turn: "t4", ID: "u9"},
	}
	extraEv.Counterexamples = []insight.Evidence{
		{Project: `C:\workspace\mpc_node`, Source: "codex", Session: "s2", Turn: "t8", ID: "ce2"},
	}
	up2, err := v.Upsert("gosunuts", []insight.Card{extraEv}, insight.UpsertOptions{Now: t2})
	if err != nil || up2.Changes[0].Action != "merged_evidence" {
		t.Fatal(up2, err)
	}
	afterMerge, err := v.List(insight.ListFilter{Users: []string{"gosunuts"}})
	if err != nil || afterMerge[0].AppliedAt != t1.Format(time.RFC3339) || len(afterMerge[0].Evidence) != 2 || len(afterMerge[0].Counterexamples) != 2 {
		t.Fatalf("AppliedAt clock reset or counterexamples lost on merge: %+v", afterMerge[0])
	}

	// Promote project -> taste.
	cands, err := v.PromotionCandidates("gosunuts")
	if err != nil || len(cands) != 1 {
		t.Fatal(cands, err)
	}
	if _, err := v.Promote("gosunuts", "project:portal-tunnel#no-pass-through-wrappers", "taste:minimalism", false, t2); err != nil {
		t.Fatal(err)
	}

	// Sync active rule into host rule file and guard local edits.
	ruleTarget := filepath.Join(t.TempDir(), "rules", "gosunuts-taste.md")
	syncRes, err := v.Sync(insight.SyncOptions{
		Users:   []string{"gosunuts"},
		Scopes:  []string{insight.ScopeTaste},
		Targets: []string{ruleTarget},
	})
	if err != nil || syncRes.ActiveRules != 1 || syncRes.Targets[0].Action != "written" {
		t.Fatal(syncRes, err)
	}
	if err := os.WriteFile(ruleTarget, []byte("# Hand-edited\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Sync(insight.SyncOptions{Users: []string{"gosunuts"}, Scopes: []string{insight.ScopeTaste}, Targets: []string{ruleTarget}}); err == nil {
		t.Fatal("overwrote unmanaged hand-edited rule file without Force")
	}
	if _, err := v.Sync(insight.SyncOptions{Users: []string{"gosunuts"}, Scopes: []string{insight.ScopeTaste}, Targets: []string{ruleTarget}, Force: true}); err != nil {
		t.Fatal(err)
	}

	// Mechanize rule -> retires from Mount and removes empty synced file.
	mech, err := v.Mechanize("gosunuts", "taste:minimalism#no-pass-through-wrappers", "ast-grep: rules/no-passthrough-wrapper.yml", false)
	if err != nil || mech.State != insight.StateMechanized {
		t.Fatal(mech, err)
	}
	mountedAfter, err := v.Mount(insight.MountOptions{Users: []string{"gosunuts"}})
	if err != nil || len(mountedAfter.Cards) != 0 || mountedAfter.MechanizedCount != 1 {
		t.Fatalf("mechanized card still consuming prompt budget: %+v", mountedAfter)
	}
	syncAfter, err := v.Sync(insight.SyncOptions{Users: []string{"gosunuts"}, Scopes: []string{insight.ScopeTaste}, Targets: []string{ruleTarget}})
	if err != nil || syncAfter.ActiveRules != 0 || syncAfter.MechanizedExcluded != 1 || syncAfter.Targets[0].Action != "removed" {
		t.Fatal(syncAfter, err)
	}
}
