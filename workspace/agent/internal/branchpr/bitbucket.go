package branchpr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
)

// Bitbucket Cloud has no batched lookup like GraphQL aliases, so a refresh asks once per
// repository: every branch of that repository due in the batch goes into one `q` filter, joined
// with OR. Calls then scale with the repositories sessions work in, not with the sessions.
//
// The budget is Bitbucket's 1000 requests an hour per account, shared with the work-item inbox.
// One refresh costs, per repository, ceil(branches/10) list calls plus one status call per open
// PR, and the main branch once an hour. An open PR is re-read every bitbucketOpenTTL (12 refreshes
// an hour), settled ones every settledTTL (6), so 10 repositories with 20 open PRs cost about
// (10+20)×12 = 360 calls an hour. Where the commit endpoint does not resolve a short hash, the
// status fallback makes that two calls per open PR: (10+40)×12 = 600. The conflict state is one
// conflicts call per open PR every bitbucketConflictTTL (4 an hour), which Bitbucket answers with a
// redirect, so two requests: 20×4×2 = 160 more. A PR asked by number (the PR feedback watch's
// held links) costs one call of its own per refresh instead of a share of a list call, plus the
// same status and conflict calls; the watch asks at most 5 per session a tick, with its notice
// switch on or off.

const (
	// bitbucketOpenTTL is GitHub's openTTL stretched for that budget: an open PR costs a status
	// call on every refresh, where GitHub answers its CI in the same single call.
	bitbucketOpenTTL = 5 * time.Minute
	// bitbucketMainTTL is how long a repository's main branch is trusted. It is asked so a
	// session on it does not show the release PR whose source it is, and it almost never moves.
	bitbucketMainTTL = time.Hour
	// bitbucketBranchesPerCall bounds one filter. The answer is a single page of the newest PRs
	// across those branches; a branch a full page leaves unanswered is asked again on its own.
	bitbucketBranchesPerCall = 10
	// bitbucketPageLen is that page.
	bitbucketPageLen = 50
	// bitbucketConflictTTL is how long an open PR's conflict state is trusted. Bitbucket answers it
	// only from a call of its own, and a conflict comes from the destination moving as often as
	// from a push; a new head re-reads it at once.
	bitbucketConflictTTL = 15 * time.Minute
	// bitbucketWatchedConflictTTL is the conflict interval of a PR a watch reads (ADR 0133 rule
	// 6.2): a watch on a conflict wants to hear sooner, at two requests per read.
	bitbucketWatchedConflictTTL = 5 * time.Minute
)

var (
	// errNotVisible is a 404: the repository is gone or this connection cannot see it, which
	// answers "no PR" like GitHub's NOT_FOUND.
	errNotVisible = errors.New("repository not visible")
	// errRefused is a 403. A connection made for cloning lacks the pull request scope, and that
	// will not change until it is reconnected, so the whole provider holds off.
	errRefused = errors.New("bitbucket refused the read")
	// errBadFilter is a 400 on the PR list: Bitbucket could not take the filter. With escaped
	// values that is expected to be one branch's odd name; a 400 for any other reason leaves the
	// branches it hits without a PR until it stops, rather than holding every row off.
	errBadFilter = errors.New("bitbucket could not parse the filter")
)

// NewBitbucket returns a cache that asks api.bitbucket.org. auth returns the whole Authorization
// value ("Bearer …" for OAuth, "Basic …" for an API token), "" when Bitbucket is not connected.
func NewBitbucket(auth func() (string, error)) *Cache {
	c := &Cache{
		Token:    auth,
		Endpoint: "https://api.bitbucket.org",
		Client:   redirectpolicy.Client(20 * time.Second),
		Async:    func(f func()) { go f() },
		entries:  map[Key]*entry{},
		batch:    batchSize,
		openTTL:  bitbucketOpenTTL,
		Label:    "bitbucket",
	}
	b := &bitbucket{c: c, main: map[string]mainEntry{}, conflicts: map[string]conflictEntry{}}
	c.fetch = b.fetch
	return c
}

type mainEntry struct {
	name string
	at   time.Time
}

