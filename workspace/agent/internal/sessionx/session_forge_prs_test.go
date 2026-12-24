package sessionx

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Two forges, the same repository path and branch on each: every row gets its own host's answer,
// from one lookup per host, and asks GitHub and Bitbucket nothing.
func TestAnnotateLinksAsksEachForgeHostItsOwnRows(t *testing.T) {
	stubLinks(t, nil, nil, nil)
	gl := &branchpr.PR{Number: 7, State: "open", URL: "https://gl.example/g/r/-/merge_requests/7", Provider: "gitlab"}
	gt := &branchpr.PR{Number: 3, State: "merged", URL: "https://gt.example:3000/sub/g/r/pulls/3", Provider: "gitea"}
	answers := map[string]*branchpr.PR{"gl.example": gl, "gt.example:3000": gt}
	origins := map[string]originRepo{
		"/a": {provider: "gitlab", repo: "g/r", host: "gl.example"},
		"/b": {provider: "gitea", repo: "g/r", host: "gt.example:3000"},
		"/c": {provider: "gitlab", repo: "g/r", host: "gl.example"},
	}
	originOf = func(dir string, _ time.Time) originRepo { return origins[dir] }
	lookupPRs = func(keys []branchpr.Key, _ time.Time) map[branchpr.Key]*branchpr.PR {
		t.Fatalf("GitHub asked about %v", keys)
		return nil
	}
	old := lookupForgePRs
	t.Cleanup(func() { lookupForgePRs = old })
	asked := map[string][]branchpr.Key{}
	lookupForgePRs = func(host, _ string, keys []branchpr.Key, _ time.Time) map[branchpr.Key]*branchpr.PR {
		asked[host] = append(asked[host], keys...)
		out := map[branchpr.Key]*branchpr.PR{}
		for _, k := range keys {
			if k.Branch == "f" {
				out[k] = answers[host]
			}
		}
		return out
	}
	t.Cleanup(func() { prFeedbackBranch.Range(func(k, _ any) bool { prFeedbackBranch.Delete(k); return true }) })
	sessions := []session.Session{
		{Name: "a", Dir: "/a", Branch: "f"},
		{Name: "b", Dir: "/b", Branch: "f"},
		{Name: "c", Dir: "/c", Branch: "other"},
	}
	annotateLinks(sessions, map[string]string{"/a": "f", "/b": "f", "/c": "other"}, time.Now())
	if sessions[0].PR != gl || sessions[1].PR != gt || sessions[2].PR != nil {
		t.Fatalf("pr = %+v / %+v / %+v", sessions[0].PR, sessions[1].PR, sessions[2].PR)
	}
	if len(asked) != 2 || len(asked["gl.example"]) != 2 || len(asked["gt.example:3000"]) != 1 {
		t.Fatalf("asked = %v, want one lookup per host", asked)
	}
	// The PR feedback watch reads the entry this lookup keeps warm, in that connection's cache.
	want := prBranchAsk{provider: origins["/a"].provider, bucket: origins["/a"].bucket(), key: branchpr.Key{Repo: origins["/a"].repo, Branch: "f"}}
	if got, _ := prFeedbackBranch.Load("a"); got != want || !strings.HasPrefix(want.bucket, "forge:") {
		t.Fatalf("PR feedback ask = %+v, want %+v", got, want)
	}
}

