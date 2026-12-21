//go:build !windows

package index

import "os"

// openShared opens path for reading. Unix lets writers delete or rename open
// files; see file_windows.go.
func openShared(path string) (*os.File, error) { return os.Open(path) }

// replaceFile renames tmp over path.
func replaceFile(tmp, path string) error { return os.Rename(tmp, path) }
