// Package branchpr answers "which pull request is this branch's, and how is it doing" for the
// session rows (#1062): the newest GitHub pull request whose head is the branch a session works
// on, with its state and the CI rollup of its head commit.
//
// The session list is polled every few seconds by every open Console, so the provider must
// never be asked from that path. Lookup only reads a cache; anything missing or stale is
// refreshed in the background, by ONE goroutine at a time, with every branch that needs it in a
// single GraphQL call. A row whose answer has not arrived yet simply shows no PR until a later
// poll.
//
// github.com (New, one GraphQL call per batch), bitbucket.org (NewBitbucket, one REST call per
// repository) and each connected GitLab or Gitea / Forgejo host (NewForge, forge.go): the
// Connections credentials. Each provider, and each forge host, is its own Cache. Any other host,
// and a provider with no connection, shows nothing.
package branchpr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
)

// PR is what a row shows. State is "open", "merged" or "closed"; Checks is "success",
// "failure", "pending", or "" when nothing ran against the head commit — which must not read
// as green.
type PR struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Draft  bool   `json:"draft,omitempty"`
	URL    string `json:"url"`
	Checks string `json:"checks,omitempty"`
	// AwaitingApproval says every pending check is a workflow held for a maintainer's approval,
	// as the panel's read of this head said: nothing runs until someone approves. The list read
	// cannot tell those from running checks, so it is false until a panel read supplies it.
	AwaitingApproval bool `json:"awaitingApproval,omitempty"`
	// Provider is set for a forge's PR only ("gitlab", "gitea"): its URL is on a host the member
	// connected, which the Console cannot tell from the URL alone. github.com and bitbucket.org
	// PRs leave it empty and are told by their host.
	Provider string `json:"provider,omitempty"`
	// Repo is a forge PR's repository path under the connection's base URL, set with Provider
	// only: URL alone cannot say where a base sub-path ends and the repository begins. It names
	// the PR's link key. Never on the wire.
	Repo string `json:"-"`
	// Title and Closes are read for the session's links (the Jira keys a title names, the GitHub
	// issues a PR closes, as "owner/repo#N") and never leave the Agent: the row does not draw them.
	Title  string   `json:"-"`
	Closes []string `json:"-"`
	// Mergeable ("MERGEABLE", "CONFLICTING", "UNKNOWN" while GitHub computes it or while the
	// latest Bitbucket conflict read of the head failed), ReviewDecision ("APPROVED", "CHANGES_REQUESTED", "REVIEW_REQUIRED",
	// or "" when no review is required; Bitbucket never says ""), and Head (the head commit)
	// decide the ready-to-merge notification. Never on the wire.
	Mergeable      string `json:"-"`
	ReviewDecision string `json:"-"`
	Head           string `json:"-"`
	// ClosedAt is when a merged or closed PR was closed (Bitbucket: its last update), so a PR
	// reopened and closed again tells apart from its first close. Never on the wire.
	ClosedAt string `json:"-"`
	// ClosedSeen is the close time a shared record has for a close whose version, held in ClosedAt
	// by then, is no time (sessionx.namedPRClose). "" otherwise. Never on the wire.
	ClosedSeen string `json:"-"`
	// ClosedAfter is the time of an earlier close of the PR that this one is later than, where a
	// shared record knows it. Never on the wire.
	ClosedAfter string `json:"-"`
	// CloseSpell marks, for a close a shared record names, the open state it followed
	// (watch.PRCursor.ClosedSpell). "" without a record. Never on the wire.
	CloseSpell string `json:"-"`
	// ChangesRequested and Conflict are what the row's chip adds to the CI mark: a reviewer asked
	// for changes (GitHub's review decision, any Bitbucket participant), and the PR no longer
	// merges cleanly. Both are read off the cache on each list, never stored.
	ChangesRequested bool `json:"changesRequested,omitempty"`
	Conflict         bool `json:"conflict,omitempty"`
	// ReviewUnread says this read does not tell whether a change request stands (Gitea / Forgejo: the
	// reviews could not be read; GitLab: the reviewers could not be read, or none of their states is a
	// request and the merge status hides whether one still blocks, see gitlabReview), so
	// ChangesRequested is no answer: a watch keeps what it last saw instead of taking the request
	// as withdrawn and telling it again once it reads. Never on the wire.
	ReviewUnread bool `json:"-"`
	// NodeID names the PR across a repository rename: GitHub's GraphQL node ID, and on Bitbucket
	// the destination repository's UUID with the PR's number. "" when the provider gave none.
	NodeID string `json:"-"`
	// FailingChecks are the failed checks of the head commit, by name, at most maxFailingChecks.
	// UnresolvedThreads counts review threads nobody resolved, of the newest maxReviewThreads
	// (GitHub; Bitbucket reports 0). Both feed the PR feedback notice and never leave the Agent.
	FailingChecks     []Check `json:"-"`
	UnresolvedThreads int     `json:"-"`
	// ChecksPending reports a check of the head commit still running or not yet reported. The
	// rollup says "failure" as soon as one check fails, and a notice sent then would name the
	// first failure of several. Never on the wire.
	ChecksPending bool `json:"-"`
	// ChecksBlocked says no result of the pending checks is on its way: they stand still until a person
	// acts (a GitLab pipeline at a blocking manual job), or every one that can be read passed and the
	// others have stayed unread (Gitea). Never on the wire.
	ChecksBlocked bool `json:"-"`
	// ChecksDigest fingerprints every check of the head with its state and update time
	// (Bitbucket; "" on GitHub, whose watch source reads REST itself), so a re-run on the same
	// commit is a new result for a watch. Never on the wire.
	ChecksDigest string `json:"-"`
	// ChecksCount counts the statuses of the head (Bitbucket; zero on GitHub, whose watch source
	// reads REST itself). FailingChecks is by name and bounded, this is the real number. Never on
	// the wire.
	ChecksCount ChecksCount `json:"-"`
	// ObservedAt is when the call that answered was sent (the cache's entry time), set as the
	// answer is stored. A PR link records it with the facts it read here (ADR 0143 decision 4).
	// Never on the wire.
	ObservedAt time.Time `json:"-"`
}

// ChecksCount is the statuses of a head commit as counted. Total and Pending are known only when
// Complete (no page of statuses was left unread); Failed is then exact, otherwise a lower bound.
// ReadFailed says the statuses could not be read at all, so no count is an observation.
type ChecksCount struct {
	Total, Failed, Pending int
	Complete               bool
	ReadFailed             bool
}

