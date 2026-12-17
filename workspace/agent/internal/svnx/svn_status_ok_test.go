package svnx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
)

// stubSvn puts an `svn` whose `status` runs the given shell lines first on PATH, so these
// cases do not need subversion installed. Every other subcommand answers nothing.
func stubSvn(t *testing.T, status string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\n[ \"$2\" = status ] || exit 0\n" + status + "\n"
	if err := os.WriteFile(filepath.Join(bin, "svn"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func fakeWorkingCopy(t *testing.T) string {
	t.Helper()
	wc := filepath.Join(t.TempDir(), "wc")
	if err := os.MkdirAll(filepath.Join(wc, ".svn"), 0o755); err != nil {
		t.Fatal(err)
	}
	return wc
}

// wantEntry checks the row the repository list serves, down to its JSON.
func wantEntry(t *testing.T, what, dir string, dirty, statusOK bool) {
	t.Helper()
	r := RepoEntry(filepath.Base(dir), dir)
	if r.StatusOK == nil || *r.StatusOK != statusOK || r.Dirty != dirty {
		got := "absent"
		if r.StatusOK != nil {
			got = map[bool]string{true: "true", false: "false"}[*r.StatusOK]
		}
		t.Fatalf("%s: dirty=%v statusOk=%s, want %v, %v", what, r.Dirty, got, dirty, statusOK)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[bool]string{true: `"statusOk":true`, false: `"statusOk":false`}[statusOK]; !strings.Contains(string(b), want) {
		t.Errorf("%s: wire = %s, want %s", what, b, want)
	}
}

// A failed `svn status` leaves dirty false, exactly like a clean copy: statusOk is the only
// thing that tells the two apart.
func TestRepoEntrySaysWhetherStatusWasRead(t *testing.T) {
	wc := fakeWorkingCopy(t)
	stubSvn(t, "exit 0")
	wantEntry(t, "clean", wc, false, true)
	stubSvn(t, "echo 'M       a.txt'")
	wantEntry(t, "modified", wc, true, true)
	stubSvn(t, "echo 'svn: E155016: The working copy database is corrupt.' >&2; exit 1")
	wantEntry(t, "failed", wc, false, false)
	stubSvn(t, "exit 0")
	wantEntry(t, "readable again", wc, false, true)
}

// A scan that outran its budget shows the last answer but never vouches for it: the copy may
// have been edited since.
func TestRepoEntryTimedOutStatusIsNotOK(t *testing.T) {
	budget := svnDirtyTimeout
	t.Cleanup(func() { svnDirtyTimeout = budget })
	for _, c := range []struct {
		name, before string
		dirty        bool
	}{
		{"never scanned", "", false},
		{"last seen clean", "exit 0", false},
		{"last seen modified", "echo 'M       a.txt'", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			wc := fakeWorkingCopy(t)
			svnDirtyTimeout = budget
			if c.before != "" {
				stubSvn(t, c.before)
				wantEntry(t, "before", wc, c.dirty, true)
			}
			stubSvn(t, "exec sleep 30")
			svnDirtyTimeout = 50 * time.Millisecond
			wantEntry(t, "timed out", wc, c.dirty, false)
		})
	}
}

// Callers that ride along on a running scan get its failure too, not a clean answer.
func TestSvnDirtySharesAFailedScan(t *testing.T) {
	wc := fakeWorkingCopy(t)
	release := filepath.Join(t.TempDir(), "release")
	stubSvn(t, "while [ ! -e '"+release+"' ]; do sleep 0.01; done; exit 1")
	type answer struct{ dirty, ok bool }
	leader := make(chan answer, 1)
	go func() {
		dirty, ok := svnDirty(wc)
		leader <- answer{dirty, ok}
	}()
	// The stub holds the scan open until it is released, so it is there to be found.
	var scan *svnDirtyScan
	for deadline := time.Now().Add(10 * time.Second); scan == nil; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no scan is running")
		}
		svnDirtyState.mu.Lock()
		scan = svnDirtyState.running[wc]
		svnDirtyState.mu.Unlock()
	}
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := <-leader; got != (answer{false, false}) {
		t.Fatalf("leader = %+v, want dirty and ok false", got)
	}

	// Listing the finished scan as running again makes the next call a rider without having to
	// catch it waiting. A call that scanned for itself would answer true, true from this stub.
	stubSvn(t, "echo 'M       a.txt'")
	svnDirtyState.mu.Lock()
	svnDirtyState.running[wc] = scan
	svnDirtyState.mu.Unlock()
	dirty, ok := svnDirty(wc)
	svnDirtyState.mu.Lock()
	delete(svnDirtyState.running, wc)
	svnDirtyState.mu.Unlock()
	if dirty || ok {
		t.Fatalf("rider: dirty=%v ok=%v, want the shared scan's false, false", dirty, ok)
	}
}

// svn reads an "@" in a path as a peg revision and refuses the status of such a folder.
func TestSvnDirtyFolderNameWithAt(t *testing.T) {
	if !svnAvailable() {
		t.Skip("svn not installed")
	}
	if _, err := exec.LookPath("svnadmin"); err != nil {
		t.Skip("svnadmin not installed")
	}
	root := t.TempDir()
	repo := filepath.Join(root, "srv")
	if out, err := exec.Command("svnadmin", "create", repo).CombinedOutput(); err != nil {
		t.Fatalf("svnadmin create: %v: %s", err, out)
	}
	wc := filepath.Join(root, "docs@main")
	if out, err := runSvnAuthed(t.Context(), nil, "checkout", "file://"+repo, wc); err != nil {
		t.Fatalf("checkout: %v: %s", err, out)
	}
	wantEntry(t, "fresh checkout", wc, false, true)
	if err := os.WriteFile(filepath.Join(wc, "new.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantEntry(t, "unversioned file", wc, true, true)
}

// Update and Cleanup pass the working copy to svn as a target, where an unterminated "@" in
// the folder name is a peg revision ("a peg revision is not allowed here").
func TestUpdateAndCleanupFolderNameWithAt(t *testing.T) {
	if !svnAvailable() {
		t.Skip("svn not installed")
	}
	if _, err := exec.LookPath("svnadmin"); err != nil {
		t.Skip("svnadmin not installed")
	}
	t.Setenv("HOME", t.TempDir())
	repo := filepath.Join(t.TempDir(), "srv")
	if out, err := exec.Command("svnadmin", "create", repo).CombinedOutput(); err != nil {
		t.Fatalf("svnadmin create: %v: %s", err, out)
	}
	// "a@" and "r@12" are the shapes where svn would take the tail for a revision.
	for _, name := range []string{"docs@main", "a@", "r@12"} {
		t.Run(name, func(t *testing.T) {
			wc := filepath.Join(gitx.ReposRoot(), name)
			if out, err := runSvnAuthed(t.Context(), nil, "checkout", "file://"+repo, wc); err != nil {
				t.Fatalf("checkout: %v: %s", err, out)
			}
			for _, h := range []struct {
				action string
				handle http.HandlerFunc
			}{{"svn-update", HandleUpdate}, {"svn-cleanup", HandleCleanup}} {
				req := httptest.NewRequest(http.MethodPost, "/repos/x/"+h.action, nil)
				req.SetPathValue("name", name)
				w := httptest.NewRecorder()
				h.handle(w, req)
				if w.Code != http.StatusOK {
					t.Errorf("%s: %d %s", h.action, w.Code, w.Body)
				}
			}
		})
	}
}

type bufSink struct{ strings.Builder }

func (s *bufSink) Tail() string { return s.String() }

// The automatic "cleanup, then retry once" for a locked copy must reach cleanup with the
// terminated target, and must repeat the original command unchanged: a checkout destination
// that gained an "@" would be another folder.
func TestLockedCopyHealsWithFolderNameWithAt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	wc := filepath.Join(gitx.ReposRoot(), "docs@main")
	if err := os.MkdirAll(filepath.Join(wc, ".svn"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Records every update / checkout / cleanup; the first update or checkout finds a lock.
	stub := func(t *testing.T) (calls func() []string) {
		t.Helper()
		bin := t.TempDir()
		log, locked := filepath.Join(bin, "log"), filepath.Join(bin, "locked")
		// The subcommand is matched as a word of its own: a substring of the whole argv would
		// also match a temp directory that happens to contain "status" or "cleanup".
		script := "#!/bin/sh\nall=\"$*\"\nwhile [ \"${1#--}\" != \"$1\" ]; do shift; done\n" +
			"case \"$1\" in info|status) exit 0;; esac\n" +
			"echo \"$all\" >>'" + log + "'\n[ \"$1\" = cleanup ] && exit 0\n" +
			"[ -e '" + locked + "' ] && exit 0\n: >'" + locked + "'\n" +
			"echo 'svn: E155004: working copy locked' >&2\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, "svn"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		return func() []string {
			b, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			return strings.Split(strings.TrimSpace(string(b)), "\n")
		}
	}
	check := func(t *testing.T, got []string, op string) {
		t.Helper()
		want := []string{op, "--non-interactive cleanup " + wc + "@", op}
		if !slices.Equal(got, want) {
			t.Fatalf("svn calls = %q, want %q", got, want)
		}
	}
	t.Run("update", func(t *testing.T) {
		calls := stub(t)
		req := httptest.NewRequest(http.MethodPost, "/repos/x/svn-update", nil)
		req.SetPathValue("name", "docs@main")
		w := httptest.NewRecorder()
		HandleUpdate(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("update: %d %s", w.Code, w.Body)
		}
		check(t, calls(), "--non-interactive --no-auth-cache update "+wc+"@")
	})
	t.Run("checkout job", func(t *testing.T) {
		calls := stub(t)
		var sink bufSink
		if out, err := runSvnAuthedHealingSink(t.Context(), &sink, wc, nil, "checkout", "file:///srv", wc); err != nil {
			t.Fatalf("checkout: %v: %s", err, out)
		}
		check(t, calls(), "--non-interactive --no-auth-cache checkout file:///srv "+wc)
	})
}
