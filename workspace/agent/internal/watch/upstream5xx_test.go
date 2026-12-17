package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const statusWatchHint = "watch source=status ref=github types=status.recovered"

// Every GitHub read path names the status watch on a 5xx, and on nothing else.
func TestGitHubHintsStatusWatchOnlyOn5xx(t *testing.T) {
	code := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
	t.Cleanup(srv.Close)
	gh := NewGitHub(func() (string, error) { return "tok", nil }, nil)
	gh.API = srv.URL

	ctx := context.Background()
	reads := map[string]func() error{
		"pr resolve": func() error { _, err := gh.Resolve(ctx, "o/r#7", ""); return err },
		"pr poll": func() error {
			_, _, _, err := gh.Poll(ctx, "github:o/r#7", nil, nil)
			return err
		},
		"run resolve": func() error {
			_, err := (&GitHubActions{GH: gh}).Resolve(ctx, "o/r:run/5", "")
			return err
		},
		"workflow resolve": func() error {
			_, err := (&GitHubActions{GH: gh}).Resolve(ctx, "o/r:ci.yml", "")
			return err
		},
		"run poll": func() error {
			_, _, _, err := (&GitHubActions{GH: gh}).Poll(ctx, runSubject("o/r", 5, 0), nil, nil)
			return err
		},
		"issue resolve": func() error {
			_, err := (&GitHubIssues{GH: gh}).Resolve(ctx, "o/r#7", "")
			return err
		},
		"graphql": func() error { _, err := gh.issueDetail(ctx, "o/r", 7); return err },
		"releases resolve": func() error {
			_, err := (&GitHubReleases{GH: gh}).Resolve(ctx, "o/r:releases", "")
			return err
		},
		"tags resolve": func() error {
			_, err := (&GitHubTags{GH: gh}).Resolve(ctx, "o/r:tags", "")
			return err
		},
	}
	for name, read := range reads {
		for _, c := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable} {
			code = c
			if err := read(); err == nil || !strings.Contains(err.Error(), statusWatchHint) {
				t.Errorf("%s on %d = %v, want the status watch hint", name, c, err)
			}
		}
		for _, c := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity} {
			code = c
			if err := read(); err == nil || strings.Contains(err.Error(), "status.recovered") {
				t.Errorf("%s on %d = %v, want an error without the hint", name, c, err)
			}
		}
	}
}

// The reads after the first one of a source carry the hint too.
func TestGitHubHintOnLaterReads(t *testing.T) {
	tags := make([]map[string]any, tagsPerPage)
	for i := range tags {
		tags[i] = map[string]any{"name": fmt.Sprintf("v%d", i)}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/pulls/7":
			_ = json.NewEncoder(w).Encode(openPull(nil, "unknown"))
		case r.URL.Path == "/repos/o/r/tags" && r.URL.Query().Get("page") != "2":
			_ = json.NewEncoder(w).Encode(tags)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(srv.Close)
	gh := NewGitHub(func() (string, error) { return "tok", nil }, nil)
	gh.API = srv.URL
	ctx := context.Background()

	_, _, _, err := gh.Poll(ctx, "github:o/r#7", nil, nil)
	if err == nil || !strings.Contains(err.Error(), statusWatchHint) || !strings.Contains(err.Error(), "/commits/") {
		t.Errorf("pr poll with checks failing = %v", err)
	}
	_, err = (&GitHubTags{GH: gh}).Resolve(ctx, "o/r:tags", "")
	if err == nil || !strings.Contains(err.Error(), statusWatchHint) || !strings.Contains(err.Error(), "tag list") {
		t.Errorf("tags resolve with page 2 failing = %v", err)
	}
}

// A pinned attempt that reads 404 asks whether the run itself exists. A 5xx there is an outage:
// neither a refusal nor a gone run.
func TestGitHubAttemptCheckKeepsTheOutage(t *testing.T) {
	base := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/attempts/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(base)
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(srv.Close)
	gh := NewGitHub(func() (string, error) { return "tok", nil }, nil)
	gh.API = srv.URL
	a := &GitHubActions{GH: gh}
	ctx := context.Background()
	pinned := "https://github.com/o/r/actions/runs/5/attempts/2"

	if _, err := a.Resolve(ctx, pinned, ""); err != nil {
		t.Errorf("resolve with the run readable = %v", err)
	}
	if _, _, _, err := a.Poll(ctx, runSubject("o/r", 5, 2), nil, nil); err != nil {
		t.Errorf("poll with the run readable = %v", err)
	}
	base = http.StatusServiceUnavailable
	var refused *ErrRefused
	var gone *ErrGone
	_, err := a.Resolve(ctx, pinned, "")
	if err == nil || errors.As(err, &refused) || !strings.Contains(err.Error(), statusWatchHint) {
		t.Errorf("resolve in an outage = %v", err)
	}
	_, _, _, err = a.Poll(ctx, runSubject("o/r", 5, 2), nil, nil)
	if err == nil || errors.As(err, &gone) || !strings.Contains(err.Error(), statusWatchHint) {
		t.Errorf("poll in an outage = %v", err)
	}
}

type statusErr int

func (e statusErr) Error() string   { return fmt.Sprintf("github %d", int(e)) }
func (e statusErr) HTTPStatus() int { return int(e) }

// The review threads come from another reader; only its 5xx earns the hint.
func TestGitHubHintOnUnreadThreads(t *testing.T) {
	for _, c := range []struct {
		code int
		want bool
	}{{http.StatusServiceUnavailable, true}, {http.StatusForbidden, false}} {
		f := newFakeGitHub()
		f.bodies[pullPath] = openPull(nil, "unknown")
		f.bodies[runsPath] = map[string]any{"total_count": 0, "check_runs": []any{}}
		f.bodies[statusPath] = map[string]any{"total_count": 0, "statuses": []any{}}
		f.bodies[reviewsPath] = []any{}
		g := newTestGitHub(t, f)
		g.Threads = func(context.Context, string, int) (int, error) { return 0, statusErr(c.code) }
		var cur json.RawMessage
		var err error
		for range ghThreadFailLimit {
			var next json.RawMessage
			_, next, _, err = g.Poll(context.Background(), "github:o/r#7", cur, []string{typeThreads})
			if err == nil {
				cur = next
			}
		}
		if err == nil || strings.Contains(err.Error(), statusWatchHint) != c.want {
			t.Errorf("threads %d = %v, hint wanted %v", c.code, err, c.want)
		}
	}
}
