package sessionx

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// snapshotFixture fakes the provider caches and the origin of every working copy.
type snapshotFixture struct {
	prs      map[branchpr.Key]*branchpr.PR // answered keys; a nil value answers "no PR"
	err      error
	asked    []branchpr.Key
	since    []time.Time
	origin   originRepo
	originOK bool
}

func newSnapshotFixture(t *testing.T) *snapshotFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	f := &snapshotFixture{prs: map[branchpr.Key]*branchpr.PR{}, origin: originRepo{provider: "github", repo: "o/r"}, originOK: true}
	of, oo := prSnapshotFetch, prSnapshotOrigin
	prSnapshotFetch = func(_ context.Context, _ string, keys []branchpr.Key, since time.Time) (map[branchpr.Key]*branchpr.PR, error) {
		f.asked = append(f.asked, keys...)
		f.since = append(f.since, since)
		if f.err != nil {
			return nil, f.err
		}
		out := map[branchpr.Key]*branchpr.PR{}
		for _, k := range keys {
			if pr, ok := f.prs[k]; ok {
				out[k] = pr
			}
		}
		return out, nil
	}
	prSnapshotOrigin = func(string) (originRepo, bool) { return f.origin, f.originOK }
	t.Cleanup(func() { prSnapshotFetch, prSnapshotOrigin = of, oo })
	return f
}

func ghPR(n int, state string) *branchpr.PR {
	return &branchpr.PR{Number: n, State: state, URL: "https://github.com/o/r/pull/" + itoaTest(n)}
}

func itoaTest(n int) string { b, _ := json.Marshal(n); return string(b) }

func postSnapshot(t *testing.T, body any) (*httptest.ResponseRecorder, PRSnapshotResponse, string) {
	t.Helper()
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	HandleQueuePRSnapshot(rec, httptest.NewRequest("POST", "/memos/pr-snapshot", strings.NewReader(string(b))))
	if rec.Header().Get(prSnapshotHeader) != "1" {
		t.Fatalf("answer without the route's mark: %d %s", rec.Code, rec.Body.String())
	}
	var out PRSnapshotResponse
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	} else {
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
	}
	return rec, out, e.Error.Code
}

const snapshotSince = "2026-11-19T10:00:00.000000Z"

// A first read is the branch's PR and the PR links held as started, created or working: never a
// reviewing or watching one, never an issue. Every answer is asked with the close as lower bound.
func TestPRSnapshotFirstReadIsTheSessionsPRs(t *testing.T) {
	f := newSnapshotFixture(t)
	session.WriteMeta(session.Meta{Name: "s", Kind: session.KindClaude, Dir: t.TempDir(), Branch: "feat", Links: []session.WorkItemLink{
		{Provider: "github", Key: "o/r#5", Role: session.LinkCreated, URL: "https://github.com/o/r/pull/5"},
		{Provider: "github", Key: "o/r#9", Role: session.LinkReviewing, URL: "https://github.com/o/r/pull/9"},
		{Provider: "github", Key: "o/r#3", Role: session.LinkWorking, URL: "https://github.com/o/r/issues/3"},
		{Provider: "github", Key: "o/r#4", Role: session.LinkWorking, URL: "https://github.com/o/r/pull/4", State: "open"},
	}})
	f.prs[branchpr.Key{Repo: "o/r", Branch: "feat"}] = ghPR(4, "open")
	f.prs[branchpr.Key{Repo: "o/r", Number: 5}] = ghPR(5, "merged")
	f.prs[branchpr.Key{Repo: "o/r", Number: 4}] = ghPR(4, "open")
	rec, out, _ := postSnapshot(t, PRSnapshotRequest{Session: "s", Since: snapshotSince})
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	got := []string{}
	for _, p := range out.PRs {
		got = append(got, p.Key+"="+p.State)
	}
	if strings.Join(got, ",") != "o/r#4=open,o/r#5=merged" {
		t.Fatalf("prs %v", got)
	}
	want, _ := time.Parse(time.RFC3339Nano, snapshotSince)
	for _, s := range f.since {
		if !s.Equal(want) {
			t.Fatalf("asked with since %v, want the close", s)
		}
	}
}

