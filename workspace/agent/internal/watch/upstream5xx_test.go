package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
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

// outageCases are the statuses of an outage, which earn the hint, and the ones that do not.
var outageCases = []struct {
	code int
	hint bool
}{
	{http.StatusInternalServerError, true}, {http.StatusBadGateway, true}, {http.StatusServiceUnavailable, true}, {599, true},
	{http.StatusBadRequest, false}, {http.StatusForbidden, false}, {http.StatusConflict, false},
	{http.StatusUnprocessableEntity, false}, {http.StatusTooManyRequests, false},
}

func checkHint(t *testing.T, what, service string, code int, err error, want bool) {
	t.Helper()
	if err == nil {
		t.Errorf("%s on %d: no error", what, code)
		return
	}
	has := strings.Contains(err.Error(), "watch source=status ref="+service+" types=status.recovered")
	if has != want || strings.Contains(err.Error(), "source=status") != want {
		t.Errorf("%s on %d = %v, %s hint wanted %v", what, code, err, service, want)
	}
	if r, perr := parseStatusRef(service); perr != nil || r.service != service {
		t.Errorf("the hint names a ref the status source refuses: %q", service)
	}
}

// Every Bitbucket Pipelines read hints at Bitbucket's status on a 5xx, and on nothing else.
func TestPipelinesHintStatusWatchOnlyOn5xx(t *testing.T) {
	const steps = "/2.0/repositories/w/r/pipelines/%7Bu-55%7D/steps/?pagelen=100"
	ctx := context.Background()
	for _, c := range outageCases {
		f := newFakeGitHub()
		p := newTestPipelines(t, f)
		f.status[plRunPathOf(57)], f.status[plList5], f.status[plList50], f.status[steps] = c.code, c.code, c.code, c.code
		f.bodies[plRunPathOf(55)] = plRunBody(55, "COMPLETED", "FAILED", "2026-11-10T01:00:00Z", "2026-11-10T02:05:00Z", "main", "")

		_, err := p.Resolve(ctx, "w/r:run/57", "")
		checkHint(t, "run resolve", "bitbucket", c.code, err, c.hint)
		_, err = p.Resolve(ctx, "w/r:pipelines", "")
		checkHint(t, "next run resolve", "bitbucket", c.code, err, c.hint)
		_, _, _, err = p.Poll(ctx, "bitbucket:w/r/pipelines/runs/57", nil, nil)
		checkHint(t, "run poll", "bitbucket", c.code, err, c.hint)
		_, _, _, err = p.Poll(ctx, plPipSubject("w/r", "", "main", 31, 0), nil, nil)
		checkHint(t, "next run poll", "bitbucket", c.code, err, c.hint)
		_, _, _, err = p.Poll(ctx, "bitbucket:w/r/pipelines/runs/55", nil, nil)
		checkHint(t, "steps of a failed run", "bitbucket", c.code, err, c.hint)
	}
}

// The Bitbucket PR source reads through a cache of another package; its 5xx earns the hint too.
func TestBitbucketHintsStatusWatchOnlyOn5xx(t *testing.T) {
	ctx := context.Background()
	for _, c := range outageCases {
		b := &Bitbucket{Read: func(context.Context, string, int) (*branchpr.PR, error) {
			return nil, fmt.Errorf("not answered: %w", &branchpr.StatusError{Provider: "bitbucket", Code: c.code})
		}}
		_, err := b.Resolve(ctx, "w/r#4", "")
		checkHint(t, "resolve", "bitbucket", c.code, err, c.hint)
		_, _, _, err = b.Poll(ctx, "bitbucket:w/r#4", nil, nil)
		checkHint(t, "poll", "bitbucket", c.code, err, c.hint)
	}
	b := &Bitbucket{Read: func(context.Context, string, int) (*branchpr.PR, error) { return nil, errors.New("connection reset") }}
	_, _, _, err := b.Poll(ctx, "bitbucket:w/r#4", nil, nil)
	checkHint(t, "poll without an answer", "bitbucket", 0, err, false)
}

// Every Jira read hints at Jira's status on a 5xx of a Jira Cloud site, and on nothing else: a
// self-hosted Jira has no public status page.
func TestJiraHintsStatusWatchOnlyOn5xxOfTheCloud(t *testing.T) {
	ctx := context.Background()
	for host, cloud := range map[string]bool{
		"acme.atlassian.net": true, "acme.atlassian.net:443": true, "jira.example.com": false, "jira.example.com:8443": false,
		"acme.atlassian.net.example.com": false, "acme.atlassian.net:8443": false, "notatlassian.net": false,
	} {
		for _, c := range outageCases {
			f := newJiraFake()
			f.host = host
			f.issueCode = c.code
			_, err := newJira(f).Resolve(ctx, "PROJ-7", "")
			checkHint(t, "resolve at "+host, "jira", c.code, err, c.hint && cloud)
			_, _, _, err = newJira(f).Poll(ctx, SubjectID("jira:"+host+"/PROJ-7"), nil, nil)
			checkHint(t, "poll at "+host, "jira", c.code, err, c.hint && cloud)

			// The second read of a watch for a status name.
			f.issueCode = 0
			j := &Jira{Get: func(ctx context.Context, path string) (JiraAnswer, error) {
				a, err := f.get(ctx, path)
				if strings.HasSuffix(path, "/statuses") {
					a.Status = c.code
				}
				return a, err
			}}
			_, err = j.Resolve(ctx, "PROJ-7:In Review", "")
			checkHint(t, "status names at "+host, "jira", c.code, err, c.hint && cloud)
		}
	}
}

// The bkt, jira and confluence wrappers are shell scripts and carry their own copies of the hint.
func TestShellWrappersCarryStatusHint(t *testing.T) {
	for file, service := range map[string]string{"bkt-auth-wrapper.sh": "bitbucket", "jira-auth-wrapper.sh": "jira", "confluence-auth-wrapper.sh": "confluence"} {
		b, err := os.ReadFile("../../../" + file)
		if err != nil {
			t.Fatal(err)
		}
		if want := StatusHint(service); !strings.Contains(string(b), want) {
			t.Errorf("workspace/%s does not contain %q", file, want)
		}
	}
}
