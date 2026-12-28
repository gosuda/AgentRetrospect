package skill

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// Start with a private copy of the file's ACL and extended attributes (including
// Finder tags). A plain temporary file plus chmod would silently lose both.
func (t *Target) stage(name string) (*os.File, error) {
	dir, err := t.dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	const flags = unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	fd, err := unix.Openat(int(dir.Fd()), filename, unix.O_RDONLY|flags, 0)
	if err != nil {
		return nil, err
	}
	src := os.NewFile(uintptr(fd), filename)
	defer src.Close()
	info, err := src.Stat()
	if err != nil || !os.SameFile(info, t.info) {
		return nil, errors.New("SKILL.md changed during review")
	}
	const cloneACL = 0x0004 // CLONE_ACL from <sys/clonefile.h>
	if err := unix.Fclonefileat(int(src.Fd()), int(dir.Fd()), name, cloneACL); err != nil {
		return nil, fmt.Errorf("cannot clone SKILL.md with its ACL and extended attributes: %w", err)
	}
	fd, err = unix.Openat(int(dir.Fd()), name, unix.O_WRONLY|flags, 0)
	if err != nil {
		return nil, errors.Join(err, t.dir.Remove(name))
	}
	f := os.NewFile(uintptr(fd), name)
	copyInfo, err := f.Stat()
	if err == nil {
		a, b := info.Sys().(*syscall.Stat_t), copyInfo.Sys().(*syscall.Stat_t)
		if a.Uid != b.Uid || a.Gid != b.Gid || a.Mode != b.Mode || b.Nlink != 1 {
			err = errors.New("cannot preserve SKILL.md owner, group or permissions")
		}
	}
	if err == nil {
		err = f.Truncate(0)
	}
	if err != nil {
		return nil, errors.Join(err, f.Close(), t.dir.Remove(name))
	}
	return f, nil
}
