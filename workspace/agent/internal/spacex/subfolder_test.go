package spacex

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidSubfolder(t *testing.T) {
	for name, want := range map[string]bool{
		"research": true, "Part-2_b.v1": true, "調査": true, "が": true, "9": true,
		"": false, ".": false, "..": false, ".claude": false, "-rf": false, "_x": false, "a/b": false, `a\b`: false,
		"a b": false, "a\n": false, "a.": false, "~x": false, "a\x00": false, "\xff": false,
		"attachments": false, "Attachments": false, strings.Repeat("a", 101): false, strings.Repeat("a", 100): true,
	} {
		if got := ValidSubfolder(name); got != want {
			t.Errorf("ValidSubfolder(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestMakeSubfolderWithoutASpacesRoot(t *testing.T) {
	withHome(t)
	if err := MakeSubfolder("own-abc123", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no ~/spaces = %v, want ErrNotFound", err)
	}
}

// The mkdir hands the folder to one caller: whatever is at the name already is left as it is.
func TestMakeSubfolderIsAlwaysNew(t *testing.T) {
	home := withHome(t)
	sp, err := Create("own")
	if err != nil {
		t.Fatal(err)
	}
	if err := MakeSubfolder(sp.Folder, "research"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(sp.Dir, "research")); err != nil || !fi.IsDir() {
		t.Fatalf("no folder was made: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sp.Dir, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, filepath.Join(sp.Dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"research", "file", "link"} {
		if err := MakeSubfolder(sp.Folder, name); !errors.Is(err, ErrSubfolderExists) {
			t.Errorf("MakeSubfolder over %q = %v, want ErrSubfolderExists", name, err)
		}
	}
	if err := MakeSubfolder("nowhere-abc123", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a space that is not there = %v, want ErrNotFound", err)
	}
	// A link beside the spaces is no space, wherever it leads and however it is spelled.
	for name, to := range map[string]string{"rel-link": sp.Folder, "abs-link": sp.Dir} {
		if err := os.Symlink(to, filepath.Join(Root(), name)); err != nil {
			t.Fatal(err)
		}
		if err := MakeSubfolder(name, "through"); !errors.Is(err, ErrNotFound) {
			t.Errorf("MakeSubfolder through %s = %v, want ErrNotFound", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(sp.Dir, "through")); !os.IsNotExist(err) {
		t.Errorf("a folder was made in the space the link names (%v)", err)
	}
	plain := filepath.Join(Root(), "plain")
	if err := os.Mkdir(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := MakeSubfolder("plain", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a folder without the marker = %v, want ErrNotFound", err)
	}
	if err := MakeSubfolder(sp.Folder, "../x"); err == nil {
		t.Error("a name that leads out of the space was accepted")
	}
}
