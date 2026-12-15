package watch

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/forgehost"
)

// The connected forges: GitLab at git.example (served under /forge), Gitea at tea.example:3443
// and at an IPv6 address. A test may change an entry; broken.example's store read fails.
type fakeSites map[string][2]string

func (s fakeSites) site(host string) (string, string, error) {
	if host == "broken.example" {
		return "", "", errors.New("store locked")
	}
	key, _ := forgehost.Find(s, host, func([2]string) bool { return true }) // as gitx.ForgeIdentity does
	e := s[key]
	return e[0], e[1], nil
}

func newSites() fakeSites {
	return fakeSites{
		"git.example":        {"gitlab", "https://git.example/forge"},
		"tea.example:3443":   {"gitea", "https://tea.example:3443"},
		"[2001:db8::1]:8443": {"gitea", "https://[2001:db8::1]:8443"},
		"moved-tea.example":  {"gitea", "https://moved-tea.example/old"},
		"old.example:08443":  {"gitea", "https://old.example:08443/Sub"},
		"case.example":       {"gitea", "https://case.example/Team"},
		"tea_x.example":      {"gitea", "https://tea_x.example"},
		"_ab_":               {"gitea", "https://_ab_"},
	}
}

type forgeCall struct {
	host, baseID, repo string
	n                  int
}

// forgeSource reads PR 7 of any repository, checking the kind and base as sessionx does.
func forgeSource(kind string, sites fakeSites, pr **branchpr.PR, calls *[]forgeCall) *Forge {
	return NewForge(kind, sites.site, func(_ context.Context, host, baseID, repo string, n int) (*branchpr.PR, error) {
		if calls != nil {
			*calls = append(*calls, forgeCall{host, baseID, repo, n})
		}
		k, base, err := sites.site(host)
		switch {
		case err != nil:
			return nil, err
		case k != kind:
			return nil, ErrForgeNotConnected
		case !SameForgeBase(host, base, baseID):
			return nil, ErrForgeMoved
		}
		if n != 7 {
			return nil, nil
		}
		return *pr, nil
	})
}

func forgeOpen() *branchpr.PR {
	return &branchpr.PR{Number: 7, State: "open", URL: "https://git.example/forge/grp/sub/proj/-/merge_requests/7", Head: "c0ffee7",
		Checks: "success", ChecksDigest: "d1", Mergeable: "MERGEABLE"}
}

