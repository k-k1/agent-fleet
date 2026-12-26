package gitx

import (
	"os"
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

// A discovery ceiling that is not absolute is ignored by git, so a relative dir has to be
// resolved before the walk into the enclosing repository can be stopped.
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

// ".." after a link means the parent of the link's target, as it does for git -C.
func TestOwnRepoResolvesLinksBeforeDotDot(t *testing.T) {
	base, away := t.TempDir(), t.TempDir()
	ownRepoFixture(t, filepath.Join(base, "app"), filepath.Join(away, "app"))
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
	if !GitBranchExists(filepath.Join(away, "app"), "made") || GitBranchExists(filepath.Join(base, "app"), "made") {
		t.Fatal("made is not in the repository git -C names")
	}
}

// A parent holding the list separator is named to git through a temporary link. The link
// has to be writable as a ceiling itself, or nothing is run.
func TestOwnRepoCeilingThroughATemporaryLink(t *testing.T) {
	base := t.TempDir()
	app := filepath.Join(base, "a"+string(filepath.ListSeparator)+"b", "app")
	ownRepoFixture(t, app)
	tmp := filepath.Join(base, "tmp")
	unlistable := filepath.Join(base, "c"+string(filepath.ListSeparator)+"d")
	for _, dir := range []string{tmp, unlistable, filepath.Join(base, "relative")} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(base)

	t.Setenv("TMPDIR", tmp)
	if !GitCreateBranch(app, "made", "main") || !GitOwnBranchExists(app, "made") {
		t.Fatal("not created")
	}
	left, err := os.ReadDir(tmp)
	if err != nil || len(left) != 0 {
		t.Fatalf("left in TMPDIR: %v %v", left, err)
	}
	if !GitBranchExists(app, "made") {
		t.Fatal("removing the link removed what it named")
	}

	for _, dir := range []string{unlistable, "relative"} {
		t.Setenv("TMPDIR", dir)
		if GitOwnBranchExists(app, "made") || GitCreateBranch(app, "other", "main") {
			t.Fatalf("ran with a ceiling git cannot read, TMPDIR=%s", dir)
		}
	}
}
