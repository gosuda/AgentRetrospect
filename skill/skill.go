// Package skill distributes the agent playbook and builds minimal handoffs.
package skill

import (
	_ "embed"
	"errors"
	"os"
	"path/filepath"

	"github.com/gosuda/AgentRetrospect/action"
)

//go:embed agent-retrospect/SKILL.md
var Instructions string

// Install never overwrites local edits to an existing skill.
func Install(root string) error {
	if root == "" {
		return errors.New("choose a skills directory")
	}
	dir := filepath.Join(root, "agent-retrospect")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "SKILL.md"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(Instructions)
	return errors.Join(err, f.Close())
}

type Plan struct {
	Pattern string `json:"pattern_id"`
	Action  string `json:"action"`
	Plan    string `json:"plan"`
}

// Brief omits private rationale, transcript excerpts and superseded decisions.
func Brief(history []action.Decision) []Plan {
	plans := []Plan{}
	seen := make(map[string]bool)
	for i := len(history) - 1; i >= 0; i-- {
		h := history[i]
		if seen[h.Pattern] {
			continue
		}
		seen[h.Pattern] = true
		if h.Action == "try" || h.Action == "revise" || h.Action == "keep" {
			plans = append(plans, Plan{h.Pattern, h.Action, h.Plan})
		}
	}
	return plans
}
