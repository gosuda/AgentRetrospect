package insight_test

import (
	"fmt"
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
		Impact:   "maintainability",
		Verify:   "Trace the caller to the state owner and check whether the wrapper enforces a contract.",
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

	// Promote project -> global.
	cands, err := v.PromotionCandidates(insight.CandidateOptions{Users: []string{"gosunuts"}})
	if err != nil || len(cands) != 1 {
		t.Fatal(cands, err)
	}
	if _, err := v.Promote(insight.PromoteOptions{
		FromUser: "gosunuts",
		FromRef:  "project:portal-tunnel#no-pass-through-wrappers",
		ToDest:   "global:minimalism",
		Now:      t2,
	}); err != nil {
		t.Fatal(err)
	}

	// Sync active rule into host rule file and guard local edits.
	ruleTarget := filepath.Join(t.TempDir(), "rules", "gosunuts-global.md")
	syncRes, err := v.Sync(insight.SyncOptions{
		Users:   []string{"gosunuts"},
		Scopes:  []string{insight.ScopeGlobal},
		Targets: []string{ruleTarget},
	})
	if err != nil || syncRes.ActiveRules != 1 || syncRes.Targets[0].Action != "written" {
		t.Fatal(syncRes, err)
	}
	if err := os.WriteFile(ruleTarget, []byte("# Hand-edited\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Sync(insight.SyncOptions{Users: []string{"gosunuts"}, Scopes: []string{insight.ScopeGlobal}, Targets: []string{ruleTarget}}); err == nil {
		t.Fatal("overwrote unmanaged hand-edited rule file without Force")
	}
	if _, err := v.Sync(insight.SyncOptions{Users: []string{"gosunuts"}, Scopes: []string{insight.ScopeGlobal}, Targets: []string{ruleTarget}, Force: true}); err != nil {
		t.Fatal(err)
	}

	// Mechanize rule -> retires from Mount and removes empty synced file.
	mech, err := v.Mechanize("gosunuts", "global:minimalism#no-pass-through-wrappers", "ast-grep: rules/no-passthrough-wrapper.yml", false)
	if err != nil || mech.State != insight.StateMechanized {
		t.Fatal(mech, err)
	}
	mountedAfter, err := v.Mount(insight.MountOptions{Users: []string{"gosunuts"}})
	if err != nil || len(mountedAfter.Cards) != 0 || mountedAfter.MechanizedCount != 1 {
		t.Fatalf("mechanized card still consuming prompt budget: %+v", mountedAfter)
	}
	syncAfter, err := v.Sync(insight.SyncOptions{Users: []string{"gosunuts"}, Scopes: []string{insight.ScopeGlobal}, Targets: []string{ruleTarget}})
	if err != nil || syncAfter.ActiveRules != 0 || syncAfter.MechanizedExcluded != 1 || syncAfter.Targets[0].Action != "removed" {
		t.Fatal(syncAfter, err)
	}
}

func budgetCard(id string) insight.Card {
	return insight.Card{
		Scope: insight.ScopeGlobal, Topic: "storage", ID: id,
		Title: "Keep writes atomic", Impact: "reliability",
		Rule: "Commit the batch as one unit.", Rejected: "Publishing partial results.",
		Trigger: "Updating multiple rows.", Verify: "Interrupt the write and inspect the old snapshot.",
		Evidence: []insight.Evidence{{Project: "app", Source: "codex", Session: "s", Turn: "t", ID: "original"}},
	}
}

func TestStageChecksCombinedReferencesBeforeWriting(t *testing.T) {
	v, err := insight.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	live := budgetCard("batch")
	live.Watch = []string{"commit"}
	if _, err := v.Upsert("alice", []insight.Card{live}, insight.UpsertOptions{}); err != nil {
		t.Fatal(err)
	}
	conflict := budgetCard("batch")
	conflict.Evidence[0].ID = "new"
	conflict.Counterexamples = live.Evidence
	tooMany := budgetCard("batch")
	tooMany.Evidence = nil
	for i := range 50 {
		ref := live.Evidence[0]
		ref.ID = fmt.Sprint(i)
		tooMany.Evidence = append(tooMany.Evidence, ref)
	}
	watch := budgetCard("batch")
	watch.Watch = []string{"one", "two", "three", "four", "five", "six", "seven", "eight"}
	for _, c := range []insight.Card{conflict, tooMany, watch} {
		if _, err := v.Upsert("alice", []insight.Card{budgetCard("other"), c}, insight.UpsertOptions{Stage: true}); err == nil {
			t.Fatal("accepted an invalid union with the live rule")
		}
	}
	if staged, err := v.List(insight.ListFilter{Users: []string{"alice"}, Staged: true}); err != nil || len(staged) != 0 {
		t.Fatalf("invalid batch left staged cards: %+v %v", staged, err)
	}
	withProof := budgetCard("batch")
	const proof = "run `go test` with \"app\""
	withProof.Evidence[0].Proof = proof
	if _, err := v.Upsert("alice", []insight.Card{withProof}, insight.UpsertOptions{Stage: true}); err != nil {
		t.Fatal(err)
	}
	staged, err := v.List(insight.ListFilter{Users: []string{"alice"}, Staged: true})
	if err != nil || len(staged) != 1 || len(staged[0].Evidence) != 1 || staged[0].Evidence[0].Proof != proof {
		t.Fatalf("lost proof or duplicated citation: %+v %v", staged, err)
	}
}

func TestGlobalBudgetCountsFinalActiveRules(t *testing.T) {
	v, err := insight.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	var cards []insight.Card
	for i := range insight.MaxActiveGlobalCards {
		cards = append(cards, budgetCard(fmt.Sprintf("rule-%d", i)))
	}
	if _, err := v.Upsert("alice", cards, insight.UpsertOptions{}); err != nil {
		t.Fatal(err)
	}
	replacement := budgetCard("replacement")
	replacement.Topic = "batch"
	retired := cards[0]
	retired.State, retired.EnforcedBy = insight.StateMechanized, "TestAtomicBatch"
	if _, err := v.Upsert("alice", []insight.Card{replacement, replacement, retired}, insight.UpsertOptions{}); err != nil {
		t.Fatalf("replacement within budget: %v", err)
	}
	local := budgetCard("local")
	local.Scope = insight.ScopeProject
	if _, err := v.Upsert("alice", []insight.Card{local}, insight.UpsertOptions{}); err != nil {
		t.Fatal(err)
	}
	opts := insight.PromoteOptions{FromUser: "alice", FromRef: "project:storage#local", ToDest: "global:storage#rule-0"}
	if _, err := v.Promote(opts); err == nil {
		t.Fatal("promotion reactivated a mechanized destination above the global budget")
	}
	if cards, err := v.List(insight.ListFilter{Users: []string{"alice"}, Scopes: []string{insight.ScopeProject}}); err != nil || len(cards) != 1 || cards[0].ID != "local" {
		t.Fatalf("refused promotion lost its source: %+v %v", cards, err)
	}
	if cards, err := v.List(insight.ListFilter{Users: []string{"alice"}, Scopes: []string{insight.ScopeGlobal}, States: []string{insight.StateActive}}); err != nil || len(cards) != insight.MaxActiveGlobalCards {
		t.Fatalf("unexpected final active set: %+v %v", cards, err)
	}
}

func TestEngineeringJudgmentBoundary(t *testing.T) {
	v, err := insight.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	product := insight.Card{
		Scope: "project", Topic: "renderer", ID: "encoding",
		Title:  "Preserve Unicode in Markdown responses",
		Impact: "correctness", Rule: "Respond with UTF-8 when exporting Korean Markdown.",
		Rejected: "Encoding exported documents with the system code page.",
		Trigger:  "Serving an exported document.",
		Verify:   "Round-trip a document containing Korean text and compare Unicode code points.",
		Evidence: []insight.Evidence{{Project: "renderer", Source: "codex", Session: "a", Turn: "1", ID: "u"}},
	}
	for _, sc := range []string{"global", "trait", "project"} {
		for _, rule := range []string{"한국어로 응답", "답변은 간결하게", "Always reply in Korean.", "Use a friendly tone.", "Use Markdown for replies."} {
			pref := product
			pref.Scope, pref.Rule = sc, rule
			for _, stage := range []bool{true, false} {
				if _, err := v.Upsert("alice", []insight.Card{pref}, insight.UpsertOptions{Stage: stage}); err == nil {
					t.Fatalf("accepted %q in %s (stage=%v)", rule, sc, stage)
				}
			}
		}
	}
	for _, field := range []string{"agent-setting", "personal-preference", "one-off", ""} {
		bad := product
		bad.Impact = field
		if _, err := v.Upsert("alice", []insight.Card{bad}, insight.UpsertOptions{}); err == nil {
			t.Fatalf("accepted impact %q", field)
		}
	}
	unverifiable := product
	unverifiable.Verify = ""
	if _, err := v.Upsert("alice", []insight.Card{unverifiable}, insight.UpsertOptions{}); err == nil {
		t.Fatal("accepted an invariant with no verification condition")
	}
	if _, err := v.Upsert("alice", []insight.Card{product}, insight.UpsertOptions{}); err != nil {
		t.Fatal(err)
	}

	// A hand-edited record beside a valid product contract must not be promoted
	// or mounted, even when it claims a valid engineering impact.
	file := filepath.Join(v.Root(), "alice", "projects", "renderer.md")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	const extra = `
## [style] Reply in Korean

- **Impact**: correctness
- **Rule**: 한국어로 응답
- **Rejected**: English replies
- **Trigger**: Every session
- **Verify**: Inspect the reply
- **Applied-At**: 2027-01-01T00:00:00Z
- **Watch**: "Korean"
- **Evidence**:
  - ` + "`project=renderer source=codex session=a turn=1 event=u`\n"
	if err := os.WriteFile(file, append(raw, extra...), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Promote(insight.PromoteOptions{FromUser: "alice", FromRef: "project:renderer#style", ToDest: "global:style"}); err == nil {
		t.Fatal("promoted a chat directive from disk")
	}
	for _, role := range []string{"implementer", "verifier"} {
		m, err := v.Mount(insight.MountOptions{Users: []string{"alice"}, Project: "renderer", Role: role})
		if err != nil || len(m.Cards) != 1 || m.Cards[0].ID != "encoding" || m.Cards[0].Impact != "correctness" {
			t.Fatalf("wrong %s selection: %+v, %v", role, m, err)
		}
	}
	if _, err := v.Mount(insight.MountOptions{Users: []string{"alice"}, Scopes: []string{"taste"}}); err == nil {
		t.Fatal("obsolete scope silently produced an empty mount")
	}
}

func TestCanonicalProjectPrivacyAndCrossUserOrgLoop(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{`C:\Users\alice\workspace\portal-tunnel`, "portal-tunnel"},
		{`/Users/bob/gosuda-0/net/portal-tunnel/cmd/relay`, "//net/portal-tunnel"},
		{`C:\workspace\0\ipc\hqq\HQQ\internal`, "//ipc/hqq/HQQ"},
		{`https://github.com/gosuda/x402-facilitator.git`, "github.com/gosuda/x402-facilitator"},
		{`git@github.com:gosuda/keyless_tls.git`, "github.com/gosuda/keyless_tls"},
		{`//devtools/agent-retrospect/insight`, "//devtools/agent-retrospect"},
	}
	for _, tc := range cases {
		if got := insight.CanonicalProject(tc.raw); got != tc.want {
			t.Fatalf("CanonicalProject(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	for _, scratch := range []string{`C:\Users\kch\AppData\Local\Temp`, `/tmp/work`, `/private/tmp/run`, `tmp`, `agy:79439297-f394-41a6-8595-a9b6df9d9936`} {
		if !insight.IsScratchProject(scratch) {
			t.Fatalf("expected IsScratchProject(%q) = true", scratch)
		}
	}

	root := filepath.Join(t.TempDir(), "corp-insights")
	v, err := insight.Open(root, filepath.Join(t.TempDir(), "pebble"))
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)

	// Two members independently record the same invariant with local OS paths in Evidence.
	aliceCard := insight.Card{
		Scope:    insight.ScopeTrait,
		Topic:    "go",
		ID:       "no-local-gomod-replace",
		Title:    "Keep committed go.mod free of local replace directives",
		Rule:     "Resolve sibling modules via root go.work and never commit ../ local replace lines in go.mod.",
		Rejected: "Committing replace x => ../y in a mirrored module go.mod.",
		Trigger:  "Editing go.mod across gosuda Go modules.",
		Impact:   "reliability",
		Verify:   "Build the exported module without its parent workspace.",
		Watch:    []string{"replace* 빼*", "go.work* 써*"},
		Evidence: []insight.Evidence{
			{Project: `C:\Users\alice\gosuda-0\net\portal-tunnel`, Source: "codex", Session: "sa1", Turn: "t1", ID: "u1"},
		},
	}
	bobCard := aliceCard
	bobCard.Evidence = []insight.Evidence{
		{Project: `/Users/bob/0/ipc/hqq/HQQ`, Source: "agy", Session: "sb1", Turn: "t2", ID: "u2"},
	}

	if _, err := v.Upsert("alice", []insight.Card{aliceCard}, insight.UpsertOptions{Now: t0}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Upsert("bob", []insight.Card{bobCard}, insight.UpsertOptions{Now: t0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}

	// Verify workstation usernames were stripped from persisted markdown files.
	rawAlice, err := os.ReadFile(filepath.Join(root, "alice", "traits", "go.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawAlice), `C:\Users\alice`) || !strings.Contains(string(rawAlice), `//net/portal-tunnel`) {
		t.Fatalf("workstation path leaked into vault file:\n%s", string(rawAlice))
	}

	// Org promotion candidates must surface the cross-member rule for gosuda.
	cands, err := v.PromotionCandidates(insight.CandidateOptions{Org: "gosuda"})
	if err != nil || len(cands) != 1 || cands[0].SuggestedUser != "gosuda" || len(cands[0].DistinctUsers) != 2 {
		t.Fatalf("expected cross-member promotion candidate for gosuda, got: %+v (%v)", cands, err)
	}

	// Promote alice -> gosuda, then merge bob -> gosuda; original t0 AppliedAt must hold.
	if _, err := v.Promote(insight.PromoteOptions{
		FromUser: "alice",
		ToUser:   "gosuda",
		FromRef:  "trait:go#no-local-gomod-replace",
		Now:      t0.Add(2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Promote(insight.PromoteOptions{
		FromUser: "bob",
		ToUser:   "gosuda",
		FromRef:  "trait:go#no-local-gomod-replace",
		Now:      t0.Add(3 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	orgCards, err := v.List(insight.ListFilter{Users: []string{"gosuda"}})
	if err != nil || len(orgCards) != 1 || len(orgCards[0].Evidence) != 2 || orgCards[0].AppliedAt != t0.Format(time.RFC3339) {
		t.Fatalf("unexpected promoted gosuda card: %+v (%v)", orgCards, err)
	}

	// Even if a member still has a local active copy before cleanup, Mount(gosuda, member) must deduplicate,
	// and once gosuda mechanizes the rule, member copies must not re-inject it into prompts.
	if _, err := v.Upsert("alice", []insight.Card{aliceCard}, insight.UpsertOptions{Now: t0}); err != nil {
		t.Fatal(err)
	}
	bundle, err := v.Mount(insight.MountOptions{Users: []string{"gosuda", "alice"}})
	if err != nil || len(bundle.Cards) != 1 {
		t.Fatalf("expected deduplicated mount across gosuda+alice, got %d cards (%v)", len(bundle.Cards), err)
	}
	if _, err := v.Mechanize("gosuda", "trait:go#no-local-gomod-replace", "capy check-replaces", false); err != nil {
		t.Fatal(err)
	}
	bundleAfterMech, err := v.Mount(insight.MountOptions{Users: []string{"gosuda", "alice"}})
	if err != nil || len(bundleAfterMech.Cards) != 0 || bundleAfterMech.MechanizedCount != 1 {
		t.Fatalf("org-mechanized rule leaked back via member duplicate: %+v (%v)", bundleAfterMech, err)
	}
}
