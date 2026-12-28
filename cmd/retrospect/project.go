package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/store"
)

// Only retain the repository host and path, never credentials or query strings.
func remoteIdentity(ctx context.Context, path string) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "git", "-C", path, "config", "--get", "remote.origin.url").Output()
	if err != nil {
		return ""
	}
	raw := strings.TrimSpace(string(data))
	if !strings.Contains(raw, "://") {
		host, repo, ok := strings.Cut(raw, ":")
		if !ok || !strings.Contains(host, "@") {
			return ""
		}
		raw = "ssh://" + host + "/" + repo
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Path == "" {
		return ""
	}
	repo := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	if repo == "" {
		return ""
	}
	id := strings.ToLower(u.Hostname()) + "/" + repo
	if !action.ValidID(id) {
		return ""
	}
	return id
}

func projectIdentity(ctx context.Context, db store.Store, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 1 && args[0] == "list" {
		entries, err := db.Workspaces()
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(entries)
	}
	if len(args) != 3 || (args[0] != "register" && args[0] != "alias") || !action.ValidID(args[1]) {
		return errors.New("use project list or project register|alias ID PATH")
	}
	path, err := filepath.Abs(args[2])
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		// A foreign workspace may only exist in the imported transcript.
		if args[0] != "alias" || !os.IsNotExist(err) || !absoluteWorkspace(args[2]) {
			return err
		}
		path = args[2]
	}
	if args[0] == "alias" && absoluteWorkspace(args[2]) && !filepath.IsAbs(args[2]) {
		path = args[2]
		info = nil
	}
	if (info != nil && !info.IsDir()) || !action.ValidID(path) {
		return errors.New("expected a workspace directory")
	}
	w := store.Workspace{Project: args[1], Path: path}
	if info != nil {
		w.Remote = remoteIdentity(ctx, path)
	}
	entries, err := db.Workspaces()
	if err != nil {
		return err
	}
	if ids := w.Candidates(entries); len(ids) > 0 {
		fmt.Fprintf(out, "Projects with the same Git remote: %q\n", ids)
	}
	if _, err := fmt.Fprintf(out, "Map %q to %q for future imports without --project? [yes/no] ", path, w.Project); err != nil {
		return err
	}
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && err != io.EOF {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(answer), "yes") {
		return nil
	}
	return db.Register(w, args[0] == "alias")
}

func absoluteWorkspace(path string) bool {
	return strings.HasPrefix(path, "/") || strings.HasPrefix(path, "\\\\") || len(path) >= 3 && path[1] == ':' && (path[2] == '/' || path[2] == '\\')
}
