// Package watch is the watch engine of ADR 0133: sessions subscribe to a subject held by an
// external provider (a pull request, later a ticket or a deployment), source adapters read the
// provider, and the engine schedules the reads, de-duplicates what they report and hands each
// new event to a sink once. The engine knows time; an adapter knows one provider.
//
// Everything here is provider-neutral. A source reports the conditions that hold now (level),
// with a Version that fingerprints the state behind each; the engine turns that into "new to
// this subscription" by remembering which (type, version) it already delivered. That is what
// lets a watch made after the checks finished still fire at once (ADR 0133 §5).
package watch

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

// SubjectID names one watched thing across sources: "github:owner/repo#12". It is written into
// a notice header, so it is always a header token (TokenOK).
type SubjectID string

// Event is one condition a source saw. Summary is composed by the source from fields it
// controls (state, counts, numbers, the subject's reference); anything a third party wrote goes
// into Data and is rendered as quoted data (ADR 0133 rule 6.5).
type Event struct {
	Source  string     `json:"source"`
	Subject SubjectID  `json:"subject"`
	Type    string     `json:"type"`
	Version string     `json:"version"`
	Summary string     `json:"summary"`
	Data    []DataItem `json:"data,omitempty"`
	At      time.Time  `json:"at"`
	// Since is when the engine first queued an event of the type that is undelivered still, this one
	// or one it replaced. Zero in a state from before the field.
	Since time.Time `json:"since,omitzero"`
	// Failed marks a pr.checks.completed whose result is a failure, so a session's watch on
	// completed checks is known to have told what a built-in's pr.checks.failed would.
	Failed bool `json:"failed,omitempty"`
	// Occurred is when the thing the event reports happened, for a source whose subject is
	// shared by watches made at different times. A subscription created at or after it treats the
	// event as history and is not told. Zero means the event is about the present.
	Occurred time.Time `json:"occurred,omitempty"`
	// Count is the number of unresolved review threads on a pr.review.threads_unresolved, so a
	// watch that told two threads stands in for a built-in's two and not for its three.
	Count int `json:"count,omitempty"`

	// Ref, Result and Named are for the member's card (Card) alone; the notice text never uses
	// them. Ref is the subject's short name, as Summary gives it (o/r#7). Result is what Summary
	// says of the outcome, as a word the Console knows (one of the source's own, never provider
	// text). Named are the things Summary names and Data does not hold, such as a new tag.
	Ref    string     `json:"ref,omitempty"`
	Result string     `json:"result,omitempty"`
	Named  []DataItem `json:"named,omitempty"`
}

// DataItem is one piece of provider text: a check name and its link, a reviewer's login.
type DataItem struct {
	Text string `json:"text"`
	URL  string `json:"url,omitempty"`
	// Key is the source's own name for the item. No notice shows it.
	Key string `json:"key,omitempty"`
	// Role, Name, State and At are the same item in parts, for the member's card, which words them
	// in the member's language: what the item is to the event (one of the Role* constants), its
	// name without the words Text puts around it, its state and its time. An item with a Role and
	// no Name is left out of the card. One without a Role is shown there as its Text.
	Role  string    `json:"role,omitempty"`
	Name  string    `json:"name,omitempty"`
	State string    `json:"state,omitempty"`
	At    time.Time `json:"at,omitzero"`
}

// same reports whether d and o are the same item. Times are compared as instants: one that was saved
// and loaded is not == to the one it was.
func (d DataItem) same(o DataItem) bool {
	if !d.At.Equal(o.At) {
		return false
	}
	d.At = o.At
	return d == o
}

