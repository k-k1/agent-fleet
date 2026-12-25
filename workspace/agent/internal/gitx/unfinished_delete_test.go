package gitx

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func unfinishedTestDir(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(home, "sessions"))
	dir := filepath.Join(home, "folder")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A record that could not be written leaves nothing in memory either: the delete is over.
func TestRecordThatCannotBeWrittenIsForgotten(t *testing.T) {
	dir := unfinishedTestDir(t)
	if err := os.MkdirAll(filepath.Dir(unfinishedDir()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unfinishedDir(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := recordDelete(dir, []session.Meta{{Name: "norec1"}}); !errors.Is(err, errDeleteNotRecorded) {
		t.Fatalf("err = %v, want errDeleteNotRecorded", err)
	}
	unfinished.mu.Lock()
	defer unfinished.mu.Unlock()
	if r := unfinished.m[unfinishedPath(dir)]; r != nil {
		t.Fatalf("left in memory: %+v", r)
	}
}

// A removal that fails with the folder gone drops the inode, on disk too: a new folder at the path
// can be given the same one, and must not read as the folder that was never taken.
func TestFailedRemovalForgetsTheInodeOfAFolderThatIsGone(t *testing.T) {
	dir := unfinishedTestDir(t)
	_, err := RemoveWithShellTrash(dir, []session.Meta{{Name: "inode1"}}, func() error {
		if got := unfinishedSessions(dir)["inode1"]; got == 0 || !neverTaken(dir, got) {
			t.Errorf("inode while the folder stands = %d", got)
		}
		return errors.Join(os.Remove(dir), errors.New("failed all the same"))
	})
	if err == nil {
		t.Fatal("the failure was not reported")
	}
	LoadUnfinishedDeletes()
	if got, held := unfinishedSessions(dir)["inode1"]; !held || got != 0 {
		t.Fatalf("inode = %d, held %v; want 0, true", got, held)
	}
}

// A session the retry failed to settle stays written down, unless it was released meanwhile.
func TestReleasedSessionDoesNotComeBackAsFailed(t *testing.T) {
	dir := unfinishedTestDir(t)
	kept, released := session.Meta{Name: "kept1"}, session.Meta{Name: "released1"}
	if _, err := recordDelete(dir, []session.Meta{kept, released}); err != nil {
		t.Fatal(err)
	}
	ReleaseFromDelete(released.Name)
	recordSettled(dir, []session.Meta{kept, released}, map[string]bool{kept.Name: true, released.Name: true}, true)
	got := unfinishedSessions(dir)
	if _, held := got[kept.Name]; !held || len(got) != 1 {
		t.Fatalf("written down = %v, want only %s", got, kept.Name)
	}
}