func TestForgeResolveRefs(t *testing.T) {
	pr := forgeOpen()
	sites := newSites()
	gl, gt := forgeSource("gitlab", sites, &pr, nil), forgeSource("gitea", sites, &pr, nil)
	glID, gtID := ForgeBaseID("https://git.example/forge"), ForgeBaseID("https://tea.example:3443")
	oldID, v6ID := ForgeBaseID("https://old.example:8443/Sub"), ForgeBaseID("https://[2001:db8::1]:8443")
	cases := []struct {
		src         *Forge
		ref, defRep string
		want        string
	}{
		{gl, "https://git.example/forge/Grp/sub/proj/-/merge_requests/7", "", "gitlab:git.example/grp/sub/proj#7:" + glID},
		{gl, "https://git.example/forge/grp/sub/proj/-/merge_requests/7/diffs#note_1", "", "gitlab:git.example/grp/sub/proj#7:" + glID},
		{gl, "https://git.example:443/forge/grp/sub/proj/-/merge_requests/7?tab=/-/merge_requests/8", "", "gitlab:git.example/grp/sub/proj#7:" + glID},
		{gl, "!7", "git.example/grp/proj", "gitlab:git.example/grp/proj#7:" + glID},
		{gl, "7", "git.example/grp/proj", "gitlab:git.example/grp/proj#7:" + glID},
		{gl, "git.example/grp/sub/proj!7", "", "gitlab:git.example/grp/sub/proj#7:" + glID},
		{gt, "https://tea.example:3443/own/demo/pulls/7", "", "gitea:tea.example:3443/own/demo#7:" + gtID},
		{gt, "https://tea.example:3443/own/demo/pulls/7/", "", "gitea:tea.example:3443/own/demo#7:" + gtID},
		// A query or fragment never names the PR: the path's own number counts.
		{gt, "https://tea.example:3443/own/demo/pulls/7?tab=/pulls/8#/pulls/9", "", "gitea:tea.example:3443/own/demo#7:" + gtID},
		{gt, "#7", "tea.example:3443/own/demo", "gitea:tea.example:3443/own/demo#7:" + gtID},
		{gt, "tea.example:3443/own/demo#7", "", "gitea:tea.example:3443/own/demo#7:" + gtID},
		// A repository named "pulls".
		{gt, "https://tea.example:3443/own/pulls/pulls/7", "", "gitea:tea.example:3443/own/pulls#7:" + gtID},
		// One server, however the host is written or stored, is one subject.
		{gt, "https://tea.example:003443/own/demo/pulls/7", "", "gitea:tea.example:3443/own/demo#7:" + gtID},
		{gt, "tea.example:00003443/own/demo#7", "", "gitea:tea.example:3443/own/demo#7:" + gtID},
		{gt, "https://old.example:8443/Sub/own/demo/pulls/7", "", "gitea:old.example:8443/own/demo#7:" + oldID},
		{gt, "old.example:08443/own/demo#7", "", "gitea:old.example:8443/own/demo#7:" + oldID},
		{gt, "#7", ForgeDefaultRepo("old.example:08443", "own/demo", "https://old.example:08443/Sub"), "gitea:old.example:8443/own/demo#7:" + oldID},
		// A notice header has no brackets.
		{gt, "https://[2001:DB8:0::1]:8443/own/demo/pulls/7", "", "gitea:_2001:db8::1_:8443/own/demo#7:" + v6ID},
		{gt, "[2001:db8::1]:08443/own/demo#7", "", "gitea:_2001:db8::1_:8443/own/demo#7:" + v6ID},
	}
	for _, c := range cases {
		got, err := c.src.Resolve(context.Background(), c.ref, c.defRep)
		if err != nil || string(got.Subject) != c.want {
			t.Errorf("%s %q: %v %q, want %q", c.src.Kind(), c.ref, err, got.Subject, c.want)
			continue
		}
		if !TokenOK(string(got.Subject)) {
			t.Errorf("%s cannot go into a notice header", got.Subject)
		}
		// The subject is read back as what it names.
		r, ok := c.src.parseSubject(got.Subject)
		if !ok || c.src.subject(r) != got.Subject || r.n != 7 {
			t.Errorf("%s: parsed back as %+v %v", got.Subject, r, ok)
		}
	}
}