// The roles of a DataItem. The Console labels each one and shows the text of a notice with a role
// it does not know.
const (
	RoleRun        = "run"        // the finished CI run
	RoleJob        = "job"        // a failed job of it
	RoleStep       = "step"       // a failed step of it
	RoleCloser     = "closer"     // what closed the issue
	RoleLinked     = "linked"     // a merged pull request linked to the issue
	RoleLabel      = "label"      // the label added
	RoleLabels     = "labels"     // every label now
	RoleStatus     = "status"     // the ticket's status
	RoleResolution = "resolution" // the ticket's resolution
	RoleTag        = "tag"        // a new tag, or a release's
	RoleRelease    = "release"    // the release's name
	RoleNotes      = "notes"      // the release's notes: never named, so never in the card
	RoleComponent  = "component"  // a component that is not operational
	RoleIncident   = "incident"   // an incident of the status page
	RoleMention    = "mention"    // who mentioned the member
	RoleDiscussion = "discussion" // a new discussion
	RoleComment    = "comment"    // a new comment on a discussion
	RoleReply      = "reply"      // a new reply to a comment on a discussion
	RoleAnswer     = "answer"     // the comment marked as a discussion's answer
)

// Hint is the source's advice on when the subject is worth asking about again.
type Hint struct {
	After time.Duration
	// Settled marks a subject that will not change on its own any more (a merged PR); the
	// engine keeps reading it rarely, because a closed PR can be reopened.
	Settled bool
	// PokeUnserved says the read could not refresh what a poke was about (it still succeeded
	// for the rest), so the engine keeps the poke time for the next read.
	PokeUnserved bool
	// Partial is what a read that otherwise succeeded could not get; "" for nothing. Its events and
	// cursor count, and list_watches shows the text as the subject's error.
	Partial string
	// View is what the read saw of the subject, for the member's watch row. nil: this source has
	// nothing to show. It is built from the reads the poll already made; a source never makes a
	// request for it.
	View *SubjectView
}

// Subject states and merge states a SubjectView carries.
const (
	ViewOpen   = "open"
	ViewDraft  = "draft"
	ViewMerged = "merged"
	ViewClosed = "closed"

	MergeMergeable = "mergeable"
	MergeConflict  = "conflict"
	MergeUnknown   = "unknown"

	ChecksPassed  = "passed"
	ChecksFailed  = "failed"
	ChecksRunning = "running"
	// ChecksPartial: some checks were not read (a page limit) and none of those read is running
	// or failed, so the CI is neither known to have passed nor to be running.
	ChecksPartial = "partial"
)

// SubjectView is a source-neutral snapshot of a watched pull request as the latest successful
// read saw it. Title is provider text written by the PR's author.
type SubjectView struct {
	Title string `json:"title,omitempty"`
	// State is one of the View* constants; Merge one of the Merge* constants, "" for a PR that is
	// no longer open (mergeability says nothing then).
	State  string     `json:"state,omitempty"`
	Merge  string     `json:"merge,omitempty"`
	Checks ViewChecks `json:"checks,omitempty"`
	// ReadAt is when the provider's answer behind this view was read. The engine stamps the poll's
	// time when the source leaves it zero; a source that reuses a cached answer (Bitbucket) says
	// when that answer was read, so a cache hit does not make an old view look new.
	ReadAt time.Time `json:"read_at,omitempty"`
	// Head is the commit the checks and the mergeability were read for ("" for a merged or closed
	// PR, or a source that does not say). The Control Plane keeps CI per head.
	Head string `json:"head,omitempty"`
	// MergeUnread says the answer had no mergeability at all (not GitHub's null, "still
	// computing"): Merge is then no reading of the pull request.
	MergeUnread bool `json:"merge_unread,omitempty"`
	// Stale says part of the view (CI or merge state) could not be refreshed on this read and is
	// what an earlier read saw.
	Stale bool `json:"stale,omitempty"`
}

