package sessionx

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// fakeForgePR serves one open, green, approved merge request (GitLab) or pull request (Gitea) on
// branch f, number 7, which reads as merged once merged is set.
func fakeForgePR(provider string, merged *atomic.Bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		done := merged.Load()
		var body string
		switch provider {
		case gitx.ForgeGitLab:
			state := "opened"
			at := "null"
			if done {
				state, at = "merged", `"2026-12-01T09:00:00.500+09:00"`
			}
			mr := `{"merged_at":` + at + `,"id":70,"iid":7,"project_id":1,"source_project_id":1,"title":"T","state":"` + state + `","source_branch":"f",` +
				`"sha":"c0ffee","detailed_merge_status":"mergeable","head_pipeline":{"id":11,"status":"success"}}`
			switch r.URL.Path {
			case "/sub/api/v4/projects/own/demo":
				body = `{"default_branch":"main"}`
			case "/sub/api/v4/projects/own/demo/merge_requests":
				body = "[" + mr + "]"
			case "/sub/api/v4/projects/own/demo/merge_requests/7":
				body = mr
			case "/sub/api/v4/projects/own/demo/pipelines/11/jobs":
				body = `[{"name":"test","status":"success"}]`
			}
		case gitx.ForgeGitea:
			state := "open"
			at := "null"
			if done {
				state, at = "closed", `"2026-12-01T09:00:00+09:00"`
			}
			pr := `{"merged_at":` + at + `,"id":70,"number":7,"title":"T","state":"` + state + `","merged":` + map[bool]string{true: "true", false: "false"}[done] +
				`,"mergeable":true,"head":{"ref":"f","sha":"c0ffee","repo":{"full_name":"own/demo"}},"base":{"sha":"beef"}}`
			switch r.URL.Path {
			case "/sub/api/v1/repos/own/demo/pulls":
				body = "[" + pr + "]"
			case "/sub/api/v1/repos/own/demo/pulls/7":
				body = pr
			case "/sub/api/v1/repos/own/demo/pulls/7/reviews":
				w.Header().Set("X-Total-Count", "1")
				body = `[{"id":1,"state":"APPROVED","user":{"id":2}}]`
			case "/sub/api/v1/repos/own/demo/commits/c0ffee/status":
				body = `{"statuses":[{"status":"success","context":"ci"}]}`
			}
		}
		if body == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}
}

func connectForge(t *testing.T, host, kind, base, ca string) {
	t.Helper()
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Git[host] = secrets.GitEntry{Kind: kind, BaseURL: base, Token: "fake-pat", CAPEM: ca}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gitx.ForgeConnChanged(host)
}

