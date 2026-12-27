package sessionx

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// reviewProbe is a create probe whose app repo has two remotes holding a branch of one name:
// origin, the repository the request was opened on, and the fork the current branch tracks, so a
// plain `git fetch` asks the fork. tip is the commit of each.
func reviewProbe(t *testing.T) (p *createProbe, originTip, forkTip, headTip string) {
	t.Helper()
	p = newCreateProbe(t)
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := gitx.Run(dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	work := filepath.Join(p.home, "work")
	remote := func(name string) string {
		bare := filepath.Join(p.home, name+".git")
		git(p.repo, "clone", "--quiet", "--bare", p.repo, bare)
		git(p.repo, "remote", "add", name, bare)
		return bare
	}
	origin, fork := remote("origin"), remote("fork")
	git(p.repo, "clone", "--quiet", origin, work)
	git(work, "config", "user.email", "t@example.com")
	git(work, "config", "user.name", "t")
	commit := func(msg string) string {
		git(work, "commit", "--quiet", "--allow-empty", "-m", msg)
		return git(work, "rev-parse", "HEAD")
	}
	forkTip = commit("on the fork")
	git(work, "push", "--quiet", fork, "HEAD:refs/heads/topic")
	headTip = commit("the request's head")
	git(work, "push", "--quiet", origin, "HEAD:refs/merge-requests/12/head", "HEAD:refs/pull/7/head")
	originTip = commit("on origin")
	git(work, "push", "--quiet", origin, "HEAD:refs/heads/topic")
	// The fork's branch is known here already; origin's is not.
	git(p.repo, "fetch", "--quiet", "fork")
	git(p.repo, "config", "branch.main.remote", "fork")
	git(p.repo, "config", "branch.main.merge", "refs/heads/main")
	return p, originTip, forkTip, headTip
}

// probeHead is the branch and commit of the worktree app@<seg>.
func probeHead(p *createProbe, seg string) (branch, head string) {
	dir := filepath.Join(p.home, "repos", "app@"+seg)
	branch, _ = gitx.Run(dir, "rev-parse", "--abbrev-ref", "HEAD")
	head, _ = gitx.Run(dir, "rev-parse", "HEAD")
	return branch, head
}

func TestReviewChecksOutTheSourceBranchFromOrigin(t *testing.T) {
	p, originTip, forkTip, _ := reviewProbe(t)
	p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "use_existing": true,
		"branch": "topic", "branch_from_origin": true}, "")
	if branch, head := probeHead(p, "topic"); branch != "topic" || head != originTip {
		t.Fatalf("worktree is %q at %s, want topic at origin's %s (the fork's is %s)", branch, head, originTip, forkTip)
	}
	if up, _ := gitx.Run(p.repo, "rev-parse", "--abbrev-ref", "topic@{upstream}"); up != "origin/topic" {
		t.Fatalf("topic tracks %q, want origin/topic", up)
	}
}

// A local branch that is behind origin starts at origin's tip even when it tracks another remote.
func TestReviewFastForwardsALocalBranchFromOrigin(t *testing.T) {
	p, originTip, _, _ := reviewProbe(t)
	runIntegrationGit(t, p.repo, "branch", "--track", "topic", "fork/topic")
	p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "use_existing": true,
		"branch": "topic", "branch_from_origin": true}, "")
	if _, head := probeHead(p, "topic"); head != originTip {
		t.Fatalf("worktree starts at %s, want origin's %s", head, originTip)
	}
}

