package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// CanonicalPath resolves symlinks on existing ancestors and normalizes drive
// letter casing on Windows so path map keys match across CLI and MCP invocations.
func CanonicalPath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("empty path")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	clean := filepath.Clean(abs)
	var suffix []string
	cur := clean
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			clean = filepath.Clean(resolved)
			break
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
	}
	if runtime.GOOS == "windows" && len(clean) >= 2 && clean[1] == ':' && clean[0] >= 'a' && clean[0] <= 'z' {
		clean = strings.ToUpper(clean[:1]) + clean[1:]
	}
	return clean, nil
}

// PathKey returns an OS-appropriate comparison key (case-folded on Windows).
func PathKey(canonicalPath string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(canonicalPath)
	}
	return canonicalPath
}

func SameOrWithinPath(base, target string) bool {
	rel, err := filepath.Rel(PathKey(base), PathKey(target))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func ConfinePath(root string, parts ...string) (string, error) {
	canonRoot, err := CanonicalPath(root)
	if err != nil {
		return "", err
	}
	joined := filepath.Join(append([]string{canonRoot}, parts...)...)
	canonTarget, err := CanonicalPath(joined)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(PathKey(canonRoot), PathKey(canonTarget))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("path escapes confined root")
	}
	return canonTarget, nil
}

// WriteAtomic writes data to a unique temporary file in path's parent directory,
// flushes it with Sync, sets mode, and atomically renames it over path.
func WriteAtomic(path string, data []byte, perm os.FileMode) error {
	dirPerm := os.FileMode(0755)
	if perm <= 0600 {
		dirPerm = 0700
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".retrospect-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	_, writeErr := tmp.Write(data)
	var syncErr error
	if writeErr == nil {
		syncErr = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	if err := os.Chmod(name, perm); err != nil {
		return err
	}
	if err := renameWithRetry(name, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// LinkNewAtomic publishes a newly created file only if path does not yet exist.
func LinkNewAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".retrospect-new-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	var syncErr error
	if writeErr == nil {
		syncErr = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), perm); err != nil {
		return err
	}
	return os.Link(tmp.Name(), path)
}

func renameWithRetry(src, dst string) error {
	var err error
	for attempt := range 6 {
		if err = os.Rename(src, dst); err == nil {
			return nil
		}
		if runtime.GOOS != "windows" {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * 8 * time.Millisecond)
	}
	return err
}

var ErrLockBusy = errors.New("local state lock busy")

// WithFileLock serializes writers across processes using an exclusive lock file
// while keeping readers completely lock-free.
func WithFileLock(lockPath string, timeout time.Duration, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0700); err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			release := func() error {
				closeErr := f.Close()
				rmErr := os.Remove(lockPath)
				if errors.Is(rmErr, os.ErrNotExist) {
					rmErr = nil
				}
				return errors.Join(closeErr, rmErr)
			}
			runErr := fn()
			return errors.Join(runErr, release())
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		// Recover orphaned lock files left behind by a killed process (>30s old).
		// On Windows, os.Remove fails with sharing violation if the holder is still alive.
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > 30*time.Second {
			_ = os.Remove(lockPath)
		}
		if time.Now().After(deadline) {
			return ErrLockBusy
		}
		time.Sleep(15 * time.Millisecond)
	}
}
