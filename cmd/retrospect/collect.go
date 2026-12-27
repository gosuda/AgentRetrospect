package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gosuda/AgentRetrospect/action"
	"github.com/gosuda/AgentRetrospect/adapter"
	"github.com/gosuda/AgentRetrospect/store"
)

type collector struct {
	db                      store.Store
	source, project, format string
	out                     io.Writer
}

func (c collector) read(r io.Reader) error {
	var events []action.Event
	err := adapter.Decode(c.source, c.format, r, func(e action.Event) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		return err
	}
	counts, err := c.db.Import(c.source, c.project, events)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.out, "added=%d duplicate=%d skipped=%d\n", counts.Added, counts.Duplicate, counts.Skipped)
	return err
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
	size     int64
	modified time.Time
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
			s := stamp{info.Size(), info.ModTime()}
			if old, ok := seen[path]; ok && old == s {
				continue
			}
			if err := c.file(path); err != nil {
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
	c := collector{db: db, out: out}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(diagnostics)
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
