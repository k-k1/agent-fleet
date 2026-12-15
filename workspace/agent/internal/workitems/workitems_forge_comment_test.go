package workitems

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/forgehost"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin/memberorigintest"
)

type forgeHit struct{ method, path, body, query string }

// forgeServer answers every request of the connection at host with answer, and records them.
func forgeServer(t *testing.T, kind, host, base, fingerprint string, answer func(w http.ResponseWriter, h forgeHit)) func() []forgeHit {
	t.Helper()
	var mu sync.Mutex
	var hits []forgeHit
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h := forgeHit{r.Method, r.URL.EscapedPath(), string(b), r.URL.RawQuery}
		mu.Lock()
		hits = append(hits, h)
		mu.Unlock()
		answer(w, h)
	}))
	t.Cleanup(srv.Close)
	old := forgeConnFor
	t.Cleanup(func() { forgeConnFor = old })
	forgeConnFor = func(h string) (gitx.ForgeConn, error) {
		if !forgehost.Same(h, host) { // as gitx.ForgeConnFor finds it
			return gitx.ForgeConn{}, gitx.ErrForgeNotConnected
		}
		return gitx.ForgeConn{Fingerprint: fingerprint, Kind: kind, BaseURL: base, APIBase: srv.URL + "/api", Client: srv.Client()}, nil
	}
	return func() []forgeHit {
		mu.Lock()
		defer mu.Unlock()
		out := append([]forgeHit(nil), hits...)
		hits = nil
		return out
	}
}

func commentJSON(provider, key, url, body string) string {
	b, _ := json.Marshal(map[string]string{"provider": provider, "key": key, "url": url, "body": body})
	return string(b)
}

func sentBody(t *testing.T, h forgeHit) string {
	t.Helper()
	var in struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(h.body), &in); err != nil {
		t.Fatalf("payload %q: %v", h.body, err)
	}
	return in.Body
}

func TestForgeCommentPostsOnceToTheItem(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := memberorigintest.Install(t)
	for _, tc := range []struct {
		name, provider, base, key, shown, path, want string
	}{
		{"gitlab issue", "gitlab", "https://git.example/gitlab", "git.example/grp/sub/proj#3", "https://git.example/gitlab/grp/sub/proj/-/issues/3",
			"/api/projects/grp%2Fsub%2Fproj/issues/3/notes", "https://git.example/gitlab/grp/sub/proj/-/issues/3#note_77"},
		{"gitlab merge request", "gitlab", "https://git.example", "git.example/grp/proj!12", "https://git.example/grp/proj/-/merge_requests/12",
			"/api/projects/grp%2Fproj/merge_requests/12/notes", "https://git.example/grp/proj/-/merge_requests/12#note_77"},
		{"gitea issue", "gitea", "https://git.example", "git.example/o/r#5", "https://git.example/o/r/issues/5",
			"/api/repos/o/r/issues/5/comments", "https://git.example/o/r/issues/5#issuecomment-77"},
		{"gitea pull request", "gitea", "https://git.example/", "git.example/o/r#6", "https://git.example/o/r/pulls/6",
			"/api/repos/o/r/issues/6/comments", "https://git.example/o/r/pulls/6#issuecomment-77"},
	} {
		hits := forgeServer(t, tc.provider, "git.example", tc.base, "", func(w http.ResponseWriter, _ forgeHit) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":77,"html_url":"https://evil.example/"}`))
		})
		w := postComment(t, s, commentJSON(tc.provider, tc.key, tc.shown, "done & <checked>\n次の行"))
		var out struct{ URL string }
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != http.StatusOK || out.URL != tc.want {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body.String())
		}
		h := hits()
		if len(h) != 1 || h[0].method != "POST" || h[0].path != tc.path || sentBody(t, h[0]) != "done & <checked>\n次の行" {
			t.Fatalf("%s: requests = %+v", tc.name, h)
		}
	}
}

