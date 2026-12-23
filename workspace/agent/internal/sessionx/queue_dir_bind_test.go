package sessionx

import (
	"os"
	"path/filepath"
	"testing"
)

// A directory made where the held one was removed is another directory, even on a file system that
// hands a freed inode number straight to the next one (ext4 does): the open handle keeps the number
// taken. A link to the held directory is not the directory either.
func TestBoundDirTellsAReplacementApart(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "app")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b := bindDir(dir)
	if !b.at(dir) || !b.at(dir+"/") {
		t.Fatal("the bound directory is not recognised at its own path")
	}
	defer b.close()

	moved := dir + ".moved"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, dir); err != nil {
		t.Fatal(err)
	}
	if b.at(dir) || b.at(dir+"/") {
		t.Error("a link to the bound directory passed for it")
	}
	if bindDir(dir) != nil {
		t.Error("a link was bound")
	}

	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(moved); err != nil {
		t.Fatal(err)
	}
	if b.at(dir) {
		t.Error("a missing directory passed for the bound one")
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if b.at(dir) {
		t.Error("a new directory at the same path passed for the bound one")
	}
}

// A directory that may be entered but not read can be started in, so it is held as well: its
// inode number is not given to a directory made after it was removed.
func TestBindDirTakesADirectoryItCannotRead(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "app")
	if err := os.Mkdir(dir, 0o100); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("the directory stays readable here (running as root?)")
	}
	b := bindDir(dir)
	if !b.at(dir) {
		t.Fatal("a directory without read permission was not bound")
	}
	defer b.close()
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if b.at(dir) {
		t.Error("a replacement passed for it")
	}
}