// conflictEntry is an open PR's conflict state as read at head. at is the last successful read,
// which the TTL runs from; asked is the last time anyone wanted it, which pruning runs from, so a
// PR whose reads keep failing still keeps the state they fall back to.
type conflictEntry struct {
	head     string
	conflict bool
	at       time.Time
	asked    time.Time
	// tried is the last read that failed; the next waits out the TTL from it as well.
	tried time.Time
	// failed marks a state that the latest read could not confirm: still the chip's fallback,
	// but not known enough to call the PR mergeable.
	failed bool
}

type bitbucket struct {
	c         *Cache
	mu        sync.Mutex
	main      map[string]mainEntry
	conflicts map[string]conflictEntry // "workspace/slug#N"
}

// bbHit is a branch's PR with the commit its build statuses are read for.
type bbHit struct {
	pr   *PR
	head string
}

func (b *bitbucket) fetch(ctx context.Context, auth string, keys []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
	out, failed := map[Key]*PR{}, map[Key]bool{}
	byRepo := map[string][]Key{}
	var repos []string
	for _, k := range keys {
		if _, ok := byRepo[k.Repo]; !ok {
			repos = append(repos, k.Repo)
		}
		byRepo[k.Repo] = append(byRepo[k.Repo], k)
	}
	// detail reads what a list does not carry: the head commit's builds and the conflict state.
	detail := func(repo string, h bbHit) *PR {
		if h.pr.State == "open" && h.head != "" {
			r := b.checksFull(ctx, auth, repo, h.pr.Number, h.head)
			h.pr.Checks, h.pr.FailingChecks, h.pr.ChecksPending, h.pr.ChecksDigest = r.state, r.failing, r.pending, r.digest
			h.pr.ChecksCount, h.pr.ChecksCount.ReadFailed = r.count, r.readFailed
			conflict, known := b.conflictKnown(ctx, auth, repo, h.pr.Number, h.head)
			h.pr.Conflict = conflict
			// Mergeable is said only from a read: a failed one falls back to "no conflict" for the
			// chip, which must not become "mergeable" for a ready-to-merge notice.
			switch {
			case !known:
				h.pr.Mergeable = "UNKNOWN"
			case conflict:
				h.pr.Mergeable = "CONFLICTING"
			default:
				h.pr.Mergeable = "MERGEABLE"
			}
		}
		return h.pr
	}
	for _, repo := range repos {
		var ks []Key
		for _, k := range byRepo[repo] {
			if k.Number <= 0 {
				ks = append(ks, k)
				continue
			}
			h, ok, wait, err := b.pull(ctx, auth, repo, k.Number)
			switch {
			case err != nil && wait > 0:
				return nil, nil, wait, err
			case err != nil:
				failed[k] = true
				noteFailCause(ctx, k, err)
			case ok:
				out[k] = detail(repo, h)
			}
		}
		if len(ks) == 0 {
			continue // asked by number only: the main branch matters to branch keys alone
		}
		main, wait, err := b.mainBranch(ctx, auth, repo)
		if errors.Is(err, errNotVisible) {
			continue // no PR for any of its branches
		}
		if err != nil {
			if wait > 0 {
				return nil, nil, wait, err
			}
			markFailed(failed, ks)
			continue
		}
		var branches []Key
		for _, k := range ks {
			// The main branch is the base of everyone's PRs, not a feature branch.
			if k.Branch != main {
				branches = append(branches, k)
			}
		}
		for len(branches) > 0 {
			n := min(len(branches), bitbucketBranchesPerCall)
			chunk := branches[:n]
			branches = branches[n:]
			got, bad, wait, err := b.pulls(ctx, auth, repo, chunk)
			if err != nil {
				return nil, nil, wait, err
			}
			markFailed(failed, bad)
			for k, h := range got {
				out[k] = detail(repo, h)
			}
		}
	}
	return out, failed, 0, nil
}

func markFailed(failed map[Key]bool, keys []Key) {
	for _, k := range keys {
		failed[k] = true
	}
}

