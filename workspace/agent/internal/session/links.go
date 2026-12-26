package session

import (
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/forgehost"
)

// Links between a session and the work items it touches (#3134). Meta.WorkItem stays the one
// item a launch was started for, because the branch-name resolver renders from it; every other
// relation lives in Meta.Links. LinksOf merges the two for the wire.
//
// A key has the work-item inbox's shape, so a link and an inbox row name the same item without
// a translation table: "owner/repo#45" on GitHub and Bitbucket, "PROJ-12" on Jira. A self-hosted
// forge's key carries its host, since two forges can hold the same path: "<host>/<path>#45" for
// an issue (and a Gitea pull request), "<host>/<path>!45" for a GitLab merge request.

// The roles a link can have, strongest first. A session holds one link per item, and a weaker
// role never replaces a stronger one: a child that inherited an item as watching and then names
// its branch after it is working on it, but a session that opened a PR has created it however
// it later refers to it.
const (
	LinkStarted   = "started"
	LinkCreated   = "created"
	LinkWorking   = "working"
	LinkReviewing = "reviewing"
	LinkWatching  = "watching"
)

// The kinds an item can be recorded as; "" is not known, never "an issue".
const (
	ItemKindPR    = "pull_request"
	ItemKindIssue = "issue"
)

var linkRank = map[string]int{LinkStarted: 5, LinkCreated: 4, LinkWorking: 3, LinkReviewing: 2, LinkWatching: 1}

// ValidLinkRole reports whether role is one a caller may set. started is not: only a launch
// records it, through Meta.WorkItem.
func ValidLinkRole(role string) bool {
	return role != LinkStarted && linkRank[role] > 0
}

// maxLinkKey matches the launch item's key clip (cleanWorkItemRef): a key is an identifier, and
// anything longer is a paste gone wrong that would ride every session listing.
const maxLinkKey = 200

// LinkRoleRank orders roles as AddLink does: higher replaces lower. 0 for a role it does not know.
func LinkRoleRank(role string) int { return linkRank[role] }

// MaxLinks bounds Meta.Links. The meta is read by every session listing, and an agent that
// links in a loop must not be able to grow it without end.
const MaxLinks = 50

// WorkItemLink is one relation. Only non-confidential coordinates: the same fields the
// work-item cache may hold (ADR 0061 decision 2), never a body.
type WorkItemLink struct {
	Provider string `json:"provider"`
	Key      string `json:"key"`
	Role     string `json:"role"`
	Title    string `json:"title,omitempty"`
	URL      string `json:"url,omitempty"`
	At       string `json:"at,omitempty"`
	// Since is the time news about this item counts from when it is older than At: the original
	// launch's, on a session that was recreated, moved or forked (Meta.WorkItemSince). Never on the
	// wire: only the Agent decides what is news, and At stays what orders the holders of a PR.
	Since string `json:"-"`
	// Kind is ItemKindPR or ItemKindIssue when the launch named it, "" otherwise.
	Kind string `json:"kind,omitempty"`
	// State is the last state seen for a pull request link: "open", "draft", "merged" or
	// "closed" ("" = never seen, or not a pull request). The Agent reads a PR's state only while
	// a session is on its branch, so it is kept here for after the session has moved on.
	State string `json:"state,omitempty"`
	// Facts are the pull request's merge conditions when it was last observed (ADR 0143
	// decision 4); nil when never observed or not a pull request. Written with State, so a
	// stopped Workspace's mirror serves the same facts the running one does.
	Facts *PRFacts `json:"facts,omitempty"`
}

// PRFacts are a pull request's merge conditions as last observed. Only enumerations and a time
// (ADR 0061 decision 2): never a check name, a review thread or a reviewer.
type PRFacts struct {
	// Checks is the head commit's CI rollup: "success", "failure", "pending", or "" when nothing
	// ran, which must not read as green.
	Checks string `json:"checks,omitempty"`
	// AwaitingApproval says every pending check is a workflow held for a maintainer's approval, so
	// a card must not word the wait as running. Only ever set with Checks "pending".
	AwaitingApproval bool `json:"awaitingApproval,omitempty"`
	ChangesRequested bool `json:"changesRequested,omitempty"`
	Conflict         bool `json:"conflict,omitempty"`
	// Ready is the Agent's own branchpr.PR.Ready() verdict. A reader must not rebuild it from the
	// other facts: that would be a second definition of "ready to merge".
	Ready bool `json:"ready,omitempty"`
	// ClosedAt is when a merged or closed PR was closed, "" otherwise. A later one on a link
	// still recorded closed is a second close: the PR was reopened and closed or merged between two
	// reads. Bitbucket has no close time, so it is never set there.
	ClosedAt string `json:"closedAt,omitempty"`
	// ObservedAt is when the provider was asked for these facts (RFC3339, UTC). A card draws
	// "as of" from it, so it is never later than the read that produced the facts.
	ObservedAt string `json:"observedAt"`
	// Head is the commit these facts are of, "" when the read did not say.
	Head string `json:"head,omitempty"`
	// Unread names what this read could not tell ("checks", "conflict", "reviews", joined by commas):
	// the field for it above is then no answer. Only an open PR has any.
	Unread string `json:"unread,omitempty"`
}

