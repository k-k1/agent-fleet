package gitx

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// listedRow returns the row the repository list would serve for dir.
func listedRow(dir string, global gitGlobals) Repo {
	repos := []Repo{{Name: filepath.Base(dir), Path: dir}}
	fillGitFacts(listCache, repos, []int{0}, global)
	return repos[0]
}

// shown renders a *bool for a failure message.
func shown(b *bool) string {
	if b == nil {
		return "absent"
	}
	return strconv.FormatBool(*b)
}

func wireStatusOK(t *testing.T, r Repo, want string) {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"statusOk":`+want) {
		t.Errorf("wire = %s, want statusOk %s", b, want)
	}
}

// A failed `git status` leaves dirty and ahead at zero, exactly like a clean copy: statusOk is
// the only thing that tells the two apart.
func TestRepoListSaysWhetherStatusWasRead(t *testing.T) {
	f := newCacheFixture(t)
	writeFile(t, filepath.Join(f.copyDir, "a.txt"), "edited\n")
	if r := listedRow(f.copyDir, f.global); r.StatusOK == nil || !*r.StatusOK || !r.Dirty {
		t.Fatalf("dirty copy: statusOk=%v dirty=%v, want true, true", shown(r.StatusOK), r.Dirty)
	}
	mustGit(t, f.copyDir, "checkout", "--", "a.txt")
	clean := listedRow(f.copyDir, f.global)
	if clean.StatusOK == nil || !*clean.StatusOK || clean.Dirty {
		t.Fatalf("clean copy: statusOk=%v dirty=%v, want true, false", shown(clean.StatusOK), clean.Dirty)
	}
	wireStatusOK(t, clean, "true")

	index := filepath.Join(f.copyDir, ".git", "index")
	good, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.copyDir, "a.txt"), "edited\n")
	writeFile(t, index, "not an index")
	broken := listedRow(f.copyDir, f.global)
	if broken.StatusOK == nil || *broken.StatusOK {
		t.Fatalf("unreadable status: statusOk=%v, want false", shown(broken.StatusOK))
	}
	wireStatusOK(t, broken, "false")

	// Repaired, it reads again.
	writeFile(t, index, string(good))
	if r := listedRow(f.copyDir, f.global); r.StatusOK == nil || !*r.StatusOK || !r.Dirty {
		t.Fatalf("repaired copy: statusOk=%v dirty=%v, want true, true", shown(r.StatusOK), r.Dirty)
	}
}

// A failed status is not kept: with no watched file changed, so under the same fingerprint, the
// next list runs git again.
func TestRepoListDoesNotCacheFailedStatus(t *testing.T) {
	f := newCacheFixture(t)
	// The first listing writes the copy's id marker into .git, which changes the fingerprint.
	WorkingCopyID(f.copyDir)
	restore := failGitMatching(t, "*--porcelain=v2*")
	if r := listedRow(f.copyDir, f.global); r.StatusOK == nil || *r.StatusOK {
		t.Fatalf("statusOk=%v, want false (status did not fail)", shown(r.StatusOK))
	}
	restore()
	if r := listedRow(f.copyDir, f.global); r.StatusOK == nil || !*r.StatusOK {
		t.Fatalf("statusOk=%v, want true: the failure was cached", shown(r.StatusOK))
	}
}

// The pushed lookup is a second git run after the status: its failure drops pushed and leaves
// the status outcome alone.
func TestRepoListStatusOKIgnoresPushedLookup(t *testing.T) {
	f := newCacheFixture(t)
	mustGit(t, f.copyDir, "worktree", "add", "-b", "topic", filepath.Join(ReposRoot(), "copy@topic"))
	failGitMatching(t, "*--contains=HEAD*")
	r := listedRow(filepath.Join(ReposRoot(), "copy@topic"), f.global)
	if !r.Worktree || r.Pushed {
		t.Fatalf("worktree=%v pushed=%v, want true, false (the lookup did not fail)", r.Worktree, r.Pushed)
	}
	if r.StatusOK == nil || !*r.StatusOK {
		t.Fatalf("statusOk=%v, want true", shown(r.StatusOK))
	}
}
