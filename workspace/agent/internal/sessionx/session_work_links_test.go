package sessionx

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func postLink(t *testing.T, name, body string) (*httptest.ResponseRecorder, []session.WorkItemLink) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/sessions/"+name+"/links", strings.NewReader(body))
	r.SetPathValue("name", name)
	w := httptest.NewRecorder()
	HandleSessionLink(w, r)
	var out struct {
		Links []session.WorkItemLink `json:"links"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out.Links
}

// stubLinkRepo answers linkRepoOf from a table of (dir, provider) → repo.
func stubLinkRepo(t *testing.T, repos map[[2]string]string) {
	t.Helper()
	old := linkRepoOf
	t.Cleanup(func() { linkRepoOf = old })
	linkRepoOf = func(dir, provider string) string { return repos[[2]string{dir, provider}] }
}

func TestSessionLinkQualifiesBareNumbersWithTheSessionsRepository(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubLinkRepo(t, map[[2]string]string{{"/wt/lk1", "github"}: "o/r"})
	session.WriteMeta(session.Meta{Name: "lk1", Dir: "/wt/lk1", Kind: session.KindClaude})

	w, links := postLink(t, "lk1", `{"provider":"github","key":"#45","title":"fix it"}`)
	if w.Code != http.StatusOK || len(links) != 1 || links[0].Key != "o/r#45" || links[0].Role != session.LinkWorking || links[0].Title != "fix it" {
		t.Fatalf("status=%d links=%+v body=%s, want o/r#45 working", w.Code, links, w.Body.String())
	}
	// A bitbucket number cannot be qualified from a GitHub origin.
	if w, _ := postLink(t, "lk1", `{"provider":"bitbucket","key":"7"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bitbucket #7 on a GitHub copy: status=%d, want 400", w.Code)
	}
	if w, _ := postLink(t, "lk1", `{"provider":"jira","key":"PROJ-9","role":"started"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("role started: status=%d, want 400 (only a launch records it)", w.Code)
	}
	if _, links := postLink(t, "lk1", `{"provider":"jira","key":"proj-9","role":"reviewing","url":"http://x/y"}`); len(links) != 2 || links[1].Key != "PROJ-9" || links[1].URL != "" {
		t.Fatalf("links=%+v, want PROJ-9 reviewing with the http URL dropped", links)
	}
	if _, links := postLink(t, "lk1", `{"provider":"github","key":"o/r#45","remove":true}`); len(links) != 1 || links[0].Key != "PROJ-9" {
		t.Fatalf("after remove links=%+v, want PROJ-9 only", links)
	}
	m, _ := session.ReadMeta("lk1")
	if len(m.Links) != 1 {
		t.Fatalf("meta links=%+v, want the one left on disk", m.Links)
	}
	if w, _ := postLink(t, "nosuch", `{"provider":"jira","key":"PROJ-1"}`); w.Code != http.StatusNotFound {
		t.Fatalf("unknown session: status=%d, want 404", w.Code)
	}
}

// stubLinkForgeSite answers linkForgeSite from a table of host → {kind, base}.
func stubLinkForgeSite(t *testing.T, sites map[string][2]string, err error) {
	t.Helper()
	old := linkForgeSite
	t.Cleanup(func() { linkForgeSite = old })
	linkForgeSite = func(host string) (string, string, error) {
		if err != nil {
			return "", "", err
		}
		s := sites[host]
		return s[0], s[1], nil
	}
}

// stubLinkForgeRepo answers linkForgeRepoOf with repo, or err, and no base URL.
func stubLinkForgeRepo(t *testing.T, repo string, err error) {
	t.Helper()
	stubLinkForgeRepoAt(t, repo, "", err)
}

// stubLinkForgeRepoAt answers linkForgeRepoOf with repo under base, or err.
func stubLinkForgeRepoAt(t *testing.T, repo, base string, err error) {
	t.Helper()
	old := linkForgeRepoOf
	t.Cleanup(func() { linkForgeRepoOf = old })
	linkForgeRepoOf = func(string, string) (string, string, error) { return repo, base, err }
}

func TestSessionLinkNamesForgeItemsByHostAndBuildsTheirPage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubLinkForgeRepo(t, "git.example:8443/grp/sub/proj", nil)
	stubLinkForgeSite(t, map[string][2]string{
		"git.example:8443": {"gitlab", "https://git.example:8443/gitlab/"},
		"gitea.example":    {"gitea", "https://gitea.example"},
	}, nil)
	session.WriteMeta(session.Meta{Name: "fg1", Dir: "/wt/fg1", Kind: session.KindClaude})

	// The page is the connection's, whatever URL the caller sent.
	w, links := postLink(t, "fg1", `{"provider":"gitlab","key":"!12","url":"https://evil.example/x"}`)
	if w.Code != http.StatusOK || len(links) != 1 || links[0].Key != "git.example:8443/grp/sub/proj!12" ||
		links[0].URL != "https://git.example:8443/gitlab/grp/sub/proj/-/merge_requests/12" {
		t.Fatalf("GitLab MR: status=%d links=%+v body=%s", w.Code, links, w.Body.String())
	}
	_, links = postLink(t, "fg1", `{"provider":"gitlab","key":"#3"}`)
	if len(links) != 2 || links[1].Key != "git.example:8443/grp/sub/proj#3" || links[1].URL != "https://git.example:8443/gitlab/grp/sub/proj/-/issues/3" {
		t.Fatalf("GitLab issue: links=%+v", links)
	}
	_, links = postLink(t, "fg1", `{"provider":"gitea","key":"Gitea.Example/o/r#5","role":"reviewing"}`)
	if len(links) != 3 || links[2].Key != "gitea.example/o/r#5" || links[2].URL != "https://gitea.example/o/r/issues/5" || links[2].Role != session.LinkReviewing {
		t.Fatalf("Gitea item: links=%+v", links)
	}
	// A host with no connection of that kind is refused, and so is a Gitea !N.
	for _, body := range []string{
		`{"provider":"gitea","key":"git.example:8443/grp/proj#1"}`,
		`{"provider":"gitlab","key":"nowhere.example/grp/proj#1"}`,
		`{"provider":"gitea","key":"gitea.example/o/r!5"}`,
	} {
		if w, _ := postLink(t, "fg1", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d, want 400", body, w.Code)
		}
	}
	// A default port is the connection's host without it, as the store keys it.
	if _, links := postLink(t, "fg1", `{"provider":"gitea","key":"gitea.example:443/o/r#6"}`); len(links) != 4 || links[3].Key != "gitea.example/o/r#6" {
		t.Fatalf(":443: links=%+v", links)
	}
	// A store that cannot be read is not "not connected", for a bare number and a full key alike.
	stubLinkForgeRepo(t, "", errors.New("store locked"))
	if w, _ := postLink(t, "fg1", `{"provider":"gitlab","key":"#4"}`); w.Code != http.StatusBadGateway {
		t.Fatalf("store error, bare number: status=%d, want 502", w.Code)
	}
	stubLinkForgeSite(t, nil, errors.New("store locked"))
	if w, _ := postLink(t, "fg1", `{"provider":"gitlab","key":"git.example:8443/grp/sub/proj#4"}`); w.Code != http.StatusBadGateway {
		t.Fatalf("store error, full key: status=%d, want 502", w.Code)
	}
	// Disconnected: the origin no longer names the forge, and a bare number still removes the one
	// link it can only mean.
	// link it can only mean in the repository the origin still points at.
	stubLinkForgeRepo(t, "", nil)
	stubLinkOrigin(t, "https://git.example:8443/gitlab/grp/sub/proj.git")
	if w, _ := postLink(t, "fg1", `{"provider":"gitea","key":"5","remove":true}`); w.Code != http.StatusBadRequest {
		t.Fatalf("remove by 5 of another repository's link: status=%d, want 400", w.Code)
	}
	stubLinkOrigin(t, "https://git.example:8443/gitlab/grp/sub/proj.git")
	if w, links := postLink(t, "fg1", `{"provider":"gitlab","key":"!12","remove":true}`); w.Code != http.StatusOK || len(links) != 3 {
		t.Fatalf("remove by !12 after disconnect: status=%d links=%+v body=%s", w.Code, links, w.Body.String())
	}
	stubLinkOrigin(t, "https://Gitea.example:443/o/r")
	if w, links := postLink(t, "fg1", `{"provider":"gitea","key":"5","remove":true}`); w.Code != http.StatusOK || len(links) != 2 {
		t.Fatalf("remove by 5 after disconnect: status=%d links=%+v", w.Code, links)
	}
}

// stubLinkOrigin answers linkOriginOf with origin.
func stubLinkOrigin(t *testing.T, origin string) {
	t.Helper()
	old := linkOriginOf
	t.Cleanup(func() { linkOriginOf = old })
	linkOriginOf = func(string) string { return origin }
}

func TestSessionLinkAsksForTheFullForgeKeyWhenABareNumberIsAmbiguous(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubLinkForgeRepo(t, "", nil)
	stubLinkOrigin(t, "https://a.example/team/g/q.git")
	link := func(key, page string) session.WorkItemLink {
		return session.WorkItemLink{Provider: "gitlab", Key: key, URL: page, Role: session.LinkWorking}
	}
	session.WriteMeta(session.Meta{Name: "fg2", Dir: "/wt/fg2", Kind: session.KindClaude, Links: []session.WorkItemLink{
		link("a.example/g/p#3", "https://a.example/team/g/p/-/issues/3"),
		// GitLab under /team: the origin's own project, as is the next-but-one at the root.
		link("a.example/g/q#3", "https://a.example/team/g/q/-/issues/3"),
		link("a.example/g/q#13", "https://a.example/team/g/q/-/issues/13"),
		link("b.example/team/g/q#3", "https://b.example/team/g/q/-/issues/3"),
		link("a.example/team/g/q#3", "https://a.example/team/g/q/-/issues/3"),
	}})
	if w, _ := postLink(t, "fg2", `{"provider":"gitlab","key":"#3","remove":true}`); w.Code != http.StatusBadRequest {
		t.Fatalf("ambiguous #3: status=%d, want 400", w.Code)
	}
	if w, links := postLink(t, "fg2", `{"provider":"gitlab","key":"a.example/g/q#3","remove":true}`); w.Code != http.StatusOK || len(links) != 4 {
		t.Fatalf("full key: status=%d links=%+v", w.Code, links)
	}
	// Another host's link with the same number is never the one a bare number means.
	// (a.example/team/g/q#3 is left: its page is the origin's repository too.)
	if w, links := postLink(t, "fg2", `{"provider":"gitlab","key":"#3","remove":true}`); w.Code != http.StatusOK || len(links) != 3 ||
		links[2].Key != "b.example/team/g/q#3" {
		t.Fatalf("#3 after the full-key removal: status=%d links=%+v", w.Code, links)
	}
}

func TestInheritLinksWatchesTheParentsItemsUnlessTheChildHasItsOwn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.WriteMeta(session.Meta{
		Name: "par1", Kind: session.KindClaude,
		WorkItem: &session.WorkItemRef{Provider: "jira", Key: "PROJ-1"},
		Links:    []session.WorkItemLink{{Provider: "github", Key: "o/r#3", Role: session.LinkCreated}},
	})
	// CreatedAt is written in local time; a non-UTC offset makes the test fail on a UTC machine too.
	child := session.Meta{Name: "kid1", OriginSession: "par1", CreatedAt: "2026-11-01T09:30:00+09:00"}
	inheritLinks(&child)
	if len(child.Links) == 1 && child.Links[0].At != "2026-11-01T00:30:00Z" {
		t.Fatalf("inherited link At=%q, want the creation instant in UTC", child.Links[0].At)
	}
	if len(child.Links) != 1 || child.Links[0].Key != "PROJ-1" || child.Links[0].Role != session.LinkWatching {
		t.Fatalf("child links=%+v, want PROJ-1 watching (not the parent's created PR)", child.Links)
	}
	own := session.Meta{Name: "kid2", OriginSession: "par1", WorkItem: &session.WorkItemRef{Provider: "jira", Key: "PROJ-2"}}
	inheritLinks(&own)
	if len(own.Links) != 0 {
		t.Fatalf("a child with its own item inherited %+v", own.Links)
	}
	none := session.Meta{Name: "kid3"}
	inheritLinks(&none)
	if len(none.Links) != 0 {
		t.Fatalf("a session with no parent inherited %+v", none.Links)
	}
}

func TestRecordBranchPRsLinksTheBranchPROnceAndOnlyWatchesForASharingChild(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, m := range []session.Meta{
		{Name: "own1", Dir: "/wt/a", Kind: session.KindClaude},
		{Name: "rev1", Dir: "/wt/a", Kind: session.KindClaude, OriginSession: "own1"},
		{Name: "gl1", Dir: "/wt/g", Kind: session.KindClaude},
	} {
		session.WriteMeta(m)
	}
	pr := &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7"}
	sessions := []session.Session{
		{Name: "own1", Dir: "/wt/a", PR: pr},
		{Name: "rev1", Dir: "/wt/a", OriginSession: "own1", PR: pr},
		// A URL that is not a github.com PR page records nothing.
		{Name: "gl1", Dir: "/wt/g", PR: &branchpr.PR{Number: 2, State: "open", URL: "https://example.com/o/r/pull/2"}},
	}
	recordBranchPRs(sessions, time.Now())

	if l := sessions[0].Links; len(l) != 1 || l[0].Key != "o/r#7" || l[0].Role != session.LinkWorking || l[0].URL != pr.URL {
		t.Fatalf("own1 links=%+v, want o/r#7 working", l)
	}
	if l := sessions[1].Links; len(l) != 1 || l[0].Role != session.LinkWatching {
		t.Fatalf("rev1 links=%+v, want o/r#7 watching: it shares its parent's copy", l)
	}
	if l := sessions[2].Links; len(l) != 0 {
		t.Fatalf("gl1 links=%+v, want none", l)
	}
	// The next poll finds the link on the row and writes nothing.
	m1, _ := session.ReadMeta("own1")
	sessions[0].Links = session.LinksOf(m1)
	recordBranchPRs(sessions[:1], time.Now().Add(time.Hour))
	m2, _ := session.ReadMeta("own1")
	if len(m2.Links) != 1 || m2.Links[0].At != m1.Links[0].At {
		t.Fatalf("a steady list rewrote the link: %+v -> %+v", m1.Links, m2.Links)
	}
}

func TestUnlinkedBranchPRStaysUnlinkedUntilLinkedByHand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubLinkRepo(t, nil)
	session.WriteMeta(session.Meta{Name: "un1", Dir: "/wt/u", Kind: session.KindClaude})
	pr := &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7"}
	poll := func() []session.WorkItemLink {
		m, _ := session.ReadMeta("un1")
		rows := []session.Session{{Name: "un1", Dir: "/wt/u", PR: pr, Links: session.LinksOf(m)}}
		recordBranchPRs(rows, time.Now())
		return rows[0].Links
	}
	if l := poll(); len(l) != 1 {
		t.Fatalf("first poll links=%+v, want the branch PR", l)
	}
	if w, l := postLink(t, "un1", `{"provider":"GitHub","key":"o/r#7","remove":true}`); w.Code != http.StatusOK || len(l) != 0 {
		t.Fatalf("remove: status=%d links=%+v", w.Code, l)
	}
	if l := poll(); len(l) != 0 {
		t.Fatalf("the next poll linked the removed PR again: %+v", l)
	}
	// A state change is not a reason to link it again either.
	pr.State = "merged"
	if l := poll(); len(l) != 0 {
		t.Fatalf("the PR's merge linked the removed PR again: %+v", l)
	}
	if _, l := postLink(t, "un1", `{"provider":"github","key":"o/r#7","role":"Reviewing"}`); len(l) != 1 || l[0].Role != session.LinkReviewing {
		t.Fatalf("relink links=%+v, want reviewing (role case ignored)", l)
	}
	if m, _ := session.ReadMeta("un1"); len(m.Unlinked) != 0 {
		t.Fatalf("relinking left the removal on record: %v", m.Unlinked)
	}
}

func TestRecordBranchPRsRaisesAWatchingLinkOnceTheCopyIsItsOwn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.WriteMeta(session.Meta{Name: "mv1", Dir: "/wt/own", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: session.LinkWatching}}})
	m, _ := session.ReadMeta("mv1")
	rows := []session.Session{{Name: "mv1", Dir: "/wt/own", PR: &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/O/R/pull/7"}, Links: session.LinksOf(m)}}
	recordBranchPRs(rows, time.Now())
	if l := rows[0].Links; len(l) != 1 || l[0].Role != session.LinkWorking {
		t.Fatalf("links=%+v, want the one link raised to working", l)
	}
}

func TestCreateFingerprintCountsTheWorkItemOnlyWhenPresent(t *testing.T) {
	base := CreateReq{ReportTo: "conv1", Dir: "/repos/app", InitialPrompt: "fix it"}
	plain := createIdempotencyKey(&base)
	a, b := base, base
	a.WorkItem = &session.WorkItemRef{Provider: "jira", Key: "PROJ-1"}
	b.WorkItem = &session.WorkItemRef{Provider: "jira", Key: "PROJ-2"}
	ka, kb := createIdempotencyKey(&a), createIdempotencyKey(&b)
	if ka == plain || ka == kb {
		t.Fatalf("fingerprints plain=%s PROJ-1=%s PROJ-2=%s: a work item must change it", plain, ka, kb)
	}
	u, v := base, base
	u.WorkItem = &session.WorkItemRef{Provider: "gitea", Key: "git.example/o/r#1", URL: "https://git.example/a/o/r/issues/1"}
	v.WorkItem = &session.WorkItemRef{Provider: "gitea", Key: "git.example/o/r#1", URL: "https://git.example/b/o/r/issues/1"}
	if createIdempotencyKey(&u) == createIdempotencyKey(&v) {
		t.Fatal("one key on two servers of a host gave one fingerprint")
	}
	empty := base
	empty.WorkItem = &session.WorkItemRef{}
	if createIdempotencyKey(&empty) != plain {
		t.Fatal("an empty work item changed the fingerprint of a launch without one")
	}
}

func TestRecordBranchPRsRaisesReviewingToWorkingButNotWorkingToWatching(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.WriteMeta(session.Meta{Name: "rv1", Dir: "/wt/rv", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: session.LinkReviewing}}})
	session.WriteMeta(session.Meta{Name: "par9", Dir: "/wt/sh", Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "kid9", Dir: "/wt/sh", Kind: session.KindClaude, OriginSession: "par9",
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#8", Role: session.LinkWorking}}})
	m, _ := session.ReadMeta("rv1")
	k, _ := session.ReadMeta("kid9")
	rows := []session.Session{
		{Name: "rv1", Dir: "/wt/rv", PR: &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7"}, Links: session.LinksOf(m)},
		{Name: "par9", Dir: "/wt/sh"},
		{Name: "kid9", Dir: "/wt/sh", OriginSession: "par9", PR: &branchpr.PR{Number: 8, State: "open", URL: "https://github.com/o/r/pull/8"}, Links: session.LinksOf(k)},
	}
	recordBranchPRs(rows, time.Now())
	if l := rows[0].Links; len(l) != 1 || l[0].Role != session.LinkWorking {
		t.Fatalf("rv1 links=%+v, want reviewing raised to working", l)
	}
	if l := rows[2].Links; len(l) != 1 || l[0].Role != session.LinkWorking {
		t.Fatalf("kid9 links=%+v, want working kept (never lowered to watching)", l)
	}
}

func TestMoveCarriesTheLaunchItemAndLinks(t *testing.T) {
	src := session.Meta{Name: "src1", Dir: "/wt/a",
		WorkItem:      &session.WorkItemRef{Provider: "github", Key: "o/r#1"},
		WorkItemState: "merged",
		WorkItemFacts: &session.PRFacts{Checks: "success", ObservedAt: "2026-11-27T10:00:00Z"},
		Links:         []session.WorkItemLink{{Provider: "github", Key: "o/r#2", Role: session.LinkReviewing}},
		Unlinked:      []string{"o/r#9"}}
	req := moveCreateReq(src, moveRecord{Target: "dst1", Kind: session.KindClaude})
	if req.WorkItem == nil || req.WorkItem.Key != "o/r#1" || len(req.links) != 1 || len(req.unlinked) != 1 {
		t.Fatalf("move request work_item=%+v links=%+v unlinked=%v, want the source's", req.WorkItem, req.links, req.unlinked)
	}
	// The target's meta keeps the launch PR's state, so its started link still reads merged.
	dst := session.Meta{Name: "dst1", WorkItem: req.WorkItem}
	applyCreateLinks(&dst, &req)
	if dst.WorkItemState != "merged" || session.LinksOf(dst)[0].State != "merged" {
		t.Fatalf("target state=%q links=%+v, want the launch PR still merged", dst.WorkItemState, session.LinksOf(dst))
	}
	if f := session.LinksOf(dst)[0].Facts; f == nil || f.Checks != "success" {
		t.Fatalf("target launch facts=%+v, want the source's", f)
	}
}

func TestCleanWorkItemRefKeysJiraAsLinksDo(t *testing.T) {
	got := cleanWorkItemRef(&session.WorkItemRef{Provider: " Jira ", Key: "proj-12"})
	if got.Provider != "jira" || got.Key != "PROJ-12" {
		t.Fatalf("cleanWorkItemRef = %+v, want jira PROJ-12", got)
	}
	if got := cleanWorkItemRef(&session.WorkItemRef{Provider: "github", Key: "#45"}); got.Key != "#45" {
		t.Fatalf("a bare GitHub number became %q; {ref} renders from it", got.Key)
	}
}

// A launch from a forge item keeps the page of that very item: its key names the server by host only.
func TestCleanWorkItemRefKeepsTheServerOfAForgeItem(t *testing.T) {
	long := "git.example/" + strings.Repeat(strings.Repeat("g", 80)+"/", 3) + "p#5"
	for _, c := range []struct{ name, provider, key, url, wantKey, want string }{
		{"issue under a base path", "gitea", "Git.Example:443/o/r#5", "https://git.example/team-a/o/r/issues/5?x=1#c", "git.example/o/r#5", "https://git.example/team-a/o/r/issues/5"},
		{"a pull request's own page", "gitea", "git.example/o/r#5", "https://git.example/o/r/pulls/5", "git.example/o/r#5", "https://git.example/o/r/pulls/5"},
		{"merge request", "gitlab", "git.example/g/p!5", "https://git.example/g/p/-/merge_requests/5", "git.example/g/p!5", "https://git.example/g/p/-/merge_requests/5"},
		{"another item's page", "gitea", "git.example/o/r#5", "https://git.example/o/r/issues/6", "git.example/o/r#5", ""},
		{"another host's page", "gitea", "git.example/o/r#5", "https://evil.example/o/r/issues/5", "git.example/o/r#5", ""},
		{"not https", "gitea", "git.example/o/r#5", "http://git.example/o/r/issues/5", "git.example/o/r#5", ""},
		{"a key past the clip keeps its number", "gitlab", long, "", long, ""},
		{"no URL for a hosted tracker", "github", "o/r#5", "https://github.com/o/r/issues/5", "o/r#5", ""},
	} {
		got := cleanWorkItemRef(&session.WorkItemRef{Provider: c.provider, Key: c.key, URL: c.url})
		if got.Key != c.wantKey || got.URL != c.want {
			t.Errorf("%s: key=%q url=%q, want %q %q", c.name, got.Key, got.URL, c.wantKey, c.want)
		}
	}
	m := session.Meta{WorkItem: &session.WorkItemRef{Provider: "gitea", Key: "git.example/o/r#5", URL: "https://git.example/team-a/o/r/issues/5"}}
	if l := session.LinksOf(m); len(l) != 1 || l[0].Role != session.LinkStarted || l[0].URL != m.WorkItem.URL {
		t.Fatalf("launch link = %+v, want the item's page on it", l)
	}
}

// The item a session was started for is never replaced, so the same key on another server is refused
// instead of answered as linked.
func TestSessionLinkRefusesTheLaunchKeyOfAnotherServer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubLinkForgeSite(t, map[string][2]string{"git.example": {"gitea", "https://git.example/team-b"}}, nil)
	start := func(page string) {
		session.WriteMeta(session.Meta{Name: "lk1", Dir: "/wt/lk1", Kind: session.KindClaude,
			WorkItem: &session.WorkItemRef{Provider: "gitea", Key: "git.example/o/r#5", URL: page}})
	}
	start("https://git.example/team-a/o/r/issues/5")
	if w, _ := postLink(t, "lk1", `{"provider":"gitea","key":"git.example/o/r#5"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "other_server") {
		t.Fatalf("another server: status=%d body=%s, want 409 other_server", w.Code, w.Body)
	}
	start("https://git.example/team-b/o/r/issues/5")
	if w, links := postLink(t, "lk1", `{"provider":"gitea","key":"git.example/o/r#5"}`); w.Code != http.StatusOK || len(links) != 1 || links[0].Role != session.LinkStarted {
		t.Fatalf("the launch item itself: status=%d links=%+v", w.Code, links)
	}
}

func TestApplyCreateLinksPrefersAMovedSessionsLinksOverInheritance(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.WriteMeta(session.Meta{Name: "par7", Kind: session.KindClaude, WorkItem: &session.WorkItemRef{Provider: "jira", Key: "PROJ-7"}})

	moved := session.Meta{Name: "dst7", OriginSession: "par7"}
	applyCreateLinks(&moved, &CreateReq{links: []session.WorkItemLink{{Provider: "github", Key: "o/r#2", Role: session.LinkReviewing}}, unlinked: []string{"o/r#9"}})
	if len(moved.Links) != 1 || moved.Links[0].Key != "o/r#2" || len(moved.Unlinked) != 1 {
		t.Fatalf("moved links=%+v unlinked=%v, want the carried ones and no inherited PROJ-7", moved.Links, moved.Unlinked)
	}
	child := session.Meta{Name: "kid7", OriginSession: "par7"}
	applyCreateLinks(&child, &CreateReq{})
	if len(child.Links) != 1 || child.Links[0].Key != "PROJ-7" || child.Links[0].Role != session.LinkWatching {
		t.Fatalf("child links=%+v, want PROJ-7 watching inherited", child.Links)
	}
}

// The branch PR's state rides on its link and follows the PR (#3166): a merge seen while the
// session is still on the branch is kept for after it has moved on, the role stays, and a
// steady state writes nothing.
func TestRecordBranchPRsKeepsThePRStateOnTheLink(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.WriteMeta(session.Meta{Name: "st1", Dir: "/wt/st", Kind: session.KindClaude})
	poll := func(pr *branchpr.PR) []session.WorkItemLink {
		t.Helper()
		m, _ := session.ReadMeta("st1")
		rows := []session.Session{{Name: "st1", Dir: "/wt/st", PR: pr, Links: session.LinksOf(m)}}
		recordBranchPRs(rows, time.Now())
		m, _ = session.ReadMeta("st1")
		return m.Links
	}
	url := "https://github.com/o/r/pull/7"
	if l := poll(&branchpr.PR{Number: 7, State: "open", Draft: true, URL: url}); len(l) != 1 || l[0].State != "draft" {
		t.Fatalf("links=%+v, want o/r#7 recorded as draft", l)
	}
	if l := poll(&branchpr.PR{Number: 7, State: "merged", URL: url}); len(l) != 1 || l[0].State != "merged" || l[0].Role != session.LinkWorking {
		t.Fatalf("links=%+v, want o/r#7 still working, now merged", l)
	}
	before, _ := session.ReadMeta("st1")
	after := poll(&branchpr.PR{Number: 7, State: "merged", URL: url})
	if after[0].At != before.Links[0].At || after[0].State != "merged" {
		t.Fatalf("a steady state rewrote the link: %+v -> %+v", before.Links, after)
	}
	// A reopened PR is followed back.
	if l := poll(&branchpr.PR{Number: 7, State: "open", URL: url}); len(l) != 1 || l[0].State != "open" {
		t.Fatalf("links=%+v, want o/r#7 open again after a reopen", l)
	}
	poll(&branchpr.PR{Number: 7, State: "merged", URL: url})
	// Moved to a branch with no PR: the last state seen stays.
	if l := poll(nil); len(l) != 1 || l[0].State != "merged" {
		t.Fatalf("links=%+v, want the merged state kept after leaving the branch", l)
	}
}

// A session launched for the PR it is on keeps its launch item as is: that record carries no
// state, and trying to give it one every poll would read the meta for nothing.
func TestRecordBranchPRsKeepsALaunchPRAsTheLaunchItemWithItsState(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.WriteMeta(session.Meta{Name: "lp1", Dir: "/wt/lp", Kind: session.KindClaude,
		WorkItem: &session.WorkItemRef{Provider: "github", Key: "o/r#7"}})
	m, _ := session.ReadMeta("lp1")
	rows := []session.Session{{Name: "lp1", Dir: "/wt/lp", PR: &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7"}, Links: session.LinksOf(m)}}
	recordBranchPRs(rows, time.Now())
	m, _ = session.ReadMeta("lp1")
	if len(m.Links) != 0 || m.WorkItemState != "merged" {
		t.Fatalf("links=%+v state=%q, want no second link and the launch PR's state recorded", m.Links, m.WorkItemState)
	}
	// A steady list writes nothing more.
	rows[0].Links = session.LinksOf(m)
	old := time.Unix(1_000_000_000, 0)
	if err := os.Chtimes(session.MetaPath("lp1"), old, old); err != nil {
		t.Fatal(err)
	}
	recordBranchPRs(rows, time.Now())
	if after, _ := os.Stat(session.MetaPath("lp1")); !after.ModTime().Equal(old) {
		t.Fatal("a steady list rewrote the meta")
	}
}

func TestRecordBranchPRsLinksABitbucketPRUnderBitbucket(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.WriteMeta(session.Meta{Name: "bb1", Dir: "/wt/b", Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "bb2", Dir: "/wt/c", Kind: session.KindClaude})
	pr := &branchpr.PR{Number: 3, State: "merged", URL: "https://bitbucket.org/w/r/pull-requests/3"}
	sessions := []session.Session{
		{Name: "bb1", Dir: "/wt/b", PR: pr},
		// GitHub's path on Bitbucket's host is no PR page.
		{Name: "bb2", Dir: "/wt/c", PR: &branchpr.PR{Number: 4, State: "open", URL: "https://bitbucket.org/w/r/pull/4"}},
	}
	recordBranchPRs(sessions, time.Now())
	l := sessions[0].Links
	if len(l) != 1 || l[0].Provider != "bitbucket" || l[0].Key != "w/r#3" || l[0].Role != session.LinkWorking ||
		l[0].State != "merged" || l[0].URL != pr.URL {
		t.Fatalf("bb1 links=%+v, want bitbucket w/r#3 working merged", l)
	}
	if len(sessions[1].Links) != 0 {
		t.Fatalf("bb2 links=%+v, want none", sessions[1].Links)
	}
	// A steady list writes nothing: the held link is found under its own provider.
	m1, _ := session.ReadMeta("bb1")
	sessions[0].Links = session.LinksOf(m1)
	recordBranchPRs(sessions[:1], time.Now().Add(time.Hour))
	if m2, _ := session.ReadMeta("bb1"); len(m2.Links) != 1 || m2.Links[0].At != m1.Links[0].At {
		t.Fatalf("a steady list rewrote the link: %+v -> %+v", m1.Links, m2.Links)
	}
	// Removed by hand, it stays removed while the session is still on the branch.
	if w, links := postLink(t, "bb1", `{"provider":"bitbucket","key":"w/r#3","remove":true}`); w.Code != 200 || len(links) != 0 {
		t.Fatalf("remove: %d %+v", w.Code, links)
	}
	sessions[0].Links = nil
	recordBranchPRs(sessions[:1], time.Now().Add(2*time.Hour))
	if m3, _ := session.ReadMeta("bb1"); len(m3.Links) != 0 || len(sessions[0].Links) != 0 {
		t.Fatalf("an unlinked Bitbucket PR came back: %+v", m3.Links)
	}
}

func TestPRLinkKeyReadsBothHosts(t *testing.T) {
	for url, want := range map[string]string{
		"https://github.com/O/R/pull/7":               "github O/R#7",
		"https://bitbucket.org/w/r/pull-requests/3":   "bitbucket w/r#3",
		"http://github.com/o/r/pull/7":                "",
		"https://bitbucket.org/w/r/pull-requests/3/x": "",
		"https://gitlab.com/o/r/pull/7":               "",
		"https://github.com/o/r/pull-requests/7":      "",
		"https://u@github.com/o/r/pull/7":             "",
	} {
		p, k, ok := prLinkKey(&branchpr.PR{URL: url})
		got := ""
		if ok {
			got = p + " " + k
		}
		if got != want {
			t.Errorf("prLinkKey(%s) = %q, want %q", url, got, want)
		}
	}
}

// The branch PR's merge conditions ride its link with the time of the read, so a board can place
// the card after the session leaves the branch and a stopped Workspace's mirror says the same.
func TestRecordBranchPRsKeepsThePRFactsOnTheLink(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.WriteMeta(session.Meta{Name: "pf1", Dir: "/wt/pf", Kind: session.KindClaude})
	t0 := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	url := "https://github.com/o/r/pull/7"
	poll := func(pr *branchpr.PR) *session.PRFacts {
		t.Helper()
		m, _ := session.ReadMeta("pf1")
		rows := []session.Session{{Name: "pf1", Dir: "/wt/pf", PR: pr, Links: session.LinksOf(m)}}
		recordBranchPRs(rows, time.Now())
		m, _ = session.ReadMeta("pf1")
		if len(m.Links) != 1 {
			t.Fatalf("links=%+v, want o/r#7 alone", m.Links)
		}
		return m.Links[0].Facts
	}
	open := func(at time.Time, checks string) *branchpr.PR {
		return &branchpr.PR{Number: 7, State: "open", URL: url, Checks: checks, Mergeable: "MERGEABLE", ObservedAt: at}
	}
	f := poll(open(t0, "pending"))
	if f == nil || f.Checks != "pending" || f.Ready || f.ObservedAt != t0.Format(time.RFC3339) {
		t.Fatalf("facts=%+v, want pending, not ready, as of %v", f, t0)
	}
	// A read two minutes later with the same facts is not worth a write.
	if f := poll(open(t0.Add(2*time.Minute), "pending")); f.ObservedAt != t0.Format(time.RFC3339) {
		t.Fatalf("facts=%+v, want the steady facts left as of the first read", f)
	}
	// Every pending check held for approval is a changed fact too: written at once, and carried
	// only while the rollup is pending.
	held := open(t0.Add(150*time.Second), "pending")
	held.AwaitingApproval = true
	if f := poll(held); !f.AwaitingApproval || f.Checks != "pending" || f.ObservedAt != held.ObservedAt.Format(time.RFC3339) {
		t.Fatalf("facts=%+v, want the approval wait recorded as of its read", f)
	}
	// A changed fact is written at once, with Ready being branchpr's own verdict.
	passed := open(t0.Add(3*time.Minute), "success")
	passed.AwaitingApproval = true // a stale flag must not ride a rollup that is no longer pending
	if f := poll(passed); f.AwaitingApproval ||
		f.Checks != "success" || !f.Ready || f.ObservedAt != t0.Add(3*time.Minute).Format(time.RFC3339) {
		t.Fatalf("facts=%+v, want green and ready as of the new read, without the wait", f)
	}
	conflict := open(t0.Add(4*time.Minute), "success")
	conflict.Mergeable, conflict.Conflict = "CONFLICTING", true
	if f := poll(conflict); !f.Conflict || f.Ready {
		t.Fatalf("facts=%+v, want a conflict that is not ready", f)
	}
	// An answer with no read time is never stamped with now.
	if f := poll(open(time.Time{}, "failure")); !f.Conflict || f.Checks != "success" {
		t.Fatalf("facts=%+v, want the last observed facts kept", f)
	}
	// Moved to a branch with no PR: the last facts seen stay.
	if f := poll(nil); f == nil || !f.Conflict {
		t.Fatalf("facts=%+v, want the facts kept after leaving the branch", f)
	}
}

// A launch PR's facts go to the meta beside its state and come back on the started link.
func TestRecordBranchPRsKeepsALaunchPRsFacts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.WriteMeta(session.Meta{Name: "lf1", Dir: "/wt/lf", Kind: session.KindClaude,
		WorkItem: &session.WorkItemRef{Provider: "github", Key: "o/r#7"}})
	m, _ := session.ReadMeta("lf1")
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	pr := &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7", Checks: "failure", ChangesRequested: true, ObservedAt: at}
	recordBranchPRs([]session.Session{{Name: "lf1", Dir: "/wt/lf", PR: pr, Links: session.LinksOf(m)}}, time.Now())
	m, _ = session.ReadMeta("lf1")
	l := session.LinksOf(m)
	if len(m.Links) != 0 || len(l) != 1 || l[0].Facts == nil || l[0].Facts.Checks != "failure" || !l[0].Facts.ChangesRequested {
		t.Fatalf("links=%+v launch facts=%+v, want the launch PR's facts on its started link", m.Links, m.WorkItemFacts)
	}
}

// A held PR link read by the PR-feedback tick records its facts even when its state stays.
func TestRecordWatchedLinkStatesKeepsTheFactsOfAHeldPR(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.WriteMeta(session.Meta{Name: "wf1", Dir: "/wt/wf", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: session.LinkCreated, State: "open"}}})
	session.WriteMeta(session.Meta{Name: "wf2", Dir: "/wt/wf2", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: session.LinkWorking, State: "open"}}})
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	w := &prWatched{provider: "github", linkKey: "o/r#7",
		holders: []prHolder{{name: "wf1", role: session.LinkCreated}, {name: "wf2", role: session.LinkWorking, viaBranch: true}},
		pr:      &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7", Checks: "pending", ObservedAt: at}}
	recordWatchedLinkStates([]*prWatched{w}, time.Now())
	m, _ := session.ReadMeta("wf1")
	if f := m.Links[0].Facts; f == nil || f.Checks != "pending" || f.ObservedAt != at.Format(time.RFC3339) || m.Links[0].State != "open" {
		t.Fatalf("link=%+v facts=%+v, want pending as of the read, state unchanged", m.Links[0], f)
	}
	if m, _ := session.ReadMeta("wf2"); m.Links[0].Facts != nil {
		t.Fatalf("facts=%+v, want the holder on the PR's branch left to recordBranchPRs", m.Links[0].Facts)
	}
	// The same facts read again soon write nothing.
	old := time.Unix(1_000_000_000, 0)
	if err := os.Chtimes(session.MetaPath("wf1"), old, old); err != nil {
		t.Fatal(err)
	}
	w.pr = &branchpr.PR{Number: 7, State: "open", URL: w.pr.URL, Checks: "pending", ObservedAt: at.Add(time.Minute)}
	recordWatchedLinkStates([]*prWatched{w}, time.Now())
	if after, _ := os.Stat(session.MetaPath("wf1")); !after.ModTime().Equal(old) {
		t.Fatal("steady facts rewrote the meta")
	}
}

