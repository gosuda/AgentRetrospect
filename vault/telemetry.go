package vault

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gosuda/AgentRetrospect/core"
)

func (v Vault) WriteTelemetry(snap core.TelemetrySnapshot, dryRun bool) (string, error) {
	if snap.SchemaVersion == 0 {
		snap.SchemaVersion = core.TelemetrySchemaVersion
	}
	if err := snap.VerifySafe(); err != nil {
		return "", err
	}
	target, err := core.ConfinePath(v.root, snap.User, "telemetry", snap.SnapshotID+".json")
	if err != nil {
		return "", err
	}
	if !dryRun {
		raw, err := json.MarshalIndent(snap, "", "  ")
		if err != nil {
			return "", err
		}
		if err := core.WriteAtomic(target, append(raw, '\n'), 0644); err != nil {
			return "", err
		}
	}
	return target, nil
}

func (v Vault) ReadTelemetry(requestedOwners []string, snapshotID string) ([]core.TelemetrySnapshot, error) {
	if snapshotID != "" && !core.ValidSlug(snapshotID) {
		return nil, errors.New("invalid --snapshot slug")
	}
	owners, err := v.resolveOwners(requestedOwners)
	if err != nil {
		return nil, err
	}
	var out []core.TelemetrySnapshot
	for _, u := range owners {
		dir, err := core.ConfinePath(v.root, u, "telemetry")
		if err != nil {
			return nil, err
		}
		var chosen string
		if snapshotID != "" {
			p, err := core.ConfinePath(v.root, u, "telemetry", snapshotID+".json")
			if err != nil {
				return nil, err
			}
			if _, err := os.Stat(p); err == nil {
				chosen = p
			}
		} else {
			entries, err := os.ReadDir(dir)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			hasLatest := false
			var names []string
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
					if e.Name() == "latest.json" {
						hasLatest = true
					} else {
						names = append(names, e.Name())
					}
				}
			}
			if hasLatest {
				chosen = filepath.Join(dir, "latest.json")
			} else if len(names) > 0 {
				slices.Sort(names)
				chosen = filepath.Join(dir, names[len(names)-1])
			}
		}
		if chosen == "" {
			continue
		}
		raw, err := os.ReadFile(chosen)
		if err != nil {
			return nil, err
		}
		var snap core.TelemetrySnapshot
		if err := json.Unmarshal(raw, &snap); err != nil {
			return nil, fmt.Errorf("parse %s: %w", chosen, err)
		}
		if snap.User != u || snap.SnapshotID+".json" != filepath.Base(chosen) {
			return nil, fmt.Errorf("snapshot identity mismatch in %s", chosen)
		}
		switch snap.SchemaVersion {
		case 1:
			// Schema 1 watch-hit counters were not reviewed observations; retain steering totals only.
			snap.Rules = nil
		case 2, core.TelemetrySchemaVersion:
		default:
			return nil, fmt.Errorf("unsupported telemetry schema %d in %s", snap.SchemaVersion, chosen)
		}
		out = append(out, snap)
	}
	return out, nil
}

type OrgReport struct {
	Org                 string                 `json:"org"`
	From                string                 `json:"from,omitempty"`
	Until               string                 `json:"until,omitempty"`
	TelemetryMembers    []string               `json:"telemetry_members"`
	VaultOwners         []string               `json:"vault_owners"`
	OrgActiveRules      int                    `json:"org_active_rules"`
	OrgMechanizedRules  int                    `json:"org_mechanized_rules"`
	MemberActiveRules   int                    `json:"member_active_rules"`
	MemberMechanized    int                    `json:"member_mechanized_rules"`
	Totals              core.SteeringTotals    `json:"totals"`
	HotspotProjects     []core.ProjectSteering `json:"hotspot_projects"`
	RuleHealth          []core.RuleHealth      `json:"rule_health,omitempty"`
	MechanizeBacklog    []core.RuleHealth      `json:"mechanize_backlog,omitempty"`
	PromotionCandidates []PromotionCandidate   `json:"promotion_candidates,omitempty"`
}

