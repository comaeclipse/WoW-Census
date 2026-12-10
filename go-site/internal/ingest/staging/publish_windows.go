//go:build windows

package staging

import (
	"errors"
	"golang.org/x/sys/windows"
	"os"
	"time"
)

// Windows may transiently deny access while another write-through publication
// completes. Retry only these sharing errors, never an arbitrary I/O failure.
func sharingRetry(fn func() error) error {
	var err error
	for attempt := 0; attempt < 10; attempt++ {
		err = fn()
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * 10 * time.Millisecond)
	}
	return err
}

// MoveFileEx without REPLACE_EXISTING preserves concurrent submissions;
// WRITE_THROUGH flushes the move before acknowledgement.
func publish(src, dst string) error {
	a, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	b, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	return sharingRetry(func() error { return windows.MoveFileEx(a, b, windows.MOVEFILE_WRITE_THROUGH) })
}

func openFile(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	var handle windows.Handle
	err = sharingRetry(func() error {
		var err error
		handle, err = windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		return err
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

func syncDir(string) error { return nil } // publish uses WRITE_THROUGH on Windows.

func lockFile(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &windows.Overlapped{})
}