// Nothing may reach a forge when the page the member read the draft against is not the one the
// connection serves.
func TestForgeCommentRefusesAnotherServersItem(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := memberorigintest.Install(t)
	hits := forgeServer(t, "gitea", "git.example:08443", "https://git.example:08443/team-b", "", func(w http.ResponseWriter, _ forgeHit) {
		w.WriteHeader(http.StatusCreated)
	})
	for name, shown := range map[string]string{
		"another sub-path": "https://git.example:8443/team-a/o/r/issues/5",
		"another number":   "https://git.example:8443/team-b/o/r/issues/6",
		"another port":     "https://git.example/team-b/o/r/issues/5",
		"plain http":       "http://git.example:8443/team-b/o/r/issues/5",
		"a query":          "https://git.example:8443/team-b/o/r/issues/5?x=1",
		"none":             "",
	} {
		w := postComment(t, s, commentJSON("gitea", "git.example:08443/o/r#5", shown, "x"))
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "connection_changed") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if w := postComment(t, s, commentJSON("gitlab", "git.example:08443/o/r#5", "https://git.example:8443/team-b/o/r/-/issues/5", "x")); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "not_connected") {
		t.Errorf("a GitLab key on a Gitea connection: %d %s", w.Code, w.Body.String())
	}
	if h := hits(); len(h) != 0 {
		t.Fatalf("requests = %+v, want none", h)
	}
	// The browser writes the port as a number; the page is still this one.
	w := postComment(t, s, commentJSON("gitea", "git.example:08443/o/r#5", "https://git.example:8443/team-b/o/r/issues/5", "x"))
	if w.Code != http.StatusOK || len(hits()) != 1 {
		t.Errorf("same page: %d %s", w.Code, w.Body.String())
	}
}

func TestForgeCommentRefusals(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := memberorigintest.Install(t)
	for _, tc := range []struct {
		provider string
		status   int
		want     string
		maybe    bool // the comment may exist all the same
	}{
		{"gitlab", 403, "the api scope", false},
		{"gitea", 403, "the write:issue scope", false},
		{"gitea", 401, "rejected the credentials", false},
		{"gitlab", 404, "visible to this connection", false},
		{"gitea", 423, "locked", false},
		{"gitlab", 429, "rate limit", false},
		// Not a comment's creation, and not a refusal either.
		{"gitlab", 202, "answered 202", true},
		{"gitlab", 504, "answered 504", true},
		{"gitea", 307, "not followed", false},
	} {
		hits := forgeServer(t, tc.provider, "git.example", "https://git.example", "", func(w http.ResponseWriter, h forgeHit) {
			if tc.status == 307 {
				w.Header().Set("Location", h.path+"x")
			}
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(`{"message":"secret echo"}`))
		})
		page := map[string]string{"gitlab": "https://git.example/o/r/-/issues/5", "gitea": "https://git.example/o/r/issues/5"}[tc.provider]
		w := postComment(t, s, commentJSON(tc.provider, "git.example/o/r#5", page, "x"))
		got := w.Body.String()
		if w.Code != http.StatusBadGateway || !strings.Contains(got, tc.want) || strings.Contains(got, "secret echo") {
			t.Errorf("%s %d: %d %s", tc.provider, tc.status, w.Code, got)
		}
		if strings.Contains(got, "may have been posted") != tc.maybe {
			t.Errorf("%s %d: %s, want maybe-posted %v", tc.provider, tc.status, got, tc.maybe)
		}
		if n := len(hits()); n != 1 {
			t.Errorf("%s %d: %d requests, want one", tc.provider, tc.status, n)
		}
	}
	// A refusal whose body breaks off is still that refusal.
	forgeServer(t, "gitea", "git.example", "https://git.example", "", func(w http.ResponseWriter, _ forgeHit) {
		w.Header().Set("Content-Length", "500")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"mess`))
	})
	if w := postComment(t, s, commentJSON("gitea", "git.example/o/r#5", "https://git.example/o/r/issues/5", "x")); !strings.Contains(w.Body.String(), "write:issue") ||
		strings.Contains(w.Body.String(), "may have been posted") {
		t.Errorf("403 cut short: %d %s", w.Code, w.Body.String())
	}
	// A connection cut before an answer says nothing about the comment, and is not retried.
	hits := forgeServer(t, "gitea", "git.example", "https://git.example", "", func(http.ResponseWriter, forgeHit) { panic(http.ErrAbortHandler) })
	w := postComment(t, s, commentJSON("gitea", "git.example/o/r#5", "https://git.example/o/r/issues/5", "x"))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "may have been posted") || len(hits()) != 1 {
		t.Errorf("cut connection: %d %s", w.Code, w.Body.String())
	}
}

