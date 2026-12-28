package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/adapter"
	"github.com/gosuda/AgentRetrospect/store"
)

type collector struct {
	db                      store.Store
	source, project, format string
	out, warnings           io.Writer
	diagnostics             string
}

func (c collector) read(r io.Reader) error {
	_, err := c.ingest(r, nil)
	return err
}

func (c collector) ingest(r io.Reader, snapshot *io.LimitedReader) (store.Counts, error) {
	var events []action.Event
	info, err := adapter.Inspect(c.source, c.format, r, func(e action.Event) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		return store.Counts{}, err
	}
	if snapshot != nil && snapshot.N != 0 {
		return store.Counts{}, io.ErrUnexpectedEOF
	}
	counts, err := c.db.Import(c.source, c.project, events)
	if err != nil {
		return store.Counts{}, err
	}
	if c.diagnostics == "json" {
		scope := "input"
		if snapshot != nil {
			scope = "decoded_segment"
		}
		return counts, json.NewEncoder(c.out).Encode(struct {
			Source string `json:"source"`
			Scope  string `json:"scope"`
			adapter.Diagnostics
			Imported  int `json:"imported"`
			Duplicate int `json:"duplicate"`
			Skipped   int `json:"skipped"`
		}{c.source, scope, info, counts.Added, counts.Duplicate, counts.Skipped})
	}
	if c.warnings != nil {
		for _, warning := range info.Warnings {
			fmt.Fprintf(c.warnings, "%s: %s\n", c.source, warning)
		}
	}
	_, err = fmt.Fprintf(c.out, "added=%d duplicate=%d skipped=%d\n", counts.Added, counts.Duplicate, counts.Skipped)
	return counts, err
}

func (c collector) file(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return c.read(f)
}

// Watch complete snapshots, not agent internals. Retry a partially appended
// file next poll, and don't pin an offset across rotations or truncations.
type stamp struct {
	size      int64
	modified  time.Time
	digest    [32]byte
	resumable bool
}

// A running watcher can resume stateless v1 streams. Verify the entire
// committed prefix before skipping it, even after rotation or in-place edits.
// Native parsers need their session state, so replay those snapshots.
func (c collector) snapshot(path string, old stamp, next *stamp) error {
	reader, err := adapter.Resolve(c.source, c.format)
	if err != nil {
		return err
	}
	if !reader.Resumable {
		return c.file(path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if old.resumable && next.size > old.size {
		if _, err := io.CopyN(h, f, old.size); err != nil {
			return err
		}
		if [32]byte(h.Sum(nil)) != old.digest {
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return err
			}
			h.Reset()
		}
	}
	start, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	input := &io.LimitedReader{R: f, N: next.size - start}
	buffer := bufio.NewReader(io.TeeReader(input, h))
	if start > 0 {
		for {
			b, err := buffer.Peek(1)
			if err == io.EOF && input.N == 0 {
				next.digest = [32]byte(h.Sum(nil))
				next.resumable = true
				return nil
			}
			if err != nil {
				return err
			}
			if !strings.ContainsRune(" \n\t\r", rune(b[0])) {
				break
			}
			_, _ = buffer.Discard(1)
		}
	}
	counts, err := c.ingest(buffer, input)
	if err != nil {
		return err
	}

	next.digest = [32]byte(h.Sum(nil))
	next.resumable = counts.Skipped == 0
	return nil
}

func (c collector) scan(patterns []string, seen map[string]stamp, diagnostics io.Writer) error {
	if err := c.db.Enabled(c.source); err != nil {
		return err
	}
	for _, pattern := range patterns {
		paths, err := filepath.Glob(pattern)
		if err != nil {
			return err
		}
		for _, path := range paths {
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			s := stamp{size: info.Size(), modified: info.ModTime()}
			if old, ok := seen[path]; ok && old.size == s.size && old.modified == s.modified {
				continue
			}
			if err := c.snapshot(path, seen[path], &s); err != nil {
				if errors.Is(err, store.ErrDisabled) {
					return err
				}
				fmt.Fprintf(diagnostics, "snapshot not imported; will retry: %v\n", err)
				continue
			}
			seen[path] = s
		}
	}
	return nil
}

func collect(ctx context.Context, db store.Store, command string, args []string, in io.Reader, out, diagnostics io.Writer) error {
	c := collector{db: db, out: out, warnings: diagnostics}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	flags.StringVar(&c.diagnostics, "diagnostics", "", "json per input or changed snapshot")
	flags.StringVar(&c.source, "source", "", "enabled source name (required)")
	flags.StringVar(&c.project, "project", "", "map this input to a project ID")
	flags.StringVar(&c.format, "format", "auto", "auto (native if available) or jsonl (v1)")
	interval := 5 * time.Second
	if command == "watch" {
		flags.DurationVar(&interval, "interval", interval, "poll interval (minimum 1s)")
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if c.diagnostics != "" && c.diagnostics != "json" {
		return errors.New("diagnostics must be json")
	}
	if !action.ValidSource(c.source) {
		return errors.New("supply --source with a lowercase source name")
	}
	if c.format != "auto" && c.format != "jsonl" {
		return errors.New("format must be auto or jsonl")
	}
	if c.project != "" && !action.ValidID(c.project) {
		return errors.New("invalid project ID")
	}
	if command == "watch" {
		if flags.NArg() == 0 || interval < time.Second {
			return errors.New("watch requires file paths or quoted globs and interval >= 1s")
		}
		seen := make(map[string]stamp)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			if err := c.scan(flags.Args(), seen, diagnostics); err != nil {
				if !errors.Is(err, store.ErrBusy) {
					return err
				}
				fmt.Fprintln(diagnostics, "database busy; will retry on the next poll")
			}
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
			}
		}
	}
	if err := db.Enabled(c.source); err != nil {
		return err
	}
	if flags.NArg() == 0 {
		return c.read(in)
	}
	for _, path := range flags.Args() {
		if err := c.file(path); err != nil {
			return err
		}
	}
	return nil
}
