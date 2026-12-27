package sessionx

// Session ↔ work item links (#3134): which tickets and PRs a session started from, works on,
// created, reviews or watches. The launch item stays Meta.WorkItem; everything else is
// Meta.Links, written here and nowhere else.
//
// Writers: POST /sessions/{name}/links (the link_work_item tool, and branch_name naming a
// branch after an item), a create from a session (the child inherits its parent's items as
// watching), the PR lookup of the session list (the branch's PR as working), and what the branch
// and PR name (session_inferred_links.go).

import (
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/forgehost"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

type linkReq struct {
	Provider string `json:"provider"`
	Key      string `json:"key"`
	Role     string `json:"role"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	Remove   bool   `json:"remove"`
}

// HandleSessionLink (POST /sessions/{name}/links) adds or, with remove, drops one link. A bare
// GitHub or Bitbucket number is qualified with the session's own repository, so an agent can
// say "45" about the repository it works in.
func HandleSessionLink(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	var req linkReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	m, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	forge := session.IsForgeLinkProvider(provider)
	var repo string
	// bases are the base paths of the forge server the request means, one per thing that names it
	// (the origin of a bare number, the url, the connection an addition's page is built from): a key
	// carries the host alone, and the host's connection may have been replaced by one at another
	// base path since the link was made, or while this request runs.
	var bases []string
	switch {
	case !forge:
		repo = linkRepoOf(m.Dir, provider)
	case session.IsBareForgeKey(req.Key):
		// Only a bare number needs the origin, and with it the connection store.
		var err error
		var base string
		if repo, base, err = linkForgeRepoOf(m.Dir, provider); err != nil && !req.Remove {
			httpx.WriteErr(w, http.StatusBadGateway, "store_failed", "cannot read the forge connections: "+err.Error())
			return
		}
		if p, known := forgeBasePath(base); known && repo != "" {
			bases = append(bases, p)
		}
	}
	key, ok := session.NormalizeLinkKey(provider, req.Key, repo)
	if !ok && forge && req.Remove && repo == "" {
		// The origin no longer names the forge (disconnected, or the store unreadable): a bare
		// number still removes the one link of this session it can only mean.
		// The launch item is left out: it cannot be removed anyway.
		var base string
		if key, base, ok = heldForgeKey(m.Links, provider, req.Key, linkOriginOf(m.Dir)); ok {
			bases = append(bases, base)
		}
	}
	if !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_key",
			"provider must be github, jira, bitbucket, gitlab or gitea, and key owner/repo#N, #N inside that repository, PROJ-12, "+
				"or <host>/<path>#N (an issue; <host>/<path>!N for a GitLab merge request)")
		return
	}
	role := strings.ToLower(strings.TrimSpace(req.Role))
	if role == "" {
		role = session.LinkWorking
	}
	if !req.Remove && !session.ValidLinkRole(role) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_role", "role must be working, reviewing, watching or created")
		return
	}
	fk, isForgeKey := session.ParseForgeLinkKey(provider, key)
	if isForgeKey {
		// Read before linkURL clips it: a page under a long base would lose its number.
		if base, placed := forgeLinkBase(provider, fk, strings.TrimSpace(req.URL)); placed {
			bases = append(bases, base)
		}
	}
	pageURL := linkURL(req.URL)
	// A forge's page is built from its connection and never taken from the caller: the Console
	// cannot vet a host of the member's own by name, only that the page belongs to the key. A
	// removal needs no connection: unlinking must work after the forge is disconnected.
	generation := gitx.ForgeGeneration() // before the connection is read
	if forge && !req.Remove {
		var status int
		var code, msg string
		if pageURL, status, code, msg = forgeLinkPage(provider, key); status != 0 {
			httpx.WriteErr(w, status, code, msg)
			return
		}
		if base, placed := forgeLinkBase(provider, fk, pageURL); placed {
			bases = append(bases, base)
		}
	}
	for _, base := range bases {
		if !sameForgeBase(base, bases[0]) {
			httpx.WriteErr(w, http.StatusConflict, "other_server",
				"nothing was changed: the request names "+key+" on two servers ("+bases[0]+"/ and "+base+"/ on "+fk.Host+"); "+
					"the host's connection may have changed, so read the item again, or give the full key without a url")
			return
		}
	}
	changed, found := false, false
	launched := ""    // the page of the launch item, when that is another server's item of this key
	outdated := false // an addition whose connection was replaced before it could replace a link
	elsewhere := ""   // the page of a link a removal left alone: it is to another server's item
	m, _ = UpdateSessionMeta(name, func(m *session.Meta) bool {
		found = true
		moved := -1
		if len(bases) > 0 {
			moved = otherServerLink(m.Links, provider, key, bases[0])
		}
		if req.Remove {
			if moved >= 0 {
				elsewhere = m.Links[moved].URL
				return false
			}
			changed = session.RemoveLink(m, provider, key)
			return changed
		}
		if m.WorkItem != nil && len(bases) > 0 {
			// What the session was started for is never replaced, and one key is one link.
			if launch := session.LinksOf(*m)[:1]; otherServerLink(launch, provider, key, bases[0]) == 0 {
				launched = launch[0].URL
				return false
			}
		}
		if moved >= 0 && gitx.ForgeGeneration() != generation {
			// The held link may be the newer one, made after the connection this page was built from was
			// replaced. The counter, not the connection itself: this lock is every session's, and the
			// store can make its reader wait.
			outdated = true
			return false
		}
		// Linking an item by hand undoes an earlier removal of it.
		forgot := session.ForgetUnlinked(m, provider, key)
		link := session.WorkItemLink{
			Provider: provider, Key: key, Role: role,
			Title: clipRunes(strings.TrimSpace(req.Title), 300), URL: pageURL,
			At: time.Now().UTC().Format(time.RFC3339),
		}
		if moved >= 0 {
			// Replaced, not kept beside it: a session holds one link per key everywhere (the Control
			// Plane's mirror has it as its primary key), and no connection reads the old item now.
			m.Links[moved], changed = link, true
		} else {
			changed = session.AddLink(m, link) || forgot
		}
		return changed
	})
	if !found {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	if outdated {
		httpx.WriteErr(w, http.StatusConflict, "forge_changed",
			"nothing was changed: a forge connection was changed while the link was made; try again")
		return
	}
	if launched != "" {
		httpx.WriteErr(w, http.StatusConflict, "other_server",
			"nothing was changed: this session was started for the item "+key+" of another server ("+launched+")")
		return
	}
	if elsewhere != "" {
		httpx.WriteErr(w, http.StatusConflict, "other_server",
			"this session's link to "+key+" is to an item on another server ("+elsewhere+"), so it was not removed; "+
				"to remove it, give the full key without a url")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, linkResp{Name: name, Changed: changed, Links: linksOrEmpty(session.LinksOf(m))})
}

// linkResp is POST /sessions/{name}/links's answer: the session's links after the call.
type linkResp struct {
	Name    string                 `json:"name"`
	Changed bool                   `json:"changed"`
	Links   []session.WorkItemLink `json:"links"`
}

func linksOrEmpty(l []session.WorkItemLink) []session.WorkItemLink {
	if l == nil {
		return []session.WorkItemLink{}
	}
	return l
}

// linkURL keeps an https URL with no userinfo, clipped; anything else is dropped. The Console
// decides per provider what it will actually open.
func linkURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return clipRunes(u.String(), 500)
}

// linkForgeRepoOf is replaced in tests: "<host>/<path>" of dir's origin on a forge connected as
// provider and that connection's base URL, "" when the origin is elsewhere. err is a connection
// store that cannot be read, which is not "on no forge".
var linkForgeRepoOf = forgeRepoForProvider

func forgeRepoForProvider(dir, provider string) (repo, base string, err error) {
	if dir == "" {
		return "", "", nil
	}
	origin, ok := gitx.GitOriginURL(dir)
	if !ok {
		return "", "", nil
	}
	kind, host, repo, base, err := gitx.ForgeOriginSite(origin)
	if err != nil || kind != provider {
		return "", "", err
	}
	return host + "/" + repo, base, nil
}

// linkOriginOf is replaced in tests: dir's origin URL, "" when it has none.
var linkOriginOf = func(dir string) string {
	if dir == "" {
		return ""
	}
	origin, _ := gitx.GitOriginURL(dir)
	return origin
}

// heldForgeKey is the key of the one forge link in links that a bare number names ("#5", "!5",
// "5" as #5) in the repository origin points at, and the base path that link is under. Without the connection the origin cannot be
// matched to a base URL, so each link's own page (which forgeLinkPage built from the base it was
// linked under) gives its repository's whole URL, and that must be the origin's: a link to
// another repository with the same number, or one whose page does not place it, is never taken.
// ok is false when none matches, or more than one does, which needs the full key.
func heldForgeKey(links []session.WorkItemLink, provider, bare, origin string) (key, linkBase string, ok bool) {
	u, err := url.Parse(gitx.SSHToHTTPS(strings.TrimSpace(origin)))
	if origin == "" || err != nil || u.Scheme != "https" || u.Host == "" {
		return "", "", false
	}
	originHost := forgehost.Canon(u.Host)
	bare = strings.TrimSpace(bare)
	if !strings.HasPrefix(bare, "#") && !strings.HasPrefix(bare, "!") {
		bare = "#" + bare
	}
	for _, l := range links {
		if !strings.EqualFold(l.Provider, provider) || !strings.HasSuffix(l.Key, bare) {
			continue
		}
		fk, ok := session.ParseForgeLinkKey(provider, l.Key)
		if !ok || fk.Host != originHost {
			continue
		}
		// The base path as the connection spelt it, the repository without case, as the origin
		// match (gitx.ForgeOriginSite) reads them: "/Team" is another application than "/team".
		base, placed := forgeLinkBase(provider, fk, l.URL)
		if !placed {
			continue
		}
		repo, under := gitx.ForgeRepoPath(base, u.EscapedPath())
		if !under || !strings.EqualFold(repo, fk.Repo) {
			continue
		}
		if key != "" {
			return "", "", false
		}
		key, linkBase = l.Key, base
	}
	return key, linkBase, key != ""
}

// forgeLinkBase is the escaped base path ("" or "/gl", as the page spells it) a forge link's page is
// under; ok is false when page is not the page of fk under some base on fk's host.
func forgeLinkBase(provider string, fk session.ForgeLinkKey, page string) (base string, ok bool) {
	u, err := url.Parse(page)
	if err != nil || u.Scheme != "https" || u.User != nil || forgehost.Canon(u.Host) != fk.Host {
		return "", false
	}
	// The page's path under an empty base: "/<repo>/-/issues/N" and the like. The Console names a
	// Gitea pull request by its own page, …/pulls/N, where a link has …/issues/N.
	tails := []string{forgeItemPage(provider, "", fk)}
	if provider == session.LinkGitea {
		tails = append(tails, "/"+fk.Repo+"/pulls/"+strconv.Itoa(fk.Number))
	}
	// Segment by segment, each decoded on its own: an escaped character of the repository is that
	// character, while an escaped slash never makes two segments. The base is cut off as written, so
	// what ValidForgeBasePath refuses in it stays refused.
	segs := strings.Split(u.EscapedPath(), "/")
	for _, tail := range tails {
		want := strings.Split(tail, "/")[1:]
		cut := len(segs) - len(want)
		if cut < 1 {
			continue
		}
		if slices.EqualFunc(segs[cut:], want, func(seg, w string) bool {
			dec, err := url.PathUnescape(seg)
			return err == nil && strings.EqualFold(dec, w)
		}) {
			base = strings.Join(segs[:cut], "/")
			return base, gitx.ValidForgeBasePath(base)
		}
	}
	return "", false
}

// forgeBasePath is a connection's base URL as forgeLinkBase answers one.
func forgeBasePath(base string) (path string, ok bool) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "", false
	}
	path = strings.TrimRight(u.EscapedPath(), "/")
	return path, gitx.ValidForgeBasePath(path)
}

// sameForgeBase compares two base paths (valid ones, see gitx.ValidForgeBasePath) as a server reads
// them: however they are escaped, and with the path's own case.
func sameForgeBase(a, b string) bool { return plainEscapes(a) == plainEscapes(b) }

// plainEscapes spells an escaped path one way: an unreserved character written as a percent-escape
// is that character (RFC 3986 6.2.2), and an escape's digits are upper case. For comparing only: the
// connection matches an origin to the base as it is written.
func plainEscapes(path string) string {
	return pathEscapeRe.ReplaceAllStringFunc(path, func(esc string) string {
		n, _ := strconv.ParseUint(esc[1:], 16, 8)
		if c := byte(n); c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			return string(rune(c))
		}
		return strings.ToUpper(esc)
	})
}

var pathEscapeRe = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)

// otherServerLink is the index of the link in links that has provider/key but whose page is under
// another base path than base: the host's connection was replaced since, and the same key there
// names another item. -1 when there is none, or when the link's page does not say (one that cannot
// be placed is taken as the key's, which is all it names).
func otherServerLink(links []session.WorkItemLink, provider, key, base string) int {
	for i, l := range links {
		if !session.SameLinkItem(l, provider, key) {
			continue
		}
		fk, ok := session.ParseForgeLinkKey(provider, l.Key)
		if !ok {
			return -1
		}
		if held, placed := forgeLinkBase(provider, fk, l.URL); placed && !sameForgeBase(held, base) {
			return i
		}
		return -1
	}
	return -1
}

// linkForgeSite is replaced in tests: the kind and web base URL of the forge connected at host.
var linkForgeSite = watchForgeSite

// forgeLinkPage is the page of a forge item: the connection's base URL, the repository path and
// the item's place in it. status is non-zero, with the error to answer, when the key's host has
// no connection of provider's kind or the store cannot be read.
func forgeLinkPage(provider, key string) (page string, status int, code, msg string) {
	fk, ok := session.ParseForgeLinkKey(provider, key)
	if !ok {
		return "", http.StatusBadRequest, "bad_key", "not a " + provider + " key: " + key
	}
	kind, base, err := linkForgeSite(fk.Host)
	if err != nil {
		// A store that cannot be read just now says nothing about the connection.
		return "", http.StatusBadGateway, "store_failed", "cannot read the forge connections: " + err.Error()
	}
	if kind != provider {
		return "", http.StatusBadRequest, "not_connected",
			"no " + forgeLabel(provider) + " is connected at " + fk.Host + " (Settings > Connections)"
	}
	return forgeItemPage(provider, base, fk), 0, "", ""
}

// forgeItemPage is the web page of fk under base: GitLab's …/-/issues/N and …/-/merge_requests/N,
// Gitea's …/issues/N, which Gitea redirects to …/pulls/N for a pull request. The path's segments
// are plain (session.ParseForgeLinkKey), so they need no escaping.
func forgeItemPage(provider, base string, fk session.ForgeLinkKey) string {
	page := strings.TrimRight(base, "/") + "/" + fk.Repo
	n := strconv.Itoa(fk.Number)
	switch {
	case fk.MR:
		return page + "/-/merge_requests/" + n
	case provider == session.LinkGitLab:
		return page + "/-/issues/" + n
	}
	return page + "/issues/" + n
}

// forgeLabel is the forge's name in a message.
func forgeLabel(provider string) string {
	if provider == session.LinkGitLab {
		return "GitLab"
	}
	return "Gitea / Forgejo"
}

// linkRepoOf is replaced in tests: the origin parse reaches gitx's internal-host dependency,
// which only package main wires.
var linkRepoOf = repoForProvider

// repoForProvider is the "owner/name" of dir's origin on provider's host ("<host>/<path>" for a
// forge kind), "" when the origin is elsewhere or unreadable.
func repoForProvider(dir, provider string) string {
	if dir == "" {
		return ""
	}
	origin, ok := gitx.GitOriginURL(dir)
	if !ok {
		return ""
	}
	switch provider {
	case "github":
		return gitx.GitHubRepoOf(origin)
	case "bitbucket":
		return gitx.BitbucketRepoOf(origin)
	case gitx.ForgeGitLab, gitx.ForgeGitea:
		// "<host>/<path>": a forge's repository is named with its host, which the path alone
		// cannot tell apart when two forges are connected.
		if kind, host, repo := gitx.ForgeRepoOf(origin); kind == provider {
			return host + "/" + repo
		}
	}
	return ""
}

// applyCreateLinks sets a new session's links: a moved session keeps the source's (carried in
// the request by moveCreateReq), any other inherits its parent's (inheritLinks).
func applyCreateLinks(meta *session.Meta, req *CreateReq) {
	// The launch item's last seen state goes with it: without it a launch PR merged before the
	// move would lose its done mark, and one merged after it would not be news to the target.
	if meta.WorkItem != nil {
		meta.WorkItemState, meta.WorkItemFacts = req.workItemState, req.workItemFacts
		meta.WorkItemSince = req.workItemSince
	}
	if len(req.links) > 0 || len(req.unlinked) > 0 {
		meta.Links, meta.Unlinked = req.links, req.unlinked
		return
	}
	inheritLinks(meta)
}

// inheritLinks gives a session-spawned child its parent's items as watching, unless the child
// was started for an item of its own. Best effort: a parent whose meta cannot be read gives
// nothing, and the child is created regardless.
func inheritLinks(child *session.Meta) {
	if child.OriginSession == "" || child.WorkItem != nil {
		return
	}
	parent, ok := session.ReadMeta(child.OriginSession)
	if !ok {
		return
	}
	// Links are stamped in UTC like every other writer, but CreatedAt is in local time. Re-format
	// the same instant rather than stamping now; an unparsable CreatedAt falls back to now.
	at := time.Now().UTC()
	if t, err := time.Parse(time.RFC3339, child.CreatedAt); err == nil {
		at = t.UTC()
	}
	for _, l := range session.InheritedLinks(parent, at.Format(time.RFC3339)) {
		session.AddLink(child, l)
	}
}

// recordBranchPRsMu serializes recordBranchPRs, and its feeding of the PR engine with the PR
// feedback tick's (observePRRead); see there.
var recordBranchPRsMu sync.Mutex

// recordBranchPRs links each session to the PR of the branch it is on, as working: whoever is
// on a PR's head branch is the one its CI and review feedback is for, whether they opened it or
// took it over. Recording it keeps the PR on the row after the session moves to another branch.
// A child that shares its parent's working copy is on the parent's branch without working on
// it (a reviewer, typically), so it only watches. The PR's state is recorded on the link too, so
// a row can tell a merged PR from one still in flight after the session has left its branch,
// and so are its merge conditions (prLinkFacts), so a board can tell its lane after that too. Only
// metas that lack the link, hold an older state or have facts due (session.PRFactsDue) are
// written, so a steady list writes nothing between refreshes.
//
// One poll at a time, from recording a state to feeding the PR notices (syncPRNotices): a poll that
// recorded a merge before the other had fed it would otherwise let that one read the recorded merge
// as history and baseline it, so the merge would never be told.
func recordBranchPRs(sessions []session.Session, now time.Time) {
	recordBranchPRsMu.Lock()
	defer recordBranchPRsMu.Unlock()
	dirOf := make(map[string]string, len(sessions))
	for _, s := range sessions {
		dirOf[s.Name] = s.Dir
	}
	noteRowPRReads(sessions)
	var notices []prNoticeHold
	// While the watch state cannot be read the engine takes no notice input
	// (watch.Engine.TakesBuiltins), and a merge or close recorded on the link now would be history
	// to the poll after the read passes (tellClosesNow).
	eng := prNoticesEngine()
	takes := eng.TakesBuiltins()
	var toldNow map[watch.SubjectID]bool
	if !takes {
		toldNow = tellClosesNow(sessions, dirOf, now)
	}
	for i := range sessions {
		s := &sessions[i]
		if s.PR == nil || s.PR.Number <= 0 {
			continue
		}
		provider, key, ok := prLinkKey(s.PR)
		if !ok {
			continue
		}
		role := session.LinkWorking
		if s.OriginSession != "" && dirOf[s.OriginSession] == s.Dir {
			role = session.LinkWatching
		}
		state := prLinkState(s.PR)
		facts := prLinkFacts(s.PR)
		cur, held := heldLink(s.Links, provider, key)
		if held && linkOfAnotherServer(cur, provider, s.PR) {
			continue // this read is another item's: the link keeps what it has
		}
		// An answer older than the read the link holds says nothing new and must not prompt a
		// notice or a write (session.PRReadStale).
		if held && (session.PRReadStale(cur.Facts, facts) || prReadBeforeLaunch(s.PR, cur, now)) {
			continue
		}
		// An answer older than one the engine already took (observePRRead) is not fed, so it must
		// not be recorded either: a merge recorded here but never observed by a PR notice made on
		// this poll would be baselined as history on the next. The hold still goes to the notices,
		// or its subscription would be retired.
		subject := prSubject(provider, key, s.PR)
		behind := prReadIsLate(subject, s.PR) || (held && prReadBehind(eng, subject, s.PR.ObservedAt))
		if held && !takes && (cur.State != state || prClosedAnew(provider, s.PR, cur)) {
			if kind, _ := prNotice(provider, s.PR, role, cur, now); (kind == prMergedNotice || kind == prClosedNotice) &&
				!toldNow[subject] {
				continue // facts included: they are one read with the state, tried again next poll
			}
		}
		// Told only about a PR the row still holds: a PR removed by hand is no longer the
		// session's, and a PR seen for the first time is linked on this poll and told from the next.
		// Only the session working on it is told, not a child watching from a shared copy.
		if held && role == session.LinkWorking {
			notices = append(notices, prNoticeHold{name: s.Name, provider: provider, key: key, link: cur, pr: s.PR})
		}
		if behind {
			continue
		}
		if held {
			carryUnreadReview(facts, cur.Facts, s.PR)
		}
		// Already linked at this role or above, with this state: nothing to write. A weaker link
		// (watching from when the copy was shared, reviewing before the session took the branch
		// over) goes through AddLink, which raises it; an unknown role from a hand-edited meta
		// ranks lowest.
		// The launch item keeps its role; only its state is recorded (Meta.WorkItemState).
		if held && cur.State == state && (cur.Role == session.LinkStarted ||
			session.LinkRoleRank(cur.Role) >= session.LinkRoleRank(role)) &&
			(facts == nil || !session.PRFactsDue(cur.Facts, *facts)) {
			continue
		}
		l := session.WorkItemLink{Provider: provider, Key: key, Role: role, URL: linkURL(s.PR.URL), At: now.UTC().Format(time.RFC3339), State: state}
		// A PR unlinked by hand stays unlinked. Checked on the meta itself: the wire does not carry
		// the removals, so such a row costs one meta read per poll and no write.
		if m, wrote := UpdateSessionMeta(s.Name, func(m *session.Meta) bool {
			if session.IsUnlinked(*m, provider, key) {
				return false
			}
			// The link may have been made under another base path since the check above.
			if cur, ok := heldLink(session.LinksOf(*m), provider, key); ok && linkOfAnotherServer(cur, provider, s.PR) {
				return false
			}
			added := session.AddLink(m, l)
			return session.RecordPRRead(m, provider, key, state, facts) || added
		}); wrote {
			s.Links = session.LinksOf(m)
		}
	}
	// A poll that began without the engine taking input kept only part of what it must feed, and
	// the engine's retry read may pass before this line: SyncBuiltins would then retire the
	// notices this poll merely did not feed. The next poll, which begins with the read passed,
	// syncs them.
	if !takes {
		return
	}
	syncPRNotices(notices, now)
}

// noteRowPRReads takes the rows' PR reads into their close records before any row is judged: one
// poll can hold two reads of a PR that show different states or close times, and they are taken in
// the order they were sent, whatever the order of the rows.
func noteRowPRReads(sessions []session.Session) {
	type read struct {
		subject       watch.SubjectID
		provider, key string
		pr            *branchpr.PR
	}
	var reads []read
	for _, s := range sessions {
		if s.PR == nil {
			continue
		}
		if provider, key, ok := prLinkKey(s.PR); ok {
			reads = append(reads, read{prSubject(provider, key, s.PR), provider, key, s.PR})
		}
	}
	sort.SliceStable(reads, func(i, j int) bool { return reads[i].pr.ObservedAt.Before(reads[j].pr.ObservedAt) })
	bySubject := map[watch.SubjectID][]*branchpr.PR{}
	for _, r := range reads {
		bySubject[r.subject] = append(bySubject[r.subject], r.pr)
	}
	// Every recorded time first: a read noted before would give the record its own.
	for _, r := range reads {
		recallPRCloseTime(r.subject, r.pr, bySubject[r.subject], func() (links []session.WorkItemLink) {
			for _, s := range sessions {
				if l, ok := heldLink(s.Links, r.provider, r.key); ok {
					links = append(links, l)
				}
			}
			return links
		})
	}
	for _, r := range reads {
		notePRRead(r.subject, r.pr)
	}
}

// tellClosesNow tells, while the watch engine takes no notice input, each merge or close
// this poll would record on a working link, to the holder the engine would name (prHoldBefore),
// as recordWatchedLinkStates tells one. It reports, per PR, whether the notice is in the outbox:
// only then may the poll record the change, which might otherwise never be told (the link
// unlinked or its session deleted before the read passes). The once key is the one the engine's
// notice uses, so the two never both tell it: GitHub's close time is stable, and any other provider's
// close is keyed by the version both share (settlePRCloseID). One
// that may have been told under a version nobody can know now (canTellPRCloseNow) is left unrecorded
// for the engine to tell.
func tellClosesNow(sessions []session.Session, dirOf map[string]string, now time.Time) map[watch.SubjectID]bool {
	type cand struct {
		hold prNoticeHold
		row  *session.Session
	}
	var cands []cand
	for i := range sessions {
		s := &sessions[i]
		if s.PR == nil || s.PR.Number <= 0 || (s.OriginSession != "" && dirOf[s.OriginSession] == s.Dir) {
			continue
		}
		provider, key, ok := prLinkKey(s.PR)
		if !ok {
			continue
		}
		cur, held := heldLink(s.Links, provider, key)
		if !held || linkOfAnotherServer(cur, provider, s.PR) || session.PRReadStale(cur.Facts, prLinkFacts(s.PR)) ||
			(cur.State == prLinkState(s.PR) && !prClosedAnew(provider, s.PR, cur)) {
			continue
		}
		if kind, _ := prNotice(provider, s.PR, session.LinkWorking, cur, now); (kind == prMergedNotice || kind == prClosedNotice) &&
			canTellPRCloseNow(prSubject(provider, key, s.PR), s.PR) {
			cands = append(cands, cand{prNoticeHold{name: s.Name, provider: provider, key: key, link: cur, pr: s.PR}, s})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return prHoldBefore(cands[i].hold, cands[j].hold) })
	told := map[watch.SubjectID]bool{}
	for _, c := range cands {
		subject := prSubject(c.hold.provider, c.hold.key, c.hold.pr)
		if _, done := told[subject]; done {
			continue
		}
		kind, _ := prNotice(c.hold.provider, c.hold.pr, session.LinkWorking, c.hold.link, now)
		told[subject] = tellPRClose(c.row, kind, c.hold.provider, c.hold.key, c.hold.pr)
	}
	return told
}

// prLinkKey is the provider and inbox key of a PR. github.com and bitbucket.org PRs are read from
// their URL (github.com/o/r/pull/N, bitbucket.org/w/r/pull-requests/N); a forge's from its
// provider and repository (branchpr.PR.Repo), under its URL's host.
func prLinkKey(pr *branchpr.PR) (provider, key string, ok bool) {
	u, err := url.Parse(pr.URL)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return "", "", false
	}
	if pr.Provider != "" {
		return forgePRLinkKey(pr, u.Host)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 {
		return "", "", false
	}
	switch {
	case u.Host == "github.com" && parts[2] == "pull":
		provider = "github"
	case u.Host == "bitbucket.org" && parts[2] == "pull-requests":
		provider = "bitbucket"
	default:
		return "", "", false
	}
	key, ok = session.NormalizeLinkKey(provider, parts[0]+"/"+parts[1]+"#"+parts[3], "")
	return provider, key, ok
}

// forgePRLinkKey is "<host>/<path>!N" for a GitLab merge request and "<host>/<path>#N" for a Gitea
// / Forgejo pull request, the shape a hand-made link and the inbox row of the same item have.
func forgePRLinkKey(pr *branchpr.PR, host string) (provider, key string, ok bool) {
	if !session.IsForgeLinkProvider(pr.Provider) || pr.Repo == "" || pr.Number <= 0 {
		return "", "", false
	}
	mark := "#"
	if pr.Provider == session.LinkGitLab {
		mark = "!"
	}
	key, ok = session.NormalizeLinkKey(pr.Provider, host+"/"+pr.Repo+mark+strconv.Itoa(pr.Number), "")
	return pr.Provider, key, ok
}

// linkOfAnotherServer reports a forge link whose page is under another base path than pr's: the
// host's connection was replaced since the link was made, and pr is another item under the same
// key (otherServerLink). A link whose page does not place it is taken as the key's.
func linkOfAnotherServer(l session.WorkItemLink, provider string, pr *branchpr.PR) bool {
	fk, ok := session.ParseForgeLinkKey(provider, l.Key)
	if !ok {
		return false
	}
	base, placed := forgeLinkBase(provider, fk, pr.URL)
	return placed && otherServerLink([]session.WorkItemLink{l}, provider, l.Key, base) == 0
}

// carryUnreadReview keeps the held answer on a requested change when this read says nothing of the
// reviews (branchpr.PR.ReviewUnread): "not read" is not "withdrawn". Ready is already false then.
func carryUnreadReview(f, held *session.PRFacts, pr *branchpr.PR) {
	if f != nil && held != nil && pr.ReviewUnread {
		f.ChangesRequested = held.ChangesRequested
	}
}

// heldLink is links' link to provider/key, and whether it holds one at all.
func heldLink(links []session.WorkItemLink, provider, key string) (session.WorkItemLink, bool) {
	for _, l := range links {
		if session.SameLinkItem(l, provider, key) {
			return l, true
		}
	}
	return session.WorkItemLink{}, false
}

// prLinkFacts are the merge conditions a PR link records, as of the read that answered them. nil
// when the answer carries no read time (only a PR built outside the cache): it is not recorded
// rather than stamped with now, because an answer the cache still holds through a provider outage
// is not a fresh one.
func prLinkFacts(pr *branchpr.PR) *session.PRFacts {
	if pr.ObservedAt.IsZero() {
		return nil
	}
	f := &session.PRFacts{
		ClosedAt: prClosedAtFact(pr),
		Checks:   pr.Checks, AwaitingApproval: pr.AwaitingApproval && pr.Checks == "pending",
		ChangesRequested: pr.ChangesRequested, Conflict: pr.Conflict,
		// Sub-second, so two reads sent within one second still order (session.PRReadStale).
		Ready: pr.Ready(), ObservedAt: pr.ObservedAt.UTC().Format(time.RFC3339Nano),
		Head: pr.Head, Unread: prUnread(pr),
	}
	// The snapshots recording reads are never the chip's displayed copy, so whether every pending
	// check is held (known only from the work-item panel's read) is asked of the cache here. The
	// facts are then as of that read: its time is later than the snapshot's, and a fact with no
	// later time would never be written (session.PRFactsDue).
	// The snapshot may call the checks none or green (a held workflow makes no check run), as the
	// chip's displayed copy does not: the facts take the read's whole answer, never ready.
	if at, held := heldPanelRead(pr); held {
		f.Checks, f.AwaitingApproval, f.Ready, f.ObservedAt = "pending", true, false, at.UTC().Format(time.RFC3339Nano)
	}
	return f
}

// prUnread is session.PRFacts.Unread of pr.
func prUnread(pr *branchpr.PR) string {
	var unread []string
	if pr.State != "open" && pr.State != "draft" {
		return ""
	}
	if pr.ChecksCount.ReadFailed && pr.Checks != "failure" { // one failed check settles it, however many were missed
		unread = append(unread, session.PRUnreadChecks)
	}
	if pr.Mergeable == "UNKNOWN" {
		unread = append(unread, session.PRUnreadConflict)
	}
	if pr.ReviewUnread {
		unread = append(unread, session.PRUnreadReviews)
	}
	return strings.Join(unread, ",")
}

// prClosedAtFact is the close time a link records (session.PRFacts.ClosedAt), only where it is the
// close itself (watch.RealCloseTime).
func prClosedAtFact(pr *branchpr.PR) string {
	if pr.State != "merged" && pr.State != "closed" {
		return ""
	}
	if provider, _, ok := prLinkKey(pr); !ok || !watch.RealCloseTime(provider) {
		return ""
	}
	return pr.ClosedAt
}

// heldPanelRead is the panel read that found pr's pending checks all held, when the cache of pr's
// provider has a newer one; replaced in tests like displayPR.
var heldPanelRead = func(pr *branchpr.PR) (time.Time, bool) {
	provider, key, ok := prLinkKey(pr)
	if !ok {
		return time.Time{}, false
	}
	repo, _, _ := strings.Cut(key, "#")
	switch provider {
	case "github":
		return sessionPRs.HeldRead(repo, pr)
	case "bitbucket":
		return sessionBBPRs.HeldRead(repo, pr)
	}
	return time.Time{}, false
}

// prLinkState is the state a PR link records: the provider's state, with an open draft told apart as
// the row's PR chip tells it.
func prLinkState(pr *branchpr.PR) string {
	if pr.State == "open" && pr.Draft {
		return "draft"
	}
	return pr.State
}
