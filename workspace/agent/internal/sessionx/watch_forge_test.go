package sessionx

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// A watch on a Gitea PR reads it through the host's row cache, under the connection's sub-path
// and pinned CA, and stops reading once the host is connected as another kind or not at all.
func TestWatchForgePRReadsThroughTheHostCache(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(gitx.ForgeKindsChanged)
	var asked atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.URL.Path != "/sub/api/v1/repos/own/demo/pulls/7" || r.Header.Get("Authorization") == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":70,"number":7,"title":"T","state":"closed","merged":true,"head":{"ref":"f","sha":"c0ffee","repo":{"full_name":"own/demo"}}}`))
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	connect := func(kind string) {
		t.Helper()
		ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
		if err := secrets.Update(func(s *secrets.Data) error {
			s.Git[host] = secrets.GitEntry{Kind: kind, BaseURL: srv.URL + "/sub", Token: "fake-pat", CAPEM: ca}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		gitx.ForgeConnChanged(host)
	}
	read := watchForgePR(gitx.ForgeGitea)
	if _, err := read(t.Context(), host, "own/demo", 7); !errors.Is(err, watch.ErrForgeNotConnected) {
		t.Fatalf("nothing connected: %v", err)
	}
	connect(gitx.ForgeGitea)
	pr, err := read(t.Context(), host, "own/demo", 7)
	if err != nil || pr == nil || pr.State != "merged" || pr.URL != srv.URL+"/sub/own/demo/pulls/7" {
		t.Fatalf("read = %+v, %v", pr, err)
	}
	// The row cache now holds it: a second read inside its freshness asks nothing.
	n := asked.Load()
	if _, err := read(t.Context(), host, "own/demo", 7); err != nil || asked.Load() != n {
		t.Fatalf("second read asked again (%d -> %d), %v", n, asked.Load(), err)
	}
	if pr, err := read(t.Context(), host, "own/demo", 8); err != nil || pr != nil {
		t.Fatalf("missing PR = %+v, %v; want no PR", pr, err)
	}
	// The same host saved as GitLab is not this source's any more.
	connect(gitx.ForgeGitLab)
	if _, err := read(t.Context(), host, "own/demo", 7); !errors.Is(err, watch.ErrForgeNotConnected) {
		t.Fatalf("connected as gitlab: %v", err)
	}
	if kind, _ := gitx.ForgeIdentity(strings.ToUpper(host)); kind != gitx.ForgeGitLab {
		t.Fatalf("ForgeIdentity kind = %q", kind)
	}
}

// A bare !N / #N is resolved in the session's working copy as "<host>/<path>", and only for the
// kind its origin is on.
func TestRepoForProviderNamesForgeReposWithTheirHost(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(gitx.ForgeKindsChanged)
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Git["git.example"] = secrets.GitEntry{Kind: gitx.ForgeGitLab, BaseURL: "https://git.example/forge", Token: "fake-pat"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gitx.ForgeKindsChanged()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://git.example/forge/grp/sub/proj.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if got := repoForProvider(dir, gitx.ForgeGitLab); got != "git.example/grp/sub/proj" {
		t.Fatalf("gitlab = %q", got)
	}
	for _, p := range []string{gitx.ForgeGitea, "github", "bitbucket"} {
		if got := repoForProvider(dir, p); got != "" {
			t.Fatalf("%s = %q, want none", p, got)
		}
	}
	// The source then reads it as the session's repository.
	src := watch.NewForge(gitx.ForgeGitLab, func(_ context.Context, host, repo string, n int) (*branchpr.PR, error) {
		if host != "git.example" || repo != "grp/sub/proj" || n != 3 {
			t.Errorf("read %s %s %d", host, repo, n)
		}
		return &branchpr.PR{Number: 3, State: "open", URL: "https://git.example/forge/grp/sub/proj/-/merge_requests/3"}, nil
	}, gitx.ForgeRepoOf)
	got, err := src.Resolve(t.Context(), "!3", repoForProvider(dir, gitx.ForgeGitLab))
	if err != nil || got.Subject != "gitlab:git.example/grp/sub/proj#3" {
		t.Fatalf("resolve = %+v, %v", got, err)
	}
	// A page of the connected forge reaches its source from the default one.
	if k := watch.ForgePRURLKind("https://git.example/forge/grp/sub/proj/-/merge_requests/3", gitx.ForgeRepoOf); k != gitx.ForgeGitLab {
		t.Fatalf("ForgePRURLKind = %q", k)
	}
}

// A forge's MR / PR reaches its own source: by source gitlab / gitea / forgejo, by its page URL
// left at the default source, and as a bare number in a working copy on that forge.
func TestWatchRoutesForgeReferencesToTheirSource(t *testing.T) {
	newWatchFixture(t)
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(gitx.ForgeKindsChanged)
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Git["git.example"] = secrets.GitEntry{Kind: gitx.ForgeGitLab, BaseURL: "https://git.example/forge", Token: "fake-pat"}
		s.Git["tea.example:3443"] = secrets.GitEntry{Kind: gitx.ForgeGitea, BaseURL: "https://tea.example:3443", Token: "fake-pat"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gitx.ForgeKindsChanged()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@git.example:forge/grp/proj.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: dir})
	read := func(_ context.Context, host, repo string, n int) (*branchpr.PR, error) {
		return &branchpr.PR{Number: n, State: "open", URL: "https://" + host + "/" + repo}, nil
	}
	gl := watch.NewForge(gitx.ForgeGitLab, read, gitx.ForgeRepoOf)
	gt := watch.NewForge(gitx.ForgeGitea, read, gitx.ForgeRepoOf)
	useWatchEngine(t, watch.New(watchDiskStore{}, newWatchSink(), stubSource{}, gl, gt))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions/{name}/watches", HandleWatchCreate)
	do := func(body string) (int, watch.Subscription, string) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/sessions/a/watches", strings.NewReader(body)))
		var c struct{ Watch watch.Subscription }
		_ = json.Unmarshal(rec.Body.Bytes(), &c)
		return rec.Code, c.Watch, rec.Body.String()
	}
	for body, want := range map[string]watch.SubjectID{
		`{"ref":"https://git.example/forge/grp/sub/proj/-/merge_requests/4","types":["pr.merged"]}`:      "gitlab:git.example/grp/sub/proj#4",
		`{"source":"gitlab","ref":"!5","types":["pr.merged"]}`:                                           "gitlab:git.example/grp/proj#5",
		`{"source":"forgejo","ref":"tea.example:3443/own/demo#6","types":["pr.checks.completed"]}`:       "gitea:tea.example:3443/own/demo#6",
		`{"source":"bitbucket","ref":"https://tea.example:3443/own/demo/pulls/7","types":["pr.merged"]}`: "gitea:tea.example:3443/own/demo#7",
	} {
		code, w, raw := do(body)
		if code != 200 || w.Subject != want {
			t.Errorf("%s: %d %s, want %s", body, code, raw, want)
		}
	}
	// forgejo names the gitea source for a bare number too.
	tea := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://tea.example:3443/own/demo.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", tea}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	session.WriteMeta(session.Meta{Name: "b", Kind: session.KindClaude, Dir: tea})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/sessions/b/watches", strings.NewReader(`{"source":"forgejo","ref":"#8","types":["pr.merged"]}`)))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"gitea:tea.example:3443/own/demo#8"`) {
		t.Fatalf("forgejo #8: %d %s", rec.Code, rec.Body.String())
	}
	// The working copy is on GitLab, so a bare #N for Gitea has no repository to name.
	if code, _, raw := do(`{"source":"gitea","ref":"#5","types":["pr.merged"]}`); code != 400 || !strings.Contains(raw, "needs a working copy") {
		t.Fatalf("gitea #5 in a GitLab working copy: %d %s", code, raw)
	}
	// A github.com pull request is not taken for a forge's.
	if code, w, _ := do(`{"ref":"o/r#1","types":["pr.merged"]}`); code != 200 || w.Source != "github" {
		t.Fatalf("github pr: %d %+v", code, w)
	}
}