// A merge whose notice cannot be queued holds back the whole read: the link keeps its open state
// and its facts, and the next tick tells the merge once and records both.
func TestRecordWatchedLinkStatesHoldsTheReadWhileItsNoticeFails(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	sent := capturePRNotices(t)
	ok := putPRNotice
	failing := true
	putPRNotice = func(once string, ev notice.Event) error {
		if failing {
			return errors.New("outbox unwritable")
		}
		return ok(once, ev)
	}
	t0 := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	before := &session.PRFacts{Checks: "pending", ObservedAt: t0.Format(time.RFC3339)}
	session.WriteMeta(session.Meta{Name: "nf1", Dir: "/wt/nf", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: session.LinkCreated, State: "open", Facts: before}}})
	merged := &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7", Checks: "success", ObservedAt: t0.Add(time.Minute)}
	w := &prWatched{provider: "github", linkKey: "o/r#7", holders: []prHolder{{name: "nf1", role: session.LinkCreated}}, pr: merged}

	recordWatchedLinkStates([]*prWatched{w}, time.Now())
	m, _ := session.ReadMeta("nf1")
	if l := m.Links[0]; l.State != "open" || l.Facts == nil || *l.Facts != *before || len(*sent) != 0 {
		t.Fatalf("link=%+v facts=%+v notices=%d, want the read held back whole while the notice fails", l, l.Facts, len(*sent))
	}

	failing = false
	recordWatchedLinkStates([]*prWatched{w}, time.Now())
	recordWatchedLinkStates([]*prWatched{w}, time.Now())
	m, _ = session.ReadMeta("nf1")
	if l := m.Links[0]; l.State != "merged" || l.Facts == nil || l.Facts.Checks != "success" || l.Facts.ObservedAt != t0.Add(time.Minute).Format(time.RFC3339) {
		t.Fatalf("link=%+v facts=%+v, want merged with the merge read's facts", l, l.Facts)
	}
	if len(*sent) != 1 || (*sent)[0].ev.Kind != prMergedNotice {
		t.Fatalf("notices=%+v, want the merge told exactly once", *sent)
	}
}