// A local branch that holds other work under the source branch's name is not what the request
// holds, and neither is the one origin had at an earlier fetch.
func TestReviewNeverStartsOnOtherCommits(t *testing.T) {
	review := func(p *createProbe) *httptest.ResponseRecorder {
		return p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "use_existing": true,
			"branch": "topic", "branch_from_origin": true}, "")
	}
	local := func(p *createProbe, at string) string {
		t.Helper()
		out, err := gitx.Run(p.repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit-tree", at+"^{tree}", "-p", at, "-m", "mine")
		if err != nil {
			t.Fatal(err)
		}
		runIntegrationGit(t, p.repo, "branch", "topic", out)
		return out
	}

	p, _, _, _ := reviewProbe(t)
	mine := local(p, "fork/topic")
	rec := review(p)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "branch_diverged") {
		t.Fatalf("diverged: %d %s, want branch_diverged", rec.Code, rec.Body)
	}
	if _, head := probeHead(p, "topic"); head != "" {
		t.Fatalf("a diverged branch was checked out at %s", head)
	}
	if at, _ := gitx.Run(p.repo, "rev-parse", "refs/heads/topic"); at != mine {
		t.Fatalf("the member's branch moved to %s", at)
	}

	// Ahead of origin: the member's own commits on top of the request stay.
	p, originTip, _, _ := reviewProbe(t)
	runIntegrationGit(t, p.repo, "fetch", "--quiet", "origin")
	mine = local(p, originTip)
	review(p)
	if _, head := probeHead(p, "topic"); head != mine {
		t.Fatalf("worktree starts at %s, want the member's %s", head, mine)
	}

	// Gone from origin since the last fetch.
	p, _, _, _ = reviewProbe(t)
	runIntegrationGit(t, p.repo, "fetch", "--quiet", "origin")
	runIntegrationGit(t, p.repo, "push", "--quiet", filepath.Join(p.home, "origin.git"), ":refs/heads/topic")
	rec = review(p)
	if _, head := probeHead(p, "topic"); head != "" || rec.Code != http.StatusBadGateway {
		t.Fatalf("a branch origin no longer has: %d, checked out at %q", rec.Code, head)
	}
}

// Two reviews of one branch at once: one gets the worktree, the other is told who has the branch.
func TestReviewsOfOneBranchAtOnce(t *testing.T) {
	p, originTip, _, _ := reviewProbe(t)
	const n = 4
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { _, errs[i] = gitx.EnsureOriginBranch(p.repo, "topic", func() error { return nil }) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Errorf("EnsureOriginBranch: %v", err)
		}
	}
	if at, _ := gitx.Run(p.repo, "rev-parse", "refs/heads/topic"); at != originTip {
		t.Fatalf("topic is at %s, want %s", at, originTip)
	}
	// The rival takes the branch after this create's own check that nobody has it.
	body := map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "use_existing": true, "branch": "topic", "branch_from_origin": true}
	plantRivalOnce(t, func() { p.post(body, "") })
	if rec := p.post(body, ""); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already checked out in working copy") {
		t.Fatalf("the second review: %d %s, want the copy that has the branch", rec.Code, rec.Body)
	}
}

