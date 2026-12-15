package branchpr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// holdUntilAbandoned keeps a request open until the client gives it up, and says so on gone. It
// lets go on its own after a while, so a request that carries no context fails the test rather
// than hanging it.
func holdUntilAbandoned(w http.ResponseWriter, r *http.Request, gone chan<- struct{}) {
	// The server notices a closed connection only once the request body is read.
	_, _ = io.Copy(io.Discard, r.Body)
	select {
	case <-r.Context().Done():
		select {
		case gone <- struct{}{}:
		default:
		}
	case <-time.After(10 * time.Second):
		w.WriteHeader(http.StatusInternalServerError)
	}
}

func fetchWithin(t *testing.T, c *Cache, k Key, d time.Duration) (map[Key]*PR, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return c.FetchSince(ctx, []Key{k}, time.Time{})
}

// The caller's context reaches every provider's requests: at its deadline FetchSince returns and
// the request is given up, not left to the client's own timeout.
func TestFetchSinceGivesTheRequestUpAtItsDeadline(t *testing.T) {
	forge := func(kind string) func(string, *http.Client) *Cache {
		return func(url string, client *http.Client) *Cache {
			return NewForge("forge.example", func() (ForgeSite, error) {
				return ForgeSite{Kind: kind, BaseURL: "https://forge.example", APIBase: url, Client: client,
					Authorize: func(*http.Request) {}}, nil
			})
		}
	}
	for name, newCache := range map[string]func(string, *http.Client) *Cache{
		"github": func(url string, _ *http.Client) *Cache { return newTestCache(url, "tok") },
		"bitbucket": func(url string, _ *http.Client) *Cache {
			c := NewBitbucket(func() (string, error) { return "Bearer t", nil })
			c.Endpoint = url
			return c
		},
		"gitlab": forge("gitlab"),
		"gitea":  forge("gitea"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gone := make(chan struct{}, 1)
			var asked atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				holdUntilAbandoned(w, r, gone)
			}))
			defer srv.Close()
			c := newCache(srv.URL, srv.Client())
			k := Key{Repo: "o/r", Number: 4}
			// Long enough for the request to reach the server on a loaded host.
			got, err := fetchWithin(t, c, k, 2*time.Second)
			if !errors.Is(err, context.DeadlineExceeded) || got != nil || asked.Load() == 0 {
				t.Fatalf("FetchSince = %v, %v, asked %d; want the deadline on a request out", got, err, asked.Load())
			}
			select {
			case <-gone:
			case <-time.After(3 * time.Second):
				t.Fatal("the request was not given up at the deadline")
			}
			if held := c.Peek([]Key{k}); len(held) != 0 {
				t.Fatalf("stored %+v from a read cut off", held[k])
			}
		})
	}
}

// A Bitbucket read whose PR answered but whose follow-up call did not is not a success past the
// deadline, is not stored, and does not record the conflict state as failed: the next read asks
// for it again.
func TestFetchSinceCutInAFollowUpCallKeepsNothing(t *testing.T) {
	var held atomic.Bool
	held.Store(true)
	var conflicts atomic.Int32
	gone := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/conflicts"):
			conflicts.Add(1)
			if held.Load() {
				holdUntilAbandoned(w, r, gone)
				return
			}
			fmt.Fprint(w, `{"values":[]}`)
		case strings.HasSuffix(r.URL.Path, "/statuses"):
			fmt.Fprint(w, `{"values":[{"state":"SUCCESSFUL","key":"ci"}]}`)
		default:
			fmt.Fprint(w, bbPR(4, "OPEN", false, "f", "o/r"))
		}
	}))
	defer srv.Close()
	c := NewBitbucket(func() (string, error) { return "Bearer t", nil })
	c.Endpoint = srv.URL
	k := Key{Repo: "o/r", Number: 4}

	got, err := fetchWithin(t, c, k, 2*time.Second)
	if !errors.Is(err, context.DeadlineExceeded) || got != nil || conflicts.Load() != 1 {
		t.Fatalf("FetchSince = %v, %v, conflict calls=%d; want the deadline in the conflict call", got, err, conflicts.Load())
	}
	if kept := c.Peek([]Key{k}); len(kept) != 0 {
		t.Fatalf("stored %+v from a read cut off", kept[k])
	}
	held.Store(false)
	got, err = fetchWithin(t, c, k, 5*time.Second)
	if err != nil || got[k] == nil || got[k].Mergeable != "MERGEABLE" || conflicts.Load() != 2 {
		t.Fatalf("next read = %+v, %v, conflict calls=%d; want the conflict state asked again", got[k], err, conflicts.Load())
	}
}

