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

	"github.com/gosuda/AgentRetrospect/core"
)

func scheduleID(home string) string {
	sum := sha256.Sum256([]byte(core.PathKey(filepath.Clean(home))))
	return fmt.Sprintf("org.gosuda.retrospect.%x", sum[:12])
}

func runSchedulerCmd(ctx context.Context, name string, args ...string) error {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, args[0], err, bytes.TrimSpace(out))
	}
	return nil
}

func absoluteSchedulePath() string {
	entries := filepath.SplitList(os.Getenv("PATH"))
	var abs []string
	for _, entry := range entries {
		if filepath.IsAbs(entry) {
			abs = append(abs, entry)
		}
	}
	return strings.Join(abs, string(os.PathListSeparator))
}

func windowsTickAction(exe, home string) (string, error) {
	if strings.ContainsAny(exe, `"%`) || strings.ContainsAny(home, `"%`) {
		return "", errors.New("Windows task paths cannot contain quotes or percent signs")
	}
	trailing := home[len(strings.TrimRight(home, `\`)):]
	return `"` + exe + `" sync --auto-tick --home "` + home + trailing + `"`, nil
}

func launchAgentXML(id, exe, home, pathEnv string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>`)
	_ = xml.EscapeText(&b, []byte(id))
	b.WriteString(`</string>
<key>ProgramArguments</key><array>`)
	for _, arg := range []string{exe, "sync", "--auto-tick", "--home", home} {
		b.WriteString("<string>")
		_ = xml.EscapeText(&b, []byte(arg))
		b.WriteString("</string>")
	}
	b.WriteString(`</array>
<key>StartInterval</key><integer>300</integer>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>`)
	_ = xml.EscapeText(&b, []byte(pathEnv))
	b.WriteString("</string></dict>\n</dict></plist>\n")
	return b.String()
}

const systemdTimerUnit = `[Timer]
OnActiveSec=5min
OnUnitActiveSec=5min
AccuracySec=1s

[Install]
WantedBy=timers.target
`

func systemdServiceUnit(exe, home, pathEnv string) string {
	quote := func(s string) string { return strconv.Quote(strings.ReplaceAll(s, "%", "%%")) }
	return "[Service]\nType=oneshot\nEnvironment=" + quote("PATH="+pathEnv) +
		"\nExecStart=" + quote(":"+exe) + " sync --auto-tick --home " + quote(home) + "\n"
}

func installSchedule(ctx context.Context, exe, home string) error {
	if !filepath.IsAbs(exe) || !filepath.IsAbs(home) {
		return errors.New("scheduling requires absolute executable and home paths")
	}
	id := scheduleID(home)
	switch runtime.GOOS {
	case "windows":
		acct, err := user.Current()
		if err != nil {
			return err
		}
		act, err := windowsTickAction(exe, home)
		if err != nil {
			return err
		}
		return runSchedulerCmd(ctx, "schtasks.exe", "/Create", "/TN", id+"-"+acct.Uid, "/SC", "MINUTE", "/MO", "5", "/TR", act, "/RU", acct.Username, "/IT", "/RL", "LIMITED", "/F")
	case "darwin":
		userHome, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		plist := filepath.Join(userHome, "Library", "LaunchAgents", id+".plist")
		if err := core.WriteAtomic(plist, []byte(launchAgentXML(id, exe, home, absoluteSchedulePath())), 0600); err != nil {
			return err
		}
		domain := "gui/" + strconv.Itoa(os.Getuid())
		_ = runSchedulerCmd(ctx, "launchctl", "bootout", domain+"/"+id)
		return runSchedulerCmd(ctx, "launchctl", "bootstrap", domain, plist)
	case "linux":
		cfgDir, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		base := filepath.Join(cfgDir, "systemd", "user", id)
		if err := core.WriteAtomic(base+".service", []byte(systemdServiceUnit(exe, home, absoluteSchedulePath())), 0600); err != nil {
			return err
		}
		if err := core.WriteAtomic(base+".timer", []byte(systemdTimerUnit), 0600); err != nil {
			return err
		}
		if err := runSchedulerCmd(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			return err
		}
		return runSchedulerCmd(ctx, "systemctl", "--user", "enable", "--now", id+".timer")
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
		acct, err := user.Current()
		if err != nil {
			return err
		}
		name := id + "-" + acct.Uid
		err = runSchedulerCmd(ctx, "schtasks.exe", "/Delete", "/TN", name, "/F")
		if err != nil {
			out, lErr := exec.CommandContext(ctx, "schtasks.exe", "/Query", "/FO", "CSV", "/NH").Output()
			if lErr == nil && !bytes.Contains(out, []byte(`"\`+name+`"`)) {
				return nil
			}
		}
		return err
	case "darwin":
		userHome, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		domain := "gui/" + strconv.Itoa(os.Getuid())
		_ = runSchedulerCmd(ctx, "launchctl", "bootout", domain+"/"+id)
		err = os.Remove(filepath.Join(userHome, "Library", "LaunchAgents", id+".plist"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	case "linux":
		cfgDir, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		base := filepath.Join(cfgDir, "systemd", "user", id)
		_ = runSchedulerCmd(ctx, "systemctl", "--user", "disable", "--now", id+".timer")
		for _, ext := range []string{".timer", ".service"} {
			if err := os.Remove(base + ext); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return runSchedulerCmd(ctx, "systemctl", "--user", "daemon-reload")
	default:
		return fmt.Errorf("scheduling unsupported on %s", runtime.GOOS)
	}
}
