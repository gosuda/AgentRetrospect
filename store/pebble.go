// Package store persists local review data as JSON keys and values in Pebble.
package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/cockroachdb/pebble/v2"
)

// Store retains a path, not an open database. Release the process lock before
// waiting for a prompt, polling a directory or decoding the next file.
type Store struct{ path string }

func Open(dir string) (Store, error) {
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return Store{}, err
		}
		dir = filepath.Join(base, "AgentRetrospect")
	}
	path, err := filepath.Abs(filepath.Join(dir, "pebble"))
	if err != nil {
		return Store{}, err
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return Store{}, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return Store{}, err
	}
	for p := path; ; p = filepath.Dir(p) {
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			return Store{}, errors.New("choose a data directory outside Git working trees")
		} else if !os.IsNotExist(err) {
			return Store{}, err
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	return Store{path}, nil
}

var ErrBusy = errors.New("database busy")

// Keep WAL recovery progress out of ordinary CLI output. Preserve Pebble's
// error and fatal handling.
type databaseLogger struct{ pebble.Logger }

func (databaseLogger) Infof(format string, args ...any) {
	if slog.Default().Enabled(context.Background(), slog.LevelDebug) {
		slog.Debug(fmt.Sprintf(format, args...))
	}
}

func (s Store) withDB(opts *pebble.Options, fn func(*pebble.DB) error) error {
	opts.Logger = databaseLogger{pebble.DefaultLogger}
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		db, err := pebble.Open(s.path, opts)
		if err == nil {
			return errors.Join(fn(db), db.Close())
		}
		if errors.Is(err, pebble.ErrDBDoesNotExist) && opts.ReadOnly {
			opts.ReadOnly = false // first invocation initializes the directory
			continue
		}
		// Windows uses ERROR_SHARING_VIOLATION for an occupied LOCK file.
		busy := errors.Is(err, syscall.EAGAIN) || (runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(32)))
		if !busy {
			return err
		}
		if time.Now().After(deadline) {
			return ErrBusy
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (s Store) view(fn func(*pebble.DB) error) error {
	return s.withDB(&pebble.Options{ReadOnly: true}, fn)
}

func (s Store) update(fn func(*pebble.Batch) error) error {
	return s.withDB(&pebble.Options{}, func(db *pebble.DB) error {
		batch := db.NewIndexedBatch()
		defer batch.Close()
		if err := fn(batch); err != nil {
			return err
		}
		if batch.Count() == 0 {
			return nil
		}
		return batch.Commit(pebble.Sync)
	})
}

// JSON arrays preserve boundaries even when a project or session contains
// quotes, path separators, or another identifier as a prefix.
func key(parts ...string) []byte {
	data, _ := json.Marshal(parts) // []string is always JSON-encodable
	return data
}

// All children start with the same tuple followed by ',' instead of ']'.
func bounds(parts ...string) *pebble.IterOptions {
	lo := key(parts...)
	lo[len(lo)-1] = ','
	hi := bytes.Clone(lo)
	hi[len(hi)-1]++
	return &pebble.IterOptions{LowerBound: lo, UpperBound: hi}
}

func scan(r pebble.Reader, prefix []string, fn func(k, v []byte) error) error {
	it, err := r.NewIter(bounds(prefix...))
	if err != nil {
		return err
	}
	defer it.Close()
	for valid := it.First(); valid; valid = it.Next() {
		v, err := it.ValueAndErr()
		if err != nil {
			return err
		}
		if err := fn(it.Key(), v); err != nil {
			return err
		}
	}
	return it.Error()
}

func get(r pebble.Reader, k []byte, dst any) (bool, error) {
	data, closer, err := r.Get(k)
	if errors.Is(err, pebble.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer closer.Close()
	if err := json.Unmarshal(data, dst); err != nil {
		return false, errors.New("invalid stored JSON value")
	}
	return true, nil
}

func put(b *pebble.Batch, k []byte, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return b.Set(k, data, nil)
}