// The fetch of a review writes no ref, not even for a moment: git dies with "bad object" in every other
// fetch of the repository that lists such a ref and reads it once it is deleted. The callback runs while
// the fetched commit is in use, when a temporary ref would still be there.
func TestReviewFetchWritesNoRef(t *testing.T) {
	p, originTip, _, headTip := reviewProbe(t)
	refs := func() string {
		t.Helper()
		out, err := gitx.Run(p.repo, "for-each-ref", "--format=%(refname) %(objectname)")
		if err != nil || !strings.Contains(out, "refs/remotes/fork/topic ") {
			t.Fatalf("for-each-ref: %v: %q", err, out)
		}
		return out
	}
	fetchHead := filepath.Join(p.repo, ".git", "FETCH_HEAD")
	if err := os.WriteFile(fetchHead, []byte("another fetch's\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Written by a fetch when the member's configuration asks for it, under one lock for the repository.
	runIntegrationGit(t, p.repo, "config", "fetch.writeCommitGraph", "true")
	before := refs()
	asked := 0
	still := func() error {
		asked++
		if now := refs(); now != before {
			t.Errorf("refs during the fetch:\n%s\nwant\n%s", now, before)
		}
		return nil
	}
	for _, c := range []struct {
		name, want string
		fetch      func() (string, error)
	}{
		{"request head", headTip, func() (string, error) { return gitx.FetchReviewHead(p.repo, "refs/merge-requests/12/head", still) }},
		{"branch", originTip, func() (string, error) { return gitx.FetchOriginBranch(p.repo, "topic", still) }},
	} {
		if gitx.OK(p.repo, "cat-file", "-e", c.want) {
			t.Fatalf("%s: the commit is here before the fetch", c.name)
		}
		if tip, err := c.fetch(); err != nil || tip != c.want {
			t.Errorf("%s: %q, %v, want %s", c.name, tip, err, c.want)
		}
	}
	if asked != 2 {
		t.Errorf("still was asked %d times, want 2", asked)
	}
	if now := refs(); now != before {
		t.Errorf("refs after the fetch:\n%s\nwant\n%s", now, before)
	}
	if b, _ := os.ReadFile(fetchHead); string(b) != "another fetch's\n" {
		t.Errorf("FETCH_HEAD holds %q", b)
	}
	if _, err := os.Stat(filepath.Join(p.repo, ".git", "objects", "info", "commit-graphs")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the fetch wrote the commit graph (%v)", err)
	}
}

// git only warns about a ref it turns down and exits 0: the warning is the one place that says why.
func TestReviewFetchTellsWhyGitTurnedTheRefDown(t *testing.T) {
	p, _, _, _ := reviewProbe(t)
	shallow := filepath.Join(p.home, "shallow.git")
	runIntegrationGit(t, p.home, "clone", "--quiet", "--bare", "--depth=1", "--branch=topic",
		"file://"+filepath.Join(p.home, "origin.git"), shallow)
	runIntegrationGit(t, p.repo, "remote", "set-url", "origin", "file://"+shallow)
	_, err := gitx.EnsureOriginBranch(p.repo, "topic", func() error { return nil })
	if err == nil || !strings.Contains(err.Error(), "shallow") {
		t.Fatalf("EnsureOriginBranch = %v, want git's reason", err)
	}
}

// A commit made on the local branch while the review is being prepared stays: the branch is moved only
// in the worktree that has it checked out.
func TestReviewKeepsACommitMadeMeanwhile(t *testing.T) {
	p, originTip, _, _ := reviewProbe(t)
	runIntegrationGit(t, p.repo, "branch", "topic", "fork/topic") // behind origin's
	mine := ""
	plantRivalOnce(t, func() {
		mine, _ = gitx.Run(p.repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit-tree", "topic^{tree}", "-p", "topic", "-m", "mine")
		runIntegrationGit(t, p.repo, "update-ref", "refs/heads/topic", mine)
	})
	body := map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "use_existing": true,
		"branch": "topic", "branch_from_origin": true}
	rec := p.post(body, "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "branch_diverged") {
		t.Fatalf("create = %d %s, want branch_diverged", rec.Code, rec.Body)
	}
	if at, _ := gitx.Run(p.repo, "rev-parse", "refs/heads/topic"); mine == "" || at != mine {
		t.Fatalf("topic is at %s, want the member's %s", at, mine)
	}
	// What the answer asks for can be done: no working copy holds the branch.
	runIntegrationGit(t, p.repo, "branch", "-m", "topic", "mine")
	p.post(body, "")
	if _, head := probeHead(p, "topic"); head != originTip {
		t.Fatalf("the next try starts at %q, want origin's %s", head, originTip)
	}
}

// Only a branch that has diverged is called so.
func TestFastForwardToCommitTellsAFailureFromADivergence(t *testing.T) {
	p, originTip, _, _ := reviewProbe(t)
	runIntegrationGit(t, p.repo, "fetch", "--quiet", "origin")
	runIntegrationGit(t, p.repo, "reset", "--quiet", "--hard", "fork/topic")
	lock := filepath.Join(p.repo, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := gitx.FastForwardToCommit(p.repo, originTip, false); err == nil || errors.Is(err, gitx.ErrBranchDiverged) {
		t.Fatalf("a locked index: %v, want git's own failure", err)
	}
	if err := gitx.FastForwardToCommit(p.repo, strings.Repeat("1", 40), false); err == nil || errors.Is(err, gitx.ErrBranchDiverged) {
		t.Fatalf("a commit git cannot read: %v, want git's own failure", err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := gitx.FastForwardToCommit(p.repo, originTip, false); err != nil {
		t.Fatal(err)
	}
}

// A refs/pull/N/head the member fetched is a base like any other local ref: only a review asks origin.
func TestNewBranchKeepsALocalPullRef(t *testing.T) {
	p, _, forkTip, _ := reviewProbe(t)
	runIntegrationGit(t, p.repo, "update-ref", "refs/pull/98/head", "refs/remotes/fork/topic") // not on origin
	p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "branch": "refs/pull/98/head", "new_branch": "mine"}, "")
	if _, head := probeHead(p, "mine"); head != forkTip {
		t.Fatalf("worktree starts at %q, want the local ref's %s", head, forkTip)
	}
}

// The origin is compared with the item's page when the create arrives: the dialog matched them from
// a list read earlier.
func TestReviewRefusesAnOriginThatIsNotTheItems(t *testing.T) {
	p, _, _, _ := reviewProbe(t)
	t.Cleanup(gitx.ForgeKindsChanged)
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Git["git.example"] = secrets.GitEntry{Kind: gitx.ForgeGitLab, BaseURL: "https://git.example/team-a", Token: "fake-pat"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gitx.ForgeKindsChanged()
	page := func(base string) *session.WorkItemRef {
		return &session.WorkItemRef{Provider: "gitlab", Key: "git.example/g/web!12", URL: "https://git.example" + base + "/g/web/-/merge_requests/12"}
	}
	// origin is a local path here, on no connection.
	for _, c := range []map[string]any{
		{"use_existing": true, "branch": "topic"},
		{"branch": "refs/merge-requests/12/head", "new_branch": "mr-12"},
		{"branch": "main", "new_branch": "feature/issue-5", "branch_from_origin": false},
		{"worktree": false},
	} {
		c["kind"], c["dir"], c["work_item"] = "claude", p.repo, page("/team-a")
		for k, v := range map[string]any{"worktree": true, "branch_from_origin": true} {
			if _, set := c[k]; !set {
				c[k] = v
			}
		}
		if rec := p.post(c, ""); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "origin_changed") {
			t.Errorf("%v: %d %s, want origin_changed", c["branch"], rec.Code, rec.Body)
		}
	}
	for _, c := range []struct {
		origin, base string
		want         bool
	}{
		{"https://git.example/team-a/G/web.git", "/team-a", true},
		{"https://git.example/team-a/g/web.git", "/team-b", false},
		{"https://git.example/team-a/g/other.git", "/team-a", false},
		{"https://other.example/g/web.git", "/team-a", false},
	} {
		runIntegrationGit(t, p.repo, "remote", "set-url", "origin", c.origin)
		if got := checkOrigin(p.repo, page(c.base)) == nil; got != c.want {
			t.Errorf("origin %s, item under %s: %v, want %v", c.origin, c.base, got, c.want)
		}
	}
	if checkOrigin(p.repo, nil) != nil || checkOrigin(p.repo, &session.WorkItemRef{Provider: "github", Key: "g/web#12"}) != nil {
		t.Error("an item that names no server was compared")
	}
}

// Changed after the check and before the fetch, the origin gives another repository's commits.
func TestReviewRefusesAnOriginChangedDuringTheFetch(t *testing.T) {
	p, _, _, _ := reviewProbe(t)
	oldForge, oldFetch := originForge, afterOriginFetch
	t.Cleanup(func() { originForge, afterOriginFetch = oldForge, oldFetch })
	item := &session.WorkItemRef{Provider: "gitlab", Key: "git.example/g/web!12", URL: "https://git.example/g/web/-/merge_requests/12"}
	for _, c := range []map[string]any{
		{"use_existing": true, "branch": "topic"},
		{"branch": "refs/merge-requests/12/head", "new_branch": "mr-12"},
	} {
		at := gitx.RepoForge{Kind: "gitlab", Base: "https://git.example", Repo: "g/web"}
		originForge = func(string) *gitx.RepoForge { return &at }
		afterOriginFetch = func() { at.Repo = "g/other" }
		c["kind"], c["dir"], c["worktree"], c["branch_from_origin"], c["work_item"] = "claude", p.repo, true, true, item
		if rec := p.post(c, ""); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "origin_changed") {
			t.Errorf("%v: %d %s, want origin_changed", c["branch"], rec.Code, rec.Body)
		}
	}
	if left, _ := gitx.Run(p.repo, "for-each-ref", "refs/heads/topic", "refs/heads/mr-12", "refs/agent-fleet/"); left != "" {
		t.Errorf("the other repository's commits were kept: %s", left)
	}
	// Unchanged, the same creates go through.
	at := gitx.RepoForge{Kind: "gitlab", Base: "https://git.example", Repo: "g/web"}
	originForge, afterOriginFetch = func(string) *gitx.RepoForge { return &at }, oldFetch
	p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "branch": "refs/merge-requests/12/head", "new_branch": "mr-12",
		"branch_from_origin": true, "work_item": item}, "")
	if branch, _ := probeHead(p, "mr-12"); branch != "mr-12" {
		t.Fatal("a review whose origin did not change was refused")
	}
}