// A credential lookup or renewal that hangs does not hold the caller past its deadline, and is
// left to finish: cutting a renewal off could lose the connection.
func TestFetchSinceStopsWaitingForTheCredentialAtItsDeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	k := Key{Repo: "o/r", Number: 4}
	for _, which := range []string{"token", "renew"} {
		t.Run(which, func(t *testing.T) {
			release, finished := make(chan struct{}), make(chan struct{})
			wait := func() (string, error) {
				defer close(finished)
				<-release
				return "new", nil
			}
			c := newTestCache(srv.URL, "tok")
			if which == "token" {
				c.Token = wait
			} else {
				c.Renew = func(string) (string, error) { return wait() }
			}
			result := make(chan error, 1)
			go func() {
				_, err := fetchWithin(t, c, k, 2*time.Second)
				result <- err
			}()
			select {
			case err := <-result:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("FetchSince = %v; want the deadline", err)
				}
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("FetchSince waited for the credential past its deadline")
			}
			close(release)
			select {
			case <-finished:
			case <-time.After(5 * time.Second):
				t.Fatal("the credential call did not finish")
			}
		})
	}
}

// The wait for the cache's lock counts toward the deadline: an answer in hand when ctx ends
// there is not stored.
func TestFetchSinceEndedWhileWaitingForTheCacheStoresNothing(t *testing.T) {
	c := newTestCache("http://unused", "tok")
	k := Key{Repo: "o/r", Number: 4}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.fetch = func(context.Context, string, []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
		c.mu.Lock()
		go func() {
			time.Sleep(100 * time.Millisecond) // FetchSince is at the lock by now
			cancel()
			c.mu.Unlock()
		}()
		return map[Key]*PR{k: {Number: 4, State: "open"}}, nil, 0, nil
	}
	got, err := c.FetchSince(ctx, []Key{k}, time.Time{})
	if !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("FetchSince = %v, %v; want the cancellation", got, err)
	}
	if kept := c.Peek([]Key{k}); len(kept) != 0 {
		t.Fatalf("stored %+v after ctx ended", kept[k])
	}
}

// A forge reads its connection once more inside the fetch; that wait ends with ctx as well.
func TestFetchSinceStopsWaitingForTheForgeConnectionAtItsDeadline(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var reads atomic.Int32
	c := NewForge("forge.example", func() (ForgeSite, error) {
		if reads.Add(1) > 1 { // the first is the "connected" look, the second the fetch's own
			<-release
		}
		return ForgeSite{Kind: "gitea"}, nil
	})
	result := make(chan error, 1)
	go func() {
		_, err := fetchWithin(t, c, Key{Repo: "o/r", Number: 4}, 2*time.Second)
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) || reads.Load() != 2 {
			t.Fatalf("FetchSince = %v, reads=%d; want the deadline in the second read", err, reads.Load())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("FetchSince waited for the connection past its deadline")
	}
}

// hungToken is a Token whose calls say they started and then hang until the test ends. Calls
// past the first hung answer "not connected" instead.
func hungToken(t *testing.T, hung int) (token func() (string, error), started <-chan struct{}, calls *atomic.Int32) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	ch := make(chan struct{}, 100)
	calls = new(atomic.Int32)
	return func() (string, error) {
		if int(calls.Add(1)) > hung {
			return "", nil
		}
		ch <- struct{}{}
		<-release
		return "old", nil
	}, ch, calls
}

