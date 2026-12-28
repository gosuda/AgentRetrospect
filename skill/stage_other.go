//go:build !darwin

package skill

import "os"

func (t *Target) stage(name string) (*os.File, error) {
	return t.dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
}