// ViewChecks is the head commit's CI. State is "" when nothing ran, so it never reads as green.
// Total and Pending are 0 when the provider's read does not count them (Bitbucket), Failed is
// then the failing checks the read named.
//
// Partial says some checks were left unread: Pending and Failed are then what was observed (a
// lower bound), never a claim about the rest, and Total is what the provider reported.
type ViewChecks struct {
	State   string `json:"state,omitempty"`
	Total   int    `json:"total,omitempty"`
	Pending int    `json:"pending,omitempty"`
	Failed  int    `json:"failed,omitempty"`
	Partial bool   `json:"partial,omitempty"`
	// Observed is, on a partial read only, how many checks were actually counted (Total adds the
	// unread ones), so the counts of a partial read can be told as a lower bound.
	Observed int `json:"observed,omitempty"`
	// Unverified says the answer behind the counts was not whole (a missing array or count, an
	// entry without a status or a conclusion): a state of "passed" or "" is then no confirmation.
	Unverified bool `json:"unverified,omitempty"`
}

// Resolved is what Resolve made of a reference.
type Resolved struct {
	Subject SubjectID
	URL     string // the subject's web page, https only; "" when unknown
	Name    string // the subject's name as its provider gives it; "" when the reference says enough
	// At is the instant a timed subject fires (the time source); zero for every other source.
	At time.Time
	// Told seeds the versions the subscription counts as already delivered, so a source can say
	// "the state that holds now is history; tell me the next one" (the fleet source's idle).
	Told map[string]string
	// Seed is state of the subject that holds at subscribe time and must survive until the first
	// read (the fleet source's open usage-limit episode). The engine hands it to the source's
	// SeedCursor together with the subject's cursor.
	Seed json.RawMessage
}

// Source is one provider's adapter.
type Source interface {
	Kind() string
	// Types are the event types this source can produce. watch refuses any other, so a watch
	// never waits for something its source cannot say (ADR 0133 §3).
	Types() []string
	// Resolve normalises a reference and checks that the member's own connection can read it.
	// It is the only place a source decides access. defaultRepo qualifies a bare "#12".
	Resolve(ctx context.Context, ref, defaultRepo string) (Resolved, error)
	// Poll reads one subject. cursor is what the previous Poll returned for it (nil the first
	// time); the events are every condition that holds now. want are the type patterns the
	// subject's subscriptions ask for, so a source can skip a costly read nobody needs.
	Poll(ctx context.Context, subject SubjectID, cursor json.RawMessage, want []string) ([]Event, json.RawMessage, Hint, error)
}

// PollItem is one subject of a batch read.
type PollItem struct {
	Subject SubjectID
	Cursor  json.RawMessage
	Want    []string
}

// PollResult is the answer for one PollItem; Subject names the item it answers.
type PollResult struct {
	Subject SubjectID
	Events  []Event
	Cursor  json.RawMessage
	Hint    Hint
	Err     error
}

// BatchPoller is a Source that reads several subjects in one call. The engine hands it its due
// subjects, least recently read first, at most MaxBatch at a time, instead of calling Poll for
// each; Poll is then unused.
type BatchPoller interface {
	Source
	MaxBatch() int
	PollBatch(ctx context.Context, items []PollItem) []PollResult
}

// MinIntervaler is a Source that bounds how often one subject is read, whatever its Hint says.
type MinIntervaler interface {
	MinPollInterval() time.Duration
}

// TypeChecker is a Source whose event types are not a fixed list (a member's MCP server): it
// judges the patterns of a watch itself, instead of the engine matching them against Types.
type TypeChecker interface {
	CheckTypes(patterns []string) error
}

// CursorSeeder is a Source that takes the Seed of a Resolve into the subject's cursor.
type CursorSeeder interface {
	SeedCursor(cursor, seed json.RawMessage) json.RawMessage
}

// BaselineSeeder is a CursorSeeder whose seed is the state that is history for the watch being
// made, on a subject other watches may already read. Taking all of it into the shared cursor
// would hide from those watches what changed since their last read, so SplitSeed takes in only
// what is history for every watch on the subject (all of it when the cursor was never seeded)
// and returns the rest, which the engine keeps on the new subscription (Own). Rebase is asked
// for each event matched against a subscription that holds an Own: it returns ev as that watch
// sees it, with cursor the read's answer, or ok false when nothing in ev is news to it. Settle
// runs after each read made for that watch (not one that was in flight when it was made) and
// returns what of own the shared cursor does not yet keep as history, nil once it all does.
type BaselineSeeder interface {
	CursorSeeder
	SplitSeed(cursor, seed json.RawMessage) (next, own json.RawMessage)
	Rebase(ev Event, cursor, own json.RawMessage) (Event, bool)
	Settle(own, cursor json.RawMessage) json.RawMessage
}