// The values of PRFacts.Unread.
const (
	PRUnreadChecks   = "checks"
	PRUnreadConflict = "conflict"
	PRUnreadReviews  = "reviews"
)

// PRFactsRefresh is how stale a held ObservedAt may get while the facts themselves stay the same.
// The branch-PR cache re-reads an open PR every two minutes, and rewriting the meta on each read
// would write every PR session's meta that often for nothing but a newer time; a changed fact is
// written at once whatever this says.
const PRFactsRefresh = 10 * time.Minute

// validPRFacts reports whether f is one SetLinkFacts records: a known checks value and a
// readable observation time.
func validPRFacts(f PRFacts) bool {
	switch f.Checks {
	case "", "success", "failure", "pending":
	default:
		return false
	}
	_, err := time.Parse(time.RFC3339, f.ObservedAt)
	return err == nil
}

// observedTimes parses both observation times; ok is false when either cannot be read.
func observedTimes(held, f *PRFacts) (heldAt, at time.Time, ok bool) {
	heldAt, err1 := time.Parse(time.RFC3339, held.ObservedAt)
	at, err2 := time.Parse(time.RFC3339, f.ObservedAt)
	return heldAt, at, err1 == nil && err2 == nil
}

// PRReadStale reports whether f comes from a read sent before the one held came from. Two calls
// for one PR can be in flight at once (a list's background refresh and a watch's fetch) and
// answer out of order, so the later arrival can be the older read: neither its state nor its
// facts may replace the newer read's. Equal times are one call's answer, so not stale.
func PRReadStale(held, f *PRFacts) bool {
	if held == nil || f == nil {
		return false
	}
	heldAt, at, ok := observedTimes(held, f)
	return ok && at.Before(heldAt)
}

// PRFactsDue reports whether f should replace held while the link's state stays: nothing held
// yet, a fact that differs, or the same facts observed at least PRFactsRefresh later. Only a
// strictly later read is due, so a stale cache answer never overwrites a fresher one.
func PRFactsDue(held *PRFacts, f PRFacts) bool {
	if !validPRFacts(f) {
		return false
	}
	if held == nil {
		return true
	}
	heldAt, at, ok := observedTimes(held, &f)
	if !ok {
		return true // only the held time can be unreadable here: validPRFacts read f's
	}
	if !at.After(heldAt) {
		return false
	}
	same := held.Checks == f.Checks && held.AwaitingApproval == f.AwaitingApproval && held.ChangesRequested == f.ChangesRequested &&
		held.Conflict == f.Conflict && held.Ready == f.Ready && held.ClosedAt == f.ClosedAt &&
		held.Head == f.Head && held.Unread == f.Unread
	return !same || at.Sub(heldAt) >= PRFactsRefresh
}

// heldFacts is m's facts for provider/key, and whether m holds the item at all.
func heldFacts(m Meta, provider, key string) (*PRFacts, bool) {
	if m.WorkItem != nil && sameItem(WorkItemLink{Provider: m.WorkItem.Provider, Key: m.WorkItem.Key}, provider, key) {
		return m.WorkItemFacts, true
	}
	for _, l := range m.Links {
		if sameItem(l, provider, key) {
			return l.Facts, true
		}
	}
	return nil, false
}

// setLinkFacts replaces the held facts of provider/key with f. Replaced, never edited in place:
// links are copied between metas by value, and an edit through the shared pointer would change
// the other meta's facts too.
func setLinkFacts(m *Meta, provider, key string, f PRFacts) {
	f.AwaitingApproval = f.AwaitingApproval && f.Checks == "pending" // a wait is a kind of pending
	if m.WorkItem != nil && sameItem(WorkItemLink{Provider: m.WorkItem.Provider, Key: m.WorkItem.Key}, provider, key) {
		m.WorkItemFacts = &f
		return
	}
	for i := range m.Links {
		if sameItem(m.Links[i], provider, key) {
			m.Links[i].Facts = &f
			return
		}
	}
}