// An answer from a call sent before the read the link holds (two calls answering out of order)
// neither writes nor prompts a notice: the closed state of the older read must not pair with the
// reopened PR's facts.
func TestRecordBranchPRsIgnoresAReadOlderThanTheOneHeld(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	sent := capturePRNotices(t)
	t0 := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	url := "https://github.com/o/r/pull/7"
	session.WriteMeta(session.Meta{Name: "or1", Dir: "/wt/or", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: session.LinkWorking, State: "open"}}})
	m, _ := session.ReadMeta("or1")
	// The newer read (sent at .700) is recorded first; the older one, sent at .100 in the same
	// second, arrives after it.
	newer := &branchpr.PR{Number: 7, State: "open", URL: url, Checks: "success", Mergeable: "MERGEABLE", ObservedAt: t0.Add(700 * time.Millisecond)}
	recordBranchPRs([]session.Session{{Name: "or1", Dir: "/wt/or", PR: newer, Links: session.LinksOf(m)}}, time.Now())
	m, _ = session.ReadMeta("or1")
	if f := m.Links[0].Facts; f == nil || !f.Ready {
		t.Fatalf("facts=%+v, want the newer read recorded", f)
	}
	*sent = nil
	old := time.Unix(1_000_000_000, 0)
	if err := os.Chtimes(session.MetaPath("or1"), old, old); err != nil {
		t.Fatal(err)
	}
	stale := &branchpr.PR{Number: 7, State: "closed", URL: url, Checks: "pending", ObservedAt: t0.Add(100 * time.Millisecond)}
	recordBranchPRs([]session.Session{{Name: "or1", Dir: "/wt/or", PR: stale, Links: session.LinksOf(m)}}, time.Now())
	if after, _ := os.Stat(session.MetaPath("or1")); !after.ModTime().Equal(old) {
		m, _ = session.ReadMeta("or1")
		t.Fatalf("an older read rewrote the meta: %+v facts=%+v", m.Links[0], m.Links[0].Facts)
	}
	if len(*sent) != 0 {
		t.Fatalf("notices=%+v, want none from an older read", *sent)
	}
}

