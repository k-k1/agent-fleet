package watch

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
)

// Two forges are connected: GitLab at git.example (served under /forge), Gitea at tea.example:3443.
func fakeOrigin(raw string) (kind, host, repo string) {
	switch {
	case strings.HasPrefix(raw, "https://git.example/forge/"):
		return "gitlab", "git.example", strings.TrimPrefix(raw, "https://git.example/forge/")
	case strings.HasPrefix(raw, "https://tea.example:3443/"):
		return "gitea", "tea.example:3443", strings.TrimPrefix(raw, "https://tea.example:3443/")
	}
	return "", "", ""
}

func fakeKindAt(host string) string {
	switch host {
	case "git.example":
		return "gitlab"
	case "tea.example:3443":
		return "gitea"
	}
	return ""
}

type forgeCall struct {
	host, repo string
	n          int
}

func forgeSource(kind string, pr **branchpr.PR, calls *[]forgeCall) *Forge {
	return NewForge(kind, func(_ context.Context, host, repo string, n int) (*branchpr.PR, error) {
		if calls != nil {
			*calls = append(*calls, forgeCall{host, repo, n})
		}
		if fakeKindAt(host) != kind {
			return nil, ErrForgeNotConnected
		}
		if n != 7 {
			return nil, nil
		}
		return *pr, nil
	}, fakeOrigin)
}

func forgeOpen() *branchpr.PR {
	return &branchpr.PR{Number: 7, State: "open", URL: "https://git.example/forge/grp/sub/proj/-/merge_requests/7", Head: "c0ffee7",
		Checks: "success", ChecksDigest: "d1", Mergeable: "MERGEABLE"}
}

func TestForgeResolveRefs(t *testing.T) {
	pr := forgeOpen()
	gl, gt := forgeSource("gitlab", &pr, nil), forgeSource("gitea", &pr, nil)
	cases := []struct {
		src         *Forge
		ref, defRep string
		want        SubjectID
	}{
		{gl, "https://git.example/forge/Grp/sub/proj/-/merge_requests/7", "", "gitlab:git.example/grp/sub/proj#7"},
		{gl, "https://git.example/forge/grp/sub/proj/-/merge_requests/7/diffs#note_1", "", "gitlab:git.example/grp/sub/proj#7"},
		{gl, "!7", "git.example/grp/proj", "gitlab:git.example/grp/proj#7"},
		{gl, "7", "git.example/grp/proj", "gitlab:git.example/grp/proj#7"},
		{gl, "git.example/grp/sub/proj!7", "", "gitlab:git.example/grp/sub/proj#7"},
		{gt, "https://tea.example:3443/own/demo/pulls/7", "", "gitea:tea.example:3443/own/demo#7"},
		{gt, "#7", "tea.example:3443/own/demo", "gitea:tea.example:3443/own/demo#7"},
		{gt, "tea.example:3443/own/demo#7", "", "gitea:tea.example:3443/own/demo#7"},
		// A repository named "pulls": the last /pulls/N is the PR's.
		{gt, "https://tea.example:3443/own/pulls/pulls/7", "", "gitea:tea.example:3443/own/pulls#7"},
	}
	for _, c := range cases {
		got, err := c.src.Resolve(context.Background(), c.ref, c.defRep)
		if err != nil || got.Subject != c.want {
			t.Errorf("%s %q: %v %q, want %q", c.src.Kind(), c.ref, err, got.Subject, c.want)
			continue
		}
		if !TokenOK(string(got.Subject)) {
			t.Errorf("%s cannot go into a notice header", got.Subject)
		}
		// The subject is read back as what it names.
		if h, r, n, ok := c.src.parseSubject(got.Subject); !ok || h+"/"+r != strings.TrimSuffix(strings.TrimSuffix(strings.SplitN(string(got.Subject), ":", 2)[1], "!7"), "#7") || n != 7 {
			t.Errorf("%s: parsed back as %q %q %d %v", got.Subject, h, r, n, ok)
		}
	}
}

