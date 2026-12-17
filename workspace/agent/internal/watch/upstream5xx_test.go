package watch

import (
	"context"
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
