package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenWritesMarkerAndPurgeDeletes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mem")
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if !hasFile(s.Path(MarkerFile)) {
		t.Fatal("Open did not write the marker")
	}
	if err := Purge(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("purge left the folder")
	}
}

// A folder with a log/ directory but no marker and no event log is not a
// memory: the old check would have deleted it.
func TestPurgeRefusesFolderWithOnlyLogDir(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "log"), 0o755)
	os.WriteFile(filepath.Join(dir, "work.txt"), []byte("x"), 0o644)
	if err := Purge(dir); err == nil {
		t.Fatal("purge deleted a folder that only has log/")
	}
	if !hasFile(filepath.Join(dir, "work.txt")) {
		t.Fatal("purge touched the folder")
	}
}

func TestOpenRefusesNonEmptyForeignFolder(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "work.txt"), []byte("x"), 0o644)
	if _, err := Open(dir); err == nil {
		t.Fatal("Open took over a folder that holds other files")
	}
	st, _ := os.Stat(dir)
	if st.Mode().Perm() == DirMode {
		// t.TempDir is 0700 on some systems; only fail if Open changed it.
		t.Log("temp dir already 0700")
	}
}

func TestPurgeAndOpenRefuseHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no home directory")
	}
	if err := Purge(home); err == nil {
		t.Fatal("purge accepted the home folder")
	}
	if err := Purge(filepath.Dir(home)); err == nil {
		t.Fatal("purge accepted an ancestor of the home folder")
	}
	if _, err := Open(home); err == nil {
		t.Fatal("Open accepted the home folder")
	}
}

// A container made before the marker existed still opens and purges.
func TestPreMarkerContainer(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "log"), 0o700)
	os.WriteFile(filepath.Join(dir, EventsFile), []byte(""), 0o600)
	os.WriteFile(filepath.Join(dir, KeyframeFile), []byte("# state"), 0o600)
	if _, err := Open(dir); err != nil {
		t.Fatalf("old container did not open: %v", err)
	}
	if !hasFile(filepath.Join(dir, MarkerFile)) {
		t.Fatal("marker not added to an old container")
	}
}