func TestForkCarriesTheItemsWithTheirFacts(t *testing.T) {
	src := session.Meta{Name: "fk0", Dir: t.TempDir(), Kind: session.KindClaude,
		WorkItem: &session.WorkItemRef{Provider: "github", Key: "o/r#1"}, WorkItemState: "open",
		WorkItemFacts: &session.PRFacts{Checks: "failure", ObservedAt: "2026-11-27T10:00:00Z"},
		Links:         []session.WorkItemLink{{Provider: "github", Key: "o/r#2", Role: session.LinkCreated, Facts: &session.PRFacts{Ready: true, ObservedAt: "2026-11-27T10:00:00Z"}}}}
	l := session.LinksOf(forkMeta(src, "fk1", "", "", ""))
	if len(l) != 2 || l[0].Facts == nil || l[0].Facts.Checks != "failure" || l[1].Facts == nil || !l[1].Facts.Ready {
		t.Fatalf("fork links=%+v, want the launch PR's and the link's facts", l)
	}
}

// The kind arrives in the launch's JSON; only the two known spellings are kept (#5062).
func TestCreateKeepsTheLaunchItemsKnownKind(t *testing.T) {
	for sent, want := range map[string]string{"pull_request": "pull_request", "issue": "issue", "pr": "", "": ""} {
		var req CreateReq
		if err := json.Unmarshal([]byte(`{"work_item":{"provider":"github","key":"o/r#1","kind":"`+sent+`"}}`), &req); err != nil {
			t.Fatal(err)
		}
		if got := cleanWorkItemRef(req.WorkItem); got.Kind != want {
			t.Errorf("kind %q kept as %q, want %q", sent, got.Kind, want)
		}
	}
}

