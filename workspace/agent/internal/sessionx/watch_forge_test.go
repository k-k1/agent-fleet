package sessionx

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// A watch on a Gitea PR reads it through the host's row cache, under the connection's sub-path
// and pinned CA. It stops reading once the host is connected as another kind, under another base
// URL, or not at all, and drops an answer read while the connection changed.
func TestWatchForgePRReadsThroughTheHostCache(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(gitx.ForgeKindsChanged)
	var asked atomic.Int32
	gate, entered := make(chan struct{}), make(chan struct{}, 1)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.Header.Get("Authorization") == "" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Path {
		case "/sub/api/v1/repos/own/demo/pulls/7":
		case "/sub/api/v1/repos/own/demo/pulls/9":
			entered <- struct{}{}
			<-gate // held until the connection has changed
		default:
			http.NotFound(w, r)
			return
		}
		n := strings.TrimPrefix(r.URL.Path, "/sub/api/v1/repos/own/demo/pulls/")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":70,"number":` + n + `,"title":"T","state":"closed","merged":true,"head":{"ref":"f","sha":"c0ffee","repo":{"full_name":"own/demo"}}}`))
	}))
	defer srv.Close()
	// Runs before srv.Close, which waits on a handler held at the gate: a test that fails while a
	// read is held still ends.
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	defer release()
	host := strings.TrimPrefix(srv.URL, "https://")
	connect := func(kind, sub, token string) {
		t.Helper()
		ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
		if err := secrets.Update(func(s *secrets.Data) error {
			s.Git[host] = secrets.GitEntry{Kind: kind, BaseURL: srv.URL + sub, Token: token, CAPEM: ca}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		gitx.ForgeConnChanged(host)
	}
	id := watch.ForgeBaseID(srv.URL + "/sub")
	read := watchForgePR(gitx.ForgeGitea)
	if _, err := read(t.Context(), host, id, "own/demo", 7); !errors.Is(err, watch.ErrForgeNotConnected) {
		t.Fatalf("nothing connected: %v", err)
	}
	connect(gitx.ForgeGitea, "/sub", "fake-pat")
	pr, err := read(t.Context(), host, id, "own/demo", 7)
	if err != nil || pr == nil || pr.State != "merged" || pr.URL != srv.URL+"/sub/own/demo/pulls/7" {
		t.Fatalf("read = %+v, %v", pr, err)
	}
	// The answer is the row cache's: the session list gets it without asking the server again.
	n := asked.Load()
	_, fp, _, _ := gitx.ForgeIdentity(host)
	if got := lookupForgePRs(host, fp, []branchpr.Key{{Repo: "own/demo", Number: 7}}, time.Now()); got[branchpr.Key{Repo: "own/demo", Number: 7}] == nil || asked.Load() != n {
		t.Fatalf("row lookup = %v, asked %d -> %d; want the watch's answer from the shared cache", got, n, asked.Load())
	}
	if pr, err := read(t.Context(), host, id, "own/demo", 8); err != nil || pr != nil {
		t.Fatalf("missing PR = %+v, %v; want no PR", pr, err)
	}
	// Saved again while a read is out: its answer belongs to the credential replaced.
	done := make(chan error, 1)
	go func() {
		_, err := read(context.Background(), host, id, "own/demo", 9)
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		release()
		t.Fatalf("read returned before it reached the server: %v", err)
	case <-time.After(30 * time.Second):
		release()
		t.Fatal("the read never reached the server")
	}
	connect(gitx.ForgeGitea, "/sub", "fake-pat-2")
	release()
	select {
	case err := <-done:
		if !errors.Is(err, errForgeReadChanged) {
			t.Fatalf("read across a change: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the read did not return")
	}
	// The same host under another base URL is another server's paths.
	connect(gitx.ForgeGitea, "/other", "fake-pat")
	if _, err := read(t.Context(), host, id, "own/demo", 7); !errors.Is(err, watch.ErrForgeMoved) {
		t.Fatalf("moved base: %v", err)
	}
	// The same host saved as GitLab is not this source's any more.
	connect(gitx.ForgeGitLab, "/sub", "fake-pat")
	if _, err := read(t.Context(), host, id, "own/demo", 7); !errors.Is(err, watch.ErrForgeNotConnected) {
		t.Fatalf("connected as gitlab: %v", err)
	}
	if kind, _, base, err := gitx.ForgeIdentity(strings.ToUpper(host)); kind != gitx.ForgeGitLab || base != srv.URL+"/sub" || err != nil {
		t.Fatalf("ForgeIdentity = %q %q %v", kind, base, err)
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
	src := watch.NewForge(gitx.ForgeGitLab, watchForgeSite, func(_ context.Context, host, _, repo string, n int) (*branchpr.PR, error) {
		if host != "git.example" || repo != "grp/sub/proj" || n != 3 {
			t.Errorf("read %s %s %d", host, repo, n)
		}
		return &branchpr.PR{Number: 3, State: "open", URL: "https://git.example/forge/grp/sub/proj/-/merge_requests/3"}, nil
	})
	got, err := src.Resolve(t.Context(), "!3", repoForProvider(dir, gitx.ForgeGitLab))
	if err != nil || string(got.Subject) != "gitlab:git.example/grp/sub/proj#3:"+watch.ForgeBaseID("https://git.example/forge") {
		t.Fatalf("resolve = %+v, %v", got, err)
	}
	// A page of the connected forge reaches its source from the default one.
	if k, err := watch.ForgePRURLKind("https://git.example/forge/grp/sub/proj/-/merge_requests/3", watchForgeSite); k != gitx.ForgeGitLab || err != nil {
		t.Fatalf("ForgePRURLKind = %q %v", k, err)
	}
	// A watch's bare ref carries the base its path was matched under.
	if got, err := watchForgeDefaultRepo(dir, gitx.ForgeGitLab); err != nil || got != "git.example/grp/sub/proj@"+watch.ForgeBaseID("https://git.example/forge") {
		t.Fatalf("watchForgeDefaultRepo = %q %v", got, err)
	}
	if got, err := watchForgeDefaultRepo(dir, gitx.ForgeGitea); err != nil || got != "" {
		t.Fatalf("watchForgeDefaultRepo gitea = %q %v", got, err)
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
	read := func(_ context.Context, host, _, repo string, n int) (*branchpr.PR, error) {
		return &branchpr.PR{Number: n, State: "open", URL: "https://" + host + "/" + repo}, nil
	}
	gl := watch.NewForge(gitx.ForgeGitLab, watchForgeSite, read)
	gt := watch.NewForge(gitx.ForgeGitea, watchForgeSite, read)
	glID, gtID := ":"+watch.ForgeBaseID("https://git.example/forge"), ":"+watch.ForgeBaseID("https://tea.example:3443")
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
		`{"ref":"https://git.example/forge/grp/sub/proj/-/merge_requests/4","types":["pr.merged"]}`:      watch.SubjectID("gitlab:git.example/grp/sub/proj#4" + glID),
		`{"source":"gitlab","ref":"!5","types":["pr.merged"]}`:                                           watch.SubjectID("gitlab:git.example/grp/proj#5" + glID),
		`{"source":"forgejo","ref":"tea.example:3443/own/demo#6","types":["pr.checks.completed"]}`:       watch.SubjectID("gitea:tea.example:3443/own/demo#6" + gtID),
		`{"source":"bitbucket","ref":"https://tea.example:3443/own/demo/pulls/7","types":["pr.merged"]}`: watch.SubjectID("gitea:tea.example:3443/own/demo#7" + gtID),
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
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"gitea:tea.example:3443/own/demo#8`+gtID+`"`) {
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
	// A store that cannot be read is no answer: a forge page URL or a bare forge number is not
	// taken for GitHub's, nor for a working copy off every forge.
	if err := os.WriteFile(secrets.Path(), []byte("not a store"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitx.ForgeKindsChanged()
	for _, body := range []string{
		`{"ref":"https://tea.example:3443/own/demo/pulls/7","types":["pr.merged"]}`,
		`{"source":"gitea","ref":"#7","types":["pr.merged"]}`,
	} {
		if code, _, raw := do(body); code != http.StatusBadGateway || !strings.Contains(raw, "cannot be read") {
			t.Errorf("store unreadable, %s: %d %s", body, code, raw)
		}
	}
	// A GitHub PR URL never waits on the forge store.
	if code, _, raw := do(`{"ref":"https://github.com/o/r/pull/3","types":["pr.merged"]}`); strings.Contains(raw, "forge connections") {
		t.Errorf("github URL with the store unreadable: %d %s", code, raw)
	}
}
