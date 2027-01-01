// Package skill shares host workflows with MCP prompt clients.
package skill

import (
	_ "embed"
	"errors"
	"regexp"
	"strings"
)

//go:embed agent-retrospect-pr/SKILL.md
var assessment string

var pullURL = regexp.MustCompile(`^https://github\.com/[a-zA-Z0-9-]+/[a-zA-Z0-9_.-]+/pull/[1-9][0-9]*/?$`)

// AssessPR prepares a prompt without reading GitHub or exporting project data.
func AssessPR(url string) (string, error) {
	if !pullURL.MatchString(url) || strings.Contains(url, "/../") || strings.Contains(url, "/./") {
		return "", errors.New("expected https://github.com/OWNER/REPO/pull/NUMBER")
	}
	return "Assess " + strings.TrimSuffix(url, "/") + "\n\n" + assessment, nil
}