// leaveWaiting makes a read and abandons it once its Token call is out.
func leaveWaiting(t *testing.T, c *Cache, k Key, started <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := c.FetchSince(ctx, []Key{k}, time.Time{})
		result <- err
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the credential call did not start")
	}
	cancel()
	// Bounded: the mock is released only in t.Cleanup, so an unbounded receive would hang the
	// package instead of failing here.
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("FetchSince = %v; want the cancellation", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("FetchSince did not return after its context was cancelled")
	}
}

// Reads that give up on a credential call that hangs leave a bounded number of them waiting.
func TestFetchSinceBoundsTheCredentialCallsItLeavesWaiting(t *testing.T) {
	token, started, calls := hungToken(t, maxWaitedCalls+3)
	c := newTestCache("http://unused", "tok")
	c.Token = token
	k := Key{Repo: "o/r", Number: 4}
	for range maxWaitedCalls {
		leaveWaiting(t, c, k, started)
	}
	for range 3 {
		if _, err := fetchWithin(t, c, k, 50*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("FetchSince = %v; want the deadline", err)
		}
	}
	if n := calls.Load(); n != maxWaitedCalls {
		t.Fatalf("%d credential calls were made, want %d", n, maxWaitedCalls)
	}
}

// A read does not wait for, or take the answer of, a credential lookup an earlier read left
// behind: the connection may have been removed or saved again since.
func TestFetchSinceLooksTheCredentialUpItself(t *testing.T) {
	token, started, _ := hungToken(t, 1)
	c := newTestCache("http://unused", "tok")
	c.Token = token
	k := Key{Repo: "o/r", Number: 4}
	leaveWaiting(t, c, k, started)
	if _, err := fetchWithin(t, c, k, 10*time.Second); !ErrNotConnected(err) {
		t.Fatalf("FetchSince = %v; want not connected while the first lookup is still out", err)
	}
}

// A slot that frees as ctx ends starts nothing: a renewal must not be sent for a caller that
// has gone.
func TestAwaitStartsNothingOnceCtxEnded(t *testing.T) {
	var w waited[int]
	var started atomic.Int32
	call := func() (int, error) { started.Add(1); return 0, nil }
	w.once.Do(func() { w.slots = make(chan struct{}, 1) })
	for range 200 {
		w.slots <- struct{}{}
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() {
			_, err := w.await(ctx, call)
			result <- err
		}()
		cancel()
		<-w.slots // ready together with ctx.Done
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("await = %v; want the cancellation", err)
		}
	}
	w.slots <- struct{}{} // the last goroutine has given its slot back
	if n := started.Load(); n != 0 {
		t.Fatalf("%d calls started after ctx ended", n)
	}
}

// A cached answer is not handed out either once ctx has ended while waiting for the cache.
func TestFetchSinceEndedBeforeACachedAnswerIsTakenFails(t *testing.T) {
	c := newTestCache("http://unused", "tok")
	k := Key{Repo: "o/r", Number: 4}
	c.entries[k] = &entry{pr: &PR{Number: 4, State: "open"}, fetched: time.Now(), direct: time.Now(), asked: time.Now()}
	inner, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &lookedAt{Context: inner, looked: make(chan struct{})}
	c.mu.Lock()
	result := make(chan error, 1)
	go func() {
		_, err := c.FetchSince(ctx, []Key{k}, time.Time{})
		result <- err
	}()
	<-ctx.looked // past the check on entry, so only one made later can see the cancellation
	cancel()
	c.mu.Unlock()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("FetchSince = %v; want the cancellation", err)
	}
}

// lookedAt is a context that says when Err was first asked.
type lookedAt struct {
	context.Context
	once   sync.Once
	looked chan struct{}
}

func (c *lookedAt) Err() error {
	err := c.Context.Err()
	c.once.Do(func() { close(c.looked) })
	return err
}
