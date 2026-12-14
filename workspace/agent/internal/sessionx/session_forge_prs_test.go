package sessionx

import (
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
	prFeedbackBranch.Store("a", prBranchAsk{provider: "github", key: branchpr.Key{Repo: "o/r", Branch: "f"}})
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
	// The PR feedback watch reads GitHub and Bitbucket only: a forge row leaves it no ask.
	if _, ok := prFeedbackBranch.Load("a"); ok {
		t.Fatal("a forge row left a PR feedback ask")
	}
}

// A forge PR is shown but not yet linked: its link keys come with the work-item links.
func TestPRLinkKeyIgnoresForgePRs(t *testing.T) {
	for _, u := range []string{"https://gl.example/g/r/-/merge_requests/7", "https://gt.example:3000/sub/g/r/pulls/3"} {
		if p, k, ok := prLinkKey(&branchpr.PR{Number: 1, URL: u, Provider: "gitlab"}); ok {
			t.Errorf("prLinkKey(%s) = %q %q", u, p, k)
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
