package sessionx

import (
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// A session's deletion must wait for a save of its side files: a save that is still staging would
// rename the file back, and a restored session would show what was deleted with it.
func TestSideFileRemovalWaitsForASave(t *testing.T) {
	for _, c := range []struct {
		name   string
		mu     *sync.Mutex
		path   func(string) string
		remove func(string)
	}{
		{"marks", &marksMu, SessionMarksPath, RemoveSessionMarks},
		{"handoff", &handoffMu, HandoffProposalPath, RemoveHandoffProposals},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			p := c.path("sabc")
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("[]"), 0o600); err != nil {
				t.Fatal(err)
			}
			c.mu.Lock()
			done := make(chan struct{})
			go func() { c.remove("sabc"); close(done) }()
			select {
			case <-done:
				t.Error("the removal did not wait for the save")
			case <-time.After(50 * time.Millisecond):
			}
			c.mu.Unlock()
			<-done
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Errorf("the file is still there: %v", err)
			}
		})
	}
}

func TestConcurrentMarksAreAllKept(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const n = 12
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := addSessionMark("sabc", &sessionMark{ID: "mk_" + strconv.Itoa(i), Quote: "q"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if list, err := readSessionMarks("sabc"); err != nil || len(list) != n {
		t.Errorf("%d marks kept of %d (err %v)", len(list), n, err)
	}
}

func TestConcurrentHandoffProposalsAreAllKept(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const n = 5
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := AddHandoffProposal("sabc", "p", "t"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if list, err := ReadHandoffProposals("sabc"); err != nil || len(list) != n {
		t.Errorf("%d proposals kept of %d (err %v)", len(list), n, err)
	}
}
