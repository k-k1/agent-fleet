package memoryx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A save into a listed repository looks at the folders first. Nothing is written when the caller
// gave up meanwhile, or when another working copy took the folder.
func TestAgentMemorySaveIntoAListedRepository(t *testing.T) {
	home, clone, _ := agentMemTestEnv(t)
	session.WriteMeta(session.Meta{Name: "of-project", Dir: home, Kind: "claude", ProjectID: "prj_1"})
	target := agentMemProjectFor(clone)
	listed, exists := ListedRepos, ProjectExists
	t.Cleanup(func() { ListedRepos, ProjectExists = listed, exists })
	ProjectExists = func(string) bool { return true }

	for _, c := range []struct {
		name          string
		gone, swapped bool
		status        int
	}{
		{"gave-up", true, false, http.StatusInternalServerError},
		{"swapped", false, true, http.StatusBadRequest},
		{"saved", false, false, http.StatusOK},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ListedRepos = func(look context.Context, _ string) []ListedRepo {
			if _, bounded := look.Deadline(); !bounded {
				t.Error("the look at the folders has no end")
			}
			if c.gone {
				cancel()
			}
			return []ListedRepo{{Dir: clone, Still: func() bool { return !c.swapped }}}
		}
		body, _ := json.Marshal(agentMemSaveReq{Session: "of-project", Repository: target.ID, Name: c.name, Description: "d", Body: "b"})
		rec := httptest.NewRecorder()
		HandleAgentMemorySave(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(string(body))))
		if rec.Code != c.status {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
		_, err := agentMemRead(agentMemCallerT(t, "claude-main"), agentMemScopeProject, c.name)
		if written := err == nil; written != (c.status == http.StatusOK) {
			t.Errorf("%s: written = %v", c.name, written)
		}
	}
}

// Waiting for the store's locks can outlast the caller, and the entry of the project.
func TestAgentMemoryWriteAsksAgainUnderItsLocks(t *testing.T) {
	_, _, _ = agentMemTestEnv(t)
	for name, stop := range map[string]func(cancel func(), listed *atomic.Bool){
		"gave up":                  func(cancel func(), _ *atomic.Bool) { cancel() },
		"unlisted":                 func(_ func(), listed *atomic.Bool) { listed.Store(false) },
		"gave up during the check": nil,
	} {
		c := agentMemCallerT(t, "claude-main")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var listed atomic.Bool
		listed.Store(true)
		c.ctx, c.still = ctx, listed.Load
		if stop == nil {
			stop = func(func(), *atomic.Bool) {}
			c.still = func() bool { cancel(); return true }
		}

		memorySnapshotMu.Lock()
		done := make(chan error, 1)
		go func() {
			_, err := agentMemSave(c, agentMemSaveReq{Name: "late", Description: "d", Body: "b"}, time.Now())
			done <- err
		}()
		stop(cancel, &listed)
		memorySnapshotMu.Unlock()
		if err := <-done; err == nil {
			t.Errorf("%s: the write was made", name)
		}
		if _, err := agentMemRead(agentMemCallerT(t, "claude-main"), agentMemScopeProject, "late"); err == nil {
			t.Errorf("%s: the memory exists", name)
		}
	}
}

// A read waits for the store's lock as well, and can outlast the entry of the project.
func TestAgentMemoryReadAsksAgainUnderItsLock(t *testing.T) {
	_, _, _ = agentMemTestEnv(t)
	own := agentMemCallerT(t, "claude-main")
	if _, err := agentMemSave(own, agentMemSaveReq{Name: "note", Description: "needle", Body: "b"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	other := *own.Project
	c := own
	c.Project, c.memberProject = nil, "prj_1"
	var on atomic.Bool
	oldHook := ListedRepos
	t.Cleanup(func() { ListedRepos = oldHook })
	ListedRepos = func(context.Context, string) []ListedRepo { return []ListedRepo{{Dir: other.Root, Still: on.Load}} }

	// Each says whether it found the memory, or the name of its repository.
	for name, find := range map[string]func() bool{
		"read":  func() bool { _, _, err := agentMemReadListed(c, "", other.ID, "note"); return err == nil },
		"holds": func() bool { return agentMemHolds(c.in(agentMemListedRepo{other, on.Load}), "note") },
		"search": func() bool {
			hits, _, err := agentMemSearchRanked(c, "needle", 0)
			return err != nil || len(hits) > 0
		},
		"index": func() bool { x, err := agentMemListIndex(c, 0); return err != nil || len(x.Others) > 0 },
	} {
		on.Store(true)
		if !find() {
			t.Fatalf("%s: does not find what is listed", name)
		}
		asked := make(chan struct{}, 100)
		ListedRepos = func(context.Context, string) []ListedRepo {
			return []ListedRepo{{Dir: other.Root, Still: func() bool { v := on.Load(); asked <- struct{}{}; return v }}}
		}
		agentMemMu.Lock()
		done := make(chan bool, 1)
		go func() { done <- find() }()
		if name != "holds" {
			<-asked // the check before the lock
		}
		on.Store(false)
		agentMemMu.Unlock()
		if <-done {
			t.Errorf("%s: found in a repository taken off the list", name)
		}
	}
}

// An edit that removes two repositories between their checks leaves neither.
func TestDropGoneIsOfOneMoment(t *testing.T) {
	removed := false
	got := agentMemDropGone([]string{"a", "b", "own"}, func(s string) bool {
		if s == "b" {
			removed = true // while b is looked at, after a
		}
		return removed && s != "own"
	})
	if !slices.Equal(got, []string{"own"}) {
		t.Errorf("left = %v", got)
	}
}
