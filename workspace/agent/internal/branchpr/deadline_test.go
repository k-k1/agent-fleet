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
	case <-time.After(5 * time.Second):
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
			gone := make(chan struct{}, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				holdUntilAbandoned(w, r, gone)
			}))
			defer srv.Close()
			c := newCache(srv.URL, srv.Client())
			k := Key{Repo: "o/r", Number: 4}
			got, err := fetchWithin(t, c, k, 100*time.Millisecond)
			if !errors.Is(err, context.DeadlineExceeded) || got != nil {
				t.Fatalf("FetchSince = %v, %v; want the deadline", got, err)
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

	got, err := fetchWithin(t, c, k, 500*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) || got != nil {
		t.Fatalf("FetchSince = %v, %v; want the deadline", got, err)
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