// RecordPRRead records one read of a pull request on m's link to provider/key (the launch item's
// going to Meta.WorkItemState and Meta.WorkItemFacts), and reports whether m changed. state is
// recorded as SetLinkState does; f, the read's facts, may be nil for a read with no time. State
// and facts are one observation, so they move together: a read older than the held facts
// (PRReadStale) writes neither, which keeps an old state from pairing with newer facts, and a
// read that moves the state renews the facts whatever PRFactsDue says, so a new state is never
// labelled with an older read's time.
func RecordPRRead(m *Meta, provider, key, state string, f *PRFacts) bool {
	held, ok := heldFacts(*m, provider, key)
	if !ok || PRReadStale(held, f) {
		return false
	}
	moved := SetLinkState(m, provider, key, state)
	if f == nil || !validPRFacts(*f) {
		return moved
	}
	if moved || PRFactsDue(held, *f) {
		setLinkFacts(m, provider, key, *f)
		return true
	}
	return false
}

// validLinkState reports whether state is one SetLinkState records.
func validLinkState(state string) bool {
	switch state {
	case "open", "draft", "merged", "closed":
		return true
	}
	return false
}

// SetLinkState records state on m's link to provider/key, and reports whether it changed. The
// launch item has no link of its own, so its state goes to Meta.WorkItemState. An unknown state
// is not recorded.
func SetLinkState(m *Meta, provider, key, state string) bool {
	if !validLinkState(state) {
		return false
	}
	if m.WorkItem != nil && sameItem(WorkItemLink{Provider: m.WorkItem.Provider, Key: m.WorkItem.Key}, provider, key) {
		if m.WorkItemState == state {
			return false
		}
		m.WorkItemState = state
		return true
	}
	for i := range m.Links {
		if sameItem(m.Links[i], provider, key) && m.Links[i].State != state {
			m.Links[i].State = state
			return true
		}
	}
	return false
}