// Narrower is a Source whose event stands for everything it still knows of, such as a list of
// mentions, where a watch should hear only what it was not told yet. Narrow returns ev as sub is to
// hear it, from cursor, the read's answer; told is the version sub was last told, "" for none. ok
// false when nothing in it is news. What waits undelivered is replaced by the next narrowed event,
// which therefore has to cover it.
type Narrower interface {
	Narrow(ev Event, cursor json.RawMessage, sub Subscription, told string) (Event, bool)
}

// Warner is a Source whose reads can succeed and still leave one watch without something it waits
// for. Warn returns what list_watches shows for sub then, "" for nothing: an error of the subject
// would show on every watch of it.
type Warner interface {
	Warn(cursor json.RawMessage, sub Subscription) string
}

// StaleJudge is a Source that can show that a read which began before a watch was made reports,
// for that watch, a condition that had already ended when it was made. Stale is asked about a
// watch made while the read was in flight, with the read's answer (cursor) and the Seed of the
// watch's own Resolve; true keeps ev from that watch, whose next read tells it what holds then.
// It answers true only when it can show both that the read observed the subject before that
// Resolve did and that the condition did not hold in what the Resolve saw. Without that proof the
// event is matched as for any watch, since a condition the read alone saw may have begun after
// the watch was made.
type StaleJudge interface {
	Stale(ev Event, cursor, seed json.RawMessage) bool
}

// SubscriptionAuthorizer is a Source whose access rule can change after Resolve judged it (a
// session that stopped being visible to the watcher). The engine asks once per tick, before any
// read is matched or delivered, and ends a subscription that is refused with a watch.ended notice;
// the subject is shared, so only that subscription goes.
type SubscriptionAuthorizer interface {
	Authorize(sub Subscription) bool
}

type subscriberKey struct{}

// WithSubscriber carries the name of the session that is subscribing into Resolve, so a source
// can judge that session's kind. Only the engine sets it.
func WithSubscriber(ctx context.Context, session string) context.Context {
	return context.WithValue(ctx, subscriberKey{}, session)
}

// SubscriberFrom is the session that is subscribing, "" outside Subscribe.
func SubscriberFrom(ctx context.Context) string {
	s, _ := ctx.Value(subscriberKey{}).(string)
	return s
}

type ownerKey struct{}

// WithOwner carries the session that will receive the notices into Resolve, so a source can
// refuse a subject that is the receiver itself. Only the engine sets it.
func WithOwner(ctx context.Context, session string) context.Context {
	return context.WithValue(ctx, ownerKey{}, session)
}

// OwnerFrom is the session that receives the notices, "" outside Subscribe.
func OwnerFrom(ctx context.Context) string {
	s, _ := ctx.Value(ownerKey{}).(string)
	return s
}

type typesKey struct{}

// WithTypes carries the type patterns of the watch being made into Resolve, so a source can refuse a
// type that this subject, unlike others of the source, never has. Only the engine sets it.
func WithTypes(ctx context.Context, types []string) context.Context {
	return context.WithValue(ctx, typesKey{}, types)
}

// TypesFrom is the type patterns of the watch being made, nil outside Subscribe.
func TypesFrom(ctx context.Context) []string {
	t, _ := ctx.Value(typesKey{}).([]string)
	return t
}

// ErrRefused is a Resolve answer the caller should show as is: the reference is malformed, the
// subject does not exist, or the member's connection cannot read it.
type ErrRefused struct{ Reason string }

func (e *ErrRefused) Error() string { return e.Reason }

