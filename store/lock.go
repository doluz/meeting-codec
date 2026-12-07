package store

import (
	"context"
	"errors"
	"os"
	"time"
)

// ErrLocked is returned when another encode holds the lock and the caller
// asked not to wait.
var ErrLocked = errors.New("another encode is running on this memory folder")

// Lock takes the exclusive encode lock. When wait is true it waits until the
// lock is free or ctx ends; otherwise it fails at once with ErrLocked.
func (s *Store) Lock(ctx context.Context, wait bool) (unlock func(), err error) {
	f, err := os.OpenFile(s.Path(LockFile), os.O_CREATE|os.O_RDWR, FileMode)
	if err != nil {
		return nil, err
	}
	for {
		ok, err := tryLock(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		if ok {
			return func() { _ = unlockFile(f); _ = f.Close() }, nil
		}
		if !wait {
			f.Close()
			return nil, ErrLocked
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ErrLocked
		case <-time.After(50 * time.Millisecond):
		}
	}
}