// forgeOriginProbe is a reviewProbe whose origin is the repository of item as long as git says it is
// origin.git, in whichever working copy is asked.
func forgeOriginProbe(t *testing.T) (p *createProbe, item *session.WorkItemRef, originTip string) {
	t.Helper()
	p, originTip, _, _ = reviewProbe(t)
	old := originForge
	t.Cleanup(func() { originForge = old })
	originForge = func(dir string) *gitx.RepoForge {
		at := &gitx.RepoForge{Kind: "gitlab", Base: "https://git.example", Repo: "g/other"}
		if url, _ := gitx.GitOriginURL(dir); filepath.Base(url) == "origin.git" {
			at.Repo = "g/web"
		}
		return at
	}
	return p, &session.WorkItemRef{Provider: "gitlab", Key: "git.example/g/web#5", URL: "https://git.example/g/web/-/issues/5"}, originTip
}

// An origin that becomes another repository with a shared history after the first check moves no
// branch and leaves no worktree.
func TestForgeLaunchMovesNothingWhenTheOriginChanges(t *testing.T) {
	for _, c := range []struct {
		seg   string
		local bool // a topic behind both remotes is here
		body  map[string]any
	}{
		{"topic", true, map[string]any{"use_existing": true, "branch": "topic"}},
		{"topic", false, map[string]any{"use_existing": true, "branch": "topic"}},
		{"fix-5", true, map[string]any{"branch": "topic", "new_branch": "fix-5"}},
	} {
		p, item, _ := forgeOriginProbe(t)
		runIntegrationGit(t, p.repo, "fetch", "--quiet", "origin")
		if c.local {
			runIntegrationGit(t, p.repo, "branch", "topic", "main")
			runIntegrationGit(t, p.repo, "config", "branch.topic.remote", "origin")
			runIntegrationGit(t, p.repo, "config", "branch.topic.merge", "refs/heads/topic")
		}
		plantRivalOnce(t, func() { t.Errorf("%s: a worktree was about to be made", c.seg) })
		before, _ := gitx.Run(p.repo, "rev-parse", "refs/heads/topic")
		real, calls := originForge, 0
		originForge = func(dir string) *gitx.RepoForge {
			at := real(dir)
			if calls++; calls == 1 {
				runIntegrationGit(t, p.repo, "remote", "set-url", "origin", filepath.Join(p.home, "fork.git"))
			}
			return at
		}
		c.body["kind"], c.body["dir"], c.body["worktree"], c.body["work_item"] = "claude", p.repo, true, item
		if rec := p.post(c.body, ""); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "origin_changed") {
			t.Errorf("%s: %d %s, want origin_changed", c.seg, rec.Code, rec.Body)
		}
		if at, _ := gitx.Run(p.repo, "rev-parse", "refs/heads/topic"); at != before {
			t.Errorf("%s: the local topic moved from %s to %s", c.seg, before, at)
		}
		if _, head := probeHead(p, c.seg); head != "" {
			t.Errorf("%s: the refused launch left its worktree at %s", c.seg, head)
		}
	}
}