func TestSessionLinkBareRemovalNeedsTheWholeRepositoryURL(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubLinkForgeRepo(t, "", nil)
	// GitLab at the root; the session works on org/team/proj, the link is team/proj's.
	stubLinkOrigin(t, "https://git.example/org/team/proj.git")
	session.WriteMeta(session.Meta{Name: "fg3", Dir: "/wt/fg3", Kind: session.KindClaude, Links: []session.WorkItemLink{
		{Provider: "gitlab", Key: "git.example/team/proj#5", URL: "https://git.example/team/proj/-/issues/5", Role: session.LinkWorking},
		{Provider: "gitlab", Key: "git.example/team/proj#6", Role: session.LinkWorking}, // no page: cannot be placed
	}})
	for _, k := range []string{"#5", "#6"} {
		if w, _ := postLink(t, "fg3", `{"provider":"gitlab","key":"`+k+`","remove":true}`); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d, want 400", k, w.Code)
		}
	}
}

func TestSessionLinkBareRemovalReadsTheBasePathWithItsCase(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubLinkForgeRepo(t, "", nil)
	// The forge is at /Team; the session's origin is another application at /team.
	stubLinkOrigin(t, "https://git.example/team/g/p.git")
	session.WriteMeta(session.Meta{Name: "fg4", Dir: "/wt/fg4", Kind: session.KindClaude, Links: []session.WorkItemLink{
		{Provider: "gitlab", Key: "git.example/g/p#5", URL: "https://git.example/Team/g/p/-/issues/5", Role: session.LinkWorking},
	}})
	if w, _ := postLink(t, "fg4", `{"provider":"gitlab","key":"#5","remove":true}`); w.Code != http.StatusBadRequest {
		t.Fatalf("another base's link: status=%d, want 400", w.Code)
	}
	// The same base, the repository spelt in another case: the same item.
	stubLinkOrigin(t, "https://git.example/Team/G/P.git")
	if w, links := postLink(t, "fg4", `{"provider":"gitlab","key":"#5","remove":true}`); w.Code != http.StatusOK || len(links) != 0 {
		t.Fatalf("repository case: status=%d links=%+v", w.Code, links)
	}
}