// mainBranch is repo's main branch, from a cache held for bitbucketMainTTL.
func (b *bitbucket) mainBranch(ctx context.Context, auth, repo string) (string, time.Duration, error) {
	now := time.Now()
	b.mu.Lock()
	e, ok := b.main[repo]
	b.mu.Unlock()
	if ok && now.Sub(e.at) < bitbucketMainTTL {
		return e.name, 0, nil
	}
	body, wait, err := b.get(ctx, auth, repoPath(repo)+"?fields=mainbranch.name")
	if err != nil {
		return "", wait, err
	}
	var r struct {
		Main *struct {
			Name string `json:"name"`
		} `json:"mainbranch"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return "", 0, fmt.Errorf("bitbucket answer: %w", err)
	}
	name := ""
	if r.Main != nil {
		name = r.Main.Name
	}
	b.mu.Lock()
	// Repositories no session works in any more go with the next answer.
	for k, old := range b.main {
		if now.Sub(old.at) >= bitbucketMainTTL {
			delete(b.main, k)
		}
	}
	b.main[repo] = mainEntry{name: name, at: now}
	b.mu.Unlock()
	return name, 0, nil
}

// pulls answers the newest PR of each branch in keys, all of one repository. failed are the
// branches Bitbucket could not answer this time; an error (with its wait) holds the whole
// provider off.
//
// Two answers are re-asked one branch at a time rather than taken for the whole chunk: a 400,
// which a single odd branch name causes and which would otherwise fail its nine neighbours on
// every refresh; and a full page, past which a branch's PR may lie, so that "absent" would read
// as "no PR" for a settledTTL.
func (b *bitbucket) pulls(ctx context.Context, auth, repo string, keys []Key) (map[Key]bbHit, []Key, time.Duration, error) {
	params := url.Values{
		"q":       {bitbucketFilter(keys)},
		"sort":    {"-created_on"},
		"pagelen": {strconv.Itoa(bitbucketPageLen)},
		// A PR object carries its whole description; only the row's columns are asked for.
		"fields": {"values." + strings.Join(bbPullFields, ",values.")},
	}
	body, wait, err := b.get(ctx, auth, repoPath(repo)+"/pullrequests?"+params.Encode())
	switch {
	case errors.Is(err, errNotVisible):
		return nil, nil, 0, nil
	case errors.Is(err, errBadFilter) && len(keys) > 1:
		return b.oneByOne(ctx, auth, repo, keys)
	case errors.Is(err, errBadFilter):
		return nil, nil, 0, nil // a name Bitbucket's filter cannot take has no PR to show
	case err != nil && wait > 0:
		return nil, nil, wait, err
	case err != nil:
		return nil, keys, 0, nil
	}
	got, full, err := parseBitbucketPulls(body, repo, keys)
	if err != nil {
		return nil, keys, 0, nil
	}
	if !full || len(keys) == 1 {
		return got, nil, 0, nil
	}
	var rest []Key
	for _, k := range keys {
		if _, ok := got[k]; !ok {
			rest = append(rest, k)
		}
	}
	more, failed, wait, err := b.oneByOne(ctx, auth, repo, rest)
	if err != nil {
		return nil, nil, wait, err
	}
	for k, h := range more {
		got[k] = h
	}
	return got, failed, 0, nil
}

// pull reads one PR of repo by number. ok is false when there is none to show: the repository or
// the PR is not visible, or its state is one the row does not know.
func (b *bitbucket) pull(ctx context.Context, auth, repo string, number int) (h bbHit, ok bool, wait time.Duration, err error) {
	body, wait, err := b.get(ctx, auth, fmt.Sprintf("%s/pullrequests/%d?fields=%s", repoPath(repo), number,
		url.QueryEscape(strings.Join(bbPullFields, ","))))
	if errors.Is(err, errNotVisible) {
		return bbHit{}, false, 0, nil
	}
	if err != nil {
		return bbHit{}, false, wait, err
	}
	var v bbPull
	if err := json.Unmarshal(body, &v); err != nil {
		return bbHit{}, false, 0, fmt.Errorf("bitbucket answer: %w", err)
	}
	if _, known := bitbucketState(v.State); !known || v.ID != number {
		return bbHit{}, false, 0, nil
	}
	return v.hit(), true, 0, nil
}

func (b *bitbucket) oneByOne(ctx context.Context, auth, repo string, keys []Key) (map[Key]bbHit, []Key, time.Duration, error) {
	got := map[Key]bbHit{}
	var failed []Key
	for _, k := range keys {
		one, bad, wait, err := b.pulls(ctx, auth, repo, []Key{k})
		if err != nil {
			return nil, nil, wait, err
		}
		failed = append(failed, bad...)
		for kk, h := range one {
			got[kk] = h
		}
	}
	return got, failed, 0, nil
}

// checks folds the build statuses of an open PR's head commit. Asked of the commit, not of the
// PR: the PR's own status list spans every commit it has had, and an old failure would keep a
// fixed PR red. A failed call leaves the checks empty rather than failing the PR.
//
// The PR list gives the head as a short hash. Should the commit endpoint not resolve one (404),
// the PR's list is read instead and only the statuses whose commit link starts with that hash are
// folded: one more call, never a stale verdict.
func (b *bitbucket) checks(auth, repo string, pr int, head string) (string, []Check, bool) {
	r := b.checksFull(context.Background(), auth, repo, pr, head)
	return r.state, r.failing, r.pending
}

// checksFull is checks with the fingerprint of the statuses it folded.
func (b *bitbucket) checksFull(ctx context.Context, auth, repo string, pr int, head string) rollup {
	if !isHex(head) {
		return rollup{}
	}
	// A failed call is no observation: readFailed tells it from a commit with no status at all.
	pages, more, broke, err := b.statusPages(ctx, auth, fmt.Sprintf("%s/commit/%s/statuses?pagelen=%d&fields=next,values.state,values.name,values.key,values.url,values.updated_on",
		repoPath(repo), head, bitbucketPageLen))
	if err == nil {
		r := rollupPages(pages, "", more)
		r.readFailed = r.readFailed || broke
		return r
	}
	if !errors.Is(err, errNotVisible) {
		return rollup{readFailed: true}
	}
	pages, more, broke, err = b.statusPages(ctx, auth, fmt.Sprintf("%s/pullrequests/%d/statuses?pagelen=%d&fields=next,values.state,values.name,values.key,values.url,values.updated_on,values.links.commit.href",
		repoPath(repo), pr, bitbucketPageLen))
	if err != nil {
		return rollup{readFailed: true}
	}
	r := rollupPages(pages, head, more)
	r.readFailed = r.readFailed || broke
	return r
}

// bitbucketStatusPages bounds the pages of statuses one PR's read follows: one call each, and
// past 50 statuses a commit is rare.
const bitbucketStatusPages = 4

// statusPages reads a status list and the pages after it, up to bitbucketStatusPages. more
// reports statuses left unread: past the bound, or behind a next link that is not this API's.
// A failed later page is the same: what it held is unknown. broke says it was a failed call, not
// the bound: the watch row then keeps its last view instead of showing a partial one.
func (b *bitbucket) statusPages(ctx context.Context, auth, path string) (pages [][]byte, more, broke bool, err error) {
	for {
		body, _, err := b.get(ctx, auth, path)
		if err != nil {
			if len(pages) == 0 {
				return nil, false, false, err
			}
			return pages, true, true, nil
		}
		pages = append(pages, body)
		var p struct {
			Next string `json:"next"`
		}
		if json.Unmarshal(body, &p) != nil || p.Next == "" {
			return pages, false, false, nil
		}
		rest, ok := strings.CutPrefix(p.Next, b.c.Endpoint)
		if !ok || !strings.HasPrefix(rest, "/") || len(pages) >= bitbucketStatusPages {
			return pages, true, false, nil
		}
		path = rest
	}
}

// conflict reports whether an open PR has files in conflict, from a cache held for
// bitbucketConflictTTL or until the head moves. A failed read answers the last state known for
// this head, else no conflict: a chip must not claim one it has not seen.
//
// Asked of /pullrequests/{id}/conflicts, which redirects to the file conflicts of the PR's
// revspec; any file listed is a conflict. Not the diffstat: since Bitbucket removed its merge
// preview (2026-09-04) a diffstat is the topic diff and never reports "merge conflict".
func (b *bitbucket) conflict(auth, repo string, pr int, head string) bool {
	c, _ := b.conflictKnown(context.Background(), auth, repo, pr, head)
	return c
}

// conflictKnown is conflict, and whether the answer comes from a read of this head (false: the
// fallback). A PR the watch engine reads (Cache.Fetch) is re-read after
// bitbucketWatchedConflictTTL instead of bitbucketConflictTTL.
func (b *bitbucket) conflictKnown(ctx context.Context, auth, repo string, pr int, head string) (bool, bool) {
	// One spelling per PR: a session's origin may carry capitals, a watch's subject does not.
	repo = strings.ToLower(repo)
	id := repo + "#" + strconv.Itoa(pr)
	ttl := bitbucketConflictTTL
	if b.c.watchedRecently(Key{Repo: repo, Number: pr}) {
		ttl = bitbucketWatchedConflictTTL
	}
	now := time.Now()
	b.mu.Lock()
	e, ok := b.conflicts[id]
	if ok {
		e.asked = now
		b.conflicts[id] = e
	}
	b.mu.Unlock()
	same := ok && e.head == head
	if same && (now.Sub(e.at) < ttl || now.Sub(e.tried) < ttl) {
		return e.conflict, !e.at.IsZero() && !e.failed
	}
	held := same && e.conflict
	conflict, err := b.readConflict(ctx, auth, repo, pr)
	if err != nil && ctx.Err() != nil {
		// The caller's deadline says nothing about Bitbucket: recording it would leave the state
		// unread for a whole TTL.
		return held, false
	}
	next := conflictEntry{head: head, conflict: conflict, at: now, asked: now}
	if err != nil {
		// A failed read waits out the TTL too, keeping what it falls back to: retried on every
		// refresh, a read that keeps failing would triple the call's share of the budget.
		next = conflictEntry{head: head, conflict: held, asked: now, tried: now, failed: true}
		if same {
			next.at = e.at
		}
	}
	b.mu.Lock()
	// PRs no session has asked about for forgetAfter go with the next answer. Not on the last
	// read: a PR still asked about whose reads fail would lose the state they fall back to.
	for k, old := range b.conflicts {
		if now.Sub(old.asked) >= forgetAfter {
			delete(b.conflicts, k)
		}
	}
	b.conflicts[id] = next
	b.mu.Unlock()
	return next.conflict, err == nil
}

func isHex(s string) bool {
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return s != ""
}

// bitbucketFilter is the `q` for keys' branches in every state: without a state term
// Bitbucket answers open PRs only, and a merged one has to read as merged.
func bitbucketFilter(keys []Key) string {
	terms := make([]string, len(keys))
	for i, k := range keys {
		terms[i] = `source.branch.name = "` + bbqlEscape(k.Branch) + `"`
	}
	return "(" + strings.Join(terms, " OR ") + `) AND (state = "OPEN" OR state = "MERGED" OR ` +
		`state = "DECLINED" OR state = "SUPERSEDED")`
}

// bbqlEscape quotes a branch name for a BBQL string literal. A branch name is whatever the member
// typed, and git allows a double quote in one.
func bbqlEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}

// parseBitbucketPulls picks each branch's newest PR from a page sorted newest first. A PR from a
// fork whose branch shares the name is skipped, as on GitHub. full reports a page Bitbucket
// filled, past which more PRs may lie.
func parseBitbucketPulls(body []byte, repo string, keys []Key) (map[Key]bbHit, bool, error) {
	var br struct {
		Values []bbPull `json:"values"`
	}
	if err := json.Unmarshal(body, &br); err != nil {
		return nil, false, fmt.Errorf("bitbucket answer: %w", err)
	}
	want := map[string]Key{}
	for _, k := range keys {
		want[k.Branch] = k
	}
	out := map[Key]bbHit{}
	for _, v := range br.Values {
		k, ok := want[v.Source.Branch.Name]
		if _, done := out[k]; !ok || done || v.ID <= 0 {
			continue
		}
		if v.Source.Repository == nil || !strings.EqualFold(v.Source.Repository.FullName, repo) {
			continue
		}
		if _, ok := bitbucketState(v.State); !ok {
			continue
		}
		out[k] = v.hit()
	}
	return out, len(br.Values) >= bitbucketPageLen, nil
}

// bbPull is one PR as the fields of bbPullFields answer it.
type bbPull struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	State string `json:"state"`
	Draft bool   `json:"draft"`
	Links struct {
		HTML struct {
			Href string `json:"href"`
		} `json:"html"`
	} `json:"links"`
	Source struct {
		Branch struct {
			Name string `json:"name"`
		} `json:"branch"`
		Repository *struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		Commit *struct {
			Hash string `json:"hash"`
		} `json:"commit"`
	} `json:"source"`
	Destination struct {
		Repository *struct {
			UUID string `json:"uuid"`
		} `json:"repository"`
	} `json:"destination"`
	UpdatedOn    string `json:"updated_on"`
	Participants []struct {
		State    *string `json:"state"`
		Approved bool    `json:"approved"`
	} `json:"participants"`
}

// bbPullFields are a PR's fields as the row reads them; the list asks them under "values.".
var bbPullFields = []string{"id", "title", "state", "draft", "links.html.href", "source.branch.name",
	"source.repository.full_name", "source.commit.hash", "destination.repository.uuid", "participants.state", "participants.approved", "updated_on"}

// hit converts v, whose state bitbucketState knows, to the row's PR and its head.
func (v bbPull) hit() bbHit {
	state, _ := bitbucketState(v.State)
	h := bbHit{pr: &PR{Number: v.ID, State: state, Draft: state == "open" && v.Draft, URL: v.Links.HTML.Href, Title: v.Title}}
	if r := v.Destination.Repository; r != nil && r.UUID != "" {
		h.pr.NodeID = r.UUID + "#" + strconv.Itoa(v.ID)
	}
	if state != "open" {
		// Bitbucket has no closed_on; the last update of a merged or declined PR stands in, so a
		// PR declined, reopened and declined again is a second close.
		h.pr.ClosedAt = v.UpdatedOn
	}
	approved := false
	for _, p := range v.Participants {
		if p.State != nil && *p.State == "changes_requested" {
			h.pr.ChangesRequested = true
		}
		if p.Approved || (p.State != nil && *p.State == "approved") {
			approved = true
		}
	}
	// Bitbucket does not say whether a repository requires a review before a merge, so a PR is
	// ready only once someone approved it and nobody asks for changes.
	switch {
	case h.pr.ChangesRequested:
		h.pr.ReviewDecision = "CHANGES_REQUESTED"
	case approved:
		h.pr.ReviewDecision = "APPROVED"
	default:
		h.pr.ReviewDecision = "REVIEW_REQUIRED"
	}
	if v.Source.Commit != nil {
		h.head = v.Source.Commit.Hash
		h.pr.Head = h.head
	}
	return h
}

// bitbucketState maps Bitbucket's states onto the row's. A declined or superseded PR is closed:
// nobody is still working on it.
func bitbucketState(s string) (string, bool) {
	switch strings.ToUpper(s) {
	case "OPEN":
		return "open", true
	case "MERGED":
		return "merged", true
	case "DECLINED", "SUPERSEDED":
		return "closed", true
	}
	return "", false
}

// readConflict asks Bitbucket whether PR pr of repo has files in conflict. An answer that does
// not read is a failed read, not "no conflict".
func (b *bitbucket) readConflict(ctx context.Context, auth, repo string, pr int) (bool, error) {
	body, _, err := b.get(ctx, auth, fmt.Sprintf("%s/pullrequests/%d/conflicts", repoPath(repo), pr))
	if err != nil {
		return false, err
	}
	var fc struct {
		Size   *int              `json:"size"`
		Values []json.RawMessage `json:"values"`
	}
	if json.Unmarshal(body, &fc) != nil || (fc.Values == nil && fc.Size == nil) {
		return false, errors.New("bitbucket conflicts answer does not read")
	}
	return len(fc.Values) > 0 || (fc.Size != nil && *fc.Size > 0), nil
}

// bitbucketRollup folds build statuses into the row's three words, with the failed ones by name
// (the key when a status has no name) and whether any build still runs. A stopped build did not pass, so it counts as a failure;
// no status at all is "", which must not read as green. With head set, only the statuses of the
// commit whose hash starts with it count.
func bitbucketRollup(body []byte, head string) (state string, failing []Check, pending bool) {
	return bitbucketRollupPages([][]byte{body}, head, false)
}

// bitbucketRollupPages is bitbucketRollup over several pages of one list. more says statuses are
// left unread, which any of them may still run.
func bitbucketRollupPages(pages [][]byte, head string, more bool) (state string, failing []Check, pending bool) {
	r := rollupPages(pages, head, more)
	return r.state, r.failing, r.pending
}

// rollup is a folded status list. digest fingerprints every status folded (key, state, update
// time), so a re-run on the same commit reads as a new result.
type rollup struct {
	state   string
	failing []Check
	pending bool
	digest  string
	// count is the statuses folded, counted as they are (failing is by name and bounded).
	count ChecksCount
	// readFailed: the statuses could not be read, so the empty state is no observation.
	readFailed bool
	blocked    bool // PR.ChecksBlocked
}

func rollupPages(pages [][]byte, head string, more bool) rollup {
	type status struct {
		State     string `json:"state"`
		Name      string `json:"name"`
		Key       string `json:"key"`
		URL       string `json:"url"`
		UpdatedOn string `json:"updated_on"`
		Links     struct {
			Commit struct {
				Href string `json:"href"`
			} `json:"commit"`
		} `json:"links"`
	}
	var all []status
	for _, body := range pages {
		var sr struct {
			Values []status `json:"values"`
		}
		if json.Unmarshal(body, &sr) != nil {
			return rollup{readFailed: true}
		}
		all = append(all, sr.Values...)
	}
	var failed, passed, pending bool
	var failing []Check
	var parts []string
	count := ChecksCount{Complete: !more}
	for _, v := range all {
		if head != "" {
			_, hash, _ := strings.Cut(v.Links.Commit.Href, "/commit/")
			if !strings.HasPrefix(strings.ToLower(hash), strings.ToLower(head)) {
				continue
			}
		}
		parts = append(parts, v.Key+"|"+v.Name+"|"+v.State+"|"+v.UpdatedOn)
		count.Total++
		switch strings.ToUpper(v.State) {
		case "FAILED", "STOPPED":
			failed = true
			count.Failed++
			name := v.Name
			if name == "" {
				name = v.Key
			}
			failing = addFailing(failing, Check{Name: name, URL: v.URL})
		case "INPROGRESS":
			pending = true
			count.Pending++
		case "SUCCESSFUL":
			passed = true
		}
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	digest := hex.EncodeToString(sum[:6])
	switch {
	case failed:
		return rollup{state: "failure", failing: failing, pending: pending || more, digest: digest, count: count}
	case pending || more:
		// Every status read passed, but some were left unread: not known to be green.
		return rollup{state: "pending", pending: true, digest: digest, count: count}
	case passed:
		return rollup{state: "success", digest: digest, count: count}
	}
	return rollup{count: count}
}

func repoPath(repo string) string {
	ws, slug, _ := strings.Cut(repo, "/")
	return "/2.0/repositories/" + url.PathEscape(ws) + "/" + url.PathEscape(slug)
}

// get performs one GET. A non-zero wait comes with an error that holds the whole provider off
// (the rate limit, a refused scope); any other error is about this one call.
func (b *bitbucket) get(ctx context.Context, auth, path string) ([]byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", b.c.Endpoint+path, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "agent-fleet")
	resp, err := b.c.Client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		// Before the body, which an outage may cut short: the status is what the caller acts on.
		return nil, 0, &StatusError{Provider: "bitbucket", Code: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, 0, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return body, 0, nil
	case http.StatusNotFound:
		return nil, 0, errNotVisible
	case http.StatusBadRequest:
		return nil, 0, errBadFilter
	case http.StatusUnauthorized:
		return nil, failBackoff, fmt.Errorf("bitbucket %d: %w", resp.StatusCode, errUnauthorized)
	case http.StatusForbidden:
		return nil, settledTTL, errRefused
	case http.StatusTooManyRequests:
		return nil, rateWait(resp.Header, time.Now()), fmt.Errorf("bitbucket rate limit")
	}
	return nil, 0, &StatusError{Provider: "bitbucket", Code: resp.StatusCode}
}