// A branch the provider answered with no PR, and no link, is "no PR": an empty list, never null.
func TestPRSnapshotNoPRIsAnEmptyList(t *testing.T) {
	f := newSnapshotFixture(t)
	session.WriteMeta(session.Meta{Name: "s", Kind: session.KindClaude, Dir: t.TempDir(), Branch: "feat"})
	f.prs[branchpr.Key{Repo: "o/r", Branch: "feat"}] = nil
	rec, _, _ := postSnapshot(t, PRSnapshotRequest{Session: "s", Since: snapshotSince})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"prs":[]`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

// Anything not answered for certain is an error, never "no PR".
func TestPRSnapshotUnknownIsNeverNoPR(t *testing.T) {
	f := newSnapshotFixture(t)
	dir := t.TempDir()
	session.WriteMeta(session.Meta{Name: "s", Kind: session.KindClaude, Dir: dir, Branch: "feat"})
	// The provider left the branch unanswered.
	if rec, _, code := postSnapshot(t, PRSnapshotRequest{Session: "s", Since: snapshotSince}); rec.Code != http.StatusServiceUnavailable || code != prSnapshotUnanswered {
		t.Fatalf("unanswered: %d %s", rec.Code, rec.Body.String())
	}
	// Not connected, held off, or failed.
	f.err = errors.New("not connected")
	if rec, _, code := postSnapshot(t, PRSnapshotRequest{Session: "s", Since: snapshotSince}); rec.Code != http.StatusServiceUnavailable || code != prSnapshotUnanswered {
		t.Fatalf("provider error: %d %s", rec.Code, rec.Body.String())
	}
	// The working copy is gone: its branch PR is unknown.
	session.WriteMeta(session.Meta{Name: "s2", Kind: session.KindClaude, Dir: filepath.Join(dir, "gone"), Branch: "feat"})
	if rec, _, code := postSnapshot(t, PRSnapshotRequest{Session: "s2", Since: snapshotSince}); rec.Code != http.StatusServiceUnavailable || code != prSnapshotUnreadable {
		t.Fatalf("missing working copy: %d %s", rec.Code, rec.Body.String())
	}
	if rec, _, code := postSnapshot(t, map[string]any{"session": "s"}); rec.Code != http.StatusBadRequest || code != prSnapshotBadRequest {
		t.Fatalf("no since: %d %s", rec.Code, rec.Body.String())
	}
}

// A session the Agent does not have answers no_session, the one answer that ends the wait. A read
// by PR number needs no session, and a PR the provider cannot show is unknown, not merged.
func TestPRSnapshotLaterReadsAskByNumber(t *testing.T) {
	f := newSnapshotFixture(t)
	if rec, _, code := postSnapshot(t, PRSnapshotRequest{Session: "nobody", Since: snapshotSince}); rec.Code != http.StatusNotFound || code != prSnapshotNoSession {
		t.Fatalf("absent session: %d %s", rec.Code, rec.Body.String())
	}
	f.prs[branchpr.Key{Repo: "o/r", Number: 4}] = ghPR(4, "merged")
	f.prs[branchpr.Key{Repo: "o/r", Number: 6}] = nil
	rec, out, _ := postSnapshot(t, PRSnapshotRequest{Session: "nobody", Since: snapshotSince,
		PRs: []PRSnapshotKey{{Provider: "github", Key: "o/r#4"}, {Provider: "github", Key: "o/r#6"}}})
	if rec.Code != http.StatusOK || len(out.PRs) != 2 || out.PRs[0].State != "merged" || out.PRs[1].State != "" {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if rec, _, code := postSnapshot(t, PRSnapshotRequest{Since: snapshotSince, PRs: []PRSnapshotKey{{Provider: "jira", Key: "o/r#4"}}}); rec.Code != http.StatusBadRequest || code != prSnapshotBadRequest {
		t.Fatalf("another provider: %d %s", rec.Code, rec.Body.String())
	}
}

// The branch the session started on is asked beside the one the copy is on now: a session that
// opened its PR and then left the branch, or detached HEAD, still has that PR.
func TestPRSnapshotAsksTheStartBranchToo(t *testing.T) {
	f := newSnapshotFixture(t)
	dir := t.TempDir()
	if _, err := gitx.Run(dir, "init", "-q", "-b", "main"); err != nil {
		t.Skip("no git: ", err)
	}
	if _, err := gitx.Run(dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "x"); err != nil {
		t.Fatal(err)
	}
	if b, _ := gitx.GitDirInfo(dir); b != "main" {
		t.Fatalf("the copy is on %q, want main", b)
	}
	session.WriteMeta(session.Meta{Name: "s", Kind: session.KindClaude, Dir: dir, Branch: "feature/4540"})
	f.prs[branchpr.Key{Repo: "o/r", Branch: "feature/4540"}] = ghPR(11, "open")
	f.prs[branchpr.Key{Repo: "o/r", Branch: "main"}] = nil // a default branch: no PR
	rec, out, _ := postSnapshot(t, PRSnapshotRequest{Session: "s", Since: snapshotSince})
	if rec.Code != http.StatusOK || len(out.PRs) != 1 || out.PRs[0].Key != "o/r#11" {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

// An origin that could not be read, and a PR the provider returned that this Agent cannot name,
// are errors: neither may read as "no PR".
func TestPRSnapshotUnreadableOriginIsNotNoPR(t *testing.T) {
	f := newSnapshotFixture(t)
	session.WriteMeta(session.Meta{Name: "s", Kind: session.KindClaude, Dir: t.TempDir(), Branch: "feat"})
	f.originOK = false
	if rec, _, code := postSnapshot(t, PRSnapshotRequest{Session: "s", Since: snapshotSince}); rec.Code != http.StatusServiceUnavailable || code != prSnapshotUnreadable {
		t.Fatalf("unreadable origin: %d %s", rec.Code, rec.Body.String())
	}
	f.originOK = true
	f.prs[branchpr.Key{Repo: "o/r", Branch: "feat"}] = &branchpr.PR{Number: 4, State: "open", URL: "not a url"}
	if rec, _, code := postSnapshot(t, PRSnapshotRequest{Session: "s", Since: snapshotSince}); rec.Code != http.StatusServiceUnavailable || code != prSnapshotUnanswered {
		t.Fatalf("unnamed PR: %d %s", rec.Code, rec.Body.String())
	}
}

// prSnapshotOrigin tells a copy with no origin from one whose origin could not be read.
func TestPRSnapshotOriginOfAWorkingTree(t *testing.T) {
	plain := t.TempDir()
	if o, ok := prSnapshotOrigin(plain); !ok || o.repo != "" {
		t.Fatalf("not a working tree: %+v %v", o, ok)
	}
	repo := t.TempDir()
	if _, err := gitx.Run(repo, "init", "-q"); err != nil {
		t.Skip("no git: ", err)
	}
	if o, ok := prSnapshotOrigin(repo); !ok || o.repo != "" {
		t.Fatalf("no origin: %+v %v", o, ok)
	}
	// A remote that is not origin is still no origin.
	if _, err := gitx.Run(repo, "remote", "add", "upstream", "https://example.invalid/o/r.git"); err != nil {
		t.Fatal(err)
	}
	if o, ok := prSnapshotOrigin(repo); !ok || o.repo != "" {
		t.Fatalf("no origin beside another remote: %+v %v", o, ok)
	}
}

// The provider read gets as long as the Control Plane waits for the answer (memoPRCallWait, 18 s):
// cut any sooner, a slow but usable read would never give a snapshot.
func TestPRSnapshotReadGetsTheCallersWait(t *testing.T) {
	newSnapshotFixture(t)
	var left time.Duration
	prSnapshotFetch = func(ctx context.Context, _ string, keys []branchpr.Key, _ time.Time) (map[branchpr.Key]*branchpr.PR, error) {
		if d, ok := ctx.Deadline(); ok {
			left = time.Until(d)
		}
		return map[branchpr.Key]*branchpr.PR{keys[0]: ghPR(3, "open")}, nil
	}
	rec, _, _ := postSnapshot(t, PRSnapshotRequest{Since: time.Now().Format(time.RFC3339Nano),
		PRs: []PRSnapshotKey{{Provider: "github", Key: "o/r#3"}}})
	if rec.Code != 200 || left < 17*time.Second || left > 18*time.Second {
		t.Fatalf("code=%d, the read was given %s", rec.Code, left)
	}
}

// A forge's PR is read like GitHub's: by the session's branch first, by number after, from the
// connection's own server. A caller that does not take forge PRs is told of none, as before.
func TestPRSnapshotReadsAForge(t *testing.T) {
	for _, tc := range []struct{ provider, mark, page string }{
		{gitx.ForgeGitLab, "!", "/sub/own/demo/-/merge_requests/7"},
		{gitx.ForgeGitea, "#", "/sub/own/demo/pulls/7"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("AF_SESSIONS_DIR", t.TempDir())
			t.Setenv("AF_SECRET_KEY", "")
			t.Cleanup(gitx.ForgeKindsChanged)
			var merged atomic.Bool
			srv := httptest.NewTLSServer(fakeForgePR(tc.provider, &merged))
			t.Cleanup(srv.Close)
			host := strings.TrimPrefix(srv.URL, "https://")
			ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
			connectForge(t, host, tc.provider, srv.URL+"/sub", ca)

			dir := t.TempDir()
			for _, args := range [][]string{{"init", "-q", "-b", "f"}, {"remote", "add", "origin", srv.URL + "/sub/own/demo.git"}} {
				if _, err := gitx.Run(dir, args...); err != nil {
					t.Skip("no git: ", err)
				}
			}
			session.WriteMeta(session.Meta{Name: "s", Kind: session.KindClaude, Dir: dir, Branch: "f"})
			ask := func(req PRSnapshotRequest) []PRSnapshotPR {
				t.Helper()
				req.Since = time.Now().UTC().Format(time.RFC3339Nano)
				rec, out, _ := postSnapshot(t, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("%d %s", rec.Code, rec.Body.String())
				}
				return out.PRs
			}

			if got := ask(PRSnapshotRequest{Session: "s"}); len(got) != 0 {
				t.Fatalf("a caller without forges was told %+v", got)
			}
			want := PRSnapshotPR{Provider: tc.provider, Key: host + "/own/demo" + tc.mark + "7", State: "open", URL: srv.URL + tc.page}
			if got := ask(PRSnapshotRequest{Session: "s", Forges: true}); len(got) != 1 || got[0] != want {
				t.Fatalf("first read %+v, want %+v", got, want)
			}
			// The held link names the same PR: still one.
			session.WriteMeta(session.Meta{Name: "s", Kind: session.KindClaude, Dir: dir, Branch: "f", Links: []session.WorkItemLink{
				{Provider: tc.provider, Key: want.Key, Role: session.LinkWorking, URL: want.URL, State: "open"}}})
			if got := ask(PRSnapshotRequest{Session: "s", Forges: true}); len(got) != 1 || got[0] != want {
				t.Fatalf("with the link held %+v, want %+v", got, want)
			}

			merged.Store(true)
			byNumber := PRSnapshotRequest{Forges: true, PRs: []PRSnapshotKey{{Provider: want.Provider, Key: want.Key, URL: want.URL}}}
			want.State = "merged"
			if got := ask(byNumber); len(got) != 1 || got[0] != want {
				t.Fatalf("by number %+v, want %+v", got, want)
			}

			// The host is connected under another base path now: its number 7 is another PR.
			connectForge(t, host, tc.provider, srv.URL, ca)
			byNumber.Since = snapshotSince
			if rec, _, code := postSnapshot(t, byNumber); rec.Code != http.StatusServiceUnavailable || code != prSnapshotUnanswered {
				t.Fatalf("another base path: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

// A held PR on a forge that cannot be asked is unknown, never "no PR"; an issue there is no PR. One
// the forge no longer shows keeps the page the next read needs.
func TestPRSnapshotForgeLinks(t *testing.T) {
	f := newSnapshotFixture(t)
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(gitx.ForgeKindsChanged)
	connectForge(t, "gt.example", gitx.ForgeGitea, "https://gt.example", "")
	f.origin = originRepo{}
	hold := func(links ...session.WorkItemLink) {
		for i := range links {
			links[i].Provider, links[i].Role = "gitea", session.LinkCreated
		}
		session.WriteMeta(session.Meta{Name: "s", Kind: session.KindClaude, Dir: t.TempDir(), Links: links})
	}
	req := PRSnapshotRequest{Session: "s", Since: snapshotSince, Forges: true}
	page := "https://gt.example/o/r/pulls/3"
	f.prs[branchpr.Key{Repo: "o/r", Number: 3}] = nil
	hold(session.WorkItemLink{Key: "gt.example/o/r#3", URL: page},
		session.WorkItemLink{Key: "gt.example/o/r#4", URL: "https://gt.example/o/r/issues/4"})
	rec, out, _ := postSnapshot(t, req)
	if want := (PRSnapshotPR{Provider: "gitea", Key: "gt.example/o/r#3", URL: page}); rec.Code != http.StatusOK || len(out.PRs) != 1 || out.PRs[0] != want {
		t.Fatalf("%d %s, want %+v alone", rec.Code, rec.Body.String(), want)
	}
	hold(session.WorkItemLink{Key: "gone.example/o/r#3", URL: "https://gone.example/o/r/pulls/3"})
	if rec, _, code := postSnapshot(t, req); rec.Code != http.StatusServiceUnavailable || code != prSnapshotUnreadable {
		t.Fatalf("a forge not connected: %d %s", rec.Code, rec.Body.String())
	}
	// The host is connected, but not under the base path the link was made for.
	hold(session.WorkItemLink{Key: "gt.example/o/r#3", URL: "https://gt.example/old/o/r/pulls/3"})
	if rec, _, code := postSnapshot(t, req); rec.Code != http.StatusServiceUnavailable || code != prSnapshotUnreadable {
		t.Fatalf("another base path: %d %s", rec.Code, rec.Body.String())
	}
	// The page names the server the PR was asked of even when the link has none, and is spelled as
	// the key is when the answer spells the repository another way.
	hold(session.WorkItemLink{Key: "gt.example/o/r#3", Kind: session.ItemKindPR})
	f.prs[branchpr.Key{Repo: "o/r", Number: 3}] = &branchpr.PR{Number: 3, State: "open", Provider: "gitea", Repo: "O/R",
		URL: "https://gt.example/O/R/pulls/3"}
	rec, out, _ = postSnapshot(t, req)
	if want := (PRSnapshotPR{Provider: "gitea", Key: "gt.example/o/r#3", State: "open", URL: page}); len(out.PRs) != 1 || out.PRs[0] != want {
		t.Fatalf("%d %s, want %+v", rec.Code, rec.Body.String(), want)
	}
	req.Forges = false
	if rec, out, _ := postSnapshot(t, req); rec.Code != http.StatusOK || len(out.PRs) != 0 {
		t.Fatalf("a caller without forges: %d %s", rec.Code, rec.Body.String())
	}
	f.asked = nil
	if rec, _, code := postSnapshot(t, PRSnapshotRequest{Since: snapshotSince, PRs: []PRSnapshotKey{{Provider: "gitea", Key: "gt.example/o/r#3"}}}); rec.Code != http.StatusServiceUnavailable || code != prSnapshotUnanswered || len(f.asked) != 0 {
		t.Fatalf("by number without forges: %d %s, asked %v", rec.Code, rec.Body.String(), f.asked)
	}
}

// One session's PRs can be on two forges. Each is asked of its own cache, and one that does not
// answer leaves the whole snapshot unanswered.
func TestPRSnapshotOnTwoForges(t *testing.T) {
	f := newSnapshotFixture(t)
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(gitx.ForgeKindsChanged)
	connectForge(t, "gt.example", gitx.ForgeGitea, "https://gt.example", "")
	f.origin = originRepo{provider: "gitlab", repo: "g/p", host: "gl.example", fp: "x"}
	f.prs[branchpr.Key{Repo: "g/p", Branch: "feat"}] = &branchpr.PR{Number: 5, State: "merged", Provider: "gitlab", Repo: "g/p",
		URL: "https://gl.example/g/p/-/merge_requests/5"}
	f.prs[branchpr.Key{Repo: "o/r", Number: 3}] = &branchpr.PR{Number: 3, State: "open", Provider: "gitea", Repo: "o/r",
		URL: "https://gt.example/o/r/pulls/3"}
	buckets, down := map[string]int{}, ""
	fetch := prSnapshotFetch
	prSnapshotFetch = func(ctx context.Context, bucket string, keys []branchpr.Key, since time.Time) (map[branchpr.Key]*branchpr.PR, error) {
		host, _, _ := strings.Cut(bucket, "|")
		buckets[host] += len(keys)
		if host == down {
			return nil, errors.New("held off")
		}
		return fetch(ctx, bucket, keys, since)
	}
	session.WriteMeta(session.Meta{Name: "s", Kind: session.KindClaude, Dir: t.TempDir(), Branch: "feat", Links: []session.WorkItemLink{
		{Provider: "gitea", Key: "gt.example/o/r#3", Role: session.LinkCreated, URL: "https://gt.example/o/r/pulls/3"}}})
	req := PRSnapshotRequest{Session: "s", Since: snapshotSince, Forges: true}
	rec, out, _ := postSnapshot(t, req)
	if len(out.PRs) != 2 || out.PRs[0].Key != "gl.example/g/p!5" || out.PRs[1].Key != "gt.example/o/r#3" {
		t.Fatalf("%d %s, want both", rec.Code, rec.Body.String())
	}
	if buckets["forge:gl.example"] != 1 || buckets["forge:gt.example"] != 1 {
		t.Fatalf("asked %v, want one key of each forge", buckets)
	}
	down = "forge:gt.example"
	if rec, _, code := postSnapshot(t, req); rec.Code != http.StatusServiceUnavailable || code != prSnapshotUnanswered {
		t.Fatalf("one forge down: %d %s", rec.Code, rec.Body.String())
	}
}

// A copy on a host that may be a forge is unread, not "no PR", while the forge connections cannot
// be read.
func TestPRSnapshotForgeStoreUnreadable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(gitx.ForgeKindsChanged)
	connectForge(t, "gt.example", gitx.ForgeGitea, "https://gt.example", "")
	if err := os.WriteFile(secrets.Path(), []byte("not a store"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitx.ForgeKindsChanged()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "f"}, {"remote", "add", "origin", "https://gt.example/o/r.git"}} {
		if _, err := gitx.Run(dir, args...); err != nil {
			t.Skip("no git: ", err)
		}
	}
	session.WriteMeta(session.Meta{Name: "s", Kind: session.KindClaude, Dir: dir, Branch: "f"})
	if rec, _, code := postSnapshot(t, PRSnapshotRequest{Session: "s", Since: snapshotSince, Forges: true}); rec.Code != http.StatusServiceUnavailable || code != prSnapshotUnreadable {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}
