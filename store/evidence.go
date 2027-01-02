package store

import (
	"errors"
	"strings"

	"github.com/cockroachdb/pebble/v2"
	"github.com/gosuda/AgentRetrospect/action"
)

// InsightEvidence identifies a visible message in a named project for 2nd-stage distillation.
// Proof is the submitter's account of a reproduction check, not a verified result.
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

// HumanRequest excludes automated review dumps and tool-only audit sources,
// including synthetic user rows imported by older readers.
func HumanRequest(e action.Event) bool {
	return e.Type == action.User && e.Source != "webjjonku" && !isSyntheticReviewDump(e.Content)
}

type CitationPolicy int

const (
	LiveJudgment CitationPolicy = iota
	StagedJudgment
	ProjectProposal
)

// VerifyInsightCitations resolves 1-50 supporting evidence and optional counterexample
// references in a single Pebble snapshot, rejects duplicates across both lists, and
// requires a human request or a verifier's reported reproduction. A proof
// string is a note, not an execution result or approval.
func (s Store) VerifyInsightCitations(defaultProject string, policy CitationPolicy, evidence, counterexamples []InsightEvidence) ([]InsightEvidence, []InsightEvidence, error) {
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
			if policy == ProjectProposal && ref.Project != defaultProject {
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

		var human, reported bool
		for i, ref := range evidence {
			res, row, err := resolveOne(ref)
			if err != nil {
				return err
			}
			human = human || HumanRequest(row.Event)
			reported = reported || (row.Source != "webjjonku" && row.Type == action.Assistant && res.Proof != "")
			resolvedEv[i] = res
		}
		if !human && !reported {
			return errors.New("cite a human request or stage a verifier report with a reproduction note")
		}
		if !human && policy != StagedJudgment && policy != ProjectProposal {
			return errors.New("a proof note is not a verified run; use --stage and review before activation")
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
