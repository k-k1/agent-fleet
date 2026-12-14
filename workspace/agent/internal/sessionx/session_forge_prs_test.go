package sessionx

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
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
	lookupForgePRs = func(host string, keys []branchpr.Key, _ time.Time) map[branchpr.Key]*branchpr.PR {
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
