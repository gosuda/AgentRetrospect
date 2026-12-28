package skill

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/gosuda/AgentRetrospect/action"
	"golang.org/x/sys/unix"
)

func TestApplyPreservesMacMetadata(t *testing.T) {
	path := fixture(t, "# Test\n")
	if err := exec.Command("/bin/chmod", "+a", "everyone deny execute", path).Run(); err != nil {
		t.Fatal(err)
	}
	acl := func() string {
		t.Helper()
		output, err := exec.Command("/bin/ls", "-ledn", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		_, rules, _ := strings.Cut(string(output), "\n")
		return rules
	}
	const tags = "com.apple.metadata:_kMDItemUserTags"
	value := []byte(`<plist version="1.0"><array><string>test</string></array></plist>`)
	if err := unix.Setxattr(path, tags, value, 0); err != nil {
		t.Fatal(err)
	}
	want := acl()
	if want == "" {
		t.Fatal("missing fixture ACL")
	}
	target, err := OpenTarget(path)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	before := target.info.Sys().(*syscall.Stat_t)
	for _, choice := range []string{"try", "stop"} {
		if err := target.Apply("app", action.Decision{Pattern: "x", Action: choice, Plan: "Test"}); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		after := info.Sys().(*syscall.Stat_t)
		if before.Uid != after.Uid || before.Gid != after.Gid || before.Mode != after.Mode || acl() != want {
			t.Fatal("owner, permissions or ACL changed")
		}
		got := make([]byte, len(value))
		if _, err := unix.Getxattr(path, tags, got); err != nil || !bytes.Equal(got, value) {
			t.Fatal("lost Finder tags", err)
		}
	}
}