// With the origin unchanged, an item's launch starts at the newest commit like any other.
func TestForgeLaunchStartsAtTheNewestCommit(t *testing.T) {
	for _, c := range []struct {
		name, seg, upstream string
		body                map[string]any
	}{
		{"existing branch", "topic", "origin", map[string]any{"use_existing": true, "branch": "topic"}},
		{"existing branch of another remote", "topic", "fork", map[string]any{"use_existing": true, "branch": "topic"}},
		{"new branch", "fix-5", "origin", map[string]any{"branch": "topic", "new_branch": "fix-5"}},
	} {
		p, item, want := forgeOriginProbe(t)
		runIntegrationGit(t, p.repo, "branch", "topic", "main")
		runIntegrationGit(t, p.repo, "config", "branch.topic.remote", c.upstream)
		runIntegrationGit(t, p.repo, "config", "branch.topic.merge", "refs/heads/topic")
		if c.upstream == "fork" {
			want, _ = gitx.Run(p.repo, "rev-parse", "fork/topic")
		}
		c.body["kind"], c.body["dir"], c.body["worktree"], c.body["work_item"] = "claude", p.repo, true, item
		p.post(c.body, "")
		if _, head := probeHead(p, c.seg); head != want {
			t.Errorf("%s: starts at %q, want %s", c.name, head, want)
		}
	}
	// A branch only a remote has.
	p, item, _ := forgeOriginProbe(t)
	runIntegrationGit(t, p.repo, "remote", "remove", "fork")
	runIntegrationGit(t, p.repo, "fetch", "--quiet", "origin") // known here, and moved on since
	work := filepath.Join(p.home, "work")
	runIntegrationGit(t, work, "commit", "--quiet", "--allow-empty", "-m", "later")
	runIntegrationGit(t, work, "push", "--quiet", "origin", "HEAD:refs/heads/topic")
	want, _ := gitx.Run(work, "rev-parse", "HEAD")
	p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "use_existing": true, "branch": "topic", "work_item": item}, "")
	if _, head := probeHead(p, "topic"); head != want {
		t.Errorf("a branch only origin has: starts at %q, want %s", head, want)
	}
}