// An open, green, approved forge PR is recorded ready on its link from the branch lookup, and its
// merge is read by number after the session has left the branch. The member is told about each once,
// the session about neither.
func TestForgePRFactsReachTheLinkAndOutliveTheBranch(t *testing.T) {
	for _, tc := range []struct{ provider, mark, page, mergedAt string }{
		{gitx.ForgeGitLab, "!", "/sub/own/demo/-/merge_requests/7", "2026-12-01T00:00:00.5Z"},
		{gitx.ForgeGitea, "#", "/sub/own/demo/pulls/7", "2026-12-01T00:00:00Z"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			f := newFeedbackFixture(t)
			t.Setenv("AF_SECRET_KEY", "")
			t.Cleanup(gitx.ForgeKindsChanged)
			notices := capturePRNotices(t)
			oldEngine := prNoticesEngine
			t.Cleanup(func() { prNoticesEngine = oldEngine })
			prNoticesEngine = func() *watch.Engine { return f.e }

			var merged atomic.Bool
			srv := httptest.NewTLSServer(fakeForgePR(tc.provider, &merged))
			t.Cleanup(srv.Close)
			host := strings.TrimPrefix(srv.URL, "https://")
			connectForge(t, host, tc.provider, srv.URL+"/sub",
				string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
			_, fp, _, err := gitx.ForgeIdentity(host)
			if err != nil {
				t.Fatal(err)
			}

			f.session("s1")
			m, _ := session.ReadMeta("s1")
			stubLinks(t, nil, nil, nil)
			originOf = func(string, time.Time) originRepo {
				return originRepo{provider: tc.provider, repo: "own/demo", host: host, fp: fp}
			}
			rows := []session.Session{{Name: "s1", Dir: m.Dir, Branch: "f", Alive: true}}
			dirBranch := map[string]string{m.Dir: "f"}
			waitForForge(t, "the branch's PR", func() bool {
				annotateLinks(rows, dirBranch, time.Now())
				return rows[0].PR != nil
			})

			// The second poll sees the link held, which is when a PR's notices start.
			for range 3 {
				recordBranchPRs(rows, time.Now())
				got, _ := session.ReadMeta("s1")
				rows[0].Links = session.LinksOf(got)
				f.e.Tick(context.Background())
			}
			key := host + "/own/demo" + tc.mark + "7"
			links := rows[0].Links
			if len(links) != 1 || links[0].Provider != tc.provider || links[0].Key != key || links[0].Role != session.LinkWorking ||
				links[0].URL != srv.URL+tc.page || links[0].State != "open" {
				t.Fatalf("links = %+v, want %s open at %s", links, key, tc.page)
			}
			if got := links[0].Facts; got == nil || !got.Ready || got.Checks != "success" || got.Conflict || got.ChangesRequested {
				t.Fatalf("facts = %+v, want ready with green checks", got)
			}

			// The session leaves the branch and the PR merges: only the read by number can see it.
			merged.Store(true)
			now := time.Now()
			waitForForge(t, "the merge on the link", func() bool {
				now = now.Add(5 * time.Minute)
				prFeedbackTick(now)
				got, _ := session.ReadMeta("s1")
				return len(got.Links) == 1 && got.Links[0].State == "merged"
			})
			// Back on the branch, the list reads the merge its link already records.
			waitForForge(t, "the merge on the row", func() bool {
				annotateLinks(rows, dirBranch, time.Now())
				return rows[0].PR != nil && rows[0].PR.State == "merged"
			})
			got, _ := session.ReadMeta("s1")
			rows[0].Links = session.LinksOf(got)
			recordBranchPRs(rows, time.Now())
			f.e.Tick(context.Background())
			if facts := got.Links[0].Facts; facts == nil || facts.Ready {
				t.Fatalf("facts after the merge = %+v, want no longer ready", facts)
			}
			if !session.PRsAllMerged(got) {
				t.Errorf("PRsAllMerged = false for a merged forge PR")
			}
			subject := tc.provider + ":" + host + "/own/demo#7:" + watch.ForgeBaseID(srv.URL+"/sub")
			if len(*notices) != 2 || (*notices)[0].once != "pr-ready|"+subject+"|c0ffee" ||
				(*notices)[1].once != "pr-merged|"+subject+"|"+tc.mergedAt {
				t.Fatalf("notices = %+v, want ready for the head and merged at %s, once each", *notices, tc.mergedAt)
			}
			for _, n := range *notices {
				if p := n.ev.Payload; p["provider"] != tc.provider || p["key"] != key || p["number"] != 7 || p["url"] != srv.URL+tc.page {
					t.Errorf("payload = %v, want %s number 7 at %s", p, key, tc.page)
				}
			}
			if len(f.sent) != 0 || len(f.member) != 0 {
				t.Fatalf("a forge PR's feedback was told: sent=%v member=%v", f.sent, f.member)
			}
		})
	}
}