// The host's connection was replaced by one at another base path: the same key names another item.
func TestSessionLinkTellsTwoServersOfOneHostApart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubLinkForgeSite(t, map[string][2]string{"git.example": {"gitea", "https://git.example/team-b"}}, nil)
	const oldPage, newPage = "https://git.example/team-a/o/r/issues/5", "https://git.example/team-b/o/r/issues/5"
	seed := func(name, page string) {
		session.WriteMeta(session.Meta{Name: name, Dir: "/wt/" + name, Kind: session.KindClaude, Links: []session.WorkItemLink{
			{Provider: "gitea", Key: "git.example/O/R#5", URL: page, Role: session.LinkCreated, Title: "Old", State: "merged", At: "2026-12-01T00:00:00Z"},
			{Provider: "gitea", Key: "git.example/o/r#6", URL: "https://git.example/team-a/o/r/issues/6", Role: session.LinkWorking},
		}})
	}

	// Linking replaces the other server's item: role, title and state are the new item's.
	seed("sv1", oldPage)
	w, links := postLink(t, "sv1", `{"provider":"gitea","key":"git.example/o/r#5","role":"watching","title":"New"}`)
	if w.Code != http.StatusOK || len(links) != 2 || links[0].URL != newPage || links[0].Role != session.LinkWatching ||
		links[0].Title != "New" || links[0].State != "" || links[0].Key != "git.example/o/r#5" {
		t.Fatalf("replace: status=%d links=%+v", w.Code, links)
	}
	// The same server's link is kept as it is, its stronger role included.
	seed("sv2", newPage)
	if _, links := postLink(t, "sv2", `{"provider":"gitea","key":"git.example/o/r#5","role":"watching","title":"New"}`); len(links) != 2 ||
		links[0].Role != session.LinkCreated || links[0].Title != "Old" {
		t.Fatalf("same server: links=%+v, want the held link", links)
	}

	// A removal that names the other server leaves the link alone: by the page the caller is looking
	// at (a Gitea pull request's own page too), and by a bare number in the origin's repository.
	seed("sv3", oldPage)
	stubLinkForgeRepoAt(t, "git.example/o/r", "https://git.example/team-b/", nil)
	for _, body := range []string{
		`{"provider":"gitea","key":"git.example/o/r#5","remove":true,"url":"` + newPage + `"}`,
		`{"provider":"gitea","key":"git.example/o/r#5","remove":true,"url":"https://git.example/team-b/o/r/pulls/5"}`,
		`{"provider":"gitea","key":"#5","remove":true}`,
	} {
		if w, _ := postLink(t, "sv3", body); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "other_server") {
			t.Fatalf("%s: status=%d body=%s, want 409 other_server", body, w.Code, w.Body.String())
		}
	}
	if m, _ := session.ReadMeta("sv3"); len(m.Links) != 2 || len(m.Unlinked) != 0 {
		t.Fatalf("a refused removal changed the meta: %+v unlinked=%v", m.Links, m.Unlinked)
	}
	// Its own page, or the full key with no page or with one that says nothing, removes it.
	for _, url := range []string{oldPage, "", "https://elsewhere.example/o/r/issues/5"} {
		seed("sv3", oldPage)
		if w, links := postLink(t, "sv3", `{"provider":"gitea","key":"git.example/o/r#5","remove":true,"url":"`+url+`"}`); w.Code != http.StatusOK || len(links) != 1 {
			t.Fatalf("remove with url %q: status=%d links=%+v", url, w.Code, links)
		}
	}
	// So does a bare number under the link's own base.
	seed("sv3", oldPage)
	stubLinkForgeRepoAt(t, "git.example/o/r", "https://git.example/team-a", nil)
	if w, links := postLink(t, "sv3", `{"provider":"gitea","key":"#5","remove":true}`); w.Code != http.StatusOK || len(links) != 1 {
		t.Fatalf("bare number under the same base: status=%d links=%+v", w.Code, links)
	}
}

