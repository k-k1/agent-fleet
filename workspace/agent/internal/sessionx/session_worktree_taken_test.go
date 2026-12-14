package sessionx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// plantRivalOnce runs rival the first time a create is about to add a worktree.
func plantRivalOnce(t *testing.T, rival func()) {
	t.Helper()
	old := beforeWorktreeAdd
	t.Cleanup(func() { beforeWorktreeAdd = old })
	done := false
	beforeWorktreeAdd = func() {
		if !done {
			done = true
			rival()
		}
	}
}

// rivalWorktree is another request's worktree at app@<seg>, holding a file it has not committed.
func rivalWorktree(p *createProbe, seg string, add ...string) string {
	dir := filepath.Join(p.home, "repos", "app@"+seg)
	runIntegrationGit(p.t, p.repo, append([]string{"worktree", "add"}, append(add, dir)...)...)
	if err := os.WriteFile(filepath.Join(dir, "uncommitted"), []byte("x"), 0o644); err != nil {
		p.t.Fatal(err)
	}
	return dir
}

// A worktree that appears between the branch checks and the add is another request's: the create
// is refused, with the answer the checks would have given.
func TestCreateRefusesAWorktreeARivalMadeFirst(t *testing.T) {
	for _, tc := range []struct {
		name  string
		body  map[string]any
		rival func(p *createProbe)
		code  string
	}{
		{"new branch", map[string]any{"new_branch": "wt-new"},
			func(p *createProbe) {
				dir := filepath.Join(p.home, "repos", "app@wt-new")
				runIntegrationGit(p.t, p.repo, "worktree", "add", "-b", "wt-new", dir)
			}, "branch_exists"},
		{"existing branch", map[string]any{"use_existing": true, "branch": "feature"},
			func(p *createProbe) {
				dir := filepath.Join(p.home, "repos", "app@feature")
				runIntegrationGit(p.t, p.repo, "worktree", "add", dir, "feature")
			}, "sessionx-stub:ErrCodeBranchInUse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newCreateProbe(t)
			ran := false
			plantRivalOnce(t, func() { tc.rival(p); ran = true })
			body := map[string]any{"kind": "claude", "dir": p.repo, "worktree": true}
			for k, v := range tc.body {
				body[k] = v
			}
			rec := p.post(body, "")
			if !ran {
				t.Fatal("the rival never ran")
			}
			if rec.Code != 409 || !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("create = %d %s, want 409 %s", rec.Code, rec.Body, tc.code)
			}
		})
	}
}

// A queue delivery is never failed for a name: it takes a throwaway branch instead.
func TestQueueCreateLeavesARivalsWorktreeAlone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(p *createProbe)
		rival func(p *createProbe) string
	}{
		{"new branch", nil, func(p *createProbe) string {
			return rivalWorktree(p, "item-issue-12", "-b", "item/issue-12")
		}},
		{"existing branch", func(p *createProbe) { runIntegrationGit(p.t, p.repo, "branch", "item/issue-12") },
			func(p *createProbe) string {
				dir := filepath.Join(p.home, "repos", "app@item-issue-12")
				runIntegrationGit(p.t, p.repo, "worktree", "add", dir, "item/issue-12")
				return dir
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newCreateProbe(t)
			if tc.setup != nil {
				tc.setup(p)
			}
			stubQueueBranch(t, "item/issue-12", "main")
			var rival string
			plantRivalOnce(t, func() { rival = tc.rival(p) })
			rec, _ := queueCreate(t, p, queueWorktreeBody(p, true))
			if rec.Code >= 300 {
				t.Fatalf("create = %d %s", rec.Code, rec.Body)
			}
			if rival == "" {
				t.Fatal("the rival never ran")
			}
			dir := p.createdMeta().Dir
			if sameDir(dir, rival) {
				t.Fatalf("the session runs in the rival's worktree %s", dir)
			}
			if got := branchOf(t, dir); !strings.HasPrefix(got, "temp/") {
				t.Errorf("the session's branch is %q, want temp/<slug>", got)
			}
		})
	}
}

// The parent launched from its own branch is the one copy a create may reuse.
func TestCreateStillReusesTheParentOnItsOwnBranch(t *testing.T) {
	p := newCreateProbe(t)
	wt := filepath.Join(p.home, "repos", "app@feature")
	runIntegrationGit(t, p.repo, "worktree", "add", wt, "feature")
	c := &createRun{}
	dir, err := c.ensureWorktree(wt, "feature", "", "")
	if err != nil || !sameDir(dir, wt) || c.createdWorktree != "" {
		t.Fatalf("ensureWorktree = %q, %v (created %q), want the parent reused", dir, err, c.createdWorktree)
	}
}
