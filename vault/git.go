package vault

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/core"
)

const (
	DefaultTrunkURL    = "https://github.com/gosuda/0.git"
	DefaultTrunkRef    = "refs/suda/main"
	DefaultPublishURL  = "https://github.com/gosuda/1.git"
	DefaultVaultPrefix = "corp/retrospect-insights"
)

func ensureBareCache(ctx context.Context, cacheDir string) error {
	if _, err := os.Stat(filepath.Join(cacheDir, "HEAD")); err == nil {
		return nil
	}
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, "git", "init", "--bare", "--quiet", cacheDir).CombinedOutput()
	if err != nil {
		return fmt.Errorf("init bare git cache: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func gitInBare(ctx context.Context, cacheDir string, extraEnv []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir=" + cacheDir}, args...)...)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("git %s: %w (%s)", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// PullOrgTrunk fetches only the organization rule subtree via a blobless bare cache,
// requiring zero local monorepo checkout.
func (v Vault) PullOrgTrunk(ctx context.Context, cacheDir, trunkURL, trunkRef, vaultPrefix, org string) (pulled bool, trunkCommit, note string, err error) {
	if !core.ValidSlug(org) {
		return false, "", "", errors.New("invalid org slug")
	}
	// The remote configuration and target ref are shared by all pulls using this cache.
	err = core.WithFileLock(filepath.Join(cacheDir, "retrospect.lock"), 5*time.Second, func() error {
		var pullErr error
		pulled, trunkCommit, note, pullErr = v.pullOrgTrunk(ctx, cacheDir, trunkURL, trunkRef, vaultPrefix, org)
		return pullErr
	})
	return pulled, trunkCommit, note, err
}

func (v Vault) pullOrgTrunk(ctx context.Context, cacheDir, trunkURL, trunkRef, vaultPrefix, org string) (pulled bool, trunkCommit, note string, err error) {
	if err := ensureBareCache(ctx, cacheDir); err != nil {
		return false, "", "", err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for _, kv := range [][2]string{
		{"remote.trunk.url", trunkURL},
		{"remote.trunk.promisor", "true"},
		{"remote.trunk.partialclonefilter", "blob:none"},
	} {
		if _, err := gitInBare(fetchCtx, cacheDir, nil, "config", kv[0], kv[1]); err != nil {
			return false, "", "", err
		}
	}
	refspec := fmt.Sprintf("+%s:refs/remotes/trunk/target", trunkRef)
	if _, err := gitInBare(fetchCtx, cacheDir, nil, "fetch", "--quiet", "--no-tags", "--filter=blob:none", "trunk", refspec); err != nil {
		return false, "", "", fmt.Errorf("fetch %s (%s): %w", trunkURL, trunkRef, err)
	}
	shaOut, err := gitInBare(fetchCtx, cacheDir, nil, "rev-parse", "--verify", "refs/remotes/trunk/target^{commit}")
	if err != nil {
		return false, "", "", err
	}
	trunkCommit = strings.TrimSpace(string(shaOut))

	cleanPrefix := strings.Trim(path.Clean(strings.ReplaceAll(vaultPrefix, `\`, "/")), "/")
	treePath := cleanPrefix + "/" + org
	// An empty listing, unlike a failed rev-parse, confirms deletion of the last rule.
	tree, err := gitInBare(fetchCtx, cacheDir, nil, "ls-tree", "-z", trunkCommit, "--", treePath)
	if err != nil {
		return false, trunkCommit, "", err
	}
	var files map[string][]byte
	if len(tree) != 0 {
		tarBytes, err := gitInBare(fetchCtx, cacheDir, nil, "archive", "--format=tar", trunkCommit+":"+treePath)
		if err != nil {
			return false, trunkCommit, "", err
		}
		files, err = readOrgTar(tarBytes, org)
		if err != nil {
			return false, trunkCommit, "", err
		}
	} else {
		note = fmt.Sprintf("%s not present on %s", treePath, trunkRef)
	}

	snapshot := filepath.Join(cacheDir, "retrospect", v.storageKey()+"-"+org+".json")
	source := sha256.Sum256([]byte(strings.Join([]string{trunkURL, trunkRef, treePath}, "\x00")))
	err = v.withWriteLock(false, func() error {
		return v.reconcileOrg(snapshot, org, hex.EncodeToString(source[:]), files)
	})
	return len(tree) != 0 && err == nil, trunkCommit, note, err
}

// Only these exact slash-separated paths are managed, both in the archive and
// when processing a previous snapshot. Never clean an alias into a rule path.
func orgRulePath(name string) (scope, topic, id string, ok bool) {
	folder, rest, _ := strings.Cut(name, "/")
	topic, file, _ := strings.Cut(rest, "/")
	id, ok = strings.CutSuffix(file, ".json")
	if !ok || !core.ValidSlug(topic) || !core.ValidSlug(id) {
		return "", "", "", false
	}
	switch folder {
	case "global":
		scope = core.ScopeGlobal
	case "traits":
		scope = core.ScopeTrait
	case "projects":
		scope = core.ScopeProject
	default:
		return "", "", "", false
	}
	return scope, topic, id, true
}

func readOrgTar(tarBytes []byte, org string) (map[string][]byte, error) {
	files := make(map[string][]byte)
	tr := tar.NewReader(bytes.NewReader(tarBytes))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}
		if err != nil {
			return nil, err
		}
		scope, topic, id, ok := orgRulePath(hdr.Name)
		if !ok {
			continue
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			return nil, fmt.Errorf("remote rule %q is not a regular file", hdr.Name)
		}
		if hdr.Size < 0 || hdr.Size > 2<<20 {
			return nil, fmt.Errorf("remote vault entry %q exceeds 2 MiB limit", hdr.Name)
		}
		data := make([]byte, hdr.Size)
		if _, err := io.ReadFull(tr, data); err != nil {
			return nil, fmt.Errorf("remote vault entry %q: %w", hdr.Name, err)
		}
		if _, err := decodeRule(data, hdr.Name, org, scope, topic, id); err != nil {
			return nil, err
		}
		files[hdr.Name] = data
	}
}

// Keep only path and digest metadata in the private cache, not rule prose or URLs.
type orgSnapshot struct {
	Source string            `json:"source"`
	Files  map[string]string `json:"files"`
}

func (v Vault) reconcileOrg(snapshot, org, source string, files map[string][]byte) (err error) {
	var previous orgSnapshot
	raw, err := os.ReadFile(snapshot)
	if err == nil {
		if err := json.Unmarshal(raw, &previous); err != nil {
			return fmt.Errorf("read org snapshot: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// A missing subtree on a different repository, ref or prefix is not a deletion.
	if files == nil && source != previous.Source {
		return nil
	}
	if len(previous.Files) == 0 && len(files) == 0 {
		return nil
	}
	if err := os.MkdirAll(v.root, 0755); err != nil {
		return err
	}
	root, err := os.OpenRoot(v.root)
	if err != nil {
		return err
	}
	defer root.Close()

	// Install all validated replacements before pruning. Restore earlier files
	// if any write, removal, or snapshot publication fails.
	undo := make(map[string][]byte)
	defer func() {
		if err != nil {
			for dest, data := range undo {
				err = errors.Join(err, replaceOrgRule(root, dest, data))
			}
		}
	}()
	apply := func(name string, data []byte) error {
		dest := filepath.Join(org, filepath.FromSlash(name))
		resolved, err := core.ConfinePath(v.root, dest)
		if err != nil {
			return err
		}
		if core.PathKey(resolved) != core.PathKey(filepath.Join(v.root, dest)) {
			return fmt.Errorf("org rule path %q crosses a symlink", dest)
		}
		before, err := root.ReadFile(dest)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if bytes.Equal(before, data) {
			return nil
		}
		// Preserve local edits when the corresponding remote file disappears.
		if data == nil && fmt.Sprintf("%x", sha256.Sum256(before)) != previous.Files[name] {
			return nil
		}
		if err := replaceOrgRule(root, dest, data); err != nil {
			return err
		}
		undo[dest] = before
		return nil
	}
	next := orgSnapshot{Source: source, Files: make(map[string]string, len(files))}
	for name, data := range files {
		if err := apply(name, data); err != nil {
			return err
		}
		next.Files[name] = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	for name := range previous.Files {
		if _, ok := next.Files[name]; ok {
			continue
		}
		if _, _, _, ok := orgRulePath(name); !ok {
			return fmt.Errorf("invalid path in org snapshot: %q", name)
		}
		if err := apply(name, nil); err != nil {
			return err
		}
	}
	if previous.Source == source && maps.Equal(previous.Files, next.Files) {
		return nil
	}
	raw, err = json.Marshal(next)
	if err != nil {
		return err
	}
	return core.WriteAtomic(snapshot, raw, 0600)
}

func replaceOrgRule(root *os.Root, dest string, data []byte) error {
	if data == nil {
		return root.Remove(dest)
	}
	if err := root.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	tmp := dest + "." + rand.Text() + ".tmp"
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	var syncErr error
	if writeErr == nil {
		syncErr = f.Sync()
	}
	if err := errors.Join(writeErr, syncErr, f.Close()); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, dest); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

// PublishTelemetry commits and pushes only the single privacy-verified telemetry
// JSON blob onto trunkCommit without touching any other repository paths.
func PublishTelemetry(ctx context.Context, cacheDir, publishURL, trunkCommit, vaultPrefix string, snap core.TelemetrySnapshot) (status, landRef, commitSHA string, err error) {
	if err := snap.VerifySafe(); err != nil {
		return "", "", "", err
	}
	pushCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	baseTreeOut, err := gitInBare(pushCtx, cacheDir, nil, "rev-parse", trunkCommit+"^{tree}")
	if err != nil {
		return "", "", "", err
	}
	baseTree := strings.TrimSpace(string(baseTreeOut))

	tmpIndex := filepath.Join(cacheDir, fmt.Sprintf("index.%s.%s.tmp", snap.User, rand.Text()))
	defer os.Remove(tmpIndex)
	idxEnv := []string{"GIT_INDEX_FILE=" + tmpIndex}
	if _, err := gitInBare(pushCtx, cacheDir, idxEnv, "read-tree", trunkCommit); err != nil {
		return "", "", "", err
	}

	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return "", "", "", err
	}
	hashCmd := exec.CommandContext(pushCtx, "git", "--git-dir="+cacheDir, "hash-object", "-w", "--stdin")
	hashCmd.Stdin = bytes.NewReader(append(raw, '\n'))
	blobOut, err := hashCmd.Output()
	if err != nil {
		return "", "", "", fmt.Errorf("hash telemetry blob: %w", err)
	}

	cleanPrefix := strings.Trim(path.Clean(strings.ReplaceAll(vaultPrefix, `\`, "/")), "/")
	userPrefix := cleanPrefix + "/" + snap.User
	repoPath := userPrefix + "/telemetry/" + snap.SnapshotID + ".json"
	if _, err := gitInBare(pushCtx, cacheDir, idxEnv, "update-index", "--add", "--cacheinfo", "100644", strings.TrimSpace(string(blobOut)), repoPath); err != nil {
		return "", "", "", err
	}

	newTreeOut, err := gitInBare(pushCtx, cacheDir, idxEnv, "write-tree")
	if err != nil {
		return "", "", "", err
	}
	newTree := strings.TrimSpace(string(newTreeOut))
	if newTree == baseTree {
		return "up_to_date", "", "", nil
	}

	h := sha1.Sum([]byte(fmt.Sprintf("%s:%s:%s", snap.User, trunkCommit, newTree)))
	changeID := "I" + hex.EncodeToString(h[:])
	msg := fmt.Sprintf("%s: sync aggregate telemetry\n\nChange-Id: %s\n", userPrefix, changeID)

	authorEnv := append(slices.Clone(idxEnv),
		"GIT_AUTHOR_NAME="+snap.User,
		"GIT_AUTHOR_EMAIL="+snap.User+"@users.noreply.github.com",
		"GIT_COMMITTER_NAME="+snap.User,
		"GIT_COMMITTER_EMAIL="+snap.User+"@users.noreply.github.com",
	)
	commitCmd := exec.CommandContext(pushCtx, "git", "--git-dir="+cacheDir, "commit-tree", newTree, "-p", trunkCommit)
	commitCmd.Env = append(os.Environ(), authorEnv...)
	commitCmd.Stdin = strings.NewReader(msg)
	commitOut, err := commitCmd.CombinedOutput()
	if err != nil {
		return "", "", "", fmt.Errorf("commit-tree: %w (%s)", err, strings.TrimSpace(string(commitOut)))
	}
	commitSHA = strings.TrimSpace(string(commitOut))

	wsRef := fmt.Sprintf("refs/ws/%s/retrospect-sync", snap.User)
	landRef = fmt.Sprintf("refs/heads/land/retrospect-sync-%s", snap.User)
	lsOut, err := gitInBare(pushCtx, cacheDir, nil, "ls-remote", publishURL, wsRef, landRef)
	if err != nil {
		return "", "", "", fmt.Errorf("ls-remote %s: %w", publishURL, err)
	}
	remoteTips := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(lsOut)), "\n") {
		if sha, ref, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok {
			remoteTips[ref] = sha
		}
	}
	pushArgs := []string{
		"push", "--quiet", "--atomic",
		fmt.Sprintf("--force-with-lease=%s:%s", wsRef, remoteTips[wsRef]),
		"--force-with-lease=" + landRef + ":",
		publishURL,
		commitSHA + ":" + wsRef,
		commitSHA + ":" + landRef,
	}
	if _, err := gitInBare(pushCtx, cacheDir, nil, pushArgs...); err != nil {
		return "", "", "", err
	}
	return "land_requested", landRef, commitSHA, nil
}
