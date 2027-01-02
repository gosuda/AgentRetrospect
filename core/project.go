package core

import (
	"net/url"
	"path"
	"slices"
	"strings"
)

var monorepoDomains = []string{
	"web", "net", "ipc", "storage", "crypto",
	"ai", "devtools", "corp", "third_party", "experimental",
}

func IsMonorepoDomain(seg string) bool {
	return slices.Contains(monorepoDomains, seg)
}

func IsGosudaMonorepoRemote(remote string) bool {
	r := strings.ToLower(strings.TrimSpace(remote))
	return strings.HasSuffix(r, "/gosuda/0")
}

// ParseRemoteURL extracts only lowercase "<host>/<owner>/<repo>", stripping
// credentials, schemes, query parameters, and ".git" suffixes.
func ParseRemoteURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || IsLocalPath(s) {
		return ""
	}
	if !strings.Contains(s, "://") {
		host, repo, ok := strings.Cut(s, ":")
		if !ok || !strings.Contains(host, "@") {
			return ""
		}
		s = "ssh://" + host + "/" + repo
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || u.Path == "" {
		return ""
	}
	repo := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	if repo == "" {
		return ""
	}
	id := strings.ToLower(u.Hostname()) + "/" + repo
	if !ValidID(id) {
		return ""
	}
	return id
}

// MonorepoPrefix normalizes a relative path under gosuda/0 to "//<domain>/<unit>".
func MonorepoPrefix(rel string) string {
	norm := strings.Trim(strings.ReplaceAll(strings.TrimSpace(rel), `\`, "/"), "/")
	if norm == "" {
		return ""
	}
	cleaned := path.Clean(norm)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return ""
	}
	parts := strings.Split(cleaned, "/")
	if len(parts) < 2 || !IsMonorepoDomain(parts[0]) {
		return ""
	}
	depth := 2
	if (parts[0] == "experimental" || (parts[0] == "ipc" && parts[1] == "hqq")) && len(parts) >= 3 {
		depth = 3
	}
	prefix := "//" + strings.Join(parts[:depth], "/")
	if !ValidID(prefix) {
		return ""
	}
	return prefix
}

func IsLocalPath(raw string) bool {
	s := strings.TrimSpace(raw)
	if len(s) >= 3 && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) && s[1] == ':' && (s[2] == '/' || s[2] == '\\') {
		return true
	}
	if strings.HasPrefix(s, `\\`) {
		return true
	}
	if strings.HasPrefix(s, "//") {
		rest := strings.TrimPrefix(s, "//")
		first, _, _ := strings.Cut(rest, "/")
		return !IsMonorepoDomain(first)
	}
	return strings.HasPrefix(s, "/") || strings.Contains(s, `\`)
}

func IsScratchProject(raw string) bool {
	norm := strings.ToLower(strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/"))
	return norm == "tmp" || norm == "temp" || norm == "/tmp" || norm == "/private/tmp" || norm == "/var/tmp" ||
		strings.HasPrefix(norm, "/tmp/") || strings.HasPrefix(norm, "/private/tmp/") ||
		strings.HasPrefix(norm, "/var/tmp/") || strings.HasPrefix(norm, "/var/folders/") ||
		strings.Contains(norm, "/appdata/local/temp") ||
		strings.HasPrefix(norm, "agy:")
}

func ProjectSlug(projectID string) string {
	s := strings.TrimSpace(projectID)
	if ValidSlug(s) {
		return s
	}
	norm := strings.TrimSuffix(strings.TrimRight(strings.ReplaceAll(s, `\`, "/"), "/"), ".git")
	if idx := strings.LastIndexByte(norm, '/'); idx >= 0 && idx+1 < len(norm) {
		norm = norm[idx+1:]
	}
	if idx := strings.LastIndexByte(norm, ':'); idx >= 0 && idx+1 < len(norm) {
		norm = norm[idx+1:]
	}
	norm = strings.ToLower(norm)
	var b strings.Builder
	lastDash := false
	for _, r := range norm {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := b.String()
	for strings.Contains(out, "..") {
		out = strings.ReplaceAll(out, "..", "-")
	}
	out = strings.Trim(out, "._-")
	if len(out) > 64 {
		out = strings.Trim(out[:64], "._-")
	}
	if !ValidSlug(out) {
		return "project"
	}
	return out
}

// CanonicalProjectID normalizes a Git URL, monorepo path, or local filesystem
// path into a portable identifier without leaking workstation paths.
func CanonicalProjectID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if remote := ParseRemoteURL(trimmed); remote != "" {
		return remote
	}
	s := Redact(trimmed)
	if strings.HasPrefix(s, "//") {
		if mp := MonorepoPrefix(strings.TrimPrefix(s, "//")); mp != "" {
			return mp
		}
	}
	if IsLocalPath(s) {
		norm := strings.Trim(strings.ReplaceAll(s, `\`, "/"), "/")
		parts := strings.Split(norm, "/")
		for i := 0; i+2 < len(parts); i++ {
			base := strings.ToLower(parts[i])
			if (base == "gosuda-0" || base == "0") && IsMonorepoDomain(parts[i+1]) {
				if mp := MonorepoPrefix(strings.Join(parts[i+1:], "/")); mp != "" {
					return mp
				}
			}
		}
		return ProjectSlug(s)
	}
	norm := strings.TrimSuffix(strings.Trim(strings.ReplaceAll(s, `\`, "/"), "/"), ".git")
	if !ValidID(norm) {
		return ProjectSlug(s)
	}
	return norm
}

func IsOrgProject(id, org string) bool {
	if org == "gosuda" && strings.HasPrefix(id, "//") {
		return MonorepoPrefix(strings.TrimPrefix(id, "//")) == id
	}
	repo, ok := strings.CutPrefix(id, "github.com/"+org+"/")
	return ok && ValidSlug(strings.ToLower(repo))
}
