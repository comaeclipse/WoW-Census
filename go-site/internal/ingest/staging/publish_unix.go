//go:build !windows

package staging

import (
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
)

func publish(src, dst string) error {
	if err := os.Link(src, dst); err != nil {
		return err
	}
	return syncDir(filepath.Dir(dst))
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func openFile(path string) (*os.File, error) { return os.Open(path) }

func lockFile(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX) }