func waitForForge(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Which forge links are read by number: a merge request by its "!" key, a Gitea pull request by
// its page, launch kind or state; never an issue, nor a forge not connected as that kind.
func TestHeldPRLinksTakesForgePRsOnAConnectedForge(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(gitx.ForgeKindsChanged)
	connectForge(t, "gl.example", gitx.ForgeGitLab, "https://gl.example", "")
	connectForge(t, "gt.example", gitx.ForgeGitea, "https://gt.example/sub", "")
	link := func(provider, key, url string) session.WorkItemLink {
		return session.WorkItemLink{Provider: provider, Key: key, Role: session.LinkWorking, URL: url}
	}
	launched := link("gitea", "gt.example/o/r#4", "")
	launched.Kind = session.ItemKindPR
	stated := link("gitea", "gt.example/o/r#5", "")
	stated.State = "open"
	got := heldPRLinks(session.Meta{Links: []session.WorkItemLink{
		link("gitlab", "gl.example/g/sub/p!1", ""),
		link("gitlab", "gl.example/g/sub/p#2", "https://gl.example/g/sub/p/-/issues/2"),
		link("gitea", "gt.example/o/r#3", "https://gt.example/sub/o/r/pulls/3"),
		launched,
		stated,
		link("gitea", "gt.example/o/r#6", "https://gt.example/sub/o/r/issues/6"),
		link("gitlab", "gone.example/g/p!8", ""),
		// The host's previous connection was at another base path.
		link("gitea", "gt.example/o/r#10", "https://gt.example/old/o/r/pulls/10"),
		// Issues, in a repository and under a path that read like a PR page.
		link("gitea", "gt.example/o/pulls#11", "https://gt.example/sub/o/pulls/issues/11"),
		link("gitea", "gt.example/o/pull#12", "https://gt.example/sub/o/pull/issues/12"),
		link("gitea", "gl.example/g/p#9", "https://gl.example/g/p/pulls/9"), // connected as GitLab
	}})
	want := []string{"gl.example/g/sub/p!1", "gt.example/o/r#3", "gt.example/o/r#4", "gt.example/o/r#5"}
	var keys []string
	for _, l := range got {
		keys = append(keys, l.Key)
	}
	if strings.Join(keys, " ") != strings.Join(want, " ") {
		t.Fatalf("held = %v, want %v", keys, want)
	}
}

// A link made under the host's previous connection names another item than the PR now at that
// key: neither recorder writes the new server's answer on it.
func TestForgePRReadLeavesAnotherServersLink(t *testing.T) {
	f := newFeedbackFixture(t)
	capturePRNotices(t)
	old := session.WorkItemLink{Provider: "gitea", Key: "gt.example/o/r#3", Role: session.LinkWorking, State: "open",
		URL: "https://gt.example/old/o/r/pulls/3"}
	f.session("s1", old)
	pr := &branchpr.PR{Number: 3, State: "merged", Provider: "gitea", Repo: "o/r", ObservedAt: time.Now(),
		URL: "https://gt.example/new/o/r/pulls/3"}
	recordBranchPRs([]session.Session{{Name: "s1", PR: pr, Links: []session.WorkItemLink{old}}}, time.Now())
	recordWatchedLinkStates([]*prWatched{{provider: "gitea", linkKey: old.Key, pr: pr,
		holders: []prHolder{{name: "s1", role: session.LinkWorking}}}}, time.Now())
	m, _ := session.ReadMeta("s1")
	if len(m.Links) != 1 || m.Links[0].State != "open" || m.Links[0].Facts != nil || m.Links[0].URL != old.URL {
		t.Fatalf("links = %+v, want the old server's link untouched", m.Links)
	}
}

// Reviews that could not be read are no answer: a change already recorded as requested stays.
func TestForgePRUnreadReviewsKeepARequestedChange(t *testing.T) {
	f := newFeedbackFixture(t)
	capturePRNotices(t)
	at := time.Now().Add(-time.Hour)
	held := session.WorkItemLink{Provider: "gitea", Key: "gt.example/o/r#3", Role: session.LinkWorking, State: "open",
		URL:   "https://gt.example/o/r/pulls/3",
		Facts: &session.PRFacts{ChangesRequested: true, ObservedAt: at.UTC().Format(time.RFC3339)}}
	read := func(observed time.Time) *branchpr.PR {
		return &branchpr.PR{Number: 3, State: "open", Provider: "gitea", Repo: "o/r", ObservedAt: observed, Checks: "success",
			ReviewUnread: true, ReviewDecision: "REVIEW_REQUIRED", URL: held.URL}
	}
	check := func(step string) {
		t.Helper()
		m, _ := session.ReadMeta("s1")
		if got := m.Links[0].Facts; got == nil || !got.ChangesRequested || got.Checks != "success" {
			t.Fatalf("%s: facts = %+v, want the request kept with the new checks", step, got)
		}
	}
	f.session("s1", held)
	recordBranchPRs([]session.Session{{Name: "s1", PR: read(at.Add(time.Minute)), Links: []session.WorkItemLink{held}}}, time.Now())
	check("branch lookup")
	f.session("s1", held)
	recordWatchedLinkStates([]*prWatched{{provider: "gitea", linkKey: held.Key, pr: read(at.Add(time.Minute)),
		holders: []prHolder{{name: "s1", role: session.LinkWorking}}}}, time.Now())
	check("read by number")
}

// forgeFeedback has the feedback fixture answer the reads of forge PRs by number from the returned
// map, by link key.
func forgeFeedback(t *testing.T, bases map[string]string) (*feedbackFixture, map[string]*branchpr.PR) {
	t.Helper()
	f := newFeedbackFixture(t)
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(gitx.ForgeKindsChanged)
	for host, base := range bases {
		kind := gitx.ForgeGitea
		if strings.HasPrefix(host, "gl") {
			kind = gitx.ForgeGitLab
		}
		connectForge(t, host, kind, base, "")
	}
	prs := map[string]*branchpr.PR{}
	lookup := prFeedbackForgeLookup
	t.Cleanup(func() { prFeedbackForgeLookup = lookup })
	prFeedbackForgeLookup = func(bucket string, keys []branchpr.Key, _ time.Time) (map[branchpr.Key]*branchpr.PR, bool) {
		out := map[branchpr.Key]*branchpr.PR{}
		for _, k := range keys {
			for _, pr := range prs {
				if (pr.Number == k.Number || k.Branch == "f") && strings.Contains(bucket, strings.Split(pr.URL, "/")[2]) {
					c := *pr
					c.ObservedAt = f.now
					out[k] = &c
				}
			}
		}
		return out, false
	}
	return f, prs
}

func (f *feedbackFixture) sweep(n int) {
	for range n {
		f.now = f.now.Add(time.Minute)
		prFeedbackTick(f.now)
		f.e.Tick(context.Background())
	}
}

// A forge PR's failed CI and change request go to its session and its conflict to the member, each
// once, through reads that say nothing of the reviews or the conflict, and an Agent restart.
func TestForgePRFeedbackIsTold(t *testing.T) {
	for _, c := range []struct{ provider, key, url, noun string }{
		{"gitlab", "gl.example/g/sub/p!3", "https://gl.example/g/sub/p/-/merge_requests/3", "MR"},
		{"gitea", "gt.example/o/r#3", "https://gt.example/o/r/pulls/3", "PR"},
	} {
		t.Run(c.provider, func(t *testing.T) {
			f, prs := forgeFeedback(t, map[string]string{"gl.example": "https://gl.example", "gt.example": "https://gt.example"})
			_, repo, _ := strings.Cut(c.key, "/")
			pr := &branchpr.PR{Number: 3, State: "open", Provider: c.provider, Repo: repo[:len(repo)-2], URL: c.url, Head: "c0ffee",
				Checks: "failure", ChecksPending: true, FailingChecks: []branchpr.Check{{Name: "unit", URL: "https://ci.example/1"}}, Mergeable: "UNKNOWN"}
			prs[c.key] = pr
			f.session("s1", session.WorkItemLink{Provider: c.provider, Key: c.key, Role: session.LinkWorking, State: "open", URL: c.url})
			f.alive["s1"], f.ready["s1"] = true, true
			f.sweep(3)
			if len(f.sent) != 0 || len(f.member) != 0 {
				t.Fatalf("told with checks running and the merge unknown: %v %v", f.sent, f.member)
			}

			pr.ChecksPending = false
			f.sweep(3)
			if len(f.sent) != 1 || !strings.Contains(f.sent[0], c.noun+" "+c.key+" ("+c.url+"): CI failed on head commit c0ffee.") ||
				!strings.Contains(f.sent[0], `- "unit" https://ci.example/1`) {
				t.Fatalf("sent = %v, want the failure once", f.sent)
			}

			pr.ChangesRequested, pr.Conflict, pr.Mergeable = true, true, "CONFLICTING"
			f.sweep(3)
			if len(f.sent) != 2 || !strings.Contains(f.sent[1], c.noun+" "+c.key+" ("+c.url+"): a reviewer requested changes.") {
				t.Fatalf("sent = %v, want the change request once", f.sent)
			}
			if len(f.member) != 1 || f.member[0].Kind != prConflictNoticeKind || f.member[0].Payload["provider"] != c.provider ||
				f.member[0].Payload["key"] != c.key || f.member[0].Payload["number"] != 3 || f.member[0].Payload["url"] != c.url {
				t.Fatalf("member = %+v, want the conflict once", f.member)
			}

			f.restart()
			hidden := *pr
			hidden.ChangesRequested, hidden.ReviewUnread, hidden.Conflict, hidden.Mergeable = false, true, false, "UNKNOWN"
			for _, read := range []*branchpr.PR{&hidden, pr, &hidden, pr} {
				prs[c.key] = read
				f.sweep(2)
			}
			if len(f.sent) != 2 || len(f.member) != 1 {
				t.Fatalf("told again after reads with no answer: %v %+v", f.sent, f.member)
			}
		})
	}
}

// The PR of a session's branch is fed from the list's own read, before any link to it is recorded or
// read by number: its running checks hold the session, and its failure is told.
func TestForgePRFeedbackFromTheBranchAlone(t *testing.T) {
	for _, c := range []struct{ provider, host, path string }{
		{"gitlab", "gl.example", "/o/r/-/merge_requests/3"}, {"gitea", "gt.example", "/o/r/pulls/3"},
	} {
		t.Run(c.provider, func(t *testing.T) {
			f, prs := forgeFeedback(t, map[string]string{c.host: "https://" + c.host})
			f.now = time.Now() // the engine's own clock judges how fresh the running checks are
			pr := &branchpr.PR{Number: 3, State: "open", Provider: c.provider, Repo: "o/r", URL: "https://" + c.host + c.path, Head: "c0ffee",
				Checks: "pending", ChecksPending: true}
			prs["branch"] = pr
			f.session("s1")
			rememberBranchAsk("s1", c.provider, originRepo{provider: c.provider, host: c.host, fp: "fp"}.bucket(), branchpr.Key{Repo: "o/r", Branch: "f"})
			f.sweep(1)
			if watches, _, ok := f.e.Wakers("s1"); !ok || watches != 1 {
				t.Fatalf("watches = %d %v, want the running checks to hold the session", watches, ok)
			}
			pr.Checks, pr.ChecksPending = "failure", false
			f.sweep(3)
			if len(f.sent) != 1 || !strings.Contains(f.sent[0], "CI failed on head commit c0ffee.") {
				t.Fatalf("sent = %v, want the failure once", f.sent)
			}
		})
	}
}

// A change request the busy session has not been told yet waits for a read that sees it: one that
// says nothing of the reviews may hide a withdrawal.
func TestForgePRUnreadReviewsHoldBackAnOwedRequest(t *testing.T) {
	f, prs := forgeFeedback(t, map[string]string{"gt.example": "https://gt.example"})
	pr := &branchpr.PR{Number: 3, State: "open", Provider: "gitea", Repo: "o/r", URL: "https://gt.example/o/r/pulls/3", Head: "c0ffee",
		Checks: "success", ChangesRequested: true}
	prs["it"] = pr
	f.session("s1", session.WorkItemLink{Provider: "gitea", Key: "gt.example/o/r#3", Role: session.LinkWorking, State: "open", URL: pr.URL})
	f.ready["s1"] = false
	f.sweep(2)
	pr.ChangesRequested, pr.ReviewUnread = false, true
	f.sweep(1)
	f.ready["s1"] = true
	f.sweep(3)
	if len(f.sent) != 0 {
		t.Fatalf("sent = %v on a read that did not see the request", f.sent)
	}
	pr.ChangesRequested, pr.ReviewUnread = true, false
	f.sweep(3)
	if len(f.sent) != 1 {
		t.Fatalf("sent = %v, want the request once it is seen", f.sent)
	}
}

// A link made before the host's connection was replaced is another server's PR: it gives a session on
// the new server's branch no hold on the PR of the same number there.
func TestForgePRFeedbackIgnoresAnotherServersLink(t *testing.T) {
	for _, c := range []struct {
		base string
		want int
	}{{"/before", 0}, {"/sub", 1}} {
		t.Run(c.base, func(t *testing.T) {
			f, prs := forgeFeedback(t, map[string]string{"gt.example": "https://gt.example/sub"})
			prs["branch"] = &branchpr.PR{Number: 3, State: "open", Provider: "gitea", Repo: "o/r", URL: "https://gt.example/sub/o/r/pulls/3",
				Head: "c0ffee", Checks: "failure"}
			f.session("s1", session.WorkItemLink{Provider: "gitea", Key: "gt.example/o/r#3", Role: session.LinkStarted, Kind: session.ItemKindPR,
				State: "open", URL: "https://gt.example" + c.base + "/o/r/pulls/3"})
			rememberBranchAsk("s1", "gitea", originRepo{provider: "gitea", host: "gt.example", fp: "fp"}.bucket(), branchpr.Key{Repo: "o/r", Branch: "f"})
			f.sweep(3)
			if len(f.sent) != c.want {
				t.Fatalf("sent = %v, want %d", f.sent, c.want)
			}
		})
	}
}

// Two servers number their PRs alike; the member hears of each one's conflict.
func TestForgePRConflictIsToldPerServer(t *testing.T) {
	f, prs := forgeFeedback(t, map[string]string{"gt1.example": "https://gt1.example", "gt2.example": "https://gt2.example"})
	var links []session.WorkItemLink
	for _, host := range []string{"gt1.example", "gt2.example"} {
		key, url := host+"/o/r#3", "https://"+host+"/o/r/pulls/3"
		prs[key] = &branchpr.PR{Number: 3, State: "open", Provider: "gitea", Repo: "o/r", URL: url, NodeID: "gitea:70",
			Head: "c0ffee", Conflict: true, Mergeable: "CONFLICTING"}
		links = append(links, session.WorkItemLink{Provider: "gitea", Key: key, Role: session.LinkWorking, State: "open", URL: url})
	}
	f.session("s1", links...)
	f.sweep(3)
	if len(f.member) != 2 || f.member[0].Payload["key"] == f.member[1].Payload["key"] {
		t.Fatalf("member = %+v, want one conflict per server", f.member)
	}
}

// A forge's links are read from their own connection's cache: peeked when it is not their turn,
// and while that cache holds off, read from it without taking a GitHub link's turn.
func TestForgeLinksReadTheirOwnCache(t *testing.T) {
	holding, peekAsked := prFeedbackHolding, prFeedbackPeekAsked
	f := newFeedbackFixture(t)
	prFeedbackHolding, prFeedbackPeekAsked = holding, peekAsked // the real buckets, not the fixture's
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(gitx.ForgeKindsChanged)
	var merged, limited atomic.Bool
	serve := fakeForgePR(gitx.ForgeGitea, &merged)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if limited.Load() {
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		serve(w, r)
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "https://")
	connectForge(t, host, gitx.ForgeGitea, srv.URL+"/sub",
		string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	link := func(number, at string) session.WorkItemLink {
		return session.WorkItemLink{Provider: "gitea", Key: host + "/own/demo#" + number, Role: session.LinkWorking,
			State: "open", At: at, URL: srv.URL + "/sub/own/demo/pulls/" + number}
	}
	bucket, seven, ok := prReadOf(link("7", ""))
	if !ok {
		t.Fatal("the link is not read")
	}
	now := time.Now()
	prFeedbackForgeLookup(bucket, []branchpr.Key{seven}, now)
	waitForForge(t, "the first read", func() bool { return prFeedbackForgePeek(bucket, []branchpr.Key{seven})[seven] != nil })
	facts := func(name string) *session.PRFacts {
		m, _ := session.ReadMeta(name)
		for _, l := range m.Links {
			if l.Key == host+"/own/demo#7" {
				return l.Facts
			}
		}
		return nil
	}

	// Five newer links take the turns, so #7 is only peeked.
	links := []session.WorkItemLink{link("7", "2026-01-01T00:00:00Z")}
	for _, n := range []string{"1", "2", "3", "4", "5"} {
		links = append(links, link(n, "2026-02-0"+n+"T00:00:00Z"))
	}
	f.session("peek", links...)
	prFeedbackTick(now)
	if facts("peek") == nil {
		t.Fatal("a link out of its turn was not read from the forge's cache")
	}

	// The forge holds off; its links neither take the GitHub link's turn nor go unread.
	waitForForge(t, "the refresh of the first turns", func() bool { return !prFeedbackHolding(bucket, time.Now()) })
	limited.Store(true)
	prFeedbackForgeLookup(bucket, []branchpr.Key{{Repo: "own/demo", Number: 8}}, time.Now())
	now = time.Now()
	waitForForge(t, "the hold", func() bool { return prFeedbackHolding(bucket, now.Add(time.Minute)) })
	resetPRLinkReads()
	f.session("peek")
	held := append(links[:6:6], session.WorkItemLink{Provider: "github", Key: "o/r#9", Role: session.LinkWorking, State: "open",
		At: "2025-01-01T00:00:00Z", URL: "https://github.com/o/r/pull/9"})
	f.session("wait", held...)
	f.asked = nil
	prFeedbackTick(now)
	if len(f.asked) != 1 || len(f.asked[0]) != 1 || f.asked[0][0] != (branchpr.Key{Repo: "o/r", Number: 9}) {
		t.Fatalf("asked = %v, want the GitHub link's turn", f.asked)
	}
	if facts("wait") == nil {
		t.Fatal("a waiting link was not read from the forge's cache")
	}
}
