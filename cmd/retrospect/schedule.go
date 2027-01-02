package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

func scheduleID(home string) string {
	home = filepath.Clean(home)
	if runtime.GOOS == "windows" {
		home = strings.ToLower(home)
	}
	sum := sha256.Sum256([]byte(home))
	return fmt.Sprintf("org.gosuda.retrospect.%x", sum[:12])
}

func scheduleCommand(ctx context.Context, name string, args ...string) error {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, args[0], err, bytes.TrimSpace(out))
	}
	return nil
}

func schedulePath() string {
	// User managers do not run the login shell that put codex and gh on PATH.
	entries := filepath.SplitList(os.Getenv("PATH"))
	absolute := entries[:0]
	for _, entry := range entries {
		if filepath.IsAbs(entry) {
			absolute = append(absolute, entry)
		}
	}
	return strings.Join(absolute, string(os.PathListSeparator))
}

func installSchedule(ctx context.Context, exe, home string) error {
	if !filepath.IsAbs(exe) || !filepath.IsAbs(home) {
		return errors.New("scheduling requires absolute executable and home paths")
	}
	id := scheduleID(home)
	switch runtime.GOOS {
	case "windows":
		account, err := user.Current()
		if err != nil {
			return err
		}
		action, err := windowsTickAction(exe, home)
		if err != nil {
			return err
		}
		return scheduleCommand(ctx, "schtasks.exe", "/Create", "/TN", id+"-"+account.Uid, "/SC", "MINUTE", "/MO", "5", "/TR", action, "/RU", account.Username, "/IT", "/RL", "LIMITED", "/F")
	case "darwin":
		path, err := launchAgentPath(id)
		if err != nil {
			return err
		}
		if err := writeScheduleFile(path, launchAgent(id, exe, home, schedulePath())); err != nil {
			return err
		}
		if err := unloadAgent(ctx, id); err != nil {
			return err
		}
		return scheduleCommand(ctx, "launchctl", "bootstrap", launchDomain(), path)
	case "linux":
		base, err := systemdBase(id)
		if err != nil {
			return err
		}
		if err := writeScheduleFile(base+".service", systemdService(exe, home, schedulePath())); err != nil {
			return err
		}
		if err := writeScheduleFile(base+".timer", systemdTimer); err != nil {
			return err
		}
		if err := scheduleCommand(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			return err
		}
		return scheduleCommand(ctx, "systemctl", "--user", "enable", "--now", id+".timer")
	default:
		return fmt.Errorf("scheduling unsupported on %s", runtime.GOOS)
	}
}

func removeSchedule(ctx context.Context, home string) error {
	if !filepath.IsAbs(home) {
		return errors.New("schedule removal requires an absolute home path")
	}
	id := scheduleID(home)
	switch runtime.GOOS {
	case "windows":
		account, err := user.Current()
		if err != nil {
			return err
		}
		name := id + "-" + account.Uid
		err = scheduleCommand(ctx, "schtasks.exe", "/Delete", "/TN", name, "/F")
		if err != nil {
			// The missing-task error is localized. Check the root task name in a successful listing.
			out, listErr := exec.CommandContext(ctx, "schtasks.exe", "/Query", "/FO", "CSV", "/NH").Output()
			if listErr == nil && !bytes.Contains(out, []byte(`"\`+name+`"`)) {
				return nil
			}
		}
		return err
	case "darwin":
		path, err := launchAgentPath(id)
		if err != nil {
			return err
		}
		if err := unloadAgent(ctx, id); err != nil {
			return err
		}
		return removeScheduleFile(path)
	case "linux":
		base, err := systemdBase(id)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(base + ".timer"); err == nil {
			if err := scheduleCommand(ctx, "systemctl", "--user", "disable", "--now", id+".timer"); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := errors.Join(removeScheduleFile(base+".timer"), removeScheduleFile(base+".service")); err != nil {
			return err
		}
		return scheduleCommand(ctx, "systemctl", "--user", "daemon-reload")
	default:
		return fmt.Errorf("scheduling unsupported on %s", runtime.GOOS)
	}
}

func windowsTickAction(exe, home string) (string, error) {
	// Task Scheduler expands environment variables even without cmd.exe.
	if strings.ContainsAny(exe, `"%`) || strings.ContainsAny(home, `"%`) {
		return "", errors.New("Windows task paths cannot contain quotes or percent signs")
	}
	// Double trailing backslashes before a closing quote (including a drive root).
	trailing := home[len(strings.TrimRight(home, `\`)):]
	return `"` + exe + `" automation tick --home "` + home + trailing + `"`, nil
}

func launchDomain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

func launchAgentPath(id string) (string, error) {
	dir, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "Library", "LaunchAgents", id+".plist"), nil
}

func unloadAgent(ctx context.Context, id string) error {
	err := scheduleCommand(ctx, "launchctl", "bootout", launchDomain()+"/"+id)
	var exit *exec.ExitError
	if errors.As(err, &exit) && (exit.ExitCode() == 3 || exit.ExitCode() == 113) {
		return nil // ESRCH or launchd service not found.
	}
	return err
}

func launchAgent(id, exe, home, path string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>`)
	xml.EscapeText(&b, []byte(id))
	b.WriteString(`</string>
<key>ProgramArguments</key><array>`)
	for _, arg := range []string{exe, "automation", "tick", "--home", home} {
		b.WriteString("<string>")
		xml.EscapeText(&b, []byte(arg))
		b.WriteString("</string>")
	}
	b.WriteString(`</array>
<key>StartInterval</key><integer>300</integer>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>`)
	xml.EscapeText(&b, []byte(path))
	b.WriteString("</string></dict>\n</dict></plist>\n")
	return b.String()
}

func systemdBase(id string) (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "systemd", "user", id), nil
}

const systemdTimer = `[Timer]
OnActiveSec=5min
OnUnitActiveSec=5min
AccuracySec=1s

[Install]
WantedBy=timers.target
`

func systemdService(exe, home, path string) string {
	// ':' disables ExecStart variable expansion; '%%' escapes unit specifiers.
	quote := func(s string) string { return strconv.Quote(strings.ReplaceAll(s, "%", "%%")) }
	return "[Service]\nType=oneshot\nEnvironment=" + quote("PATH="+path) +
		"\nExecStart=" + quote(":"+exe) + " automation tick --home " + quote(home) + "\n"
}

func writeScheduleFile(path, content string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".retrospect-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(content)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func removeScheduleFile(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