var (
	jiraKeyRe   = regexp.MustCompile(`^[A-Z][A-Z0-9_]*-[1-9][0-9]*$`)
	repoKeyRe   = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[1-9][0-9]*$`)
	issueNumRe  = regexp.MustCompile(`^#?[1-9][0-9]*$`)
	linkProvRes = map[string]*regexp.Regexp{"github": repoKeyRe, "bitbucket": repoKeyRe, "jira": jiraKeyRe}
	// A forge item: <host>/<path>#N, or <host>/<path>!N for a GitLab merge request. The host may
	// carry a port or be a bracketed IPv6 address; the path is checked segment by segment
	// (validForgeLinkRepo). The same short form the forge watch sources take.
	forgeKeyRe     = regexp.MustCompile(`^(` + forgehost.Pattern + `)/([A-Za-z0-9._/-]+)([#!])([1-9][0-9]{0,9})$`)
	forgeBareRe    = regexp.MustCompile(`^([#!])?([1-9][0-9]{0,9})$`)
	forgeLinkSegRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// The forge kinds a link can name, spelled as gitx.ForgeGitLab and gitx.ForgeGitea (this package
// cannot import gitx, which imports it).
const (
	LinkGitLab = "gitlab"
	LinkGitea  = "gitea"
)

// maxForgeLinkKey bounds a forge key, host and number included. GitLab accepts a project path of
// up to 255 characters, which maxLinkKey alone would cut off before the host is even added.
const maxForgeLinkKey = 512

// IsBareForgeKey reports a forge number with no repository ("#45", "!45", "45"), which only the
// session's origin can qualify.
func IsBareForgeKey(key string) bool { return forgeBareRe.MatchString(strings.TrimSpace(key)) }

// IsForgeLinkProvider reports a self-hosted forge's provider, whose keys carry their host.
func IsForgeLinkProvider(provider string) bool {
	return provider == LinkGitLab || provider == LinkGitea
}

// ForgeLinkKey is a forge key taken apart.
type ForgeLinkKey struct {
	Host string // the server's host, as forgehost.Canon spells it
	Repo string // repository path under the connection's base URL
	// MR is a GitLab merge request (!N). A Gitea #N is an issue or a pull request alike: the two
	// share one number sequence there.
	MR     bool
	Number int
}

// ParseForgeLinkKey takes apart a key NormalizeLinkKey made for a forge provider, one it made
// before hosts were spelled one way ("host:08443/…") included.
func ParseForgeLinkKey(provider, key string) (ForgeLinkKey, bool) {
	if !IsForgeLinkProvider(provider) || len(key) > maxForgeLinkKey {
		return ForgeLinkKey{}, false
	}
	m := forgeKeyRe.FindStringSubmatch(key)
	if m == nil || (m[3] == "!" && provider != LinkGitLab) || !forgehost.Valid(m[1]) || !validForgeLinkRepo(provider, m[2]) {
		return ForgeLinkKey{}, false
	}
	n, err := strconv.Atoi(m[4])
	if err != nil {
		return ForgeLinkKey{}, false
	}
	return ForgeLinkKey{Host: forgehost.Canon(m[1]), Repo: m[2], MR: m[3] == "!", Number: n}, true
}

// validForgeLinkRepo mirrors gitx.ValidForgeRepo: owner/name on Gitea, group[/subgroup…]/name
// (up to 20 groups) on GitLab, plain segments only. The path goes into an API URL.
func validForgeLinkRepo(provider, repo string) bool {
	segs := strings.Split(repo, "/")
	most := 2
	if provider == LinkGitLab {
		most = 21
	}
	if len(segs) < 2 || len(segs) > most {
		return false
	}
	for _, s := range segs {
		if !forgeLinkSegRe.MatchString(s) || s == "." || s == ".." {
			return false
		}
	}
	return true
}

// NormalizeLinkKey returns key in the inbox's shape for provider, qualifying a bare GitHub or
// Bitbucket number ("45", "#45") with repo ("owner/name"), and a bare forge number ("#45", "!45"
// on GitLab) with repo ("<host>/<path>"). ok is false for a provider this does not know or a key
// that cannot be made into that shape — an unqualified number with no repo would collide across
// every repository.
func NormalizeLinkKey(provider, key, repo string) (string, bool) {
	provider, key = strings.ToLower(strings.TrimSpace(provider)), strings.TrimSpace(key)
	if IsForgeLinkProvider(provider) {
		return normalizeForgeLinkKey(provider, key, repo)
	}
	if len(key) > maxLinkKey {
		return "", false
	}
	re, known := linkProvRes[provider]
	if !known {
		return "", false
	}
	if provider == "jira" {
		key = strings.ToUpper(key)
	} else if issueNumRe.MatchString(key) {
		if repo == "" {
			return "", false
		}
		key = repo + "#" + strings.TrimPrefix(key, "#")
	}
	return key, re.MatchString(key)
}

// normalizeForgeLinkKey is NormalizeLinkKey for a forge. The host is spelled as the connection
// store keys it (forgehost.Canon); the path keeps its case for display (sameItem ignores it).
func normalizeForgeLinkKey(provider, key, repo string) (string, bool) {
	if len(key) > maxForgeLinkKey {
		return "", false
	}
	if m := forgeBareRe.FindStringSubmatch(key); m != nil {
		if repo == "" {
			return "", false
		}
		mark := m[1]
		if mark == "" {
			mark = "#"
		}
		key = repo + mark + m[2]
	}
	key = canonLinkKey(provider, key)
	_, ok := ParseForgeLinkKey(provider, key)
	return key, ok
}

// canonLinkKey is key with a forge's host in its one spelling (forgehost.Canon), any other
// provider's as it is. A meta can hold a key from before hosts were spelled one way, which names the
// item the new spelling does.
func canonLinkKey(provider, key string) string {
	if !IsForgeLinkProvider(strings.ToLower(provider)) {
		return key
	}
	host, rest, ok := strings.Cut(key, "/")
	if !ok {
		return key
	}
	return forgehost.Canon(host) + "/" + rest
}

// LinksOf is every link of m, the launch item first as started. A forge key's host is in its one
// spelling whatever the meta holds (canonLinkKey), so the Console and the Control Plane's mirror,
// which compare keys as text, never see two keys of one item.
func LinksOf(m Meta) []WorkItemLink {
	if m.WorkItem == nil && len(m.Links) == 0 {
		return nil
	}
	out := make([]WorkItemLink, 0, len(m.Links)+1)
	if wi := m.WorkItem; wi != nil {
		l := WorkItemLink{Provider: strings.ToLower(wi.Provider), Key: canonLinkKey(wi.Provider, wi.Key), Role: LinkStarted, Title: wi.Title, URL: wi.URL, Kind: wi.Kind, State: m.WorkItemState, Facts: m.WorkItemFacts}
		// A launch PR is read by number from the start, and that first read is judged against the
		// time the link was made: without one, an answer cached before the launch would be taken
		// and a merge after it would pass for history. Other launch items are never read unasked.
		if t, err := time.Parse(time.RFC3339, m.CreatedAt); wi.Kind == ItemKindPR && err == nil {
			l.At = t.UTC().Format(time.RFC3339)
		}
		if t, err := time.Parse(time.RFC3339, m.WorkItemSince); wi.Kind == ItemKindPR && err == nil {
			l.Since = t.UTC().Format(time.RFC3339)
		}
		out = append(out, l)
	}
	for _, l := range m.Links {
		if m.WorkItem != nil && sameItem(l, m.WorkItem.Provider, m.WorkItem.Key) {
			continue
		}
		if IsForgeLinkProvider(strings.ToLower(l.Provider)) {
			l.Key = canonLinkKey(l.Provider, l.Key)
			if slices.ContainsFunc(out, func(o WorkItemLink) bool { return sameItem(o, l.Provider, l.Key) }) {
				continue
			}
		}
		out = append(out, l)
	}
	return out
}

// sameItem compares case-insensitively on both parts: GitHub and Bitbucket owner/repo names are,
// and a Jira key is upper-cased by NormalizeLinkKey anyway, so "O/R#45" from a PR URL and
// "o/r#45" typed by an agent are one item. A forge's host is compared in its one spelling.
func sameItem(l WorkItemLink, provider, key string) bool {
	return strings.EqualFold(l.Provider, provider) && strings.EqualFold(canonLinkKey(provider, l.Key), canonLinkKey(provider, key))
}

// SameLinkItem is sameItem for callers outside the package.
func SameLinkItem(l WorkItemLink, provider, key string) bool { return sameItem(l, provider, key) }

// AddLink records l on m. It reports whether m changed: an item already held with an equal or
// stronger role only fills a missing title or URL, and the launch item is never duplicated.
func AddLink(m *Meta, l WorkItemLink) bool {
	if m.WorkItem != nil && sameItem(l, m.WorkItem.Provider, m.WorkItem.Key) {
		return false
	}
	for i := range m.Links {
		cur := &m.Links[i]
		if !sameItem(*cur, l.Provider, l.Key) {
			continue
		}
		changed := false
		if linkRank[l.Role] > linkRank[cur.Role] {
			cur.Role, cur.At, changed = l.Role, l.At, true
		}
		if cur.Title == "" && l.Title != "" {
			cur.Title, changed = l.Title, true
		}
		if cur.URL == "" && l.URL != "" {
			cur.URL, changed = l.URL, true
		}
		if cur.Kind == "" && l.Kind != "" {
			cur.Kind, changed = l.Kind, true
		}
		return changed
	}
	if len(m.Links) >= MaxLinks {
		return false
	}
	m.Links = append(m.Links, l)
	return true
}

// RemoveLink drops the link to provider/key. The launch item cannot be removed here: the
// branch-name resolver still renders from it. A removed item is also remembered in
// Meta.Unlinked, so the session list does not link the branch's PR again on its next poll.
func RemoveLink(m *Meta, provider, key string) bool {
	if m.WorkItem != nil && sameItem(WorkItemLink{Provider: m.WorkItem.Provider, Key: m.WorkItem.Key}, provider, key) {
		return false
	}
	changed := false
	if !IsUnlinked(*m, provider, key) {
		if len(m.Unlinked) >= MaxLinks {
			m.Unlinked = m.Unlinked[1:]
		}
		m.Unlinked = append(m.Unlinked, unlinkedEntry(provider, key))
		changed = true
	}
	// Every match: a meta can hold one forge item under two spellings of its host.
	kept := make([]WorkItemLink, 0, len(m.Links))
	for _, l := range m.Links {
		if !sameItem(l, provider, key) {
			kept = append(kept, l)
		}
	}
	if len(kept) < len(m.Links) {
		m.Links, changed = kept, true
	}
	return changed
}

// unlinkedEntry is provider/key as Meta.Unlinked holds it: a GitHub key bare, as metas written
// before other providers were recorded hold it, any other prefixed with its provider. The same
// owner/repo#N can exist on github.com and bitbucket.org, and removing one must not hide the
// other. A GitHub key never contains a colon, so it cannot read as a prefixed entry (a forge key
// may, for its host's port, but always behind its own prefix).
func unlinkedEntry(provider, key string) string {
	if p := strings.ToLower(provider); p != "github" {
		return p + ":" + canonLinkKey(p, key)
	}
	return key
}

// sameUnlinked compares an entry Meta.Unlinked holds with one unlinkedEntry made: the held one may
// spell a forge's host another way.
func sameUnlinked(held, entry string) bool {
	if p, key, ok := strings.Cut(held, ":"); ok && IsForgeLinkProvider(p) {
		held = unlinkedEntry(p, key)
	}
	return strings.EqualFold(held, entry)
}

// IsUnlinked reports whether provider/key was removed by hand (RemoveLink).
func IsUnlinked(m Meta, provider, key string) bool {
	e := unlinkedEntry(provider, key)
	for _, k := range m.Unlinked {
		if sameUnlinked(k, e) {
			return true
		}
	}
	return false
}

// ForgetUnlinked drops provider/key from Meta.Unlinked: linking an item again by hand undoes the
// removal.
func ForgetUnlinked(m *Meta, provider, key string) bool {
	e := unlinkedEntry(provider, key)
	// Every match, as RemoveLink: one left would keep the item unlinked.
	kept := make([]string, 0, len(m.Unlinked))
	for _, k := range m.Unlinked {
		if !sameUnlinked(k, e) {
			kept = append(kept, k)
		}
	}
	if len(kept) == len(m.Unlinked) {
		return false
	}
	m.Unlinked = kept
	return true
}

// LaunchItemSince is when m's launch item was first linked: the original launch's time on a
// successor, m's own creation otherwise.
func LaunchItemSince(m Meta) string {
	if m.WorkItemSince != "" {
		return m.WorkItemSince
	}
	return m.CreatedAt
}

// CarryWorkItems gives dst the launch item and links of src, with their last seen states and PR
// facts: a slot made again (recreate) or forked works on the same items. One helper, so a field
// added to the item record reaches both paths.
func CarryWorkItems(dst *Meta, src Meta) {
	dst.WorkItem, dst.WorkItemState, dst.WorkItemFacts = src.WorkItem, src.WorkItemState, src.WorkItemFacts
	if src.WorkItem != nil {
		dst.WorkItemSince = LaunchItemSince(src)
	}
	dst.Links, dst.Unlinked = src.Links, src.Unlinked
}

// InheritedLinks is what a child started by parent watches: the items the parent was started
// for or is working on. What the parent created or only watches is not the child's business.
func InheritedLinks(parent Meta, at string) []WorkItemLink {
	var out []WorkItemLink
	for _, l := range LinksOf(parent) {
		if l.Role == LinkStarted || l.Role == LinkWorking {
			out = append(out, WorkItemLink{Provider: l.Provider, Key: l.Key, Role: LinkWatching, Title: l.Title, URL: l.URL, Kind: l.Kind, At: at, State: l.State, Facts: l.Facts})
		}
	}
	return out
}

// PRsAllMerged reports a session whose own pull requests are all finished, at least one of them
// merged (#3131): the PRs it started from, worked on or created, as their links last recorded
// them. A PR it only reviews or watches is someone else's to finish. A PR link with no recorded
// state (one linked before states were) is not known to be finished, so it blocks; an item with
// no state that is not a PR (an issue, a ticket) neither counts nor blocks. A forge link
// with no state does not block, even a merge request: it can stay unread for good (a Gitea / Forgejo
// pull request linked by hand, a server disconnected), which would keep the offer away for good. Any other launch item with no
// state blocks only when the launch recorded it as a PR: one of unknown kind is taken as an issue,
// since blocking on it would stop every session launched from an issue. A PR launched before kinds
// were recorded can so be misjudged, and the offer is confirmed and restorable. The Console's prsAllMerged (sessionLinks.ts) reads the
// same rule off the row.
func PRsAllMerged(m Meta) bool {
	merged := false
	for _, l := range LinksOf(m) {
		if l.Role != LinkStarted && l.Role != LinkWorking && l.Role != LinkCreated {
			continue
		}
		switch l.State {
		case "merged":
			merged = true
		case "open", "draft":
			return false
		case "":
			if (l.Kind == ItemKindPR && !IsForgeLinkProvider(l.Provider)) || isPRURL(l.URL) {
				return false
			}
		}
	}
	return merged
}

// isPRURL reports a github.com or bitbucket.org pull request page, the URLs PR links carry.
func isPRURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 {
		return false
	}
	return u.Host == "github.com" && parts[2] == "pull" || u.Host == "bitbucket.org" && parts[2] == "pull-requests"
}