func TestForgeResolveRefusals(t *testing.T) {
	pr := forgeOpen()
	sites := newSites()
	var calls []forgeCall
	gl, gt := forgeSource("gitlab", sites, &pr, &calls), forgeSource("gitea", sites, &pr, &calls)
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
		// A page outside the connection's sub-path, another forge's page, a project page with
		// the marker only in its query or fragment, and pages of something else.
		{gl, "https://git.example/grp/proj/-/merge_requests/7", "", "not a GitLab merge request page"},
		{gl, "https://tea.example:3443/own/demo/pulls/7", "", "not a GitLab merge request page"},
		{gt, "https://git.example/forge/grp/proj/-/merge_requests/7", "", "not a Gitea / Forgejo pull request page"},
		{gt, "https://tea.example:3443/own/demo?tab=/pulls/7", "", "not a Gitea / Forgejo pull request page"},
		{gl, "https://git.example/forge/grp/proj#/-/merge_requests/7", "", "not a GitLab merge request page"},
		{gl, "https://git.example/forge/grp/proj/-/issues/7", "", "not a GitLab merge request page"},
		{gl, "https://u:p@git.example/forge/grp/proj/-/merge_requests/7", "", "not a GitLab merge request page"},
		{gl, "https://git.example/forge/grp/%2e%2e/proj/-/merge_requests/7", "", "not a GitLab merge request page"},
		{gl, "http://git.example/forge/grp/proj/-/merge_requests/7", "", "not a GitLab merge request page"},
		// A dot segment anywhere, after the number too, is another page in a browser.
		{gt, "https://tea.example:3443/own/demo/pulls/7/../8", "", "not a Gitea / Forgejo pull request page"},
		{gt, "https://tea.example:3443/own/demo/pulls/7/%2e%2e/8", "", "not a Gitea / Forgejo pull request page"},
		{gl, "https://git.example/forge/grp/proj/-/merge_requests/7/./diffs", "", "not a GitLab merge request page"},
		// A backslash is a separator to a browser; an empty segment is not a path read here.
		{gt, "https://tea.example:3443/own/demo/pulls/7/sub\\..\\..\\8", "", "not a Gitea / Forgejo pull request page"},
		{gt, "https://tea.example:3443/own/demo/pulls/7/sub%5C..%5C..%5C8", "", "not a Gitea / Forgejo pull request page"},
		{gt, "https://tea.example:3443//own/demo/pulls/7", "", "not a Gitea / Forgejo pull request page"},
		{gt, "https://tea.example:3443/own//demo/pulls/7", "", "not a Gitea / Forgejo pull request page"},
		// A host Poll could not read back is refused before any read.
		{gt, "https://tea_x.example/own/demo/pulls/7", "", "cannot be named in a watch notice"},
		{gt, "https://_ab_/own/demo/pulls/7", "", "cannot be named in a watch notice"},
		// An IPv6 zone, or brackets around no address, is no server's name.
		{gt, "[fe80::1%25eth0]:8443/own/demo#7", "", "give a Gitea / Forgejo pull request as its URL"},
		{gt, "[::::]/own/demo#7", "", "no Gitea / Forgejo is connected"},
		// A host connected as the other kind, or not at all.
		{gt, "git.example/grp/proj#7", "", "no Gitea / Forgejo is connected"},
		{gl, "nowhere.example/grp/proj!7", "", "no GitLab is connected"},
		// Gitea has no groups; dot segments never reach an API path.
		{gt, "tea.example:3443/a/b/c#7", "", "repository path"},
		{gl, "git.example/grp/../proj!7", "", "repository path"},
		// A host or path that cannot go into a notice header is refused before any read.
		{gl, "git.example/" + strings.Repeat("g/", 20) + strings.Repeat("x", 150) + "!7", "", "cannot be named in a watch notice"},
		// The number names nothing the connection can read.
		{gl, "!8", "git.example/grp/proj", "not a merge request your GitLab connection can read"},
	}
	for _, c := range cases {
		calls = nil
		_, err := c.src.Resolve(context.Background(), c.ref, c.defRep)
		var ref *ErrRefused
		if !errors.As(err, &ref) || !strings.Contains(ref.Reason, c.why) {
			t.Errorf("%s %q: %v, want a refusal saying %q", c.src.Kind(), c.ref, err, c.why)
		}
		if strings.Contains(c.why, "watch notice") && len(calls) != 0 {
			t.Errorf("%q was read before it was refused", c.ref)
		}
	}
	// A store that cannot be read is no refusal: nothing about the connection is known.
	for _, ref := range []string{"broken.example/own/demo#7", "https://broken.example/own/demo/pulls/7"} {
		_, err := gt.Resolve(context.Background(), ref, "")
		if err == nil || errors.As(err, new(*ErrRefused)) {
			t.Fatalf("store error on %q: %v, want a plain error", ref, err)
		}
	}
}

