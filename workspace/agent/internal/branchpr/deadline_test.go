package branchpr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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
				_, err := fetchWithin(t, c, k, 200*time.Millisecond)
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
		_, err := fetchWithin(t, c, Key{Repo: "o/r", Number: 4}, 500*time.Millisecond)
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

// Reads that give up on a credential call that hangs share it: a store that stays locked does
// not gather one waiting call per read.
func TestFetchSinceSharesOneHangingCredentialCall(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var calls atomic.Int32
	c := newTestCache("http://unused", "tok")
	c.Token = func() (string, error) {
		calls.Add(1)
		<-release
		return "tok", nil
	}
	for range 4 {
		if _, err := fetchWithin(t, c, Key{Repo: "o/r", Number: 4}, 100*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("FetchSince = %v; want the deadline", err)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d credential calls are waiting, want 1", n)
	}
}

// A read that starts while an earlier credential lookup is still out does not take that lookup's
// answer: the connection may have been removed since it read the store.
func TestFetchSinceDoesNotTakeACredentialReadBeforeItAsked(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	release := make(chan struct{})
	var calls atomic.Int32
	c := newTestCache(srv.URL, "tok")
	c.Token = func() (string, error) {
		if calls.Add(1) == 1 {
			<-release
			return "old", nil // read before the disconnect
		}
		return "", nil
	}
	k := Key{Repo: "o/r", Number: 4}
	if _, err := fetchWithin(t, c, k, 100*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("FetchSince = %v; want the deadline", err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := fetchWithin(t, c, k, 10*time.Second)
		result <- err
	}()
	time.Sleep(100 * time.Millisecond) // the second read is waiting on the first lookup by now
	close(release)
	if err := <-result; !ErrNotConnected(err) || requests.Load() != 0 || calls.Load() != 2 {
		t.Fatalf("FetchSince = %v, requests=%d, lookups=%d; want not connected from a new lookup", err, requests.Load(), calls.Load())
	}
}

// A cached answer is not handed out either once ctx has ended while waiting for the cache.
func TestFetchSinceEndedBeforeACachedAnswerIsTakenFails(t *testing.T) {
	c := newTestCache("http://unused", "tok")
	k := Key{Repo: "o/r", Number: 4}
	c.entries[k] = &entry{pr: &PR{Number: 4, State: "open"}, fetched: time.Now(), direct: time.Now(), asked: time.Now()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.mu.Lock()
	result := make(chan error, 1)
	go func() {
		_, err := c.FetchSince(ctx, []Key{k}, time.Time{})
		result <- err
	}()
	time.Sleep(100 * time.Millisecond) // FetchSince is at the lock by now
	cancel()
	c.mu.Unlock()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("FetchSince = %v; want the cancellation", err)
	}
}