// A forge PR's link key is its host and repository, "!" for a GitLab merge request. The base
// sub-path is not part of the repository, so it comes from PR.Repo, never from the URL.
func TestPRLinkKeyNamesForgePRs(t *testing.T) {
	for _, tc := range []struct{ provider, url, repo, want string }{
		{"gitlab", "https://GL.example:443/forge/g/sub/r/-/merge_requests/7", "g/sub/r", "gl.example/g/sub/r!7"},
		{"gitea", "https://gt.example:3000/sub/own/r/pulls/7", "own/r", "gt.example:3000/own/r#7"},
	} {
		p, k, ok := prLinkKey(&branchpr.PR{Number: 7, URL: tc.url, Provider: tc.provider, Repo: tc.repo})
		if !ok || p != tc.provider || k != tc.want {
			t.Errorf("prLinkKey(%s) = %q %q %v, want %q", tc.url, p, k, ok, tc.want)
		}
	}
	for _, pr := range []*branchpr.PR{
		{Number: 7, URL: "https://gl.example/g/r/-/merge_requests/7", Provider: "gitlab"},             // no repository
		{Number: 7, URL: "http://gl.example/g/r/-/merge_requests/7", Provider: "gitlab", Repo: "g/r"}, // not https
		{Number: 7, URL: "https://gl.example/g/r/-/merge_requests/7", Provider: "svn", Repo: "g/r"},   // no such forge
		{Number: 0, URL: "https://gt.example/own/r/pulls/0", Provider: "gitea", Repo: "own/r"},        // no number
	} {
		if p, k, ok := prLinkKey(pr); ok {
			t.Errorf("prLinkKey(%+v) = %q %q, want none", *pr, p, k)
		}
	}
}