// A comment must not close, merge or assign anything, whatever the draft holds.
func TestGitLabCommentRunsNoQuickAction(t *testing.T) {
	for in, want := range map[string]string{
		"/close":                               `\/close`,
		"done\n/close\n/merge\n/assign @x":     "done\n" + `\/close` + "\n" + `\/merge` + "\n" + `\/assign @x`,
		"a\r\n/close\r\nb":                     "a\n" + `\/close` + "\nb",
		"a\n\r/Close":                          "a\n\n" + `\/Close`,
		"/label ~bug":                          `\/label ~bug`,
		"a\n/close\v\nb":                       "a\n" + `\/close` + "\nb",
		"a\n/close\f\n\x00/merge\n":            "a\n" + `\/close` + "\n" + `\/merge` + "\n",
		"a\tb\n/close\tnow":                    "a\tb\n" + `\/close` + "\tnow",
		"a\n/loc\u212a\n/\u017fubscribe\u3000": "a\n" + `\/loc` + "\u212a\n" + `\/` + "\u017fubscribe\u3000",
		"/close\u00a0/x\n/ x\n//x":             `\/close` + "\u00a0/x\n" + `\/ x` + "\n" + `\//x`,
		"see /close and src/close\n - /x":      "see /close and src/close\n - /x",
		"/home/dev/x.go changed\n/usr/bin/x":   "/home/dev/x.go changed\n/usr/bin/x",
	} {
		if got := gitlabLiteralText(in); got != want {
			t.Errorf("gitlabLiteralText(%q) = %q, want %q", in, got, want)
		}
	}
	t.Setenv("HOME", t.TempDir())
	s := memberorigintest.Install(t)
	hits := forgeServer(t, "gitlab", "git.example", "https://git.example", "", func(w http.ResponseWriter, _ forgeHit) { w.WriteHeader(http.StatusCreated) })
	w := postComment(t, s, commentJSON("gitlab", "git.example/o/r#5", "https://git.example/o/r/-/issues/5", "x\n/close"))
	// A 201 whose body says nothing is still a posted comment.
	if h := hits(); w.Code != http.StatusOK || len(h) != 1 || sentBody(t, h[0]) != "x\n"+`\/close` {
		t.Fatalf("%d %s %+v", w.Code, w.Body.String(), h)
	}
}