func (v Vault) OrgReport(org string, requestedOwners []string, snapshotID string) (OrgReport, error) {
	if org == "" {
		org = "gosuda"
	}
	if !core.ValidSlug(org) {
		return OrgReport{}, errors.New("invalid --org slug")
	}
	owners, err := v.resolveOwners(requestedOwners)
	if err != nil {
		return OrgReport{}, err
	}
	snaps, err := v.ReadTelemetry(requestedOwners, snapshotID)
	if err != nil {
		return OrgReport{}, err
	}
	allRules, err := v.List(ListFilter{Owners: owners})
	if err != nil {
		return OrgReport{}, err
	}
	rep := OrgReport{Org: org, VaultOwners: owners}
	activeByRev := map[string]core.Rule{}
	for _, r := range allRules {
		switch r.State {
		case core.StateActive:
			activeByRev[r.Revision()] = r
			if r.Owner == org {
				rep.OrgActiveRules++
			} else {
				rep.MemberActiveRules++
			}
		case core.StateMechanized:
			if r.Owner == org {
				rep.OrgMechanizedRules++
			} else {
				rep.MemberMechanized++
			}
		}
	}
	if !slices.Contains(owners, org) {
		orgActive, err := v.List(ListFilter{Owners: []string{org}, States: []string{core.StateActive}})
		if err != nil {
			return OrgReport{}, err
		}
		for _, r := range orgActive {
			activeByRev[r.Revision()] = r
		}
	}

	if len(snaps) > 0 {
		rep.From, rep.Until = snaps[0].From, snaps[0].Until
	}
	type projAcc struct {
		ps      core.ProjectSteering
		members map[string]bool
	}
	byProj := map[string]*projAcc{}
	type ruleAcc struct {
		h        core.RuleHealth
		members  map[string]bool
		projects map[string]bool
	}
	byRule := map[string]*ruleAcc{}
	var ruleOrder []string

	for _, snap := range snaps {
		if snap.From != rep.From || snap.Until != rep.Until {
			return OrgReport{}, errors.New("cannot aggregate differing telemetry windows")
		}
		if !slices.Contains(rep.TelemetryMembers, snap.User) {
			rep.TelemetryMembers = append(rep.TelemetryMembers, snap.User)
		}
		rep.Totals.Add(snap.Totals)
		for _, ps := range snap.Projects {
			cp := core.CanonicalProjectID(ps.Project)
			acc := byProj[cp]
			if acc == nil {
				acc = &projAcc{ps: core.ProjectSteering{Project: cp, ProjectSlug: core.ProjectSlug(cp)}, members: map[string]bool{}}
				byProj[cp] = acc
			}
			acc.members[snap.User] = true
			acc.ps.Add(ps.SteeringTotals)
		}
		for _, rh := range snap.Rules {
			rule, ok := activeByRev[rh.Revision]
			if !ok || rule.Owner != rh.Owner || (rh.Owner != org && rh.Owner != snap.User) || rule.Ref() != rh.Ref {
				continue
			}
			ra := byRule[rh.Revision]
			if ra == nil {
				ra = &ruleAcc{
					h:        core.RuleHealth{Ref: rh.Ref, Owner: rh.Owner, Revision: rh.Revision, Title: rule.Title, ApprovedAt: rule.AppliedAt},
					members:  map[string]bool{},
					projects: map[string]bool{},
				}
				byRule[rh.Revision] = ra
				ruleOrder = append(ruleOrder, rh.Revision)
			}
			if ra.members[snap.User] {
				return OrgReport{}, fmt.Errorf("duplicate rule measurement for %s on %s", snap.User, rh.Ref)
			}
			ra.members[snap.User] = true
			for _, p := range rh.Projects {
				if cp := core.CanonicalProjectID(p); cp != "" {
					ra.projects[cp] = true
				}
			}
			ra.h.Before.Add(rh.Before)
			ra.h.Confirmed.Add(rh.Confirmed)
			ra.h.Estimated.Add(rh.Estimated)
			ra.h.WatchCandidates += rh.WatchCandidates
			ra.h.Undelivered += rh.Undelivered
		}
	}
	slices.Sort(rep.TelemetryMembers)

	for _, acc := range byProj {
		acc.ps.Members = len(acc.members)
		acc.ps.Finalize()
		rep.HotspotProjects = append(rep.HotspotProjects, acc.ps)
	}
	slices.SortFunc(rep.HotspotProjects, func(a, b core.ProjectSteering) int {
		return cmp.Or(
			cmp.Compare(b.LongSessions6Plus, a.LongSessions6Plus),
			cmp.Compare(b.RequestsPerSession, a.RequestsPerSession),
			cmp.Compare(b.HumanRequests, a.HumanRequests),
			strings.Compare(a.Project, b.Project),
		)
	})

	for _, rev := range ruleOrder {
		ra := byRule[rev]
		for m := range ra.members {
			ra.h.Members = append(ra.h.Members, m)
		}
		slices.Sort(ra.h.Members)
		for p := range ra.projects {
			ra.h.Projects = append(ra.h.Projects, p)
		}
		slices.Sort(ra.h.Projects)
		ra.h.Finish()
		rep.RuleHealth = append(rep.RuleHealth, ra.h)
		if ra.h.Verdict == "recurring" {
			rep.MechanizeBacklog = append(rep.MechanizeBacklog, ra.h)
		}
	}
	slices.SortFunc(rep.MechanizeBacklog, func(a, b core.RuleHealth) int {
		return cmp.Or(cmp.Compare(b.Confirmed.Violations, a.Confirmed.Violations), strings.Compare(a.Ref, b.Ref))
	})

	cands, err := v.PromotionCandidates(requestedOwners, org)
	if err != nil {
		return OrgReport{}, err
	}
	rep.PromotionCandidates = cands
	return rep, nil
}