// ErrGone is a Poll answer that says the subject itself no longer exists or can no longer be read
// (a deleted run, a repository the connection lost). After goneConfirm failed reads in a row the
// engine ends the subject's watches and tells their owners the reason, instead of backing off
// forever. Reason is composed by the source from fields it controls (rule 6.5).
type ErrGone struct{ Reason string }

func (e *ErrGone) Error() string { return e.Reason }

// EventEnded is the notice an owner gets when its watch is ended because the subject is gone.
const EventEnded = "watch.ended"

// goneConfirm is how many consecutive ErrGone reads end a watch. The reads are spread by the
// error backoff, so a transient 404 from the provider does not end a healthy watch.
const goneConfirm = 3

// ErrRateLimited makes the engine leave the source alone until Until.
type ErrRateLimited struct{ Until time.Time }

func (e *ErrRateLimited) Error() string {
	return "rate limited until " + e.Until.UTC().Format(time.RFC3339)
}

// Until says when a subscription ends besides its deadline.
const (
	UntilFirst    = "first"    // after the first delivered event (the default)
	UntilDeadline = "deadline" // only at its deadline or with its owner
)

// Limits and defaults of ADR 0133 rule 6.2 / 6.3.
const (
	MaxPerOwner     = 20
	MaxTotal        = 200
	DefaultLifetime = 7 * 24 * time.Hour
	MaxLifetime     = 30 * 24 * time.Hour
)

// Subscription is one watch a session asked for.
type Subscription struct {
	ID      string    `json:"id"`
	Owner   string    `json:"owner"` // the session that owns the watch and receives its notices
	Source  string    `json:"source"`
	Subject SubjectID `json:"subject"`
	Ref     string    `json:"ref"` // the reference as the session gave it, for list_watches
	// Name is the subject's name as its provider gives it. Third-party text.
	Name string `json:"untrusted_name,omitempty"`
	// Requester is the session that asked when it is not the owner: a child that subscribed
	// with notify parent. The subscription belongs to the owner (ADR 0133 §5).
	Requester string    `json:"requester,omitempty"`
	URL       string    `json:"url,omitempty"`
	Types     []string  `json:"types"`
	Until     string    `json:"until"`
	Created   time.Time `json:"created"`
	Expires   time.Time `json:"expires"`
	// Due is when a time watch fires (UTC); zero for every other source. WakeID is the Control
	// Plane booking that starts a stopped workspace for it (ADR 0133 §7), set only for a watch
	// asked for with wake.
	Due    time.Time `json:"due,omitempty"`
	Wake   bool      `json:"wake,omitempty"`
	WakeID string    `json:"wake_id,omitempty"`
	// RepliesUntil: the member allowed the owner to answer this watch's notices without a
	// confirmation until then (SetReplies). The Control Plane decides on each reply; this says
	// whether to ask it, and shows the member.
	RepliesUntil time.Time `json:"replies_until,omitzero"`
	// Told is the version last delivered per event type. Sources report only what holds now,
	// so for a session's watch the last version per type is all de-duplication needs.
	Told map[string]string `json:"told,omitempty"`
	// ToldHeads are the heads a built-in knows were told, per head-keyed type, oldest first and
	// bounded: a force-push can bring one back, and Told alone would tell it again. Unlike Told,
	// which a claim sets before the delivery, a head enters only once it is certain (confirm).
	ToldHeads map[string][]string `json:"told_heads,omitempty"`
	// RunSeen is the pr.checks.completed version in Told whose result this agent saw: its claim
	// of the watch's notice, or a read of that version. A watch saved by an earlier agent has
	// none, and a built-in keeps the cover by type for a failure of that run's head until a read
	// shows whether the run it told failed (coverLocked); a run that passed gives back what the
	// built-in took (SavedCover).
	RunSeen string `json:"run_seen,omitempty"`
	// Pending are matched events not yet delivered, at most one per type (the newest state
	// replaces an older one that was never delivered, ADR 0133 §5).
	Pending []Event `json:"pending,omitempty"`
	// Heard are the links of comments not older than Told says that another watch of the session
	// showed it meanwhile (hear). The next notice leaves them out.
	Heard []string `json:"heard,omitempty"`
	// HeardAt is when the first of Heard was shown: the watch that waits longest tells next.
	HeardAt time.Time `json:"heard_at,omitzero"`
	// Done marks a first-match subscription whose notice is being injected. It is claimed on
	// disk before the injection, so a crash in between loses that notice instead of repeating
	// it; a load drops it.
	Done bool `json:"done,omitempty"`
	// Own is what this watch alone counts as history on a subject it shares with watches made
	// earlier (BaselineSeeder). Reads made for the watch settle it until the shared cursor
	// holds all of it.
	Own json.RawMessage `json:"own,omitempty"`

	// Built-in subscriptions only (builtin.go); a session's watch leaves them empty.
	// Builtin is the purpose that keeps the subscription.
	Builtin string `json:"builtin,omitempty"`
	// Notify is NotifyMember for one delivered to the member; Fallback NotifyMember sends to the
	// member when the owner is archived or takes no prompt.
	Notify   string `json:"notify,omitempty"`
	Fallback string `json:"fallback,omitempty"`
	// Max caps the deliveries, Sent counts them; SentAt is the last one into the owner session.
	Max    int       `json:"max,omitempty"`
	Sent   int       `json:"sent,omitempty"`
	SentAt time.Time `json:"sent_at,omitempty"`
	// Combine delivers every pending event in one notice.
	Combine bool `json:"combine,omitempty"`
	// Baseline types take the first observed state as told; Observed marks that it was seen.
	Baseline []string `json:"baseline,omitempty"`
	Observed bool     `json:"observed,omitempty"`
	// Tag is the feature's own key for the subject, for the sink.
	Tag string `json:"tag,omitempty"`
	// SavedCover marks a Told failure that rests only on runs no read has shown yet.
	SavedCover *SavedCover `json:"saved_cover,omitempty"`

	// Existing is set only on the answer to a repeated watch call: the subscription returned is
	// the one the session already held. It is never stored.
	Existing bool `json:"existing,omitempty"`
}