func TestForgePollReadsItsSubject(t *testing.T) {
	pr := forgeOpen()
	sites := newSites()
	var calls []forgeCall
	gl := forgeSource("gitlab", sites, &pr, &calls)
	glID := ForgeBaseID("https://git.example/forge")
	sub := SubjectID("gitlab:git.example/grp/sub/proj#7:" + glID)
	evs, cur, hint, err := gl.Poll(context.Background(), sub, nil, nil)
	if err != nil || types(evs) != "pr.checks.completed,pr.mergeable,pr.ready" || hint.After != bbOpenAfter {
		t.Fatalf("green MR: %v %s %+v", err, types(evs), hint)
	}
	if len(calls) != 1 || calls[0] != (forgeCall{"git.example", glID, "grp/sub/proj", 7}) {
		t.Fatalf("read %+v", calls)
	}
	if evs[0].Source != "gitlab" || !strings.Contains(evs[0].Summary, "MR grp/sub/proj!7") {
		t.Fatalf("event %+v", evs[0])
	}
	pr.State = "closed"
	evs, _, hint, _ = gl.Poll(context.Background(), sub, cur, nil)
	if types(evs) != "pr.closed" || !hint.Settled || !strings.Contains(evs[0].Summary, "closed without being merged") {
		t.Fatalf("closed: %s %+v", types(evs), evs)
	}

	// Gone only on a definite "no such PR"; another kind's or a malformed subject is not this
	// source's.
	if _, _, _, err := gl.Poll(context.Background(), SubjectID("gitlab:git.example/grp/proj#8:"+glID), nil, nil); !errors.As(err, new(*ErrGone)) {
		t.Fatalf("missing MR: %v", err)
	}
	for _, bad := range []SubjectID{
		SubjectID("gitea:tea.example:3443/own/demo#7:" + ForgeBaseID("https://tea.example:3443")),
		"gitlab:git.example/grp/proj!7:" + SubjectID(glID), "gitlab:git.example/grp/proj#7",
	} {
		if _, _, _, err := gl.Poll(context.Background(), bad, nil, nil); err == nil {
			t.Fatalf("%s was read by the gitlab source", bad)
		}
	}
	// A disconnected forge is a refusal, which the engine retries; it never ends the watch.
	gt := forgeSource("gitea", sites, &pr, nil)
	_, _, _, err = gt.Poll(context.Background(), SubjectID("gitea:gone.example/own/demo#7:"+ForgeBaseID("https://gone.example")), nil, nil)
	if !errors.As(err, new(*ErrRefused)) || errors.As(err, new(*ErrGone)) {
		t.Fatalf("disconnected: %v", err)
	}
}

// A watch made before hosts were spelled one way names its host, and hashes its base, as they were
// typed. It is read as long as the same server is connected, saved again under the one spelling or not.
func TestForgePollReadsASubjectWithTheHostAsTyped(t *testing.T) {
	pr := forgeOpen()
	sites := newSites()
	gt := forgeSource("gitea", sites, &pr, nil)
	sub := SubjectID("gitea:old.example:08443/own/demo#7:" + forgeBaseHash("https://old.example:08443/Sub"))
	read := func() error {
		_, _, _, err := gt.Poll(context.Background(), sub, nil, nil)
		return err
	}
	if err := read(); err != nil {
		t.Fatalf("stored as typed: %v", err)
	}
	delete(sites, "old.example:08443")
	sites["old.example:8443"] = [2]string{"gitea", "https://old.example:8443/Sub"}
	if err := read(); err != nil {
		t.Fatalf("saved again: %v", err)
	}
	sites["old.example:8443"] = [2]string{"gitea", "https://old.example:8443/other"}
	if err := read(); err == nil || !strings.Contains(err.Error(), "another server URL") {
		t.Fatalf("another base: %v", err)
	}
	if SameForgeBase("other.example:08443", "https://old.example:8443/Sub", forgeBaseHash("https://other.example:08443/Sub")) {
		t.Fatal("another host's base is taken for this one")
	}
}

