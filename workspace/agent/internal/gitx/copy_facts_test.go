package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCopyFactsOf(t *testing.T) {
	root := t.TempDir()
	remote, dir := filepath.Join(root, "remote.git"), filepath.Join(root, "work")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	facts := func() CopyFacts {
		t.Helper()
		f, err := CopyFactsOf(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		f.Branch = ""
		if f.Head != "" {
			f.Head = "set"
		}
		return f
	}
	check := func(when string, want CopyFacts) {
		t.Helper()
		if got := facts(); got != want {
			t.Errorf("%s: %+v, want %+v", when, got, want)
		}
	}
	git("init", "-q", "--bare", remote)
	git("init", "-q", dir)
	check("no commit yet", CopyFacts{})
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	check("untracked file", CopyFacts{Dirty: true})
	git("-C", dir, "add", "a")
	git("-C", dir, "commit", "-qm", "one")
	check("no remote", CopyFacts{Head: "set"})
	git("-C", dir, "remote", "add", "origin", remote)
	check("a branch without an upstream is not pushed", CopyFacts{Head: "set", HasRemote: true})
	git("-C", dir, "push", "-q", "origin", "HEAD")
	check("pushed", CopyFacts{Head: "set", HasRemote: true, OnRemote: true})

	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := CopyFactsOf(context.Background(), dir); err == nil {
		t.Errorf("a repository git cannot read answered %+v", f)
	}
}
