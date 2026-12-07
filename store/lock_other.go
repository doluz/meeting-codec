//go:build !unix

package store

import (
	"os"
	"time"
)

// On platforms without flock, the lock is an exclusive lock file created with
// O_EXCL next to the lock path. A crashed process leaves it behind; it is
// treated as stale after one hour.
func tryLock(f *os.File) (bool, error) {
	p := f.Name() + ".held"
	if st, err := os.Stat(p); err == nil && time.Since(st.ModTime()) > time.Hour {
		_ = os.Remove(p)
	}
	h, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, FileMode)
	if err != nil {
		if os.IsExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, h.Close()
}

func unlockFile(f *os.File) error { return os.Remove(f.Name() + ".held") }
