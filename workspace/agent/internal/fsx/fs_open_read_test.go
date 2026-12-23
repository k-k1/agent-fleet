package fsx

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

// What OpenRead opens leaves the workspace (a file attached to a Teams post), so it keeps to the file
// view's rules.
func TestOpenReadKeepsToTheFileView(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AF_BROWSE_ROOT", root)
	for _, name := range []string{"out/r.md", ".ssh/id"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, ".ssh"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"out/r.md", filepath.Join(root, "out/r.md")} {
		f, shown, err := OpenRead(p)
		if err != nil || shown != "out/r.md" {
			t.Fatalf("%s: %q, %v", p, shown, err)
		}
		if b, _ := io.ReadAll(f); string(b) != "x" {
			t.Errorf("%s read %q", p, b)
		}
		_ = f.Close()
	}
	for _, p := range []string{".ssh/id", filepath.Join(root, ".ssh/id"), "link/id", "out", "out/../.ssh/id", "/etc/passwd", ""} {
		if f, _, err := OpenRead(p); err == nil {
			_ = f.Close()
			t.Errorf("%s was opened", p)
		}
	}
}