// tokenRE is the header token set of ADR 0133 §5: nothing in it can close a notice header or
// start a new line.
var tokenRE = regexp.MustCompile(`^[A-Za-z0-9.:/#_-]{1,200}$`)

// TokenOK reports whether s may be written into a notice header.
func TokenOK(s string) bool { return tokenRE.MatchString(s) }

// typeRE is an event type pattern: "pr.checks.completed", "pr.checks.*", "pr.*".
var typeRE = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*(\.\*)?$`)

// MatchType reports whether pattern selects typ. A pattern ends either in a name or in ".*".
func MatchType(pattern, typ string) bool {
	if p, ok := strings.CutSuffix(pattern, ".*"); ok {
		return strings.HasPrefix(typ, p+".")
	}
	return pattern == typ
}

// checkTypes refuses patterns that are malformed or select nothing the source can produce.
func checkTypes(patterns, available []string) error {
	if len(patterns) == 0 {
		return &ErrRefused{"types is required, e.g. [\"pr.checks.completed\"]; this source offers " + strings.Join(available, ", ")}
	}
	if len(patterns) > 20 {
		return &ErrRefused{"at most 20 types"}
	}
	for _, p := range patterns {
		if !typeRE.MatchString(p) {
			return &ErrRefused{"bad type " + quoteShort(p) + ": use a name such as pr.checks.completed, or a prefix such as pr.checks.*"}
		}
		ok := false
		for _, t := range available {
			if MatchType(p, t) {
				ok = true
				break
			}
		}
		if !ok {
			return &ErrRefused{"this source cannot report " + quoteShort(p) + "; it offers " + strings.Join(available, ", ")}
		}
	}
	return nil
}

func quoteShort(s string) string {
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60]) + "…"
	}
	b, _ := json.Marshal(s)
	return string(b)
}