// A connection saved again under another base URL at the same host is another server's paths:
// the watch is not read there, and is again once the base is back.
func TestForgeWatchFollowsItsBaseURL(t *testing.T) {
	pr := forgeOpen()
	sites := newSites()
	gt := forgeSource("gitea", sites, &pr, nil)
	got, err := gt.Resolve(context.Background(), "https://moved-tea.example/old/own/demo/pulls/7", "")
	if err != nil {
		t.Fatal(err)
	}
	sites["moved-tea.example"] = [2]string{"gitea", "https://moved-tea.example/new"}
	_, _, _, err = gt.Poll(context.Background(), got.Subject, nil, nil)
	var ref *ErrRefused
	if !errors.As(err, &ref) || !strings.Contains(ref.Reason, "another server URL") {
		t.Fatalf("moved: %v", err)
	}
	// The same path under the new base is another subject.
	got2, err := gt.Resolve(context.Background(), "https://moved-tea.example/new/own/demo/pulls/7", "")
	if err != nil || got2.Subject == got.Subject {
		t.Fatalf("new base: %v %q, want a subject of its own", err, got2.Subject)
	}
	sites["moved-tea.example"] = [2]string{"gitea", "https://moved-tea.example/old/"}
	if _, _, _, err := gt.Poll(context.Background(), got.Subject, nil, nil); err != nil {
		t.Fatalf("base back: %v", err)
	}
}

// Reviews that could not be read say nothing: no watch is told of a request not seen this time,
// and the request seen before is not a new one when it is read again.
func TestForgeUnreadReviewsKeepTheChangeRequest(t *testing.T) {
	pr := forgeOpen()
	pr.ChangesRequested = true
	gt := forgeSource("gitea", newSites(), &pr, nil)
	sub := SubjectID("gitea:tea.example:3443/own/demo#7:" + ForgeBaseID("https://tea.example:3443"))
	crVersion := func(evs []Event) string {
		for _, e := range evs {
			if e.Type == "pr.review.changes_requested" {
				return e.Version
			}
		}
		return ""
	}
	evs, cur, _, _ := gt.Poll(context.Background(), sub, nil, nil)
	first := crVersion(evs)
	pr.ChangesRequested, pr.ReviewUnread = false, true
	evs, cur, _, _ = gt.Poll(context.Background(), sub, cur, nil)
	if first == "" || crVersion(evs) != "" {
		t.Fatalf("unread reviews: %q (first %q), want no change request told", crVersion(evs), first)
	}
	pr.ChangesRequested, pr.ReviewUnread = true, false
	evs, _, _, _ = gt.Poll(context.Background(), sub, cur, nil)
	if crVersion(evs) != first {
		t.Fatalf("after the unread read: %q, want %q (no new episode)", crVersion(evs), first)
	}
}

// The base URL's path keeps its case: /Team and /team are two servers.
func TestForgeBaseIDKeepsThePathCase(t *testing.T) {
	if ForgeBaseID("https://case.example/Team") == ForgeBaseID("https://case.example/team") {
		t.Fatal("/Team and /team share a base id")
	}
	if ForgeBaseID("HTTPS://Case.Example/Team/") != ForgeBaseID("https://case.example/Team") {
		t.Fatal("scheme, host case or a trailing slash changed the base id")
	}
	pr := forgeOpen()
	sites := newSites()
	gt := forgeSource("gitea", sites, &pr, nil)
	got, err := gt.Resolve(context.Background(), "https://case.example/Team/own/demo/pulls/7", "")
	if err != nil {
		t.Fatal(err)
	}
	sites["case.example"] = [2]string{"gitea", "https://case.example/team"}
	if _, _, _, err := gt.Poll(context.Background(), got.Subject, nil, nil); !errors.As(err, new(*ErrRefused)) {
		t.Fatalf("/Team watch read under /team: %v", err)
	}
}

// A bare number's repository path is relative to the base the origin was matched under: if the
// connection moved before the watch is made, the path is not taken under the new base.
func TestForgeBareRefKeepsItsOriginBase(t *testing.T) {
	pr := forgeOpen()
	sites := newSites()
	gt := forgeSource("gitea", sites, &pr, nil)
	def := ForgeDefaultRepo("moved-tea.example", "own/demo", "https://moved-tea.example/old")
	if got, err := gt.Resolve(context.Background(), "#7", def); err != nil || !strings.HasSuffix(string(got.Subject), ":"+ForgeBaseID("https://moved-tea.example/old")) {
		t.Fatalf("same base: %+v %v", got, err)
	}
	sites["moved-tea.example"] = [2]string{"gitea", "https://moved-tea.example/new"}
	_, err := gt.Resolve(context.Background(), "#7", def)
	var ref *ErrRefused
	if !errors.As(err, &ref) || !strings.Contains(ref.Reason, "changed while the watch was made") {
		t.Fatalf("moved before the watch: %v", err)
	}
}

