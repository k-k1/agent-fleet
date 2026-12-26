package gitx

import (
	"os"
	"path/filepath"
	"testing"
)

// A discovery ceiling that is not absolute is ignored by git, so a relative dir has to be
// resolved before the walk into the enclosing repository can be stopped.
func TestOwnRepoBranchFromARelativeDir(t *testing.T) {
	outer := t.TempDir()
	git(t, outer, "init", "-q", "-b", "main")
	git(t, outer, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "outer")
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