// Check is one failed check of a PR's head commit. URL is the provider's, unchecked: whoever
// shows it vets it.
type Check struct {
	Name string
	URL  string
}

const (
	// maxFailingChecks bounds the names a notice quotes: past ten, the list is noise and the PR
	// page says the rest.
	maxFailingChecks = 10
	// maxCheckContexts and maxReviewThreads bound what one PR asks for in the batched call. A head
	// with more check runs than this reports the failures among the first ones only; the rollup
	// state still covers them all.
	maxCheckContexts = 50
	maxReviewThreads = 50
)

// addFailing appends one failed check, keeping the list sorted by name, unique and bounded.
func addFailing(list []Check, c Check) []Check {
	if c.Name == "" {
		return list
	}
	for _, have := range list {
		if have.Name == c.Name {
			return list
		}
	}
	list = append(list, c)
	sort.SliceStable(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	if len(list) > maxFailingChecks {
		list = list[:maxFailingChecks]
	}
	return list
}

// Ready reports a PR anyone could merge now: open, not a draft, its checks green, no conflict,
// and approved or needing no review. An unknown mergeability is not ready: GitHub answers
// UNKNOWN while it computes, and a later refresh reads the answer.
func (p *PR) Ready() bool {
	return p != nil && p.State == "open" && !p.Draft && p.Checks == "success" && p.Mergeable == "MERGEABLE" &&
		(p.ReviewDecision == "" || p.ReviewDecision == "APPROVED")
}

// Key names one branch of one repository on the cache's provider, or with Number set one PR of
// it by number (Branch is then ignored). Repo is "owner/name" ("workspace/slug" on Bitbucket). A
// PR asked by number is answered whoever's branch it comes from: the caller already holds it.
type Key struct {
	Repo   string
	Branch string
	Number int
}

const (
	// openTTL is how stale an open PR may get. It bounds how long a row says "open" after a
	// merge, and how late a CI result appears.
	openTTL = 2 * time.Minute
	// settledTTL covers merged / closed PRs and branches with none. A closed PR can be reopened
	// and a branch can gain one, so these are re-read too, just less often.
	settledTTL = 10 * time.Minute
	// failBackoff is the wait after a call that failed for any reason but the rate limit: the
	// cache's, when the whole call failed, and a key's own when only its alias did.
	failBackoff = 5 * time.Minute
	// rateBackoff is the wait after a rate-limited call that did not say when the limit resets.
	rateBackoff = 15 * time.Minute
	// forgetAfter drops a branch no list has asked about for this long.
	forgetAfter = time.Hour
	// batchSize caps the branches one call asks about. Each is one aliased repository lookup with
	// up to 5 PRs, each with its last commit's check contexts (maxCheckContexts), its newest review
	// threads (maxReviewThreads) and up to 3 closing issues: about 20,000 nodes a full batch, far
	// below GraphQL's 500,000, and a cost of a few points.
	batchSize = 40
)

type entry struct {
	pr *PR
	// fetched is when the call that answered was sent (zero: never answered): an answer can only
	// say what the provider knew when it was asked, never when it arrived.
	fetched time.Time
	// direct is when this key itself was last asked, by the same rule. fetched also moves when
	// another key's answer names the same PR (storeLocked); direct does not, so a branch entry
	// handed an old PR's answer by a read of that PR's number is not taken as a fresh read of the
	// branch (FetchSince).
	direct time.Time
	asked  time.Time // last time a list wanted this key
	// tried is when a refresh last sent this key, answered or not. A refresh reads the keys tried
	// (or read directly) longest ago first; direct cannot order them, since a key that fails or is cut off by a hold
	// keeps its old direct, and so would stay at the head of every refresh.
	tried time.Time
	// place, when set, is the key's place in the refresh order in the stead of tried / direct: a
	// hold cut its follow-up reads (jobs, statuses, reviews), so it goes ahead of the keys read
	// whole. Behind the head, it is set just before that refresh, which leaves the keys the
	// refresh never reached in front, and kept while the key goes on being cut, so that the cut
	// keys take turns. At the head, see Cache.keepFront. Cleared by the next direct read or
	// failure.
	place time.Time
	// retryAt is when a key the provider could not answer (one alias failed in an otherwise good
	// call) may be asked again. It is the key's own wait: the other keys of the cache go on being
	// read, so one PR the token cannot read does not delay a new link's first read by minutes.
	retryAt time.Time
	// retryCause is the HTTP status error that set retryAt, nil for any other cause. Read only while
	// retryAt is ahead, so every place that sets one sets the other.
	retryCause error
	// seeded: pr came from another key's read (siblingLocked), not from a call for this key. It is
	// answered at once but is not fresh, so the key is still read on its own: the other read may
	// predate the link that asks, and what a link reads first is the state its changes are told from.
	seeded bool
}

// turn is where the key stands in the refresh order: the key with the oldest turn is read first.
// A read by Fetch or a watch since the last refresh counts as a turn.
func (e *entry) turn() time.Time {
	switch {
	case !e.place.IsZero():
		return e.place
	case e.direct.After(e.tried):
		return e.direct
	}
	return e.tried
}

func (e *entry) fresh(now time.Time, open time.Duration) bool {
	if e.fetched.IsZero() || e.seeded {
		return false
	}
	ttl := settledTTL
	if e.pr != nil && e.pr.State == "open" {
		ttl = open
	}
	return now.Sub(e.fetched) < ttl
}

// Cache is the per-Agent store. The zero value is not usable; use New.
type Cache struct {
	// Token returns the provider's credential (the GitHub token; Bitbucket's whole
	// Authorization value), "" when the provider is not connected. Read on every refresh,
	// so connecting or disconnecting takes effect without a restart. An error means the store
	// could not be read, which says nothing about the connection: the answers held are kept.
	Token func() (string, error)
	// Renew, when set, is asked for a replacement after the provider answers a token with 401:
	// the recorded expiry of a renewable token can be wrong. The batch is retried once with
	// the token it returns.
	Renew func(rejected string) (string, error)
	// Endpoint is GitHub's GraphQL URL, or Bitbucket's REST base URL; tests point it at a local
	// server.
	Endpoint string
	Client   *http.Client
	// Async runs the refresh. Tests set it to run inline.
	Async func(func())
	// keepFront answers, for a key or a follow-up read that was cut although it went first,
	// whether it goes first once more (a wider window may hold it) or yields (it may fit no
	// window). Random: any fixed rule falls into step with some repeating sequence of window
	// sizes, and then something is never read. Tests replace it.
	keepFront func() bool
	// fetch asks the provider about one batch. failed are the keys it could not answer this
	// time; wait is how long to hold off after an error, and errUnauthorized asks for Renew.
	// ctx goes on every request: it carries the deadline of a caller that waits (FetchSince).
	fetch   func(ctx context.Context, token string, keys []Key) (map[Key]*PR, map[Key]bool, time.Duration, error)
	batch   int
	openTTL time.Duration

	// Label names the provider in the log lines of a hold ("github", "bitbucket").
	Label string

	// creds holds the Token and Renew calls a FetchSince waits on.
	creds waited[string]

	mu        sync.Mutex
	entries   map[Key]*entry
	inflight  bool
	holdUntil time.Time
	// holdCause is the HTTP status error that set holdUntil, nil for any other cause: a read
	// refused by the hold still says the provider answered with an outage.
	holdCause error
	// watched is when Fetch last asked about a key: a PR a watch reads.
	watched map[Key]time.Time
	// panel is the newest detail read of each PR, shown over its snapshot by LookupDisplay only.
	panel map[panelKey]Read
}

// watchedFor is how long a key counts as watched after Fetch last read it. A live watch reads
// once a minute, so a short window ends soon after the watch does.
const watchedFor = 15 * time.Minute

// watchedRecently reports whether a watch read k within watchedFor.
func (c *Cache) watchedRecently(k Key) bool {
	k.Repo = strings.ToLower(k.Repo)
	c.mu.Lock()
	defer c.mu.Unlock()
	at, ok := c.watched[k]
	return ok && time.Since(at) < watchedFor
}

func coinFlip() bool { return rand.IntN(2) == 0 }

// byRefresh marks a refresh's context: only the refresh, one at a time, moves the follow-up order
// a forge keeps (forge.go).
type byRefresh struct{}

// errUnauthorized marks a 401 from the API: the token was rejected.
var errUnauthorized = errors.New("token rejected")

// New returns a cache that asks api.github.com.
func New(token func() (string, error)) *Cache {
	c := &Cache{
		Token:    token,
		Endpoint: "https://api.github.com/graphql",
		Client:   redirectpolicy.Client(20 * time.Second),
		Async:    func(f func()) { go f() },
		entries:  map[Key]*entry{},
		batch:    batchSize,
		openTTL:  openTTL,
	}
	c.fetch = c.fetchGitHub
	c.Label = "github"
	return c
}

// Peek returns what is known for keys right now, as Lookup does, but neither counts them as asked
// nor starts a refresh: a caller that asks about a key only in turn still reads what every other
// read of the same PR keeps current (storeLocked), at no cost to the provider. A PR asked by
// number with no entry of its own is answered by another key's read of that PR (siblingLocked); a
// key nothing has read, or one forgotten, answers nothing.
func (c *Cache) Peek(keys []Key) map[Key]*PR {
	out := map[Key]*PR{}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range keys {
		if e := c.entries[k]; e != nil && e.pr != nil {
			out[k] = e.pr
		} else if e == nil {
			if pr, _ := c.siblingLocked(k); pr != nil {
				out[k] = pr
			}
		}
	}
	return out
}

// Answered reports whether what is held for k, a PR or none, is the provider's current word: it was
// read, and no read that was due since has failed or been held off. An answer nobody asked again for
// twice settledTTL is no longer current either.
func (c *Cache) Answered(k Key, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[k]
	return e != nil && !e.fetched.IsZero() && now.Sub(e.fetched) < 2*settledTTL && !c.failingLocked(e, now)
}

// Fresh reports that a read of k itself came through and is not due again, so it speaks against a
// failure elsewhere. An answer taken over from another key does not: that one's reads may be failing.
func (c *Cache) Fresh(k Key, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[k]
	return e != nil && e.fresh(now, c.openTTL)
}

// Failing reports that a read of k that was due failed or was held off, so what is held for k is old.
func (c *Cache) Failing(k Key, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[k]
	return e != nil && c.failingLocked(e, now)
}

func (c *Cache) failingLocked(e *entry, now time.Time) bool {
	return !e.fresh(now, c.openTTL) && (e.tried.After(e.fetched) || c.holdUntil.After(e.fetched))
}

// siblingLocked is the newest read of the PR that the number key k names which some other key
// holds, with when its call was sent. A session row's branch lookup reads the same PR that a held
// link names by number, so a link made after that read need not wait for a call of its own. nil
// for a key that is not by number, or when nobody holds the PR.
func (c *Cache) siblingLocked(k Key) (*PR, time.Time) {
	if k.Number <= 0 {
		return nil, time.Time{}
	}
	return c.newestLocked(k.Repo, k.Number, time.Time{})
}

// PeekAsked is Peek that also counts the keys that have an entry as asked now, so a caller whose
// asks a backoff holds (Holding) keeps its entries from being forgotten, without starting a
// refresh or making an entry for a key never looked up.
func (c *Cache) PeekAsked(keys []Key, now time.Time) map[Key]*PR {
	out := map[Key]*PR{}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range keys {
		e := c.entries[k]
		if e == nil {
			if pr, _ := c.siblingLocked(k); pr != nil {
				out[k] = pr
			}
			continue
		}
		e.asked = now
		if e.pr != nil {
			out[k] = e.pr
		}
	}
	return out
}

// Lookup returns what is known for keys right now and starts one background refresh for the
// ones that are missing or stale. It never waits on the network.
func (c *Cache) Lookup(keys []Key, now time.Time) map[Key]*PR {
	out, _ := c.LookupHeld(keys, now)
	return out
}

// LookupHeld is Lookup, and also reports held: some of keys were due and no refresh started
// for them, because one is in flight or the cache is backing off after a failure. A caller that
// takes turns over more keys than it asks at once needs it: counting a held ask as a turn lets
// one key that keeps failing, whose failure holds the whole cache, starve the others.
func (c *Cache) LookupHeld(keys []Key, now time.Time) (out map[Key]*PR, held bool) {
	out = map[Key]*PR{}
	var due []Key
	queued := map[Key]bool{}
	c.mu.Lock()
	for _, k := range keys {
		// Sessions sharing a working copy ask about the same key; it is one alias in the call.
		if queued[k] {
			continue
		}
		queued[k] = true
		e := c.entries[k]
		if e == nil {
			e = &entry{}
			// A PR asked by number for the first time is answered at once from what another key
			// already read of it, so a hold on the cache does not leave it with nothing. The read
			// of its own still follows (seeded).
			if pr, at := c.siblingLocked(k); pr != nil {
				e.pr, e.fetched, e.seeded = pr, at, true
			}
			c.entries[k] = e
		}
		e.asked = now
		if e.pr != nil {
			out[k] = e.pr
		}
		if !e.fresh(now, c.openTTL) && !now.Before(e.retryAt) {
			due = append(due, k)
		}
	}
	for k, e := range c.entries {
		if now.Sub(e.asked) > forgetAfter {
			delete(c.entries, k)
		}
	}
	start := len(due) > 0 && !c.inflight && !now.Before(c.holdUntil)
	if start {
		c.inflight = true
	}
	c.mu.Unlock()
	if start {
		c.Async(func() { c.refresh(due) })
	}
	return out, len(due) > 0 && !start
}

// Holding reports whether a Lookup now would start no refresh whatever it was asked: one is in
// flight, or the cache is backing off after a failure. A caller sharing a turn among keys of
// several caches gives the turn to the keys of one that is not holding.
func (c *Cache) Holding(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inflight || now.Before(c.holdUntil)
}

// refresh asks GitHub about due and stores the answers. On failure the previous answers stay:
// a row keeps the PR it showed rather than blinking out while GitHub is unreachable.
func (c *Cache) refresh(due []Key) {
	// No caller waits on a row refresh: each request is bounded by the HTTP client's own timeout.
	ctx := context.WithValue(context.Background(), byRefresh{}, true)
	var hold time.Duration
	var why string // what put the hold on, for the log
	var cause error
	defer func() {
		c.mu.Lock()
		c.inflight = false
		if hold > 0 {
			c.holdUntil = time.Now().Add(hold)
			c.holdCause = nil
			var st *StatusError
			if errors.As(cause, &st) {
				c.holdCause = st
			}
		}
		c.mu.Unlock()
		// Logged, because a hold is what makes a newly asked PR wait for its first read: without
		// this line a late first read cannot be told from a slow rotation.
		if hold > 0 {
			log.Printf("branchpr: %s refresh held off for %s: %s", c.label(), hold.Round(time.Second), why)
		}
	}()
	token, err := c.Token()
	if err != nil {
		hold, why = failBackoff, "the token could not be read"
		return
	}
	if token == "" {
		// Not connected: nothing to show, and nothing to ask until a later poll finds a token.
		// The answers read with the old connection go too — a row must not keep showing a PR
		// and its CI from a connection the member has removed.
		hold, why = failBackoff, "not connected"
		c.mu.Lock()
		for _, e := range c.entries {
			e.pr = nil
			e.fetched, e.direct, e.retryAt, e.place = time.Time{}, time.Time{}, time.Time{}, time.Time{}
		}
		c.mu.Unlock()
		return
	}
	// The oldest turn goes first (entry.turn), a key never tried before all: a provider that holds
	// the cache off at the same point of every refresh (a rate limit that outlasts the TTL) then
	// still reaches the keys it cut off last time instead of rereading the same head of the list.
	c.mu.Lock()
	last := make(map[Key]time.Time, len(due))
	for _, k := range due {
		if e := c.entries[k]; e != nil {
			last[k] = e.turn()
		}
	}
	c.mu.Unlock()
	due = append([]Key(nil), due...)
	sort.SliceStable(due, func(i, j int) bool { return last[due[i]].Before(last[due[j]]) })
	// head has the window from its start (Cache.keepFront). It is the head of the whole refresh,
	// not of a batch or a repository, which may start with the window half spent.
	var head Key
	if len(due) > 0 {
		head = due[0]
	}
	// Before every batch's own send time, so a key cut in a later batch still goes ahead of the
	// keys an earlier one read whole.
	before := time.Now().Add(-time.Nanosecond)
	ctx, causes := withFailCauses(ctx)
	for len(due) > 0 {
		n := min(len(due), c.batch)
		batch := due[:n]
		due = due[n:]
		started := time.Now()
		got, failed, wait, err := c.fetch(ctx, token, batch)
		if errors.Is(err, errUnauthorized) && c.Renew != nil {
			if nt, rerr := c.Renew(token); rerr == nil && nt != "" && nt != token {
				token = nt
				started = time.Now()
				got, failed, wait, err = c.fetch(ctx, token, batch)
			}
		}
		if err != nil {
			// A forge that held off partway answered some keys first: keep those (forge.go).
			var part *partialHold
			if errors.As(err, &part) {
				c.mu.Lock()
				retry := time.Now().Add(failBackoff)
				stored, kept := map[Key]bool{}, map[Key]bool{}
				for _, k := range batch {
					e := c.entries[k]
					switch {
					case e == nil:
					case part.done[k]:
						place, turn := e.place, e.turn()
						e.retryAt, e.tried = time.Time{}, started
						c.storeLocked(k, e, got[k], started)
						// Not when a newer read of the key or its PR answers it.
						stored[k] = e.fetched.Equal(started)
						if part.cut[k] && stored[k] {
							switch {
							case k != head:
								if place.IsZero() {
									place = before
								}
								e.place = place
							case c.keepFront():
								// Never zero, so a key never read at all still goes first.
								if turn.IsZero() {
									turn = time.Unix(0, 0)
								}
								e.place = turn
							}
						}
					case part.failed[k]:
						e.retryAt, e.retryCause, e.tried, e.place = retry, nil, started, time.Time{}
					case part.stuck[k]:
						// Its read was sent and cut, with nothing to store. The rule of a cut key:
						// behind the head it keeps a place, at the head it keeps the front or yields.
						switch {
						case k != head:
							if e.place.IsZero() {
								e.place = before
							}
						case c.keepFront():
							// turn is place while one is kept; never zero, as for a cut key.
							e.place = e.turn()
							if e.place.IsZero() {
								e.place = time.Unix(0, 0)
							}
						default:
							e.tried, e.place = started, time.Time{}
						}
					}
				}
				// A PR's order is kept when some entry holds this call's answer of it, the key that
				// was answered with it or a sibling storeLocked handed it to.
				for k := range part.done {
					if pr := got[k]; pr != nil && pr.Number > 0 {
						kept[k] = c.holdsAnswerLocked(k.Repo, pr.Number, started)
					}
				}
				c.mu.Unlock()
				if part.keep != nil {
					part.keep(kept)
				}
			}
			hold, why, cause = wait, err.Error(), err
			return
		}
		c.mu.Lock()
		retry := time.Now().Add(failBackoff)
		for _, k := range batch {
			if e := c.entries[k]; e != nil {
				e.tried, e.place = started, time.Time{}
			}
			if failed[k] {
				// Keeps its last answer, and is asked again after failBackoff. The wait is the key's
				// own: holding the whole cache for one PR the provider cannot answer made every
				// other key, a new link's first read among them, wait out the same minutes.
				// A read of the key sent later and answered already says this failure is over.
				if e := c.entries[k]; e != nil && !started.Before(e.direct) {
					e.retryAt, e.retryCause = retry, causes.of(k)
				}
				continue
			}
			if e := c.entries[k]; e != nil {
				e.retryAt = time.Time{}
				c.storeLocked(k, e, got[k], started)
			}
		}
		c.mu.Unlock()
		if len(failed) > 0 {
			log.Printf("branchpr: %s could not answer %d of %d keys, each is asked again after %s", c.label(), len(failed), len(batch), failBackoff)
		}
	}
}

// label names the provider in log lines.
func (c *Cache) label() string {
	if c.Label != "" {
		return c.Label
	}
	return "provider"
}

// storeLocked records pr as k's answer and hands it to every other entry that holds the same PR,
// so a PR asked by number (a watch) and by branch (a session row) is one answer: whichever read
// it last keeps the other fresh, and a Lookup does not ask GitHub again within its TTL. A branch
// entry is matched by the PR it last held, so a branch that moved to another PR keeps its old
// answer for one TTL more at worst. sent is when the call that answered was sent.
//
// A background refresh and a Fetch can be in flight for one PR at once and answer out of order,
// so two orders are kept apart. Which PR a key names (or that it names none) is the key's own
// read to say: an answer from a call sent before the key's last direct read does not rename it.
// What a PR says is any read's: the answer takes the newest known snapshot of that PR, from
// whichever key read it, and is still handed to the other keys holding that PR when it no longer
// names k's, so a late arrival never puts an older read back, a PR link never records one as a
// change (session.PRFactsDue), and a newer read of the old PR still reaches its number key.
func (c *Cache) storeLocked(k Key, e *entry, pr *PR, sent time.Time) {
	// Stamped only while unset: the answer is new and unseen until its first store, and a second
	// key answered by the same PR in one call stores it again, by then visible to Lookup's callers.
	if pr != nil && pr.ObservedAt.IsZero() {
		pr.ObservedAt = sent
	}
	at := sent
	if pr != nil && pr.Number > 0 {
		if newer, newerAt := c.newestLocked(k.Repo, pr.Number, sent); newer != nil {
			pr, at = newer, newerAt
		}
	}
	if !sent.Before(e.direct) {
		e.pr, e.fetched, e.direct, e.seeded = pr, at, sent, false
		e.place = time.Time{}
	}
	if pr == nil || pr.Number <= 0 {
		return
	}
	for ok, oe := range c.entries {
		if ok == k || oe == e || !strings.EqualFold(ok.Repo, k.Repo) || at.Before(oe.fetched) {
			continue
		}
		same := ok.Number == pr.Number || (ok.Number == 0 && oe.pr != nil && oe.pr.Number == pr.Number)
		if same {
			oe.pr, oe.fetched = pr, at
		}
	}
}

// holdsAnswerLocked reports whether some entry of repo holds, as its answer, the snapshot of PR
// number from the call sent at sent.
func (c *Cache) holdsAnswerLocked(repo string, number int, sent time.Time) bool {
	for ek, e := range c.entries {
		if e.pr != nil && e.pr.Number == number && e.fetched.Equal(sent) && strings.EqualFold(ek.Repo, repo) {
			return true
		}
	}
	return false
}

// newestLocked is the snapshot of PR number in repo that some entry holds from a call sent after
// sent, the newest of them, and when that call was sent; nil when no entry holds a newer one.
func (c *Cache) newestLocked(repo string, number int, sent time.Time) (*PR, time.Time) {
	var best *PR
	bestAt := sent
	for ok, oe := range c.entries {
		if oe.pr == nil || oe.pr.Number != number || !strings.EqualFold(ok.Repo, repo) || !oe.fetched.After(bestAt) {
			continue
		}
		best, bestAt = oe.pr, oe.fetched
	}
	return best, bestAt
}

// Fetch answers keys from the cache when every entry is fresh, and otherwise asks the provider
// now and waits for the answer, for a caller that cannot act on a stale or missing entry (the watch engine's first read of a subject, ADR 0133 rule 6.2). The
// answers are stored as a background refresh would store them. A key GitHub could not answer
// is absent from the result; a PR that does not exist answers nil.
func (c *Cache) Fetch(ctx context.Context, keys []Key) (map[Key]*PR, error) {
	return c.FetchSince(ctx, keys, time.Time{})
}

// FetchSince is Fetch for a caller that may use only answers the provider gave after since: a
// cached entry whose own last call was sent before it is asked again however fresh it is. A queue's PR snapshot needs
// this (ADR 0137, addendum 2026-11-19): a "no PR" cached before the delivery closed stays fresh for
// settledTTL and would otherwise hide a PR opened just before the close.
//
// ctx bounds the call: once it ends the call returns an error and stores nothing. c.mu is taken
// without it, being held only over in-memory work, never across a request or a store read.
func (c *Cache) FetchSince(ctx context.Context, keys []Key, since time.Time) (map[Key]*PR, error) {
	ctx, _ = withFailCauses(ctx)
	return c.fetchSince(ctx, keys, since)
}

// FetchOne is FetchSince for one key. A key the provider could not answer this time is an error
// here, wrapping the StatusError behind it when there was one.
func (c *Cache) FetchOne(ctx context.Context, k Key, since time.Time) (*PR, error) {
	ctx, causes := withFailCauses(ctx)
	got, err := c.fetchSince(ctx, []Key{k}, since)
	if err != nil {
		return nil, err
	}
	pr, ok := got[k]
	if !ok {
		return nil, because(fmt.Errorf("%s did not answer for the pull request this time", c.label()), causes.of(k))
	}
	return pr, nil
}

func (c *Cache) fetchSince(ctx context.Context, keys []Key, since time.Time) (map[Key]*PR, error) {
	if len(keys) == 0 {
		return map[Key]*PR{}, nil
	}
	if len(keys) > c.batch {
		return nil, fmt.Errorf("at most %d keys per fetch", c.batch)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	c.mu.Lock()
	for k, e := range c.entries {
		if now.Sub(e.asked) > forgetAfter {
			delete(c.entries, k)
		}
	}
	c.mu.Unlock()
	// Fresh answers are as good as a call, and a hold after an error or a rate limit applies to
	// Fetch as it does to the background refresh.
	c.mu.Lock()
	cached, allFresh := map[Key]*PR{}, true
	for _, k := range keys {
		e := c.entries[k]
		if e == nil || !e.fresh(now, c.openTTL) || (!since.IsZero() && e.direct.Before(since)) {
			allFresh = false
			break
		}
		e.asked = now
		cached[k] = e.pr
	}
	hold, holdCause := c.holdUntil, c.holdCause
	// A key the provider could not answer waits out its own failBackoff here too, as the cache's
	// hold made every call wait before a failed key had a wait of its own. It is left out of the
	// call and, being unanswered, out of the result.
	if !allFresh {
		var ask []Key
		var cause error
		for _, k := range keys {
			if e := c.entries[k]; e != nil && now.Before(e.retryAt) {
				if cause == nil {
					cause = e.retryCause
				}
				continue
			}
			ask = append(ask, k)
		}
		if len(ask) == 0 {
			c.mu.Unlock()
			return nil, because(fmt.Errorf("the provider could not answer these keys a moment ago; asked again after %s", failBackoff), cause)
		}
		keys = ask
	}
	c.mu.Unlock()
	if allFresh {
		c.mu.Lock()
		defer c.mu.Unlock()
		if ctx.Err() != nil {
			return nil, errTooLate(ctx)
		}
		c.markWatchedLocked(keys, now)
		return cached, nil
	}
	if now.Before(hold) {
		return nil, because(fmt.Errorf("the provider is held off until %s after an error", hold.Format(time.RFC3339)), holdCause)
	}
	token, err := c.creds.await(ctx, c.Token)
	if ctx.Err() != nil {
		return nil, errTooLate(ctx)
	}
	if err != nil {
		return nil, err
	}
	if token == "" {
		return nil, errNotConnected
	}
	started := time.Now()
	got, failed, _, err := c.fetch(ctx, token, keys)
	if errors.Is(err, errUnauthorized) && c.Renew != nil {
		rejected := token
		nt, rerr := c.creds.await(ctx, func() (string, error) { return c.Renew(rejected) })
		if rerr == nil && nt != "" && nt != token {
			started = time.Now()
			got, failed, _, err = c.fetch(ctx, nt, keys)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, errTooLate(ctx)
		}
		return nil, err
	}
	out := map[Key]*PR{}
	c.mu.Lock()
	defer c.mu.Unlock()
	// Asked under the lock, so the wait for it counts too. And asked although fetch succeeded: a
	// forge or Bitbucket read cut short in its follow-up calls still answers the PR, with its
	// checks and conflict state unread, and must not be stored.
	if ctx.Err() != nil {
		return nil, errTooLate(ctx)
	}
	now = time.Now()
	var answered []Key
	for _, k := range keys {
		if !failed[k] {
			answered = append(answered, k)
		}
	}
	c.markWatchedLocked(answered, now)
	for _, k := range keys {
		if failed[k] {
			continue
		}
		e := c.entries[k]
		if e == nil {
			e = &entry{}
			c.entries[k] = e
		}
		e.asked = now
		e.retryAt = time.Time{}
		c.storeLocked(k, e, got[k], started)
		out[k] = e.pr // got[k], or a newer answer already held (storeLocked)
	}
	return out, nil
}

// markWatchedLocked records keys a watch has read: only reads that answered count, so a fetch
// refused by a hold does not shorten anyone's intervals.
func (c *Cache) markWatchedLocked(keys []Key, now time.Time) {
	if c.watched == nil {
		c.watched = map[Key]time.Time{}
	}
	for k, at := range c.watched {
		if now.Sub(at) >= watchedFor {
			delete(c.watched, k)
		}
	}
	for _, k := range keys {
		k.Repo = strings.ToLower(k.Repo)
		c.watched[k] = now
	}
}

// errTooLate is FetchSince's answer once ctx has ended.
func errTooLate(ctx context.Context) error {
	return fmt.Errorf("the provider did not answer in time: %w", ctx.Err())
}

// errNotConnected is Fetch's answer when the provider has no credential.
var errNotConnected = errors.New("not connected")

// ErrNotConnected reports whether err is Fetch's "not connected" answer.
func ErrNotConnected(err error) bool { return errors.Is(err, errNotConnected) }

// prFields is what one PR node answers, for a branch's list and for a PR asked by number alike.
var prFields = fmt.Sprintf("id number title state isDraft url mergeable reviewDecision closedAt headRepositoryOwner{login} "+
	"closingIssuesReferences(first:3){nodes{number repository{nameWithOwner}}} "+
	"reviewThreads(last:%d){nodes{isResolved}} "+
	"commits(last:1){nodes{commit{oid statusCheckRollup{state contexts(first:%d){"+
	"checkRunCountsByState{state count} statusContextCountsByState{state count} nodes{__typename "+
	"... on CheckRun{name status conclusion detailsUrl} ... on StatusContext{context state targetUrl}}}}}}}",
	maxReviewThreads, maxCheckContexts)

// query builds one aliased repository lookup per key. Values travel as variables, never
// spliced into the query text: a branch name is whatever the member typed.
func query(keys []Key) (string, map[string]any) {
	var decl, body strings.Builder
	vars := map[string]any{}
	for i, k := range keys {
		owner, name, _ := strings.Cut(k.Repo, "/")
		o, n, b := fmt.Sprintf("o%d", i), fmt.Sprintf("n%d", i), fmt.Sprintf("b%d", i)
		vars[o], vars[n] = owner, name
		if k.Number > 0 {
			vars[b] = k.Number
			fmt.Fprintf(&decl, "$%s:String!,$%s:String!,$%s:Int!,", o, n, b)
			fmt.Fprintf(&body, "r%d:repository(owner:$%s,name:$%s){owner{login} pullRequest(number:$%s){%s}} ",
				i, o, n, b, prFields)
			continue
		}
		vars[b] = k.Branch
		fmt.Fprintf(&decl, "$%s:String!,$%s:String!,$%s:String!,", o, n, b)
		// first:5 rather than 1: a branch name reused by a fork's PR into this repository
		// also matches headRefName, and parse skips those.
		fmt.Fprintf(&body, "r%d:repository(owner:$%s,name:$%s){owner{login} defaultBranchRef{name} "+
			"pullRequests(headRefName:$%s,first:5,orderBy:{field:CREATED_AT,direction:DESC}){nodes{%s}}} ",
			i, o, n, b, prFields)
	}
	return "query(" + strings.TrimSuffix(decl.String(), ",") + "){" + body.String() + "}", vars
}

// StatusError is an HTTP answer of the provider's that carries no result; callers read the status
// to tell an outage (5xx) from the rest.
type StatusError struct {
	Provider string // "github" or "bitbucket"
	Code     int
}

func (e *StatusError) Error() string   { return fmt.Sprintf("%s %d", e.Provider, e.Code) }
func (e *StatusError) HTTPStatus() int { return e.Code }

// failCauses holds, for one refresh or fetch, the StatusError behind keys in fetch's failed map.
// It travels on fetch's context (withFailCauses), so two reads out at once never mix theirs.
type failCauses map[Key]*StatusError

type failCausesKey struct{}

func withFailCauses(ctx context.Context) (context.Context, failCauses) {
	m := failCauses{}
	return context.WithValue(ctx, failCausesKey{}, m), m
}

// noteFailCause records why k could not be answered. An error that is no StatusError clears what
// an earlier attempt of the same read left.
func noteFailCause(ctx context.Context, k Key, err error) {
	m, _ := ctx.Value(failCausesKey{}).(failCauses)
	if m == nil {
		return
	}
	delete(m, k)
	var st *StatusError
	if errors.As(err, &st) {
		m[k] = st
	}
}

// of is k's cause, a nil error when none is known.
func (m failCauses) of(k Key) error {
	if st := m[k]; st != nil {
		return st
	}
	return nil
}

// because adds cause to err when there is one.
func because(err, cause error) error {
	if cause == nil {
		return err
	}
	return fmt.Errorf("%w: %w", err, cause)
}

// fetchGitHub runs one batch. failed are the keys GitHub could not answer this time (their alias
// carried an error other than NOT_FOUND). wait is how long to hold off after an error.
func (c *Cache) fetchGitHub(ctx context.Context, token string, keys []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
	q, vars := query(keys)
	payload, err := json.Marshal(map[string]any{"query": q, "variables": vars})
	if err != nil {
		return nil, nil, failBackoff, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, nil, failBackoff, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "agent-fleet")
	resp, err := c.Client.Do(req)
	if err != nil {
		return nil, nil, failBackoff, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
			return nil, nil, rateWait(resp.Header, time.Now()), fmt.Errorf("github %d", resp.StatusCode)
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, nil, failBackoff, fmt.Errorf("github %d: %w", resp.StatusCode, errUnauthorized)
		}
		return nil, nil, failBackoff, &StatusError{Provider: "github", Code: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, nil, failBackoff, err
	}
	got, failed, limited, err := parse(body, keys)
	if limited {
		return nil, nil, rateWait(resp.Header, time.Now()), fmt.Errorf("github rate limit")
	}
	if err != nil {
		return nil, nil, failBackoff, err
	}
	return got, failed, 0, nil
}

// rateWait reads when the provider will take calls again: Retry-After (GitHub's secondary limit,
// Bitbucket's 429), the reset stamp of GitHub's primary one, and rateBackoff when neither says.
func rateWait(h http.Header, now time.Time) time.Duration {
	if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	if h.Get("X-RateLimit-Remaining") == "0" {
		if r, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			if d := time.Unix(r, 0).Sub(now); d > 0 {
				return d + time.Second
			}
		}
	}
	return rateBackoff
}

// parse reads one batch's answer. Keys whose repository GitHub could not resolve (NOT_FOUND:
// renamed, not visible to the token) answer nil — no PR — like a branch that has none. Any
// other error on an alias puts its key in failed: GraphQL answers 200 with partial data, and
// taking a failed alias for "no PR" would wipe a row's PR for a whole settledTTL. An error
// that names no alias, a body that does not decode, or no data at all fails the batch. limited
// reports a rate-limit answer, which GraphQL delivers as 200 with an error of type RATE_LIMITED.
func parse(body []byte, keys []Key) (out map[Key]*PR, failed map[Key]bool, limited bool, err error) {
	type repo struct {
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
		DefaultBranch *struct {
			Name string `json:"name"`
		} `json:"defaultBranchRef"`
		PullRequests struct {
			Nodes []ghPRNode `json:"nodes"`
		} `json:"pullRequests"`
		PullRequest *ghPRNode `json:"pullRequest"`
	}
	var gr struct {
		Data   map[string]*repo `json:"data"`
		Errors []struct {
			Type string `json:"type"`
			Path []any  `json:"path"`
		} `json:"errors"`
	}
	out = map[Key]*PR{}
	failed = map[Key]bool{}
	if err := json.Unmarshal(body, &gr); err != nil {
		return nil, nil, false, fmt.Errorf("github answer: %w", err)
	}
	for _, e := range gr.Errors {
		if e.Type == "RATE_LIMITED" {
			return nil, nil, true, nil
		}
	}
	if gr.Data == nil {
		return nil, nil, false, fmt.Errorf("github answered no data")
	}
	for _, e := range gr.Errors {
		if e.Type == "NOT_FOUND" {
			continue
		}
		i := -1
		if len(e.Path) > 0 {
			if alias, ok := e.Path[0].(string); ok && strings.HasPrefix(alias, "r") {
				if n, err := strconv.Atoi(alias[1:]); err == nil && n >= 0 && n < len(keys) {
					i = n
				}
			}
		}
		if i < 0 {
			return nil, nil, false, fmt.Errorf("github error %s", e.Type)
		}
		failed[keys[i]] = true
	}
	for i, k := range keys {
		r := gr.Data["r"+strconv.Itoa(i)]
		if r == nil || failed[k] {
			continue
		}
		if k.Number > 0 {
			if n := r.PullRequest; n != nil && n.Number == k.Number {
				out[k] = n.pr()
			}
			continue
		}
		// The default branch is the base of everyone's PRs, not a feature branch: a session on
		// develop would otherwise show the develop → main release PR as its own.
		if r.DefaultBranch != nil && r.DefaultBranch.Name == k.Branch {
			continue
		}
		for _, n := range r.PullRequests.Nodes {
			if n.HeadOwner == nil || !strings.EqualFold(n.HeadOwner.Login, r.Owner.Login) {
				continue // a fork's branch that happens to share the name
			}
			out[k] = n.pr()
			break
		}
	}
	return out, failed, false, nil
}

// ghPRNode is one PR as GitHub answers prFields.
type ghPRNode struct {
	ID      string `json:"id"`
	Number  int    `json:"number"`
	Title   string `json:"title"`
	State   string `json:"state"`
	IsDraft bool   `json:"isDraft"`
	URL     string `json:"url"`
	// Mergeable and ReviewDecision are GitHub's enums; reviewDecision is null when the
	// repository requires no review.
	Mergeable      string  `json:"mergeable"`
	ReviewDecision *string `json:"reviewDecision"`
	ClosedAt       *string `json:"closedAt"`
	Closing        struct {
		Nodes []struct {
			Number int `json:"number"`
			Repo   struct {
				Name string `json:"nameWithOwner"`
			} `json:"repository"`
		} `json:"nodes"`
	} `json:"closingIssuesReferences"`
	HeadOwner *struct {
		Login string `json:"login"`
	} `json:"headRepositoryOwner"`
	Threads struct {
		Nodes []struct {
			IsResolved bool `json:"isResolved"`
		} `json:"nodes"`
	} `json:"reviewThreads"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				OID    string `json:"oid"`
				Rollup *struct {
					State    string `json:"state"`
					Contexts struct {
						// The counts cover every context, past the first maxCheckContexts read.
						RunCounts    []stateCount   `json:"checkRunCountsByState"`
						StatusCounts []stateCount   `json:"statusContextCountsByState"`
						Nodes        []checkContext `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

// pr converts n to the row's PR.
func (n *ghPRNode) pr() *PR {
	pr := &PR{Number: n.Number, State: strings.ToLower(n.State), Draft: n.IsDraft, URL: n.URL, Title: n.Title,
		Mergeable: n.Mergeable, NodeID: n.ID, Conflict: n.Mergeable == "CONFLICTING"}
	if n.ReviewDecision != nil {
		pr.ReviewDecision = *n.ReviewDecision
		pr.ChangesRequested = pr.ReviewDecision == "CHANGES_REQUESTED"
	}
	for _, t := range n.Threads.Nodes {
		if !t.IsResolved {
			pr.UnresolvedThreads++
		}
	}
	if n.ClosedAt != nil {
		pr.ClosedAt = *n.ClosedAt
	}
	for _, c := range n.Closing.Nodes {
		if c.Number > 0 && c.Repo.Name != "" {
			pr.Closes = append(pr.Closes, c.Repo.Name+"#"+strconv.Itoa(c.Number))
		}
	}
	if len(n.Commits.Nodes) > 0 {
		pr.Head = n.Commits.Nodes[0].Commit.OID
		if r := n.Commits.Nodes[0].Commit.Rollup; r != nil {
			pr.Checks = rollupState(r.State)
			for _, c := range r.Contexts.Nodes {
				if f, ok := c.failed(); ok {
					pr.FailingChecks = addFailing(pr.FailingChecks, f)
				}
				pr.ChecksPending = pr.ChecksPending || c.pending()
			}
			// The counts span every context, so one still running past the first ones read
			// holds the notice too: the rollup says FAILURE as soon as any one has failed.
			for _, c := range r.Contexts.RunCounts {
				switch strings.ToUpper(c.State) {
				case "QUEUED", "IN_PROGRESS", "WAITING", "PENDING", "REQUESTED":
					pr.ChecksPending = pr.ChecksPending || c.Count > 0
				}
			}
			for _, c := range r.Contexts.StatusCounts {
				switch strings.ToUpper(c.State) {
				case "PENDING", "EXPECTED":
					pr.ChecksPending = pr.ChecksPending || c.Count > 0
				}
			}
			pr.ChecksPending = pr.ChecksPending || pr.Checks == "pending"
		}
	}
	return pr
}

// stateCount is one line of a rollup's count of contexts by state.
type stateCount struct {
	State string `json:"state"`
	Count int    `json:"count"`
}

// checkContext is one entry of a rollup: a check run (Actions and other apps) or a commit status.
type checkContext struct {
	Type       string `json:"__typename"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	DetailsURL string `json:"detailsUrl"`
	Context    string `json:"context"`
	State      string `json:"state"`
	TargetURL  string `json:"targetUrl"`
}

// failed reports a context that counts against the rollup, as GitHub's rollup counts it: a
// cancelled or timed-out run did not pass either. A run still going has no conclusion yet.
func (c checkContext) failed() (Check, bool) {
	switch c.Type {
	case "CheckRun":
		switch strings.ToUpper(c.Conclusion) {
		case "FAILURE", "TIMED_OUT", "CANCELLED", "ACTION_REQUIRED", "STARTUP_FAILURE":
			return Check{Name: c.Name, URL: c.DetailsURL}, true
		}
	case "StatusContext":
		switch strings.ToUpper(c.State) {
		case "FAILURE", "ERROR":
			return Check{Name: c.Context, URL: c.TargetURL}, true
		}
	}
	return Check{}, false
}

// pending reports a context that has not finished: a check run not yet completed (queued,
// in progress, waiting), or a commit status still pending or only expected.
func (c checkContext) pending() bool {
	switch c.Type {
	case "CheckRun":
		return c.Status != "" && !strings.EqualFold(c.Status, "COMPLETED")
	case "StatusContext":
		switch strings.ToUpper(c.State) {
		case "PENDING", "EXPECTED":
			return true
		}
	}
	return false
}

// rollupState maps GitHub's StatusState onto the row's three words. EXPECTED is a required
// status nobody has reported yet, so it is still waiting.
func rollupState(s string) string {
	switch strings.ToUpper(s) {
	case "SUCCESS":
		return "success"
	case "FAILURE", "ERROR":
		return "failure"
	case "PENDING", "EXPECTED":
		return "pending"
	}
	return ""
}
