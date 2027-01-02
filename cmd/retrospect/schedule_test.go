package main

import (
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestScheduleIdentityAndRemoval(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "one")
	id := scheduleID(first)
	if id != scheduleID(first+string(os.PathSeparator)+".") || id == scheduleID(filepath.Join(dir, "two")) {
		t.Fatal("schedule identity must survive path cleaning and isolate homes")
	}
	path := filepath.Join(dir, "user units", id+".service")
	if err := writePrivateFile(path, []byte(systemdService("/opt/bin/app", first, "/bin"))); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := removeScheduleFile(path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed service stat: %v", err)
	}
}

func TestWindowsTickQuoting(t *testing.T) {
	const exe = `C:\Program Files\Agent & Tools\retrospect.exe`
	for home, want := range map[string]string{
		`C:\`:                `"C:\\"`,
		`C:\Alice Smith\데이터`: `"C:\Alice Smith\데이터"`,
	} {
		got, err := windowsTickAction(exe, home)
		if err != nil || got != `"C:\Program Files\Agent & Tools\retrospect.exe" automation tick --home `+want {
			t.Fatalf("task action for %q: %q, %v", home, got, err)
		}
	}
	for _, home := range []string{`C:\%TEMP%`, `C:\x" --other`} {
		if _, err := windowsTickAction(exe, home); err == nil {
			t.Fatalf("unsafe task path accepted: %q", home)
		}
	}
}

func TestLaunchAgentArgumentBoundaries(t *testing.T) {
	const exe = `/Applications/A & B/retrospect`
	const home = `/Users/Alice/"</string><string>" and $HOME`
	const path = `/opt/bin:/apps/A & B`
	var plist struct {
		Args     []string `xml:"dict>array>string"`
		Interval int      `xml:"dict>integer"`
		Path     string   `xml:"dict>dict>string"`
	}
	if err := xml.Unmarshal([]byte(launchAgent("example", exe, home, path)), &plist); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plist.Args, []string{exe, "automation", "tick", "--home", home}) || plist.Interval != 300 || plist.Path != path {
		t.Fatalf("unexpected launchd job: %+v", plist)
	}
}

func TestSystemdTickEscaping(t *testing.T) {
	unit := systemdService(`/opt/A B/%u/app`, "/data/\"${USER}\\x\nExecStart=/bad", `/usr/bin:/A B/%h`)
	lines := strings.Split(strings.TrimSuffix(unit, "\n"), "\n")
	if len(lines) != 4 || lines[2] != `Environment="PATH=/usr/bin:/A B/%%h"` ||
		lines[3] != `ExecStart=":/opt/A B/%%u/app" automation tick --home "/data/\"${USER}\\x\nExecStart=/bad"` {
		t.Fatalf("unsafe unit:\n%s", unit)
	}
}