// A bare number is read off the origin the way the connected path reads it: an extra slash after
// the base path is dropped, one before it is not the base.
func TestSessionLinkBareRemovalReadsTheOriginAsTheConnectionDoes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubLinkForgeRepo(t, "", nil)
	for origin, want := range map[string]int{
		"https://git.example/gitlab//g/p.git": http.StatusOK,
		"https://git.example/gitlab/g/p.git/": http.StatusOK,
		"https://git.example//gitlab/g/p.git": http.StatusBadRequest,
		"https://git.example/gitlabs/g/p.git": http.StatusBadRequest,
	} {
		session.WriteMeta(session.Meta{Name: "fg5", Dir: "/wt/fg5", Kind: session.KindClaude, Links: []session.WorkItemLink{
			{Provider: "gitlab", Key: "git.example/g/p#5", URL: "https://git.example/gitlab/g/p/-/issues/5", Role: session.LinkWorking},
		}})
		stubLinkOrigin(t, origin)
		if w, _ := postLink(t, "fg5", `{"provider":"gitlab","key":"#5","remove":true}`); w.Code != want {
			t.Errorf("%s: status=%d, want %d", origin, w.Code, want)
		}
	}
}

// Two things of one request that name two servers change nothing: the connection can be replaced
// between the read the caller acts on and the write, or between the origin's match and the page.
func TestSessionLinkRefusesARequestThatNamesTwoServers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	page := func(base string) string { return "https://git.example" + base + "/o/r/issues/5" }
	seed := func(base string) {
		session.WriteMeta(session.Meta{Name: "tw1", Dir: "/wt/tw1", Kind: session.KindClaude, Links: []session.WorkItemLink{
			{Provider: "gitea", Key: "git.example/o/r#5", URL: page(base), Role: session.LinkCreated, Title: "Old"},
		}})
	}
	refused := func(what, body, base string) {
		t.Helper()
		if w, _ := postLink(t, "tw1", body); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "other_server") {
			t.Fatalf("%s: status=%d body=%s, want 409 other_server", what, w.Code, w.Body.String())
		}
		if m, _ := session.ReadMeta("tw1"); len(m.Links) != 1 || m.Links[0].URL != page(base) || m.Links[0].Role != session.LinkCreated || len(m.Unlinked) != 0 {
			t.Fatalf("%s: the meta changed: %+v unlinked=%v", what, m.Links, m.Unlinked)
		}
	}

	stubLinkForgeSite(t, map[string][2]string{"git.example": {"gitea", "https://git.example/team-c"}}, nil)
	seed("/team-a")
	refused("an addition from team-b's page, team-c connected by now",
		`{"provider":"gitea","key":"git.example/o/r#5","url":"`+page("/team-b")+`"}`, "/team-a")
	stubLinkForgeRepoAt(t, "git.example/o/r", "https://git.example/team-a", nil)
	refused("a bare addition, the connection replaced after the origin was matched", `{"provider":"gitea","key":"#5"}`, "/team-a")
	refused("a removal whose number and url disagree",
		`{"provider":"gitea","key":"#5","remove":true,"url":"`+page("/team-b")+`"}`, "/team-a")

	// The repository part of a page may be escaped too.
	for _, action := range []string{`,"remove":true`, ""} {
		refused("another server's page with an escaped repository"+action,
			`{"provider":"gitea","key":"git.example/o/r#5","url":"https://git.example/team-b/%6F/r/issues/5"`+action+`}`, "/team-a")
	}

	// A page longer than the 500 characters a link keeps still names its server.
	long := strings.Repeat("/"+strings.Repeat("b", 100), 5)
	refused("a removal from a page under a long base",
		`{"provider":"gitea","key":"git.example/o/r#5","remove":true,"url":"`+page(long)+`"}`, "/team-a")

	// The link found by the origin alone is replaced before the removal is written.
	stubLinkForgeRepo(t, "", nil)
	old := linkOriginOf
	t.Cleanup(func() { linkOriginOf = old })
	linkOriginOf = func(string) string {
		seed("/team-b")
		return "https://git.example/team-a/o/r.git"
	}
	refused("a bare removal racing a replacement", `{"provider":"gitea","key":"#5","remove":true}`, "/team-b")
}