// A forge connection saved or removed reclassifies every origin and starts that host, and only
// that host, on a new PR cache: neither answers nor a hold read under the old base URL or token
// outlive it, and another host keeps its own.
func TestForgeConnectionChangeDropsDerivedCaches(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	resetOriginCache(t)
	t.Cleanup(gitx.ForgeKindsChanged)
	connect := func(host, base, token string) {
		t.Helper()
		if err := secrets.Update(func(s *secrets.Data) error {
			s.Git[host] = secrets.GitEntry{Kind: gitx.ForgeGitea, BaseURL: base, Token: token}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		gitx.ForgeConnChanged(host)
	}
	connect("a.example", "https://a.example/old", "pat-a")
	connect("b.example", "https://b.example", "pat-b")
	reads := 0
	originsOf = func(dirs []string) map[string]string {
		reads++
		return map[string]string{"/w": "https://a.example/old/o/r.git"}
	}
	now := time.Now()
	warmOrigins([]string{"/w"}, now)
	warmOrigins([]string{"/w"}, now)
	if reads != 1 {
		t.Fatalf("read the origin %d times before a change, want 1", reads)
	}
	old, _ := freshOrigin("/w", now)
	if old.repo != "o/r" || old.fp == "" {
		t.Fatalf("origin = %+v", old)
	}
	ca := forgePRCache("A.example", old.fp)
	if forgePRCache("a.example", old.fp) != ca {
		t.Fatal("one host, two caches")
	}
	// Another host's change keeps a.example's cache and whatever it holds.
	connect("b.example", "https://b.example", "pat-b2")
	if gitx.ForgeFingerprint("a.example") != old.fp || forgePRCache("a.example", old.fp) != ca {
		t.Fatal("b.example's change replaced a.example's cache")
	}
	// a.example moves to /new: the row matched under /old gets no answer until it is matched again,
	// and the host starts on a new cache.
	connect("a.example", "https://a.example/new", "pat-a")
	if got := lookupForgePRs("a.example", old.fp, []branchpr.Key{{Repo: "o/r", Branch: "f"}}, now); got != nil {
		t.Fatalf("a row matched under the old connection got %v", got)
	}
	if _, err := forgeSite("a.example", old.fp); err == nil {
		t.Fatal("the old cache may still read the new connection")
	}
	cn := forgePRCache("a.example", gitx.ForgeFingerprint("a.example"))
	if cn == nil || cn == ca {
		t.Fatal("the host kept its cache across its connection change")
	}
	// A poll that matched its rows before the change and runs late neither gets nor installs a
	// cache: the new one stays.
	if forgePRCache("a.example", old.fp) != nil || forgePRCache("a.example", gitx.ForgeFingerprint("a.example")) != cn {
		t.Fatal("a late poll under the old connection replaced the new cache")
	}
	// Removed, then saved again with the same settings: a new identity, so the cache (and any hold)
	// of the connection before the removal does not come back.
	before := gitx.ForgeFingerprint("a.example")
	if err := secrets.Update(func(s *secrets.Data) error { delete(s.Git, "a.example"); return nil }); err != nil {
		t.Fatal(err)
	}
	gitx.ForgeConnChanged("a.example")
	if gitx.ForgeFingerprint("a.example") != "" || forgePRCache("a.example", before) != nil {
		t.Fatal("a removed connection still answers")
	}
	connect("a.example", "https://a.example/new", "pat-a")
	if gitx.ForgeFingerprint("a.example") == before || forgePRCache("a.example", gitx.ForgeFingerprint("a.example")) == cn {
		t.Fatal("reconnecting with the same settings brought the old cache back")
	}
	if _, ok := freshOrigin("/w", now); ok {
		t.Fatal("an origin classified before the change is still fresh")
	}
	warmOrigins([]string{"/w"}, now)
	if o, _ := freshOrigin("/w", now); reads != 2 || o.repo != "" {
		t.Fatalf("after the change: %d reads, origin %+v; /old is no longer the forge's", reads, o)
	}
}

// The store holds a connection as it was typed before hosts were spelled one way. Rows, watches and
// links that spell its host either way are on one server: one PR cache, one key, one page.
func TestForgeStoredUnderAnotherSpellingIsOneServer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(gitx.ForgeKindsChanged)
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Git["old.example:08443"] = secrets.GitEntry{Kind: gitx.ForgeGitea, BaseURL: "https://old.example:08443/tea", Token: "fake"}
		s.Git["[2001:db8::1]:8443"] = secrets.GitEntry{Kind: gitx.ForgeGitLab, BaseURL: "https://[2001:db8::1]:8443", Token: "fake"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gitx.ForgeConnChanged("old.example:08443")
	fp := gitx.ForgeFingerprint("old.example:8443")
	if c := forgePRCache("old.example:08443", fp); c == nil || forgePRCache("old.example:8443", fp) != c {
		t.Fatal("one connection, two PR caches")
	}

	const key, page = "old.example:8443/o/r#5", "https://old.example:08443/tea/o/r/issues/5"
	session.WriteMeta(session.Meta{Name: "sp1", Dir: "/wt/sp1", Kind: session.KindClaude, Links: []session.WorkItemLink{
		{Provider: "gitea", Key: "old.example:08443/o/r#5", URL: page, Role: session.LinkWatching},
	}})
	// Linked again by the one spelling, by the old one, and with the page as the Console shows it.
	for _, body := range []string{
		`{"provider":"gitea","key":"old.example:8443/o/r#5","role":"reviewing"}`,
		`{"provider":"gitea","key":"old.example:08443/o/r#5","role":"working"}`,
		`{"provider":"gitea","key":"old.example:8443/o/r#5","url":"https://old.example:8443/tea/o/r/issues/5"}`,
	} {
		w, links := postLink(t, "sp1", body)
		if w.Code != http.StatusOK || len(links) != 1 || links[0].Key != key || links[0].URL != page {
			t.Fatalf("%s: %d %+v %s", body, w.Code, links, w.Body)
		}
	}
	// A bare number, after the connection is gone, from an origin that spells the host either way.
	stubLinkForgeRepo(t, "", nil)
	stubLinkOrigin(t, "https://old.example:8443/tea/o/r.git")
	if w, links := postLink(t, "sp1", `{"provider":"gitea","key":"#5","remove":true}`); w.Code != http.StatusOK || len(links) != 0 {
		t.Fatalf("bare removal: %d %+v %s", w.Code, links, w.Body)
	}

	w, links := postLink(t, "sp1", `{"provider":"gitlab","key":"[2001:DB8:0::1]:08443/g/p!7","url":"https://[2001:db8::1]:8443/g/p/-/merge_requests/7"}`)
	if w.Code != http.StatusOK || len(links) != 1 || links[0].Key != "[2001:db8::1]:8443/g/p!7" || links[0].URL != "https://[2001:db8::1]:8443/g/p/-/merge_requests/7" {
		t.Fatalf("IPv6: %d %+v %s", w.Code, links, w.Body)
	}
	if w, links := postLink(t, "sp1", `{"provider":"gitlab","key":"[2001:db8::1]:8443/g/p!7","remove":true}`); w.Code != http.StatusOK || len(links) != 0 {
		t.Fatalf("IPv6 removal: %d %+v %s", w.Code, links, w.Body)
	}
}