func TestForgePRURLKind(t *testing.T) {
	sites := newSites()
	for ref, want := range map[string]string{
		"https://git.example/forge/grp/proj/-/merge_requests/3": "gitlab",
		"https://tea.example:3443/own/demo/pulls/3":             "gitea",
		"https://tea.example:3443/own/demo/pulls/3?x=1#y":       "gitea",
		"https://github.com/o/r/pull/3":                         "",
		"https://git.example/grp/proj/-/merge_requests/3":       "", // outside the sub-path
		"https://tea.example:3443/own/demo/issues/3":            "",
		"https://tea.example:3443/own/demo?tab=/pulls/3":        "",
		"own/demo#3": "",
	} {
		if got, err := ForgePRURLKind(ref, sites.site); got != want || err != nil {
			t.Errorf("%q: %q %v, want %q", ref, got, err, want)
		}
	}
	// A forge-looking page on an unreadable store is no answer; any other page never asks.
	if _, err := ForgePRURLKind("https://broken.example/own/demo/pulls/3", sites.site); err == nil {
		t.Error("store error on a forge page was dropped")
	}
	asked := 0
	count := func(h string) (string, string, error) { asked++; return sites.site(h) }
	for _, ref := range []string{"https://github.com/o/r/pull/3", "https://bitbucket.org/w/r/pull-requests/3", "https://broken.example/o/r/pull/3",
		"https://github.com/o/pulls/pull/3", "https://bitbucket.org/w/pulls/pull-requests/3", "https://github.com/-/merge_requests/pull/3",
		"https://github.com/pulls/3/pull/4", "https://github.com/o/r/tree/main/pulls/x", "https://github.com/o/r/tree/-/merge_requests/x"} {
		if k, err := ForgePRURLKind(ref, count); k != "" || err != nil {
			t.Errorf("%q: %q %v", ref, k, err)
		}
	}
	if asked != 0 {
		t.Errorf("the connection store was read %d times for pages no forge serves", asked)
	}
}

// The 21st watch of a kind is refused; another kind still has room.
func TestForgeWatchesAreCappedPerKind(t *testing.T) {
	pr := forgeOpen()
	sites := newSites()
	gl, gt := forgeSource("gitlab", sites, &pr, nil), forgeSource("gitea", sites, &pr, nil)
	e := New(&memStore{}, &fakeSink{answer: Wait}, gl, gt)
	ctx := context.Background()
	sub := func(owner, src, ref string) error {
		_, err := e.Subscribe(ctx, Request{Owner: owner, Source: src, Ref: ref, Types: []string{"pr.merged"}})
		return err
	}
	for i := range forgeMaxSubscriptions {
		if err := sub("o"+string(rune('a'+i)), "gitlab", "git.example/grp/proj!7"); err != nil {
			t.Fatalf("watch %d: %v", i+1, err)
		}
	}
	var ref *ErrRefused
	if err := sub("z", "gitlab", "git.example/grp/proj!7"); !errors.As(err, &ref) || !strings.Contains(ref.Reason, "gitlab watches") {
		t.Fatalf("21st gitlab watch: %v", err)
	}
	if err := sub("z", "gitea", "tea.example:3443/own/demo#7"); err != nil {
		t.Fatalf("gitea after gitlab's cap: %v", err)
	}
	for _, typ := range gt.Types() {
		if typ == "pr.review.threads_unresolved" {
			t.Fatal("threads_unresolved is offered without a read that counts threads")
		}
	}
}