// A conditional include can rewrite the origin for one working copy. The session runs in the new
// worktree, which the condition does not match. (Settings in config.worktree are copied by
// `git worktree add`.)
func TestForgeLaunchChecksTheNewWorktreesOwnOrigin(t *testing.T) {
	p, item, _ := forgeOriginProbe(t)
	origin, fork := filepath.Join(p.home, "origin.git"), filepath.Join(p.home, "fork.git")
	runIntegrationGit(t, p.repo, "remote", "set-url", "origin", fork)
	inc := filepath.Join(p.home, "only-the-parent")
	runIntegrationGit(t, p.repo, "config", "--file", inc, "url."+origin+".insteadOf", fork)
	runIntegrationGit(t, p.repo, "config", "includeIf.gitdir:"+filepath.Join(p.repo, ".git")+".path", inc)
	if checkOrigin(p.repo, item) != nil {
		t.Fatal("the parent's own origin is not the item's: nothing is tested")
	}
	rec := p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "branch": "main", "new_branch": "fix-5", "work_item": item}, "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "origin_changed") {
		t.Fatalf("create = %d %s, want origin_changed", rec.Code, rec.Body)
	}
	if _, head := probeHead(p, "fix-5"); head != "" {
		t.Error("the refused launch left its worktree")
	}
	if !strings.Contains(rec.Body.String(), "fix-5") {
		t.Errorf("the answer does not name the branch that is left: %s", rec.Body)
	}
}

