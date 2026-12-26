package gitx

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// ownRepoFixture makes a repository at each path, each with a commit of its own.
func ownRepoFixture(t *testing.T, dirs ...string) {
	t.Helper()
	// An inherited one would send the setup, commits included, into that repository.
	for _, key := range []string{"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		git(t, dir, "init", "-q", "-b", "main")
		git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "base of "+dir)
		// The negative assertions below would pass with no repository there at all.
		if !GitBranchExists(dir, "main") {
			t.Fatalf("no repository at %s", dir)
		}
	}
}

// A discovery ceiling that is not absolute is ignored by git, so a relative dir must not
// turn into one.
func TestOwnRepoBranchFromARelativeDir(t *testing.T) {
	outer := t.TempDir()
	ownRepoFixture(t, outer)
	if err := os.Mkdir(filepath.Join(outer, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(outer)
	if GitOwnBranchExists("app", "main") {
		t.Fatal("main of the enclosing repository was taken for app's")
	}
	if GitCreateBranch("app", "stray", "main") || GitBranchExists(outer, "stray") {
		t.Fatal("stray was created in the enclosing repository")
	}
}

// ".." after a link means the parent of the link's target, as it does for git -C, both for
// the repository acted on and for the ceiling.
func TestOwnRepoResolvesLinksBeforeDotDot(t *testing.T) {
	base, away := t.TempDir(), t.TempDir()
	app := filepath.Join(away, "app")
	ownRepoFixture(t, away, app, filepath.Join(base, "app"))
	if err := os.Mkdir(filepath.Join(away, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(away, "nested"), filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(base)
	if !GitCreateBranch("link/../app", "made", "main") {
		t.Fatal("not created")
	}
	if !GitBranchExists(app, "made") || GitBranchExists(filepath.Join(base, "app"), "made") {
		t.Fatal("made is not in the repository git -C names")
	}
	if err := os.RemoveAll(filepath.Join(app, ".git")); err != nil {
		t.Fatal(err)
	}
	if GitOwnBranchExists("link/../app", "main") {
		t.Fatal("main of the repository around the target was taken for app's")
	}
}

// A parent holding the ceiling list's separator, with git reached through a wrapper that
// hands on only the standard descriptors, as one written in Python does.
func TestOwnRepoUnderAParentHoldingTheSeparator(t *testing.T) {
	outer := filepath.Join(t.TempDir(), "a"+string(filepath.ListSeparator)+"b")
	app := filepath.Join(outer, "app")
	ownRepoFixture(t, outer, app)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	wrapper := "#!/bin/sh\nexec 3>&- 4>&-\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))

	if !GitCreateBranch(app, "made", "main") || !GitOwnBranchExists(app, "made") {
		t.Fatal("not created")
	}

	// Without procfs the ceiling cannot be named, so even a healthy copy is left alone.
	kept := cwdParent
	cwdParent = filepath.Join(bin, "no-procfs")
	if GitOwnBranchExists(app, "made") || GitCreateBranch(app, "other", "main") {
		t.Fatal("ran with a ceiling git cannot resolve")
	}
	cwdParent = kept

	if err := os.RemoveAll(filepath.Join(app, ".git")); err != nil {
		t.Fatal(err)
	}
	if GitOwnBranchExists(app, "main") {
		t.Fatal("main of the enclosing repository was taken for app's")
	}
	if GitCreateBranch(app, "stray", "main") || GitBranchExists(outer, "stray") {
		t.Fatal("stray was created in the enclosing repository")
	}
}

// A hook inherits the ceiling and may run git from a folder below the working copy.
func TestOwnRepoHookRunningGitInASubfolder(t *testing.T) {
	app := filepath.Join(t.TempDir(), "app")
	ownRepoFixture(t, app)
	if err := os.Mkdir(filepath.Join(app, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	hook := "#!/bin/sh\ncd sub && git rev-parse --git-dir >/dev/null\n"
	if err := os.WriteFile(filepath.Join(app, ".git", "hooks", "reference-transaction"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if !GitCreateBranch(app, "made", "main") {
		t.Fatal("the hook's git did not find the repository")
	}
}