func TestForgeResolveRefusals(t *testing.T) {
	pr := forgeOpen()
	gl, gt := forgeSource("gitlab", &pr, nil), forgeSource("gitea", &pr, nil)
	cases := []struct {
		src         *Forge
		ref, defRep string
		why         string
	}{
		// GitLab's #N is an issue.
		{gl, "#7", "git.example/grp/proj", "written !N"},
		{gt, "!7", "tea.example:3443/own/demo", "written #N"},
		// No forge origin in the working copy.
		{gl, "!7", "", "needs a working copy"},
		// A page outside the connection's sub-path, and another forge's page.
		{gl, "https://git.example/grp/proj/-/merge_requests/7", "", "not under the base URL"},
		{gl, "https://tea.example:3443/own/demo/pulls/7", "", "not a GitLab merge request page"},
		{gt, "https://git.example/forge/grp/proj/-/merge_requests/7", "", "not a Gitea / Forgejo pull request page"},
		// A host connected as the other kind, or not at all.
		{gt, "git.example/grp/proj#7", "", "no Gitea / Forgejo is connected"},
		{gl, "nowhere.example/grp/proj!7", "", "no GitLab is connected"},
		// Gitea has no groups; dot segments never reach an API path.
		{gt, "tea.example:3443/a/b/c#7", "", "repository path"},
		{gl, "git.example/grp/../proj!7", "", "repository path"},
		// The number names nothing the connection can read.
		{gl, "!8", "git.example/grp/proj", "not a merge request your GitLab connection can read"},
	}
	for _, c := range cases {
		_, err := c.src.Resolve(context.Background(), c.ref, c.defRep)
		var ref *ErrRefused
		if !errors.As(err, &ref) || !strings.Contains(ref.Reason, c.why) {
			t.Errorf("%s %q: %v, want a refusal saying %q", c.src.Kind(), c.ref, err, c.why)
		}
	}
}

func TestForgePollReadsItsSubject(t *testing.T) {
	pr := forgeOpen()
	var calls []forgeCall
	gl := forgeSource("gitlab", &pr, &calls)
	evs, cur, hint, err := gl.Poll(context.Background(), "gitlab:git.example/grp/sub/proj#7", nil, nil)
	if err != nil || types(evs) != "pr.checks.completed,pr.mergeable,pr.ready" || hint.After != bbOpenAfter {
		t.Fatalf("green MR: %v %s %+v", err, types(evs), hint)
	}
	if len(calls) != 1 || calls[0] != (forgeCall{"git.example", "grp/sub/proj", 7}) {
		t.Fatalf("read %+v", calls)
	}
	if evs[0].Source != "gitlab" || !strings.Contains(evs[0].Summary, "MR grp/sub/proj!7") {
		t.Fatalf("event %+v", evs[0])
	}
	pr.State = "closed"
	evs, _, hint, _ = gl.Poll(context.Background(), "gitlab:git.example/grp/sub/proj#7", cur, nil)
	if types(evs) != "pr.closed" || !hint.Settled || !strings.Contains(evs[0].Summary, "closed without being merged") {
		t.Fatalf("closed: %s %+v", types(evs), evs)
	}

	// Gone only on a definite "no such PR"; another kind's subject is not this source's.
	if _, _, _, err := gl.Poll(context.Background(), "gitlab:git.example/grp/proj#8", nil, nil); !errors.As(err, new(*ErrGone)) {
		t.Fatalf("missing MR: %v", err)
	}
	for _, bad := range []SubjectID{"gitea:tea.example:3443/own/demo#7", "gitlab:git.example/grp/proj!7"} {
		if _, _, _, err := gl.Poll(context.Background(), bad, nil, nil); err == nil {
			t.Fatalf("%s was read by the gitlab source", bad)
		}
	}
	// A disconnected forge is a refusal, which the engine retries; it never ends the watch.
	gt := forgeSource("gitea", &pr, nil)
	_, _, _, err = gt.Poll(context.Background(), "gitea:gone.example/own/demo#7", nil, nil)
	if !errors.As(err, new(*ErrRefused)) || errors.As(err, new(*ErrGone)) {
		t.Fatalf("disconnected: %v", err)
	}
}

func TestForgePRURLKind(t *testing.T) {
	for ref, want := range map[string]string{
		"https://git.example/forge/grp/proj/-/merge_requests/3": "gitlab",
		"https://tea.example:3443/own/demo/pulls/3":             "gitea",
		"https://github.com/o/r/pull/3":                         "",
		"https://git.example/grp/proj/-/merge_requests/3":       "", // outside the sub-path
		"https://tea.example:3443/own/demo/issues/3":            "",
		"own/demo#3": "",
	} {
		if got := ForgePRURLKind(ref, fakeOrigin); got != want {
			t.Errorf("%q: %q, want %q", ref, got, want)
		}
	}
}

func TestForgeWatchesAreCappedPerKind(t *testing.T) {
	var src Source = &Forge{ForgeKind: "gitlab"}
	l, ok := src.(interface{ MaxSubscriptions() int })
	if !ok || l.MaxSubscriptions() != forgeMaxSubscriptions {
		t.Fatal("the forge source does not bound its watches")
	}
	for _, typ := range (&Forge{ForgeKind: "gitea"}).Types() {
		if typ == "pr.review.threads_unresolved" {
			t.Fatal("threads_unresolved is offered without a read that counts threads")
		}
	}
}