// One base written two ways is one server.
func TestSessionLinkReadsAnEscapedBaseAsTheSameServer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubLinkForgeSite(t, map[string][2]string{"git.example": {"gitea", "https://git.example/%74eam-%c3%a9"}}, nil)
	session.WriteMeta(session.Meta{Name: "es1", Dir: "/wt/es1", Kind: session.KindClaude, Links: []session.WorkItemLink{
		{Provider: "gitea", Key: "git.example/o/r#5", URL: "https://git.example/team-%C3%A9/o/r/issues/5", Role: session.LinkCreated, Title: "Old"},
	}})
	if w, links := postLink(t, "es1", `{"provider":"gitea","key":"git.example/o/r#5","role":"watching"}`); w.Code != http.StatusOK ||
		len(links) != 1 || links[0].Role != session.LinkCreated || links[0].Title != "Old" {
		t.Fatalf("add: status=%d links=%+v, want the held link", w.Code, links)
	}
	if w, links := postLink(t, "es1", `{"provider":"gitea","key":"git.example/o/r#5","remove":true,"url":"https://git.example/%74eam-%c3%a9/o/r/issues/5"}`); w.Code != http.StatusOK || len(links) != 0 {
		t.Fatalf("remove: status=%d links=%+v", w.Code, links)
	}
	for _, c := range []struct {
		a, b string
		want bool
	}{{"/Team", "/team", false}, {"/a%2Bb", "/a+b", false}, {"/a%2bb", "/a%2Bb", true}, {"/a%2eb", "/a.b", true}, {"/a%2Fb", "/a/b", false}} {
		if got := sameForgeBase(c.a, c.b); got != c.want {
			t.Errorf("sameForgeBase(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// An addition that read the connection before it was replaced must not undo one made after.
func TestSessionLinkKeepsTheNewerLinkWhenTheConnectionChangedMeanwhile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const newer = "https://git.example/team-b/o/r/issues/5"
	seed := func(url string) {
		session.WriteMeta(session.Meta{Name: "nw1", Dir: "/wt/nw1", Kind: session.KindClaude, Links: []session.WorkItemLink{
			{Provider: "gitea", Key: "git.example/o/r#5", URL: url, Role: session.LinkReviewing, Title: "Newer"},
		}})
	}
	old := linkForgeSite
	t.Cleanup(func() { linkForgeSite = old })
	seed("https://git.example/team-a/o/r/issues/5")
	linkForgeSite = func(string) (string, string, error) {
		// The connection is replaced and another request links team-b's item right after this read.
		gitx.ForgeConnChanged("git.example")
		seed(newer)
		return "gitea", "https://git.example/team-a", nil
	}
	if w, _ := postLink(t, "nw1", `{"provider":"gitea","key":"git.example/o/r#5"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "forge_changed") {
		t.Fatalf("status=%d body=%s, want 409 forge_changed", w.Code, w.Body.String())
	}
	if m, _ := session.ReadMeta("nw1"); len(m.Links) != 1 || m.Links[0].URL != newer || m.Links[0].Title != "Newer" || m.Links[0].Role != session.LinkReviewing {
		t.Fatalf("links=%+v, want the newer link", m.Links)
	}
}

func TestForgeLinkBaseReadsAPageAsItsServerDoes(t *testing.T) {
	for _, c := range []struct {
		page, base string
		placed     bool
	}{
		{"https://git.example/team/o/widget.js/issues/5", "/team", true},
		{"https://git.example/team/o/widget%2Ejs/pulls/5", "/team", true},
		{"https://git.example/%74eam/%6F/WIDGET.js/issues/5", "/%74eam", true},
		{"https://git.example/o/widget.js/issues/5", "", true},
		// An escaped slash is no separator, and what a base may not hold is still refused.
		{"https://git.example/team%2Fo/widget.js/issues/5", "", false},
		{"https://git.example/team/o%2Fwidget.js/issues/5", "", false},
		{"https://git.example/te%2Eam/o/widget.js/issues/5", "", false},
		{"https://git.example/%2E%2E/o/widget.js/issues/5", "", false},
		{"https://git.example/xo/widget.js/issues/5", "", false},
		{"https://git.example/team/o/widget.js/issues/6", "", false},
	} {
		fk := session.ForgeLinkKey{Host: "git.example", Repo: "o/widget.js", Number: 5}
		base, placed := forgeLinkBase("gitea", fk, c.page)
		if placed != c.placed || placed && base != c.base {
			t.Errorf("%s: base=%q placed=%v, want %q %v", c.page, base, placed, c.base, c.placed)
		}
	}
}

// An origin the connected match does not take must not name a link once the fallback reads it.
func TestSessionLinkBareRemovalTakesNoOriginTheConnectionRefuses(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubLinkForgeRepo(t, "", nil)
	stubLinkOrigin(t, "https://git.example/t%65am/o/r.git")
	session.WriteMeta(session.Meta{Name: "fg6", Dir: "/wt/fg6", Kind: session.KindClaude, Links: []session.WorkItemLink{
		{Provider: "gitlab", Key: "git.example/o/r#5", URL: "https://git.example/team/o/r/-/issues/5", Role: session.LinkWorking},
	}})
	if w, _ := postLink(t, "fg6", `{"provider":"gitlab","key":"#5","remove":true}`); w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400", w.Code)
	}
	if m, _ := session.ReadMeta("fg6"); len(m.Links) != 1 || len(m.Unlinked) != 0 {
		t.Fatalf("links=%+v unlinked=%v, want the old link kept", m.Links, m.Unlinked)
	}
}