// The branch an existing branch follows can be another one in the new worktree than in the parent:
// it moves to the commit of the one it follows there.
func TestForgeLaunchReadsTheUpstreamInTheNewWorktree(t *testing.T) {
	p, item, _ := forgeOriginProbe(t)
	runIntegrationGit(t, p.repo, "branch", "topic", "main")
	runIntegrationGit(t, p.repo, "config", "branch.topic.remote", "origin")
	runIntegrationGit(t, p.repo, "config", "branch.topic.merge", "refs/heads/older")
	runIntegrationGit(t, p.repo, "push", "--quiet", "origin", "fork/topic:refs/heads/older")
	want, _ := gitx.Run(p.repo, "rev-parse", "fork/topic") // origin's topic holds it and more
	inc := filepath.Join(p.home, "only-the-parent")
	runIntegrationGit(t, p.repo, "config", "--file", inc, "branch.topic.merge", "refs/heads/topic")
	runIntegrationGit(t, p.repo, "config", "includeIf.gitdir:"+filepath.Join(p.repo, ".git")+".path", inc)
	if _, ref := gitx.UpstreamBranch(p.repo, "topic"); ref != "refs/heads/topic" {
		t.Fatalf("the parent follows %s: nothing is tested", ref)
	}
	p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "use_existing": true, "branch": "topic", "work_item": item}, "")
	if _, head := probeHead(p, "topic"); head != want {
		t.Fatalf("starts at %q, want %s, the commit of the branch it follows there", head, want)
	}
}

// The network is asked once more in the new worktree after its origin was checked: by a fetch that
// fails, when the branch follows another one there, and by a pull from another remote. An origin that
// changed meanwhile still refuses the launch.
func TestForgeLaunchChecksTheOriginAfterTheLastFetch(t *testing.T) {
	for _, remote := range []string{"origin", "fork"} {
		t.Run("follows "+remote, func(t *testing.T) {
			p, item, _ := forgeOriginProbe(t)
			runIntegrationGit(t, p.repo, "branch", "topic", "main")
			runIntegrationGit(t, p.repo, "config", "branch.topic.remote", remote)
			runIntegrationGit(t, p.repo, "config", "branch.topic.merge", "refs/heads/topic")
			if remote == "origin" {
				// In the new worktree it follows a branch that the repository origin becomes does not have.
				runIntegrationGit(t, p.repo, "push", "--quiet", "origin", "fork/topic:refs/heads/older")
				inc := filepath.Join(p.home, "only-the-parent")
				runIntegrationGit(t, p.repo, "config", "branch.topic.merge", "refs/heads/older")
				runIntegrationGit(t, p.repo, "config", "--file", inc, "branch.topic.merge", "refs/heads/topic")
				runIntegrationGit(t, p.repo, "config", "includeIf.gitdir:"+filepath.Join(p.repo, ".git")+".path", inc)
			}
			real, changed := originForge, false
			originForge = func(dir string) *gitx.RepoForge {
				at := real(dir)
				if !changed && !sameDir(dir, p.repo) {
					changed = true
					runIntegrationGit(t, p.repo, "remote", "set-url", "origin", filepath.Join(p.home, "fork.git"))
				}
				return at
			}
			rec := p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "use_existing": true, "branch": "topic", "work_item": item}, "")
			if !changed || rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "origin_changed") {
				t.Fatalf("create = %d %s, want origin_changed", rec.Code, rec.Body)
			}
			if _, head := probeHead(p, "topic"); head != "" {
				t.Errorf("the refused launch left its worktree at %s", head)
			}
		})
	}
}

