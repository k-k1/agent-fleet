// Package assistfacts collects what the renewed Assistant speaks from (ADR 0159 decision 3): the
// member's sessions that wait, working copies with unsaved work, pull requests that need a hand
// and sign-ins that ended. No model takes part, and nothing is resumed or answered. The sessions are
// read as one poll of the session list, with that poll's effects: it stamps stopped sessions, tells
// the turn ends it is the first to see, and starts the background refresh of pull requests.
//
// Two rules shape the types. A fact never stands for something that was not observed: what could
// not be read or was never measured is a Gap of its Source, because an empty list would read as
// "nothing to do". And a fact carries a key and a version (ledger.go), so that hiding one hides
// this occurrence and not the next.
package assistfacts

import (
	"context"
	"slices"
	"sort"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudlogin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// Kinds of fact.
const (
	KindSession     = "session"      // a session waits for the member, or its last turn failed
	KindWorkingCopy = "working_copy" // work only this workspace has
	KindPullRequest = "pull_request" // an open pull request that needs a hand or is ready
	KindSignIn      = "sign_in"      // a sign-in that ended or lacks a permission
)

// Sources, one per kind of read that can fail on its own.
const (
	SourceSessions      = "sessions"
	SourceWorkingCopies = "working_copies"
	SourcePullRequests  = "pull_requests"
	SourceAgents        = "agent_sign_ins"
	SourceMCP           = "mcp_sign_ins"
	SourceCloud         = "cloud_sign_ins"
)

// How a fact was seen.
const (
	SeenNow  = "now"  // read for this answer, or within the refresh of the cache it comes from
	SeenLast = "last" // the newest observation there is, which may no longer hold
)

// Why something is missing from the facts.
const (
	GapUnreadable = "unreadable"     // a read failed
	GapUnmeasured = "never_measured" // nothing has looked yet, or nothing here can
	GapStale      = "stale"          // the newest observation is too old to say that nothing waits
	GapBusy       = "busy"           // work is under way, so it was not judged
)

// Fact is one thing that waits for the member. No string in it was scanned: Title, Folder, Branch,
// Item, URL and a session's Display can all hold text another person or an agent chose, so each goes
// to a model or a notification only through Clean. Key is a reference and never text to show.
type Fact struct {
	// Key names the subject and stays the same for as long as it exists. Version names this
	// occurrence of its state.
	Key     string `json:"key"`
	Version string `json:"version"`
	Kind    string `json:"kind"`
	// Reasons say what holds, most pressing first. For a session exactly one of "question",
	// "plan", "permission", "blocked", "spend_limit", "turn_failed".
	Reasons []string `json:"reasons"`
	Title   string   `json:"title,omitempty"`
	// Sessions are the member's sessions the fact belongs to, newest first.
	Sessions []SessionRef `json:"sessions,omitempty"`
	// AskID names the one time a question, plan or permission was put, "" when the kind cannot
	// tell. An answer has to be bound to it.
	AskID  string `json:"askId,omitempty"`
	Folder string `json:"folder,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Provider and Item name a pull request (provider and link key), or the thing to sign in to:
	// Provider "mcp", "agent", "aws" or "gcp", Item the server id, agent kind or profile.
	Provider string `json:"provider,omitempty"`
	Item     string `json:"item,omitempty"`
	URL      string `json:"url,omitempty"`
	// Since is when the Agent first saw this occurrence, which can be later than its start.
	Since      string `json:"since"`
	ObservedAt string `json:"observedAt"`
	Seen       string `json:"seen"`

	// EndedAt is the end of the turn a "turn_failed" is about, in the form of status.WorkEnd.At.
	EndedAt string `json:"-"`
	// Work is where work on a pull request can start, nil when no single working copy follows from it.
	Work *Work `json:"-"`
	// Answer is the question of a session that one press can answer, nil when the session has to be opened.
	Answer *sessionx.AskOffer `json:"-"`

	source string
	mark   mark
	// unknown are the reasons this observation could not judge: their absence says nothing (ledger.go).
	unknown []string
	// superseded: a newer read of the subject was told before, and its place is a gap (Ledger.version).
	superseded bool
}

// Work is the working copy that has a pull request's branch checked out.
type Work struct {
	// Session is the newest session of the pull request there.
	Session string
	Folder  string
	Branch  string
	// Beside counts the sessions that run there now, none of them busy.
	Beside int
}

// SessionRef names a session and the label the Console shows for it.
type SessionRef struct {
	Name    string `json:"name"`
	Display string `json:"display"`
	Kind    string `json:"kind"`
	Alive   bool   `json:"alive"`
}

// Gap is something that belongs in a source and could not be told.
type Gap struct {
	// Key is the key the fact would have, "" when the whole source is meant.
	Key    string `json:"key,omitempty"`
	Reason string `json:"reason"`
	// Subject is what to call it: a session, a folder, a server.
	Subject string `json:"subject,omitempty"`
}

// Source says how far one read got. Read false means that the absence of its facts says nothing.
type Source struct {
	Name       string `json:"name"`
	Read       bool   `json:"read"`
	ObservedAt string `json:"observedAt"`
	Gaps       []Gap  `json:"gaps,omitempty"`
}

// Snapshot is one collection. Extracts is nil unless the caller asked for them.
type Snapshot struct {
	CollectedAt string    `json:"collectedAt"`
	Facts       []Fact    `json:"facts"`
	Sources     []Source  `json:"sources"`
	Extracts    []Extract `json:"extracts,omitempty"`
	// ExtractsLeft counts the sessions left out because of the limits, some of them without
	// knowing whether they had anything to quote.
	ExtractsLeft int `json:"extractsLeft,omitempty"`
}

// Reads are the collector's inputs, injectable for tests.
type Reads struct {
	Now      func() time.Time
	Sessions func(ctx context.Context) (sessionx.Listing, error)
	Ask      func(m session.Meta, alive bool) (sessionx.Ask, bool)
	// TurnEnd is the end of the session's newest turn as recorded or observed.
	TurnEnd func(m session.Meta) status.TurnEndRead
	// TurnStart is when the session's newest turn started, "" when none was seen.
	TurnStart func(m session.Meta) string
	// Answer is the final text of the session's newest turn. has is false for a kind that cannot
	// prove one, read is false when its log could not be read far enough to tell.
	Answer func(m session.Meta) (ans agents.FinalAnswer, read, has bool)
	// Conversation names the conversation Answer reads.
	Conversation func(m session.Meta) string
	// Current reports that m still names a session of this workspace: not moved, archived, retired
	// or replaced since m was read.
	Current func(m session.Meta) bool
	// SignInEnded is asked only of a stopped session. failed says that its last turn failed.
	SignInEnded func(m session.Meta, failed bool) bool
	// LinkReads says whether what l holds of its pull request can be old because its reads fail.
	LinkReads func(s session.Session, l session.WorkItemLink, now time.Time) sessionx.PRLinkRead
	// CopyKind tells what dir is: "git", "svn", or "" for a folder without version control.
	CopyKind func(dir string) (string, error)
	Copy     func(ctx context.Context, dir string) (gitx.CopyFacts, error)
	Servers  func() ([]mcpreg.ServerDef, error)
	OAuth    func(id string) (mcpreg.OAuthStatus, error)
	// AWS and GCP answer read=false when requests exist whose profile is not known.
	AWS, GCP func(now time.Time) (pending []cloudlogin.PendingLogin, read bool)
	// Problem says why a text must not leave the workspace, "" when it may (memoryx's scanner).
	Problem func(s string) string
	Ledger  *Ledger
}

// Collector serves collections one at a time: an older one that finished after a newer one would
// otherwise take the ledger back.
type Collector struct {
	reads Reads
	// turn holds one token. A channel and not a mutex, so that a caller who gave up stops waiting.
	turn chan struct{}
}

func New(r Reads) *Collector {
	return &Collector{reads: r, turn: make(chan struct{}, 1)}
}

// view is what the kinds' builders share.
type view struct {
	r     Reads
	now   time.Time
	at    string
	rows  []session.Session
	metas map[string]session.Meta
	ends  map[string]status.TurnEndRead
	// asks are what the waiting sessions were read to ask: a fact and its extract must be of the
	// same asking, so neither reads it again.
	asks map[string]sessionx.Ask
}

// Collect reads every source once. An error means that the ledger could not be read: versions
// made up without it would bring back everything the member put aside.
//
// The caller waits no longer than ctx. The session list is read by code that
// takes no context, so a read that hangs there (a dead mount) keeps the turn until it returns, and
// later callers are answered with their own timeout. One hung collection is all there ever is.
func (c *Collector) Collect(ctx context.Context, extracts bool) (Snapshot, error) {
	select {
	case c.turn <- struct{}{}:
	case <-ctx.Done():
		return Snapshot{}, ctx.Err()
	}
	type result struct {
		snap Snapshot
		err  error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-c.turn }()
		snap, err := c.collect(ctx, extracts)
		done <- result{snap, err}
	}()
	select {
	case r := <-done:
		return r.snap, r.err
	case <-ctx.Done():
		return Snapshot{}, ctx.Err()
	}
}

func (c *Collector) collect(ctx context.Context, extracts bool) (Snapshot, error) {
	unlock, err := c.reads.Ledger.lock()
	if err != nil {
		return Snapshot{}, err
	}
	defer unlock()
	// The turn and the end of ctx can come together, and the list below does things (it stamps, it
	// tells): nothing of it for a caller who has gone.
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	now := c.reads.Now()
	v := &view{r: c.reads, now: now, at: stamp(now), ends: map[string]status.TurnEndRead{}, asks: map[string]sessionx.Ask{}}

	list, err := c.reads.Sessions(ctx)
	sess := Source{Name: SourceSessions, Read: err == nil, ObservedAt: v.at}
	v.rows, v.metas = list.Rows, list.Metas
	for name, m := range v.metas {
		v.ends[name] = c.reads.TurnEnd(m)
	}
	sort.Strings(list.Unreadable)
	for _, n := range list.Unreadable {
		sess.Gaps = append(sess.Gaps, Gap{Key: sessionKey(n), Reason: GapUnreadable, Subject: n})
	}
	// A session whose record cannot be read hides its working copy, its pull requests and the end
	// of its agent's sign-in too.
	whole := err == nil && len(list.Unreadable) == 0
	agentSrc := Source{Name: SourceAgents, Read: whole, ObservedAt: v.at}

	waiting, signIns := v.sessionFacts()
	copies, copySrc := v.copyFacts(ctx, whole)
	prs, prSrc := v.pullRequestFacts(whole)
	mcp, mcpSrc := v.mcpFacts()
	cloud, cloudSrc := v.cloudFacts()

	snap := Snapshot{CollectedAt: v.at, Facts: []Fact{}, Sources: []Source{sess, copySrc, prSrc, agentSrc, mcpSrc, cloudSrc}}
	for _, fs := range [][]Fact{waiting, signIns, mcp, cloud, prs, copies} {
		snap.Facts = append(snap.Facts, fs...)
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err // what a cancelled read missed must not reach the ledger
	}
	if err := c.reads.Ledger.version(snap.Facts, snap.Sources, now); err != nil {
		return Snapshot{}, err
	}
	snap.Facts = slices.DeleteFunc(snap.Facts, func(f Fact) bool {
		if f.superseded {
			snap.staleGap(f)
		}
		return f.superseded || len(f.Reasons) == 0
	})
	if extracts {
		snap.Extracts, snap.ExtractsLeft = c.extracts(ctx, v, snap.Facts)
	}
	return snap, nil
}

// staleGap names f's subject as a gap of its source, unless it is one already.
func (s *Snapshot) staleGap(f Fact) {
	for i := range s.Sources {
		src := &s.Sources[i]
		if src.Name == f.source && !slices.ContainsFunc(src.Gaps, func(g Gap) bool { return g.Key == f.Key }) {
			src.Gaps = append(src.Gaps, Gap{Key: f.Key, Reason: GapStale, Subject: f.Item})
		}
	}
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func ref(s session.Session) SessionRef {
	return SessionRef{Name: s.Name, Display: s.Display, Kind: s.Kind, Alive: s.Alive}
}
