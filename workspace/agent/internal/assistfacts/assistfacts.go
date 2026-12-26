// Package assistfacts collects what the renewed Assistant speaks from (ADR 0159 decision 3): the
// member's sessions that wait, working copies with unsaved work, pull requests that need a hand
// and sign-ins that ended. No model takes part. Everything is read from what the Agent already
// holds or can read locally; nothing is resumed, answered or fetched for it.
//
// Two rules shape the types. A fact never stands for something that was not observed: what could
// not be read or was never measured is a Gap of its Source, because an empty list would read as
// "nothing to do". And a fact carries a key and a version (ledger.go), so that hiding one hides
// this occurrence and not the next.
package assistfacts

import (
	"context"
	"sort"
	"sync"
	"time"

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
)

// Fact is one thing that waits for the member. The strings that come from outside Agent Fleet
// (Title above all) are other people's text and are not scanned here: they go to a model or a
// notification only through Clean.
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

	source string
	mark   mark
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
	// ExtractsLeft counts the sessions that would have had an extract but for the limit.
	ExtractsLeft int `json:"extractsLeft,omitempty"`
}

// Reads are the collector's inputs, injectable for tests.
type Reads struct {
	Now func() time.Time
	// Metas are the session records; an error means that they could not be listed.
	Metas func() (metas []session.Meta, unreadable []string, err error)
	Rows  func(ctx context.Context) []session.Session
	Ask   func(m session.Meta) (sessionx.Ask, bool)
	// TurnEnd is the end of the session's newest turn as recorded or observed.
	TurnEnd func(m session.Meta) status.TurnEndRead
	Answer  func(m session.Meta) (text string, ok bool)
	// CopyKind tells what dir is: "git", "svn", or "" for a folder without version control.
	CopyKind func(dir string) string
	Copy     func(dir string) (gitx.CopyFacts, error)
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
	mu    sync.Mutex
	// answers are the cleaned extracts of finished turns, by session. Reading one parses the whole
	// transcript.
	answers map[string]Extract
}

func New(r Reads) *Collector { return &Collector{reads: r, answers: map[string]Extract{}} }

// view is what the kinds' builders share.
type view struct {
	r     Reads
	now   time.Time
	at    string
	rows  []session.Session
	metas map[string]session.Meta
	ends  map[string]status.TurnEndRead
}

// Collect reads every source once. An error means that the ledger could not be read: versions
// made up without it would bring back everything the member put aside.
func (c *Collector) Collect(ctx context.Context, extracts bool) (Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.reads.Now()
	v := &view{r: c.reads, now: now, at: stamp(now), metas: map[string]session.Meta{}, ends: map[string]status.TurnEndRead{}}

	metas, unreadable, err := c.reads.Metas()
	sess := Source{Name: SourceSessions, Read: err == nil, ObservedAt: v.at}
	if err == nil {
		// The rows first: building them records the turn ends and the PR reads used below.
		v.rows = c.reads.Rows(ctx)
		for _, m := range metas {
			v.metas[m.Name] = m
			v.ends[m.Name] = c.reads.TurnEnd(m)
		}
		sort.Strings(unreadable)
		for _, n := range unreadable {
			sess.Gaps = append(sess.Gaps, Gap{Key: sessionKey(n), Reason: GapUnreadable, Subject: n})
		}
	}
	// A session whose record cannot be read hides its working copy and its pull requests too.
	whole := err == nil && len(unreadable) == 0

	waiting, signIns := v.sessionFacts()
	copies, copySrc := v.copyFacts(ctx, whole)
	prs, prSrc := v.pullRequestFacts(whole)
	mcp, mcpSrc := v.mcpFacts()
	cloud, cloudSrc := v.cloudFacts()

	snap := Snapshot{CollectedAt: v.at, Facts: []Fact{}, Sources: []Source{sess, copySrc, prSrc, mcpSrc, cloudSrc}}
	for _, fs := range [][]Fact{waiting, signIns, mcp, cloud, prs, copies} {
		snap.Facts = append(snap.Facts, fs...)
	}
	if err := c.reads.Ledger.version(snap.Facts, snap.Sources, now); err != nil {
		return Snapshot{}, err
	}
	if extracts {
		snap.Extracts, snap.ExtractsLeft = c.extracts(v, snap.Facts)
	}
	return snap, nil
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func ref(s session.Session) SessionRef {
	return SessionRef{Name: s.Name, Display: s.Display, Kind: s.Kind, Alive: s.Alive}
}
