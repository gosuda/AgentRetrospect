package vault

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	treeSpec := trunkCommit + ":" + cleanPrefix + "/" + org
	if _, err := gitInBare(fetchCtx, cacheDir, nil, "rev-parse", "--verify", "-q", treeSpec); err != nil {
		return false, trunkCommit, fmt.Sprintf("%s/%s not yet landed on %s; keeping local vault", cleanPrefix, org, trunkRef), nil
	}
	tarBytes, err := gitInBare(fetchCtx, cacheDir, nil, "archive", "--format=tar", treeSpec)
	if err != nil {
		return false, trunkCommit, "", err
	}
	if err := v.extractOrgTar(tarBytes, org); err != nil {
		return false, trunkCommit, "", err
	}
	return true, trunkCommit, "", nil
}

func (v Vault) extractOrgTar(tarBytes []byte, org string) error {
	if err := os.MkdirAll(v.root, 0755); err != nil {
		return err
	}
	root, err := os.OpenRoot(v.root)
	if err != nil {
		return err
	}
	defer root.Close()

	tr := tar.NewReader(bytes.NewReader(tarBytes))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		if hdr.Size < 0 || hdr.Size > 2<<20 {
			return fmt.Errorf("remote vault entry %q exceeds 2 MiB limit", hdr.Name)
		}
		cleanRel := path.Clean(strings.TrimPrefix(strings.ReplaceAll(hdr.Name, `\`, "/"), "/"))
		parts := strings.Split(cleanRel, "/")
		// Accept <scope>/<topic>/<id>.json rule files only.
		if len(parts) != 3 || (parts[0] != "global" && parts[0] != "traits" && parts[0] != "projects") ||
			!core.ValidSlug(parts[1]) || !strings.HasSuffix(parts[2], ".json") || !core.ValidSlug(strings.TrimSuffix(parts[2], ".json")) {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, hdr.Size+1))
		if err != nil || int64(len(data)) > hdr.Size {
			return fmt.Errorf("remote vault entry %q size mismatch", hdr.Name)
		}
		dest := filepath.Join(org, parts[0], parts[1], parts[2])
		if err := root.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		tmp := dest + "." + rand.Text() + ".tmp"
		f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err != nil {
			return err
		}
		_, wErr := f.Write(data)
		var sErr error
		if wErr == nil {
			sErr = f.Sync()
		}
		cErr := f.Close()
		if err := errors.Join(wErr, sErr, cErr); err != nil {
			_ = root.Remove(tmp)
			return err
		}
		if err := root.Rename(tmp, dest); err != nil {
			_ = root.Remove(tmp)
			return err
		}
	}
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
