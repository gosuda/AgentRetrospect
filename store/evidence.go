package store

import (
	"errors"
	"strings"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

// InsightEvidence identifies a visible message in a named project for 2nd-stage distillation.
// Proof optionally names a concrete reproduction check (for example a red-to-green test or failing
// command) that validated an independent-context verifier finding in a no-human-review workflow.
type InsightEvidence struct {
	Project string `json:"project_id"`
	Source  string `json:"source"`
	Session string `json:"session_id"`
	Turn    string `json:"turn_id"`
	ID      string `json:"event_id"`
	Proof   string `json:"proof,omitempty"`
}

var syntheticReviewPrefixes = []string{
	"fix:",
	"<!-- coderabbit",
	"@coderabbitai",
	"greptile review",
	"copilot review",
}

func isSyntheticReviewDump(content string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(content))
	for _, p := range syntheticReviewPrefixes {
		if strings.HasPrefix(trimmed, p) {
			return true
		}
	}
	return false
}

// VerifyInsightCitations resolves 1-50 supporting evidence and optional counterexample
// references in a single Pebble snapshot, rejects duplicates across both lists, and
// enforces provenance: supporting evidence requires either >=1 non-synthetic human user request
// or >=1 reproduced defect citation carrying a concrete Proof artifact, blocking unverified review echoes.
func (s Store) VerifyInsightCitations(defaultProject string, lockToDefaultProject bool, evidence, counterexamples []InsightEvidence) ([]InsightEvidence, []InsightEvidence, error) {
	if len(evidence) == 0 || len(evidence) > 50 {
		return nil, nil, errors.New("supply 1-50 evidence references")
	}
	if len(evidence)+len(counterexamples) > 50 {
		return nil, nil, errors.New("use at most 50 total evidence and counterexample citations")
	}
	resolvedEv := make([]InsightEvidence, len(evidence))
	var resolvedCounter []InsightEvidence
	if len(counterexamples) > 0 {
		resolvedCounter = make([]InsightEvidence, len(counterexamples))
	}
	type citationKey struct {
		project, source, session, turn, id string
	}
	err := s.view(func(db *pebble.DB) error {
		seen := make(map[citationKey]bool, len(evidence)+len(counterexamples))
		resolveOne := func(ref InsightEvidence) (InsightEvidence, record, error) {
			if strings.TrimSpace(ref.Project) == "" {
				ref.Project = defaultProject
			}
			if lockToDefaultProject && ref.Project != defaultProject {
				return InsightEvidence{}, record{}, errors.New("citation project_id must match the MCP server project")
			}
			ref.Proof = action.Redact(strings.Join(strings.Fields(ref.Proof), " "))
			if len(ref.Proof) > 512 {
				return InsightEvidence{}, record{}, errors.New("citation proof must be at most 512 bytes")
			}
			if !action.ValidID(ref.Project) || !action.ValidSource(ref.Source) || !action.ValidID(ref.Session) || !action.ValidID(ref.Turn) || !action.ValidID(ref.ID) {
				return InsightEvidence{}, record{}, errors.New("invalid citation reference")
			}
			ck := citationKey{ref.Project, ref.Source, ref.Session, ref.Turn, ref.ID}
			if seen[ck] {
				return InsightEvidence{}, record{}, errors.New("duplicate citation reference")
			}
			seen[ck] = true
			var row record
			ok, err := get(db, key("event", ref.Project, ref.Source, ref.Session, ref.ID), &row)
			if err != nil {
				return InsightEvidence{}, record{}, err
			}
			if !ok || row.Turn != ref.Turn || row.Type == action.UsageOnly {
				return InsightEvidence{}, record{}, errors.New("citation does not match a visible message in project " + ref.Project)
			}
			return ref, row, nil
		}

		hasVerifiedProvenance := false
		for i, ref := range evidence {
			res, row, err := resolveOne(ref)
			if err != nil {
				return err
			}
			if (row.Type == action.User && !isSyntheticReviewDump(row.Content)) || res.Proof != "" {
				hasVerifiedProvenance = true
			}
			resolvedEv[i] = res
		}
		if !hasVerifiedProvenance {
			return errors.New("insight evidence must cite >=1 human user request or carry a concrete reproduction proof (unverified review dumps are rejected)")
		}
		for i, ref := range counterexamples {
			res, _, err := resolveOne(ref)
			if err != nil {
				return err
			}
			resolvedCounter[i] = res
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return resolvedEv, resolvedCounter, nil
}