// tea reads origin's URL as it is written. With a rewrite to another repository of the same server
// it would show that one's item of the same number.
func TestGiteaLaunchRefusesAnOriginOnlyGitRewrites(t *testing.T) {
	p, _, _, _ := reviewProbe(t)
	t.Cleanup(gitx.ForgeKindsChanged)
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Git["git.example"] = secrets.GitEntry{Kind: gitx.ForgeGitea, BaseURL: "https://git.example", Token: "fake-pat"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gitx.ForgeKindsChanged()
	item := &session.WorkItemRef{Provider: "gitea", Key: "git.example/o/current#5", URL: "https://git.example/o/current/issues/5"}
	for _, u := range []string{"https://git.example/o/current.git", "git@git.example:o/current.git"} {
		runIntegrationGit(t, p.repo, "remote", "set-url", "origin", u)
		if err := checkOrigin(p.repo, item); err != nil {
			t.Errorf("origin %s: %v", u, err)
		}
	}
	runIntegrationGit(t, p.repo, "remote", "set-url", "origin", "https://git.example/o/old.git")
	runIntegrationGit(t, p.repo, "config", "url.https://git.example/o/current.git.insteadOf", "https://git.example/o/old.git")
	for _, worktree := range []bool{true, false} {
		rec := p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": worktree, "branch": "main", "new_branch": "fix-5", "work_item": item}, "")
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "origin_rewritten") {
			t.Errorf("worktree %v: %d %s, want origin_rewritten", worktree, rec.Code, rec.Body)
		}
	}
}

func TestReviewRefusesASourceBranchOriginDoesNotHave(t *testing.T) {
	p, _, _, _ := reviewProbe(t)
	runIntegrationGit(t, p.repo, "update-ref", "refs/remotes/fork/only-fork", "refs/remotes/fork/topic")
	rec := p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "use_existing": true,
		"branch": "only-fork", "branch_from_origin": true}, "")
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "worktree_failed") {
		t.Fatalf("create = %d %s, want worktree_failed", rec.Code, rec.Body)
	}
	if _, head := probeHead(p, "only-fork"); head != "" {
		t.Fatalf("the fork's branch of that name was checked out at %s", head)
	}
}

// A fork's merge / pull request is no branch of origin: a new branch starts at the head ref.
func TestReviewStartsANewBranchAtTheRequestsHead(t *testing.T) {
	for ref, name := range map[string]string{"refs/merge-requests/12/head": "mr-12", "refs/pull/7/head": "pr-7"} {
		p, _, _, headTip := reviewProbe(t)
		p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "branch": ref, "new_branch": name, "branch_from_origin": true}, "")
		if branch, head := probeHead(p, name); branch != name || head != headTip {
			t.Errorf("%s: worktree is %q at %s, want %s at %s", ref, branch, head, name, headTip)
		}
		if left, _ := gitx.Run(p.repo, "for-each-ref", "refs/agent-fleet/"); left != "" {
			t.Errorf("%s: the fetch left %s", ref, left)
		}
	}
	p, _, _, _ := reviewProbe(t)
	rec := p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "branch": "refs/pull/99/head", "new_branch": "pr-99", "branch_from_origin": true}, "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "review_head_gone") || !strings.Contains(rec.Body.String(), "refs/pull/99/head") {
		t.Fatalf("a head origin does not have: %d %s", rec.Code, rec.Body)
	}
}

func TestReviewHeadRefShapes(t *testing.T) {
	for ref, want := range map[string]bool{
		"refs/pull/7/head": true, "refs/merge-requests/12/head": true,
		"refs/pull/7/merge": false, "refs/pull/0/head": false, "refs/heads/main": false, "main": false,
		"refs/pull/7/head:refs/heads/main": false, "x/refs/pull/7/head": false, "": false,
	} {
		if got := gitx.IsReviewHeadRef(ref); got != want {
			t.Errorf("IsReviewHeadRef(%q) = %v, want %v", ref, got, want)
		}
	}
}

func TestCreateFingerprintCountsTheOriginBranch(t *testing.T) {
	a := CreateReq{ReportTo: "c", Dir: "/r", Branch: "topic", UseExisting: true}
	b := a
	b.BranchFromOrigin = true
	if createIdempotencyKey(&a) == createIdempotencyKey(&b) {
		t.Fatal("a review of origin's branch has the fingerprint of any branch of that name")
	}
}
