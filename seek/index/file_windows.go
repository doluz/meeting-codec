//go:build windows

package index

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
	"time"
)

// openShared opens path for reading and lets other processes delete or
// rename it while it is open. os.Open on Windows does not share delete
// access, so a reader holding a segment or the manifest would make the
// writer's rename of MANIFEST and its removal of old segments fail with
// "Access is denied". Unix allows both on open files.
func openShared(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

// replaceFile renames tmp over path. A reader that opened path a moment ago
// without delete sharing (another tool, an antivirus scan) can make the
// rename fail briefly; it is retried for up to about one second.
func replaceFile(tmp, path string) error {
	var err error
	for wait := time.Millisecond; wait < 300*time.Millisecond; wait *= 2 {
		if err = os.Rename(tmp, path); err == nil || !retryable(err) {
			return err
		}
		time.Sleep(wait)
	}
	return err
}

func retryable(err error) bool {
	const errorSharingViolation = syscall.Errno(32)
	return errors.Is(err, syscall.ERROR_ACCESS_DENIED) || errors.Is(err, errorSharingViolation)
}