func TestForgeDetailSaysWhetherTheTokenMayComment(t *testing.T) {
	for _, tc := range []struct {
		name, provider string
		status         int
		body           string
		want           bool
	}{
		{"gitlab api", "gitlab", 200, `{"scopes":["read_repository","api"]}`, true},
		{"gitlab read_api", "gitlab", 200, `{"scopes":["read_api","write_repository"]}`, false},
		{"gitlab too old to say", "gitlab", 404, `{"message":"404"}`, false},
		{"gitea write:issue", "gitea", 422, `{"message":"[Body]: Required"}`, true},
		{"gitea without it", "gitea", 403, `{"message":"token does not have at least one of required scope(s)"}`, false},
		{"forgejo write:issue", "gitea", 404, `{"message":"IsErrIssueNotExist","errors":["issue does not exist [id: 0, repo_id: 1, index: 0]"]}`, true},
		{"gitea hidden repository", "gitea", 404, `{"message":"The target couldn't be found.","errors":[]}`, false},
		{"gitea behind a proxy that refuses", "gitea", 422, `{"message":"request blocked"}`, false},
		{"gitea behind a proxy's own page", "gitea", 422, `<html>[Body]:</html>`, false},
		{"gitea server error", "gitea", 500, `{}`, false},
	} {
		fp := "test:" + tc.name
		hits := forgeServer(t, tc.provider, "git.example", "https://git.example", fp, func(w http.ResponseWriter, h forgeHit) {
			switch h.path {
			case "/api/projects/o%2Fr/issues/5", "/api/repos/o/r/issues/5":
				_, _ = w.Write([]byte(`{"title":"t","state":"` + map[string]string{"gitlab": "opened", "gitea": "open"}[tc.provider] + `"}`))
			case "/api/personal_access_tokens/self", "/api/repos/o/r/issues/0/comments":
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})
		ask := func() int {
			code, out, raw := postForgeDetail(t, commentJSON(tc.provider, "git.example/o/r#5", "", ""))
			if code != http.StatusOK || out.CanComment != tc.want {
				t.Fatalf("%s: %d %s, want canComment %v", tc.name, code, raw, tc.want)
			}
			checks := 0
			for _, h := range hits() {
				// The one write sent here is the one that cannot create anything.
				if h.method != "GET" && (h.path != "/api/repos/o/r/issues/0/comments" || h.body != "{}") {
					t.Fatalf("%s: %+v", tc.name, h)
				}
				if h.path == "/api/personal_access_tokens/self" || h.method == "POST" {
					checks++
				}
			}
			return checks
		}
		if n := ask(); n != 1 {
			t.Errorf("%s: %d scope checks, want 1", tc.name, n)
		}
		// A yes holds for the connection; anything else is asked again.
		if n := ask(); n != map[bool]int{true: 0, false: 1}[tc.want] {
			t.Errorf("%s: %d scope checks on the second read", tc.name, n)
		}
	}
}

// An item read through a redirect is not known to be the one a comment on its key would reach.
func TestForgeDetailOffersNoCommentOnAMovedItem(t *testing.T) {
	hits := forgeServer(t, "gitlab", "git.example", "https://git.example", "test:moved", func(w http.ResponseWriter, h forgeHit) {
		switch h.path {
		case "/api/projects/g%2Fp/issues/2":
			w.Header().Set("Location", "/api/projects/g%2Fq/issues/2")
			w.WriteHeader(http.StatusFound)
		case "/api/projects/g%2Fq/issues/2":
			_, _ = w.Write([]byte(`{"title":"moved","state":"opened"}`))
		case "/api/personal_access_tokens/self":
			_, _ = w.Write([]byte(`{"scopes":["api"]}`))
		}
	})
	for key, want := range map[string]bool{"git.example/g/p#2": false, "git.example/g/q#2": true} {
		if code, out, raw := postForgeDetail(t, commentJSON("gitlab", key, "", "")); code != http.StatusOK || out.Title != "moved" || out.CanComment != want {
			t.Errorf("%s: %d %s, want canComment %v", key, code, raw, want)
		}
	}
	hits()
}

// The scope check's answer counts only from the URL asked: a redirect can end at another token's.
func TestForgeDetailTrustsNoRedirectedScopeCheck(t *testing.T) {
	forgeServer(t, "gitlab", "git.example", "https://git.example", "test:redirected-scope", func(w http.ResponseWriter, h forgeHit) {
		switch h.path {
		case "/api/personal_access_tokens/self":
			w.Header().Set("Location", "/api/personal_access_tokens/7")
			w.WriteHeader(http.StatusFound)
		case "/api/personal_access_tokens/7":
			_, _ = w.Write([]byte(`{"scopes":["api"]}`))
		default:
			_, _ = w.Write([]byte(`{"title":"t","state":"opened"}`))
		}
	})
	for range 2 { // the second read would find a yes remembered
		if code, out, raw := postForgeDetail(t, commentJSON("gitlab", "git.example/g/p#2", "", "")); code != http.StatusOK || out.Title != "t" || out.CanComment {
			t.Fatalf("redirected scope check: %d %s", code, raw)
		}
	}
}

// A forge that stalls on the scope check does not hold back an item already read. That very check
// goes on after the read's request is over, and its late yes counts for the next read.
func TestForgeDetailDoesNotWaitForAStalledScopeCheck(t *testing.T) {
	old := forgeScopeWait
	t.Cleanup(func() { forgeScopeWait = old })
	forgeScopeWait = 10 * time.Millisecond
	const fp, body = "test:stalled", `{"provider":"gitlab","key":"git.example/g/p#2"}`
	release := make(chan struct{})
	hits := forgeServer(t, "gitlab", "git.example", "https://git.example", fp, func(w http.ResponseWriter, h forgeHit) {
		if h.path == "/api/personal_access_tokens/self" {
			<-release
			_, _ = w.Write([]byte(`{"scopes":["api"]}`))
			return
		}
		_, _ = w.Write([]byte(`{"title":"t","state":"opened"}`))
	})
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	began := time.Now()
	w := httptest.NewRecorder()
	HandleWorkItemsDetail(w, httptest.NewRequestWithContext(ctx, "POST", "/work-items/detail", strings.NewReader(body)))
	waited := time.Since(began)
	cancel() // as the server does once the handler has returned
	close(release)
	if waited >= forgeScopeTimeout {
		t.Errorf("the read waited %v for the scope check", waited)
	}
	if raw := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(raw, `"title":"t"`) || strings.Contains(raw, "canComment") {
		t.Fatalf("stalled check: %d %s", w.Code, raw)
	}
	for deadline := time.Now().Add(forgeScopeTimeout); ; time.Sleep(5 * time.Millisecond) {
		if _, ok := forgeCommentScope.Load(fp); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the late yes was never remembered")
		}
	}
	if code, out, raw := postForgeDetail(t, body); code != http.StatusOK || !out.CanComment {
		t.Fatalf("next read: %d %s", code, raw)
	}
	checks := 0
	for _, h := range hits() {
		if h.path == "/api/personal_access_tokens/self" {
			checks++
		}
	}
	if checks != 1 {
		t.Errorf("%d scope checks, want the first one's answer reused", checks)
	}
}
