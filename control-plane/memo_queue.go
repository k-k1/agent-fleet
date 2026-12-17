package main

// Message queues, step 1a (ADR 0137 sections 1, 3 and 10, issue #4156): the queue settings,
// a message's state and provenance, the release bound to a content hash, and what the token
// face and /mcp may not do to a queue. Nothing here starts a session.
//
// Which face a request arrived by is fixed by the route it was registered on (routes.go,
// mcp_wiring.go) and passed into the shared memo cores as a memoVia. No request field can set
// a state, a provenance, a release hash or a release time.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentkinds"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentroutes"
	"github.com/k-k1/agent-fleet/control-plane/internal/memoafter"
	"github.com/k-k1/agent-fleet/control-plane/internal/memomodel"
	"github.com/k-k1/agent-fleet/control-plane/internal/memorecipe"
	"github.com/k-k1/agent-fleet/control-plane/internal/memoref"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Bounds on a create into a queue from the token face or /mcp (ADR 0137 section 3). The
// values are provisional (ADR 0137 open question 1).
const (
	memoQueueBodyMax       = 16 << 10
	memoQueueRatePerMinute = 30
	memoEnvelopePrefix     = "[agent-fleet:"
	memoProducerMax        = 200
)

// Settings bounds (ADR 0137 section 6).
const (
	memoQueueMaxActiveDefault = 2
	memoQueueMaxActiveMax     = 6
	memoQueueBatchDefault     = 1
	memoQueueBatchMax         = 20
	// A delivery open longer than max_task_hours is overdue (ADR 0137 section 6).
	memoQueueMaxTaskHoursDefault = 12
	memoQueueMaxTaskHoursMax     = 72
	// Fires by themselves: the daily bound, the longest window and the largest threshold.
	memoQueueMaxFiresDefault = 20
	memoQueueMaxFiresMax     = 200
	memoQueueWindowMax       = 24 * 60
	memoQueueOpenAfterMax    = 100
	memoQueueInstructionMax  = 16 << 10
)

// memoFace is the route a memo request arrived by.
type memoFace int

const (
	// memoFaceConsole is /api/memos*, with the member's Console session.
	memoFaceConsole memoFace = iota
	// memoFaceToken is /internal/memos*, with AF_MEMO_TOKEN from inside the workspace.
	memoFaceToken
	// memoFaceMCP is the CP's /mcp memo tools, with a PAT or an OAuth grant.
	memoFaceMCP
)

// memoVia is the face plus the attribution it carries: on the token face the session name and
// origin the Agent relay supplies, on /mcp the connection id. Attribution only: no rule reads it.
type memoVia struct {
	face                     memoFace
	producer, producerOrigin string
	// continuation and queueDelivery are the claim of a create that follows the message a queue
	// run was given (memo_continuation.go): the model's boolean, and the delivery id the Agent
	// stamped from the session's meta. Read on the token face only, and only as a claim: the
	// Control Plane decides from its own rows.
	continuation  bool
	queueDelivery string
	// askModel asks the member's Agent about the model a write names (memoModelAsk); nil asks nobody.
	askModel memomodel.Ask
}

var memoViaConsole = memoVia{face: memoFaceConsole}

func (v memoVia) provenance() string {
	switch v.face {
	case memoFaceConsole:
		return store.MemoProvenanceMember
	case memoFaceMCP:
		return store.MemoProvenanceMCP
	default:
		return store.MemoProvenanceWorkspace
	}
}

// fromWorkspace is a face that the member's Console session does not stand behind.
func (v memoVia) fromWorkspace() bool { return v.face != memoFaceConsole }

// memoContentHash is what a release is bound to: the body, the kind, the ref path, the
// attachments, the reference, the prerequisites, the start time, the run recipe, the repo and the category. The category is its name, so a rename changes the
// hash and a pending message's release is re-recorded in the same transaction.
func memoContentHash(m store.Memo) string {
	parts := append([]string{"memo-content/v1", m.Kind, m.Body, m.RefPath, m.Attachments, m.Repo, m.Category}, memoRefHashParts(m)...)
	parts = append(parts, memoafter.HashParts(m)...)
	parts = append(parts, memoafter.StartAfterHashParts(m)...)
	b, _ := json.Marshal(append(parts, memorecipe.HashParts(m)...))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// memoEffectiveProvenance reads an empty provenance as workspace, except on a row with an
// inbox origin: a binary that predates the column takes memos in without writing it.
func memoEffectiveProvenance(m store.Memo) string {
	if m.Provenance == "" && m.OriginItemID != "" {
		return store.MemoProvenanceInbox
	}
	if m.Provenance == "" {
		return store.MemoProvenanceWorkspace
	}
	return m.Provenance
}

func memoIsInbox(m store.Memo) bool {
	return m.OriginItemID != "" || m.Provenance == store.MemoProvenanceInbox
}

// memoStateLocked is a state from claimed on: such a message cannot be changed.
func memoStateLocked(s string) bool {
	switch s {
	case store.MemoStateClaimed, store.MemoStateDelivered, store.MemoStateUnconfirmed, store.MemoStateSuperseded:
		return true
	}
	return false
}

func memoNow() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// memoAcceptedBySetting is the one rule that skips the release press for a message from inside
// the workspace: the queue's switch is on, the message came by the token face, and the Agent
// named the session's origin as user. The token face is required because /mcp carries no
// session, and the recorded provenance and origin because an update carries no caller identity.
// Anything else, an empty or unknown origin included, answers false.
func memoAcceptedBySetting(m store.Memo, via memoVia, accept bool) bool {
	return accept && via.face == memoFaceToken &&
		memoEffectiveProvenance(m) == store.MemoProvenanceWorkspace && m.ProducerOrigin == store.MemoOriginUser
}

// memoEnter puts a message that enters a queue into its first state: pending for the member's
// own note arriving by the Console and, with the queue's switch on, for a message from a session
// the member started; held for everything else (ADR 0137 section 3). accept is the switch of the
// queue it enters. A memo the member already sent by hand enters as delivered: pending would
// fire it again.
func memoEnter(m store.Memo, via memoVia, accept bool) store.Memo {
	m.ReleasedBy = ""
	m.ChainID, m.ChainSeq, m.ChainDelivery = "", 0, ""
	if m.SentAt != "" {
		m.State, m.ReleaseHash, m.ReleasedAt = store.MemoStateDelivered, "", ""
		return m
	}
	if via.face == memoFaceConsole && memoEffectiveProvenance(m) == store.MemoProvenanceMember {
		m.State, m.ReleaseHash, m.ReleasedAt = store.MemoStatePending, memoContentHash(m), memoNow()
		return m
	}
	if memoAcceptedBySetting(m, via, accept) {
		m.State, m.ReleaseHash, m.ReleasedAt, m.ReleasedBy = store.MemoStatePending, memoContentHash(m), memoNow(), store.MemoReleasedBySetting
		return m
	}
	m.State, m.ReleaseHash, m.ReleasedAt = store.MemoStateHeld, "", ""
	return m
}

// memoQueueMove applies the queue rules to one row that goes from prev to next, where inPrev
// and inNext say whether each lies in a queue. Every write path that can change a hashed field
// or a row's queue goes through it, so a pending message's release hash is its content hash
// after every write. A plain note that stays out of every queue comes back unchanged. accept is
// the switch of the queue next is in (false when it is in none).
func memoQueueMove(prev, next store.Memo, inPrev, inNext, accept bool, via memoVia) (store.Memo, *apiError) {
	if inNext && memoIsInbox(next) {
		return next, &apiError{http.StatusConflict, errCodeMemoInboxInQueue, "a memo taken in from the inbox cannot be in a queue: it is sent alone, by you"}
	}
	moved := inPrev != inNext || memoContentHash(prev) != memoContentHash(next)
	if prev.State == store.MemoStateClaimed && moved {
		return next, &apiError{http.StatusConflict, errCodeMemoLocked, "this message has been taken by a delivery and cannot be changed"}
	}
	// A row in a flush in flight keeps what is being sent until the flush settles when it is,
	// or would become, a queue message: otherwise the settle would mark delivered a content
	// that entered the queue after the send began.
	if prev.SendToken != "" && (prev.State != "" || inNext) && moved {
		return next, &apiError{http.StatusConflict, errCodeMemoSending, "this message is being sent"}
	}
	if !inNext {
		// A plain note waits for nothing: a list left behind would block its every later move,
		// and come back if the category became a queue again.
		next.State, next.ReleaseHash, next.ReleasedAt, next.ReleasedBy = "", "", "", ""
		next.AfterIDs, next.HeldReason, next.StartAfter, next.Recipe = "", "", "", ""
		return next, nil
	}
	// A superseded message was replaced by a tidy run and comes back only by undoing it: whatever
	// else moves it, it never enters a queue again as held or pending.
	if prev.State == store.MemoStateSuperseded {
		return next, nil
	}
	if !inPrev || prev.State == "" {
		return memoEnter(next, via, accept), nil
	}
	if memoStateLocked(prev.State) || !moved {
		return next, nil
	}
	if prev.State == store.MemoStatePending {
		switch {
		case memoAcceptedBySetting(next, via, accept) && prev.Recipe == next.Recipe:
			// The switch already accepts that such a session could have added this text as a
			// new message, so a change of it keeps the state and records the release again.
			next.ReleaseHash, next.ReleasedAt, next.ReleasedBy = memoContentHash(next), memoNow(), store.MemoReleasedBySetting
		case via.fromWorkspace():
			next.State, next.ReleaseHash, next.ReleasedAt, next.ReleasedBy = store.MemoStateHeld, "", "", ""
		default:
			// The member's own edit keeps what admitted the message: a continuation stays one, so an
			// edit or a rename of its queue does not make it the root of a fresh chain.
			by := ""
			if prev.ReleasedBy == store.MemoReleasedByContinuation {
				by = prev.ReleasedBy
			}
			next.ReleaseHash, next.ReleasedAt, next.ReleasedBy = memoContentHash(next), memoNow(), by
		}
	}
	return next, nil
}

// memoTxErr carries an apiError out of a store.MemoTx callback, which rolls back on it.
type memoTxErr struct{ *apiError }

func (e memoTxErr) Error() string { return e.message }

func memoTxFail(aerr *apiError) error { return memoTxErr{aerr} }

// memoTxResult turns a MemoTx error back into the apiError to answer with.
func memoTxResult(err error) *apiError {
	if err == nil {
		return nil
	}
	var te memoTxErr
	if errors.As(err, &te) {
		return te.apiError
	}
	return internalErr(err)
}

// inQueue reports whether (repo, category) is a queue.
func memoInQueue(tx store.MemoTxOps, repo, category string) (bool, error) {
	_, ok, err := tx.QueueOf(repo, category)
	return ok, err
}

// memoMoveBucket moves every row of (repo, from) to category to, applying the queue rules to
// each. nextQueue is the destination's settings, or zero when it is plain. This handles the
// rename, the merge, the category delete and the settings create or delete. Those run through the
// Console or touch no queue from the token face, so accept is always false here: moving a bucket
// never makes a message pending by the switch.
func memoMoveBucket(tx store.MemoTxOps, repo, from, to string, inPrev bool, nextQueue store.MemoQueue, sameQueue bool, via memoVia) error {
	inNext := nextQueue.CategoryID != ""
	rows, err := tx.ListMemosIn(repo, from)
	if err != nil {
		return err
	}
	// dest is what the destination holds: for a merge the survivor's own rows, for a bucket that
	// becomes a queue (from == to) it starts empty and fills with the rows as they enter.
	var dest []store.Memo
	if inNext && to != from {
		if dest, err = tx.ListMemosIn(repo, to); err != nil {
			return err
		}
	}
	for _, prev := range rows {
		next := prev
		next.Category = to
		next, aerr := memoQueueMove(prev, next, inPrev, inNext, false, via)
		if aerr != nil {
			return memoTxFail(aerr)
		}
		if !via.fromWorkspace() && inPrev && inNext && prev.State == store.MemoStatePending && next.State == store.MemoStatePending {
			// A rename or a merge changes the release copy and hash and nothing that says who approved:
			// a switch-accepted, tidy-made or continuation message must not become the member's own.
			// The destination's own rules still decide what it may start (memoContinue).
			next.ReleasedBy = prev.ReleasedBy
		}
		if !sameQueue && prev.ChainID != "" {
			// A merge into another category ends the chain: the destination is another queue.
			next.ChainID, next.ChainSeq, next.ChainDelivery = "", 0, ""
		}
		if inNext {
			next = memoCheckMovedRecipe(nextQueue, next)
		}
		// The rows that stay or become open in a queue hold each reference once. A bucket that
		// cannot be made so is refused whole: which of two notes to drop is the member's choice.
		if inNext && memoOpenState(next.State) {
			if dup, ok := memoOpenRefIn(dest, next); ok {
				return memoTxFail(memoRefDuplicate(dup))
			}
			dest = append(dest, next)
		}
		if next != prev {
			if err := tx.WriteMemo(next); err != nil {
				return err
			}
		}
		// A merge into another queue leaves the order the run-next mark was a place in (memoUpdateFor);
		// a rename of the same queue keeps it.
		if !sameQueue && prev.RunNext {
			if _, err := tx.SetMemoRunNext(prev.ID, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// memoCreateBounds are the checks on a create into a queue from inside the workspace or /mcp.
// It answers the message to return instead when an identical one is already waiting.
func memoCreateBounds(tx store.MemoTxOps, m store.Memo) (*store.Memo, *apiError, error) {
	if len(m.Body) > memoQueueBodyMax {
		return nil, &apiError{http.StatusRequestEntityTooLarge, errCodeMemoTooLarge, fmt.Sprintf("a message in a queue is at most %d bytes", memoQueueBodyMax)}, nil
	}
	if strings.HasPrefix(m.Body, memoEnvelopePrefix) {
		return nil, &apiError{http.StatusBadRequest, errCodeMemoEnvelope, "a message that starts with \"" + memoEnvelopePrefix + "\" is refused"}, nil
	}
	rows, err := tx.ListMemosIn(m.Repo, m.Category)
	if err != nil {
		return nil, nil, err
	}
	h := memoContentHash(m)
	for i := range rows {
		if (rows[i].State == store.MemoStateHeld || rows[i].State == store.MemoStatePending) && memoContentHash(rows[i]) == h {
			return &rows[i], nil, nil
		}
	}
	n, err := tx.CountQueueIntakeSince(time.Now().UTC().Add(-time.Minute).Format(time.RFC3339))
	if err != nil {
		return nil, nil, err
	}
	if n >= memoQueueRatePerMinute {
		return nil, &apiError{http.StatusTooManyRequests, errCodeMemoRateLimited, fmt.Sprintf("at most %d messages a minute go into queues from a session", memoQueueRatePerMinute)}, nil
	}
	return nil, nil, nil
}

// clipProducer bounds the attribution the token face carries.
func clipProducer(s string) string {
	s = strings.TrimSpace(s)
	for len(s) > memoProducerMax {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

// --- Queue settings: Console only ----------------------------------------------------------

// memoQueueDTO is a queue's settings on the wire. Repo and category name the category row it
// belongs to, for display.
type memoQueueDTO struct {
	CategoryID       string  `json:"categoryId"`
	Repo             string  `json:"repo"`
	Category         string  `json:"category"`
	CategoryPosition int     `json:"categoryPosition"`
	Instruction      string  `json:"instruction"`
	AgentKind        string  `json:"agentKind"`
	Model            string  `json:"model"`
	Effort           string  `json:"effort"`
	Route            string  `json:"route"`
	SpendCapUSD      float64 `json:"spendCapUsd"`
	Worktree         bool    `json:"worktree"`
	// AcceptOwnSessions is the switch "accept from sessions I started": a message from a session
	// the member started enters without a release. Off by default.
	AcceptOwnSessions bool `json:"acceptOwnSessions"`
	// ContinuationMax is how many continuations of one released message a run may add without a
	// press (0 turns it off, at most memoContinuationCeiling). The default for every queue is 4.
	ContinuationMax int `json:"continuationMax"`
	MaxActive       int `json:"maxActive"`
	Batch           int `json:"batch"`
	// MaxTaskHours is how long one of its deliveries may stay open before it is overdue.
	MaxTaskHours int `json:"maxTaskHours"`
	// When the queue fires by itself (ADR 0137 section 6): OpenCron, OpenMinutes and TZ are a
	// window, OpenAfter a threshold, none of them always. MaxFiresPerDay bounds 24 hours.
	OpenCron       string `json:"openCron"`
	OpenMinutes    int    `json:"openMinutes"`
	TZ             string `json:"tz"`
	OpenAfter      int    `json:"openAfter"`
	MaxFiresPerDay int    `json:"maxFiresPerDay"`
	// State, set by the Control Plane: Paused is the circuit breaker (PausedAt, PausedReason),
	// Draining a threshold queue that is emptying, and NoReportAt is set while its fires by
	// themselves are held back because the workspace's Agent does not send the queue report.
	Paused       bool   `json:"paused"`
	PausedAt     string `json:"pausedAt"`
	PausedReason string `json:"pausedReason"`
	Draining     bool   `json:"draining"`
	NoReportAt   string `json:"noReportAt"`
	// NoRefsAt is set while the Agent cannot show a reference: the messages that carry one stay
	// where they are, and the rest of the queue fires as usual.
	NoRefsAt string `json:"noRefsAt"`
	// Tidy turns the tidy run before a fire on (ADR 0137 section 8), TidyDestinations are the
	// queues a run may move a message to as pending, and NoTidyAt is set while the workspace's
	// Agent cannot tidy. A guard rail, not a wall: see memo_tidy.go.
	Tidy             bool     `json:"tidy"`
	TidyDestinations []string `json:"tidyDestinations"`
	NoTidyAt         string   `json:"noTidyAt"`
	Enabled          bool     `json:"enabled"`
	Generation       int      `json:"generation"`
	// Revision names the settings as they are now (memoQueueRevision). A settings PUT sends back the
	// one its form was opened on.
	Revision  string `json:"revision"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
	// Waiting is set by the list only: why a queue with notes waiting starts nothing now (see
	// memoQueueWaiting). Absent when nothing waits or a run can start.
	Waiting *memoWaiting `json:"waiting,omitempty"`
	// FireBlock is set by the list only: why a press of "Run now" would be refused now (see
	// memoFireBlock), a reason of the same shape as Waiting. Absent when a press would claim
	// something.
	FireBlock *memoWaiting `json:"fireBlock,omitempty"`
	// RepoCheck is the last read of the repository's settings file (#4881), present only while it
	// was compared with the settings and the category as they are now.
	RepoCheck *memoRepoCheckWire `json:"repoCheck,omitempty"`
}

func memoQueueToDTO(q store.MemoQueue, c store.MemoCategory) memoQueueDTO {
	return memoQueueDTO{CategoryID: q.CategoryID, Repo: c.Repo, Category: c.Name, CategoryPosition: c.Position, Instruction: q.Instruction,
		AgentKind: q.AgentKind, Model: q.Model, Effort: q.Effort, Route: q.Route, SpendCapUSD: q.SpendCapUSD,
		Worktree: q.Worktree, AcceptOwnSessions: q.AcceptOwnSessions, ContinuationMax: memoContinuationMax(q), MaxActive: q.MaxActive, Batch: q.Batch, MaxTaskHours: memoQueueTaskHours(q),
		OpenCron: q.OpenCron, OpenMinutes: q.OpenMinutes, TZ: q.TZ, OpenAfter: q.OpenAfter, MaxFiresPerDay: memoQueueFiresPerDay(q),
		Paused: q.Paused, PausedAt: q.PausedAt, PausedReason: q.PausedReason, Draining: q.Draining, NoReportAt: q.NoReportAt, NoRefsAt: q.NoRefsAt,
		Tidy: q.Tidy, TidyDestinations: nonNilIDs(q.TidyDestinations), NoTidyAt: q.NoTidyAt,
		Enabled: q.Enabled, Generation: q.Generation, Revision: memoQueueRevision(q), CreatedAt: q.CreatedAt, UpdatedAt: q.UpdatedAt,
		RepoCheck: memoRepoCheckOf(q, c)}
}

// memoQueueIn is a PUT body. Omitted numbers and worktree take their defaults: a PUT replaces
// the whole settings row.
type memoQueueIn struct {
	Instruction string  `json:"instruction"`
	AgentKind   string  `json:"agentKind"`
	Model       string  `json:"model"`
	Effort      string  `json:"effort"`
	Route       string  `json:"route"`
	SpendCapUSD float64 `json:"spendCapUsd"`
	Worktree    *bool   `json:"worktree"`
	// AcceptOwnSessions omitted means off.
	AcceptOwnSessions bool `json:"acceptOwnSessions"`
	// ContinuationMax is omitted for the default of 4 (a PUT replaces the row), 0 turns it off.
	ContinuationMax *int `json:"continuationMax"`
	MaxActive       *int `json:"maxActive"`
	Batch           *int `json:"batch"`
	// MaxTaskHours is omitted for the default, like the numbers above.
	MaxTaskHours   *int   `json:"maxTaskHours"`
	OpenCron       string `json:"openCron"`
	OpenMinutes    int    `json:"openMinutes"`
	TZ             string `json:"tz"`
	OpenAfter      int    `json:"openAfter"`
	MaxFiresPerDay *int   `json:"maxFiresPerDay"`
	Enabled        bool   `json:"enabled"`
	// Tidy omitted means off, like AcceptOwnSessions. TidyDestinations are category ids.
	Tidy             bool     `json:"tidy"`
	TidyDestinations []string `json:"tidyDestinations"`
}

// memoQueuePutIn is PUT /api/memo-queues/{categoryId}: the settings, and the revision of the ones
// the form was opened on, "" when the category had none. A revision that is not the stored one's
// answers 409 memo_queue_settings_stale and an omitted one 400 memo_queue_revision_required, so a
// form never overwrites settings it did not show.
type memoQueuePutIn struct {
	memoQueueIn
	Revision *string `json:"revision"`
}

// memoQueueRevision names a queue's settings by their content, like memoRepoApprovalTag: updatedAt
// has one-second steps, and a pause, a resume or a drain must not refuse an open form.
func memoQueueRevision(q store.MemoQueue) string {
	in := memoQueueInFrom(q)
	// A row being saved holds nil where the same row read back holds an empty list.
	in.TidyDestinations = nonNilIDs(in.TidyDestinations)
	b, _ := json.Marshal(in)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

func nonNilIDs(ids []string) []string {
	if ids == nil {
		return []string{}
	}
	return ids
}

// memoQueueFiresPerDay is the queue's daily bound, the default for a row that never had one.
func memoQueueFiresPerDay(q store.MemoQueue) int {
	if q.MaxFiresPerDay < 1 {
		return memoQueueMaxFiresDefault
	}
	return q.MaxFiresPerDay
}

// memoQueueTaskHours is the queue's overdue bound, the default for a row that never had one.
func memoQueueTaskHours(q store.MemoQueue) int {
	if q.MaxTaskHours < 1 {
		return memoQueueMaxTaskHoursDefault
	}
	return q.MaxTaskHours
}

func badQueueSettings(msg string) *apiError {
	return &apiError{http.StatusBadRequest, errCodeMemoQueueBadSettings, msg}
}

// validate normalizes a PUT body into the settings row (category, membership and timestamps
// unset).
func (in memoQueueIn) validate() (store.MemoQueue, *apiError) {
	q := store.MemoQueue{
		Instruction: strings.TrimSpace(in.Instruction),
		AgentKind:   strings.TrimSpace(in.AgentKind),
		Model:       strings.TrimSpace(in.Model),
		Effort:      strings.TrimSpace(in.Effort),
		Route:       strings.TrimSpace(in.Route),
		SpendCapUSD: in.SpendCapUSD,
		Worktree:    true,
		MaxActive:   memoQueueMaxActiveDefault,
		Batch:       memoQueueBatchDefault,
		Enabled:     in.Enabled,

		AcceptOwnSessions: in.AcceptOwnSessions,
		ContinuationMax:   memoContinuationDefault,
		Tidy:              in.Tidy,
		MaxTaskHours:      memoQueueMaxTaskHoursDefault,
		MaxFiresPerDay:    memoQueueMaxFiresDefault,
		OpenCron:          strings.TrimSpace(in.OpenCron),
		OpenMinutes:       in.OpenMinutes,
		TZ:                strings.TrimSpace(in.TZ),
		OpenAfter:         in.OpenAfter,
	}
	if q.AgentKind == "" {
		q.AgentKind = "claude"
	}
	if q.AgentKind == "shell" || q.AgentKind == "ssm" {
		return q, badQueueSettings("a queue's consumer must be an agent: " + q.AgentKind + " is refused")
	}
	if err := agentkinds.CheckCreateKind(q.AgentKind); err != nil {
		return q, badQueueSettings(err.Error())
	}
	if q.Model != "" && !launchModelRe.MatchString(q.Model) {
		return q, badQueueSettings("model is not a model id")
	}
	if !validRecipeToken(q.Effort) {
		return q, badQueueSettings("effort is not an effort level")
	}
	if q.Route != "" {
		if _, err := agentroutes.CheckCreateRoute(q.AgentKind, &agentroutes.Selection{Route: q.Route}); err != nil {
			return q, badQueueSettings(err.Error())
		}
	}
	if q.SpendCapUSD < 0 || q.SpendCapUSD > maxLaunchBudgetUS || q.SpendCapUSD != q.SpendCapUSD {
		return q, badQueueSettings(fmt.Sprintf("spendCapUsd must be between 0 and %d (0 = no cap)", maxLaunchBudgetUS))
	}
	if in.Worktree != nil {
		q.Worktree = *in.Worktree
	}
	if in.ContinuationMax != nil {
		q.ContinuationMax = *in.ContinuationMax
	}
	if q.ContinuationMax < 0 || q.ContinuationMax > memoContinuationCeiling {
		return q, badQueueSettings(fmt.Sprintf("continuationMax must be between 0 and %d", memoContinuationCeiling))
	}
	if in.MaxActive != nil {
		q.MaxActive = *in.MaxActive
	}
	if q.MaxActive < 1 || q.MaxActive > memoQueueMaxActiveMax {
		return q, badQueueSettings(fmt.Sprintf("maxActive must be between 1 and %d", memoQueueMaxActiveMax))
	}
	if in.Batch != nil {
		q.Batch = *in.Batch
	}
	if q.Batch < 1 || q.Batch > memoQueueBatchMax {
		return q, badQueueSettings(fmt.Sprintf("batch must be between 1 and %d", memoQueueBatchMax))
	}
	if in.MaxTaskHours != nil {
		q.MaxTaskHours = *in.MaxTaskHours
	}
	if q.MaxTaskHours < 1 || q.MaxTaskHours > memoQueueMaxTaskHoursMax {
		return q, badQueueSettings(fmt.Sprintf("maxTaskHours must be between 1 and %d", memoQueueMaxTaskHoursMax))
	}
	if in.MaxFiresPerDay != nil {
		q.MaxFiresPerDay = *in.MaxFiresPerDay
	}
	if q.MaxFiresPerDay < 1 || q.MaxFiresPerDay > memoQueueMaxFiresMax {
		return q, badQueueSettings(fmt.Sprintf("maxFiresPerDay must be between 1 and %d", memoQueueMaxFiresMax))
	}
	if q.OpenAfter < 0 || q.OpenAfter > memoQueueOpenAfterMax {
		return q, badQueueSettings(fmt.Sprintf("openAfter must be between 0 (off) and %d", memoQueueOpenAfterMax))
	}
	if q.OpenCron != "" {
		if q.OpenAfter != 0 {
			return q, badQueueSettings("a queue opens in a window or after a number of messages, not both")
		}
		if _, err := parseCron(q.OpenCron); err != nil {
			return q, badQueueSettings("openCron: " + err.Error())
		}
		if q.OpenMinutes < 1 || q.OpenMinutes > memoQueueWindowMax {
			return q, badQueueSettings(fmt.Sprintf("openMinutes must be between 1 and %d", memoQueueWindowMax))
		}
		if q.TZ != "" {
			if _, err := time.LoadLocation(q.TZ); err != nil {
				return q, badQueueSettings("tz is not an IANA time zone")
			}
		}
	} else {
		q.OpenMinutes, q.TZ = 0, ""
	}
	if len(q.Instruction) > memoQueueInstructionMax {
		return q, badQueueSettings(fmt.Sprintf("instruction is at most %d bytes", memoQueueInstructionMax))
	}
	seen := map[string]bool{}
	for _, id := range in.TidyDestinations {
		id = strings.TrimSpace(id)
		if id == "" {
			return q, badQueueSettings("tidyDestinations holds an empty id")
		}
		if !seen[id] {
			seen[id] = true
			q.TidyDestinations = append(q.TidyDestinations, id)
		}
	}
	if len(q.TidyDestinations) > store.MaxTidyDestinations {
		return q, badQueueSettings(fmt.Sprintf("tidyDestinations holds at most %d queues", store.MaxTidyDestinations))
	}
	if q.Enabled && q.Instruction == "" {
		return q, &apiError{http.StatusBadRequest, errCodeMemoQueueNoInstruction, "a queue without an instruction cannot be enabled"}
	}
	return q, nil
}

// memoQueuesWire is GET /api/memo-queues: the member's queues and whether their tenant lets
// them create one (tenant.memo_queues). Existing queues are listed whatever the switch says.
type memoQueuesWire struct {
	TenantEnabled bool `json:"tenantEnabled"`
	OpenRuns      int  `json:"openRuns"`
	RunLimit      int  `json:"runLimit"`
	// RepoSettings is whether the repository settings routes are on (AF_MEMO_QUEUE_REPO_SETTINGS):
	// the Console offers the check and the export only then.
	RepoSettings bool           `json:"repoSettings"`
	Queues       []memoQueueDTO `json:"queues"`
}

// listQueues is also served on the token face (GET /internal/memo-queues), read-only.
func (a memoAPI) listQueues(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	on, err := a.mgr.store.GetTenantMemoQueues(r.Context(), mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	qs, err := a.store.ListMemoQueues(r.Context(), mv.MembershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	cats, err := a.store.ListCategories(r.Context(), mv.MembershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	byID := map[string]store.MemoCategory{}
	for _, c := range cats {
		byID[c.ID] = c
	}
	stats, err := a.store.ListMemberQueuePendingStats(r.Context(), mv.MembershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := make([]memoQueueDTO, 0, len(qs))
	queueSet := make(map[string]struct{}, len(qs))
	for _, q := range qs {
		queueSet[q.CategoryID] = struct{}{}
	}
	now := time.Now()
	var capacity store.MemoRunCapacity
	err = a.store.MemoRead(r.Context(), mv.MembershipID, func(rd store.MemoWaitOps) error {
		var err error
		capacity, err = rd.MemoRunCapacity("")
		if err != nil {
			return err
		}
		for _, q := range qs {
			c, ok := byID[q.CategoryID]
			if !ok {
				continue
			}
			dto := memoQueueToDTO(q, c)
			if !a.mgr.memoRepoSettings {
				// The card that would show the difference is not offered: neither is a mark for it.
				dto.RepoCheck = nil
			}
			// A destination whose queue settings are gone is not shown: apply ignores it the same way.
			dto.TidyDestinations = []string{}
			for _, id := range q.TidyDestinations {
				if _, isQ := queueSet[id]; isQ {
					dto.TidyDestinations = append(dto.TidyDestinations, id)
				}
			}
			var err error
			if dto.Waiting, err = memoQueueWaiting(rd, q, on, stats[q.CategoryID], now); err != nil {
				return err
			}
			if dto.FireBlock, err = memoFireBlock(rd, q, stats[q.CategoryID]); err != nil {
				return err
			}
			out = append(out, dto)
		}
		return nil
	})
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, memoQueuesWire{TenantEnabled: on, OpenRuns: capacity.Open, RunLimit: capacity.Limit,
		RepoSettings: a.mgr.memoRepoSettings, Queues: out})
}

// putQueue creates or replaces a category's queue settings. A category that becomes a queue
// takes its memos in under the rules of a Console write: the member's own become pending,
// everything else held. A category holding a memo taken in from the inbox cannot become one.
// Refused while the member's tenant has memo queues off (tenant_memo_queues.go): that switch
// is what keeps queue rows away from a Control Plane binary without the queue rules.
// The body names the revision it was made from (memoQueuePutIn), compared behind the membership's
// lock: an approval whose answer a proxy lost may commit after the Console read the settings again,
// and no client can tell that order.
func (a memoAPI) putQueue(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	if on, err := a.mgr.store.GetTenantMemoQueues(r.Context(), mv.TenantID); err != nil || !on {
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		writeAPIErr(w, &apiError{http.StatusConflict, errCodeMemoQueuesDisabled, "your tenant has not turned memo queues on"})
		return
	}
	var body memoQueuePutIn
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	if body.Revision == nil {
		// A code of its own: a Console loaded before the field existed shows this message.
		writeAPIErr(w, &apiError{http.StatusBadRequest, errCodeMemoQueueRevisionRequired,
			"revision (the settings being edited) is required; reload the Console and edit the settings again"})
		return
	}
	in := body.memoQueueIn
	q, aerr := in.validate()
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	var out memoQueueDTO
	models := memomodel.New(a.mgr.memoModelAsk(r.Context(), mv.MembershipID))
	err := models.Do(func() error {
		return a.store.MemoTx(r.Context(), mv.MembershipID, func(tx store.MemoTxOps) error {
			c, ok, err := tx.GetCategory(r.PathValue("categoryId"))
			if err != nil {
				return err
			}
			if !ok {
				return memoTxFail(&apiError{http.StatusNotFound, "not_found", "category not found"})
			}
			cur, existed, err := tx.GetQueue(c.ID)
			if err != nil {
				return err
			}
			now := ""
			if existed {
				now = memoQueueRevision(cur)
			}
			if now != *body.Revision {
				return memoTxFail(&apiError{http.StatusConflict, errCodeMemoQueueSettingsStale,
					"the settings changed since they were read; read them again and retry"})
			}
			saved, err := memoPutQueueTx(tx, c, mv.MembershipID, q, in, nil, models)
			if err != nil {
				return err
			}
			out = memoQueueToDTO(saved, c)
			return nil
		})
	})
	if aerr := memoTxResult(err); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// memoPutQueueTx saves validated settings q (from in.validate) for category c inside a MemoTx and
// answers the row as stored. Every write of queue settings goes through it: the Console's PUT and
// the approval of a repository's settings file. kept are tidy destinations the write carries over
// as stored, unchecked: the approval does not touch the destinations, and one whose settings were
// removed since still names a category a tidy offers (memoTidyDestinations). models checks a model
// the write changes the run of; run the transaction through its Do.
func memoPutQueueTx(tx store.MemoTxOps, c store.MemoCategory, membershipID string, q store.MemoQueue, in memoQueueIn, kept []string, models *memomodel.Check) (store.MemoQueue, error) {
	cur, existed, err := tx.GetQueue(c.ID)
	if err != nil {
		return store.MemoQueue{}, err
	}
	// A destination is another queue of the member's: a run could not move a message out of a
	// queue into itself, and an id that is no queue of theirs names nothing.
	for _, id := range q.TidyDestinations {
		if slices.Contains(kept, id) && id != c.ID {
			continue
		}
		if _, isQ, err := tx.GetQueue(id); err != nil {
			return store.MemoQueue{}, err
		} else if !isQ || id == c.ID {
			return store.MemoQueue{}, memoTxFail(badQueueSettings("tidyDestinations must name other queues of yours"))
		}
	}
	// Settings that keep their agent, model and route are saved whatever the Agent says of them now:
	// a model its vendor retired must not stop the member from turning the queue off.
	if run := memoModelRun(q.AgentKind, q.Model, q.Route); !existed || run != memoModelRun(cur.AgentKind, cur.Model, cur.Route) {
		if aerr, err := memoModelRefused(models, run); err != nil {
			return store.MemoQueue{}, err
		} else if aerr != nil {
			return store.MemoQueue{}, memoTxFail(aerr)
		}
	}
	now := store.NowTS()
	q.CategoryID, q.MembershipID, q.UpdatedAt = c.ID, membershipID, now
	if existed {
		q.CreatedAt, q.Generation, q.NoTidyAt = cur.CreatedAt, cur.Generation, cur.NoTidyAt
		// A client that does not know the field (an older Console tab) must not turn the member's
		// 0 back into the default: an omitted value keeps what is stored.
		if in.ContinuationMax == nil {
			q.ContinuationMax = cur.ContinuationMax
		}
	} else {
		q.CreatedAt = now
		if err := memoMoveBucket(tx, c.Repo, c.Name, c.Name, false, q, false, memoViaConsole); err != nil {
			return store.MemoQueue{}, err
		}
	}
	if err := tx.PutQueue(q); err != nil {
		return store.MemoQueue{}, err
	}
	if existed {
		// New defaults may leave a message's recipe unable to create a run: it is held now, so the
		// list's counts (SQL) agree at once with what a fire would claim.
		rows, err := tx.ListMemosIn(c.Repo, c.Name)
		if err != nil {
			return store.MemoQueue{}, err
		}
		if _, err := memoHoldInvalidRecipes(tx, q, rows); err != nil {
			return store.MemoQueue{}, err
		}
	}
	return q, nil
}

// deleteQueue removes a category's settings: its messages leave the queue and are plain notes
// again. Deleting settings that do not exist is a no-op.
func (a memoAPI) deleteQueue(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	err := a.store.MemoTx(r.Context(), mv.MembershipID, func(tx store.MemoTxOps) error {
		c, ok, err := tx.GetCategory(r.PathValue("categoryId"))
		if err != nil {
			return err
		}
		if !ok {
			return memoTxFail(&apiError{http.StatusNotFound, "not_found", "category not found"})
		}
		if _, isQ, err := tx.GetQueue(c.ID); err != nil || !isQ {
			return err
		}
		if err := memoMoveBucket(tx, c.Repo, c.Name, c.Name, true, store.MemoQueue{}, false, memoViaConsole); err != nil {
			return err
		}
		return tx.DeleteQueue(c.ID)
	})
	if aerr := memoTxResult(err); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// resumeQueue (POST /api/memo-queues/{categoryId}/resume) lifts the circuit breaker's pause and
// restarts its count from now. Console only. A queue that is not paused answers the same.
func (a memoAPI) resumeQueue(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	// Behind the membership lock, like the breaker's pause, so that a pause decided on failures
	// from before this resume cannot land after it.
	found := false
	err := a.store.MemoTx(r.Context(), mv.MembershipID, func(tx store.MemoTxOps) (err error) {
		found, err = tx.ResumeQueue(r.PathValue("categoryId"), store.DeliveryTS(time.Now()))
		return err
	})
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !found {
		writeAPIErr(w, &apiError{http.StatusNotFound, "not_found", "queue not found"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Release: Console only -----------------------------------------------------------------

// memoReleaseIn names the messages a release card showed, each with the content hash it showed.
type memoReleaseIn struct {
	Items []memoReleaseItem `json:"items"`
}

type memoReleaseItem struct {
	ID          string `json:"id"`
	ContentHash string `json:"contentHash"`
}

// memoReleaseOut is a release's answer: the messages now pending, or, with 409, the ones whose
// content no longer matches what the card showed. Nothing is released when any is stale.
type memoReleaseOut struct {
	Released []memoDTO `json:"released"`
	Stale    []string  `json:"stale"`
}

// release moves held messages to pending, all or none, each only if its current content hash
// is the one the member saw. Each release is a conditional write on the message's own row.
func (a memoAPI) release(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	var in memoReleaseIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	if len(in.Items) == 0 {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "no_ids", "items is required"})
		return
	}
	out := memoReleaseOut{Released: []memoDTO{}, Stale: []string{}}
	err := a.store.MemoTx(r.Context(), mv.MembershipID, func(tx store.MemoTxOps) error {
		at := memoNow()
		for _, it := range in.Items {
			m, ok, err := tx.GetMemo(it.ID)
			if err != nil {
				return err
			}
			if !ok {
				return memoTxFail(&apiError{http.StatusNotFound, "not_found", "memo not found"})
			}
			h := memoContentHash(m)
			if m.State == store.MemoStatePending && m.ReleaseHash == h && h == it.ContentHash {
				out.Released = append(out.Released, memoToDTO(m))
				continue
			}
			if m.State != store.MemoStateHeld && m.State != store.MemoStatePending {
				return memoTxFail(&apiError{http.StatusConflict, errCodeMemoLocked, "only a held message can be released"})
			}
			inQ, err := memoInQueue(tx, m.Repo, m.Category)
			if err != nil {
				return err
			}
			if !inQ {
				return memoTxFail(&apiError{http.StatusConflict, errCodeMemoInQueue, "this memo is not in a queue"})
			}
			if h != it.ContentHash {
				out.Stale = append(out.Stale, m.ID)
				continue
			}
			won, err := tx.ReleaseMemo(m, h, at)
			if err != nil {
				return err
			}
			if !won {
				out.Stale = append(out.Stale, m.ID)
				continue
			}
			m.State, m.ReleaseHash, m.ReleasedAt, m.ReleasedBy = store.MemoStatePending, h, at, ""
			m.ChainID, m.ChainSeq, m.ChainDelivery = "", 0, ""
			out.Released = append(out.Released, memoToDTO(m))
		}
		if len(out.Stale) > 0 {
			return memoTxFail(&apiError{http.StatusConflict, errCodeMemoReleaseStale, "a message changed since it was shown"})
		}
		return nil
	})
	if aerr := memoTxResult(err); aerr != nil {
		if aerr.code == errCodeMemoReleaseStale {
			writeJSON(w, http.StatusConflict, memoReleaseConflict{Error: memoReleaseConflictErr{Code: aerr.code, Message: aerr.message, Stale: out.Stale}})
			return
		}
		writeAPIErr(w, aerr)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// memoReleaseConflict is the 409 of a stale release: the usual error envelope plus the ids
// whose content changed, so the card can be refreshed.
type memoReleaseConflict struct {
	Error memoReleaseConflictErr `json:"error"`
}

type memoReleaseConflictErr struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Stale   []string `json:"stale"`
}

// --- Typed references (ADR 0137 section 4) ----------------------------------------------------
// A message may carry a pointer {provider, key, url} to a work item, with the member's own note
// beside it. The item's body is never copied: the session reads it with gh or jira.

// memoRefWire is a reference on the wire. In a patch an object with all three empty clears it.
type memoRefWire struct {
	Provider string `json:"provider"`
	Key      string `json:"key"`
	URL      string `json:"url"`
}

func (r memoRefWire) empty() bool { return r.Provider == "" && r.Key == "" && r.URL == "" }

func memoRefToWire(m store.Memo) *memoRefWire {
	if m.RefKey == "" {
		return nil
	}
	return &memoRefWire{Provider: m.RefProvider, Key: m.RefKey, URL: m.RefURL}
}

func memoRefInvalid(format string, a ...any) *apiError {
	return &apiError{http.StatusBadRequest, errCodeMemoRefInvalid, fmt.Sprintf(format, a...)}
}

// memoRefNormalize is memoref.Normalize against workItemProviders.
func memoRefNormalize(in memoRefWire) (memoRefWire, *apiError) {
	r, err := memoref.Normalize(memoref.Ref{Provider: in.Provider, Key: in.Key, URL: in.URL}, func(p string) bool { return workItemProviders[p] })
	if err != nil {
		return memoRefWire{}, memoRefInvalid("%s", err.Error())
	}
	return memoRefWire{Provider: r.Provider, Key: r.Key, URL: r.URL}, nil
}
func memoSetRef(m store.Memo, r memoRefWire) store.Memo {
	m.RefProvider, m.RefKey, m.RefURL = r.Provider, r.Key, r.URL
	return m
}

// memoOpenState is a state a message can still be fired from or is being fired in: held and
// pending wait to be fired, claimed is taken by a fire. unconfirmed (no session could be found
// and nothing fires it by itself), delivered and superseded are closed, so the same item can
// be added again.
func memoOpenState(s string) bool {
	switch s {
	case store.MemoStateHeld, store.MemoStatePending, store.MemoStateClaimed:
		return true
	}
	return false
}

// memoOpenRefIn finds the open message of rows that carries the same reference as m, other than
// m itself.
func memoOpenRefIn(rows []store.Memo, m store.Memo) (store.Memo, bool) {
	id := memoRefIdent(m)
	if id == "" {
		return store.Memo{}, false
	}
	for _, r := range rows {
		if r.ID != m.ID && memoOpenState(r.State) && memoRefIdent(r) == id {
			return r, true
		}
	}
	return store.Memo{}, false
}

// memoRefIdent is what two messages of one queue are compared by (idx_memo_open_ref).
func memoRefIdent(m store.Memo) string {
	id := memoref.Ident(m.RefProvider, m.RefKey)
	if scope := memoref.Scope(m.RefProvider, m.RefKey, m.RefURL); scope != "" {
		id += "\x00" + scope
	}
	return id
}

func memoRefDuplicate(existing store.Memo) *apiError {
	return &apiError{http.StatusConflict, errCodeMemoRefDuplicate,
		fmt.Sprintf("%s is already waiting in this queue as message %s", existing.RefKey, existing.ID)}
}

// memoRefHashParts is appended to the content hash of a message that carries a reference. A
// message without one hashes as it did before references existed, so no release already
// recorded changes.
func memoRefHashParts(m store.Memo) []string {
	if m.RefKey == "" {
		return nil
	}
	return []string{"ref", m.RefProvider, m.RefKey, m.RefURL}
}

// memoStartAfterParse is memoafter.ParseStartAfter with its refusal as the API's answer (400
// memo_start_after_invalid).
func memoStartAfterParse(raw string, now time.Time) (string, *apiError) {
	at, err := memoafter.ParseStartAfter(raw, now)
	if err != nil {
		return "", &apiError{http.StatusBadRequest, errCodeMemoStartAfterInvalid, err.Error()}
	}
	return at, nil
}

// memoStartAfterOutside is the refusal of a start time on a note outside every queue: nothing would
// make it wait.
func memoStartAfterOutside() *apiError {
	return &apiError{http.StatusBadRequest, errCodeMemoStartAfterInvalid, "a start time is only for a note of an auto-run category"}
}

// memoRunNextOutside is the refusal of the run-next mark on a create outside every queue: no claim
// would read it.
func memoRunNextOutside() *apiError {
	return &apiError{http.StatusBadRequest, errCodeMemoRunNextInvalid, "runNext is only for a note of an auto-run category"}
}

// memoAfterResolve is memoafter.Resolve with its refusal as the API's answer (400 memo_after_invalid).
// It reads the member's other rows through tx, so call it in the MemoTx that writes the list.
func memoAfterResolve(tx store.MemoTxOps, self store.Memo, rows []store.Memo, in []string, inQueue bool) (string, *apiError, error) {
	out, inv, err := memoafter.Resolve(self, rows, in, inQueue, tx.GetMemo)
	if err != nil {
		return "", nil, err
	}
	if inv != nil {
		return "", &apiError{http.StatusBadRequest, errCodeMemoAfterInvalid, inv.Msg}, nil
	}
	return out, nil, nil
}

func derefRef(r *memoRefWire) memoRefWire {
	if r == nil {
		return memoRefWire{}
	}
	return *r
}

// memoRefLine is a reference as a line of a hand-sent message.
func memoRefLine(m store.Memo) string {
	return "作業項目: " + m.RefKey + " (" + m.RefURL + ")"
}

// --- Run recipes (ADR 0137, addendum 2026-11-23) ---

func badMemoRecipe(msg string) *apiError {
	return &apiError{http.StatusBadRequest, errCodeMemoRecipeInvalid, msg}
}

func memoRecipeOutside() *apiError {
	return badMemoRecipe("an agent, model, effort or route is only for a note of an auto-run category")
}

// memoRecipeCheck validates a recipe exactly as the queue settings validate theirs (memoQueueIn.validate).
// queueKind is the agent kind of the category the message is in: a route is checked against the
// kind the run will really use.
func memoRecipeCheck(r memorecipe.Recipe, queueKind string) *apiError {
	if r.AgentKind == "shell" || r.AgentKind == "ssm" {
		return badMemoRecipe("a queue's consumer must be an agent: " + r.AgentKind + " is refused")
	}
	if err := agentkinds.CheckCreateKind(r.AgentKind); err != nil {
		return badMemoRecipe(err.Error())
	}
	if r.Model != "" && !launchModelRe.MatchString(r.Model) {
		return badMemoRecipe("model is not a model id")
	}
	if !validRecipeToken(r.Effort) {
		return badMemoRecipe("effort is not an effort level")
	}
	if r.Route != "" {
		kind := r.AgentKind
		if kind == "" {
			kind = queueKind
		}
		if _, err := agentroutes.CheckCreateRoute(kind, &agentroutes.Selection{Route: r.Route}); err != nil {
			return badMemoRecipe(err.Error())
		}
	}
	return nil
}

// memoModelRun is what the model check needs of an effective recipe or of a queue's settings.
func memoModelRun(kind, model, route string) memomodel.Run {
	return memomodel.Run{Kind: scheduleInjectKind(kind), Model: model, Route: route}
}

// memoModelRefused is the refusal of a write whose model the Agent says it cannot run. err is for
// models.Do: return it from the transaction as it is.
func memoModelRefused(models *memomodel.Check, run memomodel.Run) (*apiError, error) {
	why, err := models.Refusal(run)
	if err != nil || why == "" {
		return nil, err
	}
	return &apiError{http.StatusBadRequest, errCodeMemoModelUnavailable,
		run.Kind + " cannot run the model " + strconv.Quote(run.Model) + ": " + clipRunes(why, memoRefusalMessageMax)}, nil
}

// memoRecipeModelRefused is memoModelRefused for a message that names its own model, under the
// settings of the category it is in. One that names none runs on the category's, which the
// category's own write checked.
func memoRecipeModelRefused(models *memomodel.Check, q store.MemoQueue, m store.Memo) (*apiError, error) {
	if memorecipe.Of(m).Model == "" {
		return nil, nil
	}
	return memoModelRefused(models, memoRecipeRun(q, m))
}

func memoRecipeRun(q store.MemoQueue, m store.Memo) memomodel.Run {
	e := memorecipe.Effective(q, m)
	return memoModelRun(e.AgentKind, e.Model, e.Route)
}

// memoModelAskWait bounds one question to the Agent, which may have to run a CLI for its answer.
// Two of them (memomodel's most) stay under the 20 s the Agent's memo relay waits for a write.
const memoModelAskWait = 6 * time.Second

// memoModelAsk asks the member's Agent whether it is known to refuse a run. Only a workspace that
// is running is asked: saving a memo never starts one, and creates no record or key for it. Every
// failure answers "" (see memomodel).
func (m *manager) memoModelAsk(ctx context.Context, membershipID string) memomodel.Ask {
	return func(run memomodel.Run) string {
		ctx, cancel := context.WithTimeout(ctx, memoModelAskWait)
		defer cancel()
		ws, ok, err := m.store.GetWorkspaceByMembership(ctx, membershipID)
		if err != nil || !ok {
			return ""
		}
		var rt runtime.Runtime
		if c, ok := m.cachedRTFor(membershipID); ok && c.ws.ID == ws.ID {
			rt = c.rt
		} else {
			rt = m.runtimeFor(ws, noSecretKeys)
		}
		if rt.State(ctx) != "running" {
			return ""
		}
		body, whole, err := agentTextWhole(ctx, rt, http.MethodGet, run.Path(), nil)
		if err != nil || !whole {
			return ""
		}
		return memomodel.Refusal(body)
	}
}

const memoHeldRecipeInvalid = "recipe_invalid"

// memoRecipeEffectiveProblem says why a message that carries a recipe cannot run with it under the
// category's settings now, "" when it can or when it carries none. Held with this reason, it waits
// for a person instead of being claimed again and again.
func memoRecipeEffectiveProblem(q store.MemoQueue, m store.Memo) string {
	if m.Recipe == "" {
		return ""
	}
	e := memorecipe.Effective(q, m)
	if err := agentkinds.CheckCreateKind(e.AgentKind); err != nil {
		return memoHeldRecipeInvalid
	}
	if e.Route != "" {
		if _, err := agentroutes.CheckCreateRoute(e.AgentKind, &agentroutes.Selection{Route: e.Route}); err != nil {
			return memoHeldRecipeInvalid
		}
	}
	return ""
}

// memoRecipeEligible narrows an eligibility test to the messages whose recipe the run could be
// created with: one the claim would hold for a person must not count towards an open threshold or
// start a drain by itself.
func memoRecipeEligible(q store.MemoQueue, eligible func(store.Memo) bool) func(store.Memo) bool {
	return func(m store.Memo) bool {
		return eligible(m) && memoRecipeEffectiveProblem(q, m) == ""
	}
}

func memoHeldForRecipe(m store.Memo, why string) store.Memo {
	m.State, m.ReleaseHash, m.ReleasedAt, m.ReleasedBy = store.MemoStateHeld, "", "", ""
	raw, _ := json.Marshal(memoafter.HeldReason{Reason: why, At: store.DeliveryTS(time.Now())})
	m.HeldReason = string(raw)
	return m
}

// memoHoldInvalidRecipe puts a pending message whose recipe cannot run back for approval.
func memoHoldInvalidRecipe(q store.MemoQueue, m store.Memo) store.Memo {
	if m.State == store.MemoStatePending && m.SentAt == "" && m.SendToken == "" && m.DeliveryID == "" {
		if why := memoRecipeEffectiveProblem(q, m); why != "" {
			return memoHeldForRecipe(m, why)
		}
	}
	return m
}

// memoCheckMovedRecipe checks the recipe under the destination's settings. A held message still
// needs approval even when the move resolves its recipe problem.
func memoCheckMovedRecipe(q store.MemoQueue, m store.Memo) store.Memo {
	if m.State != store.MemoStateHeld {
		return memoHoldInvalidRecipe(q, m)
	}
	if m.SentAt != "" || m.SendToken != "" || m.DeliveryID != "" {
		return m
	}
	if m.HeldReason != "" {
		reason := memoafter.ParseHeldReason(m.HeldReason)
		if reason == nil || reason.Reason != memoHeldRecipeInvalid {
			return m
		}
	}
	if why := memoRecipeEffectiveProblem(q, m); why == "" {
		m.HeldReason = ""
	} else if m.HeldReason == "" {
		m = memoHeldForRecipe(m, why)
	}
	return m
}

// memoHoldInvalidRecipes holds the pending messages of rows whose recipe cannot create a run under
// the queue's settings now, and returns rows as they stand after. The dispatcher calls it before
// it counts, so the member's list (which counts in SQL) agrees with what a fire would claim after
// the next tick instead of waiting on a message that never can be claimed.
func memoHoldInvalidRecipes(tx store.MemoTxOps, q store.MemoQueue, rows []store.Memo) ([]store.Memo, error) {
	out := rows
	for i, m := range rows {
		next := memoHoldInvalidRecipe(q, m)
		if next.State == m.State {
			continue
		}
		if err := tx.WriteMemo(next); err != nil {
			return nil, err
		}
		if &out[0] == &rows[0] {
			out = append([]store.Memo(nil), rows...)
		}
		out[i] = next
	}
	return out, nil
}

// memoRunNextIn is the body of POST /api/memos/{id}/run-next: true sets the mark, false clears it.
// A pointer, so an empty body is refused instead of read as a clear.
type memoRunNextIn struct {
	RunNext *bool `json:"runNext"`
}

// setRunNext is POST /api/memos/{id}/run-next: the member's "Run next" / "Clear run next" on a
// waiting message of a queue (issue #5021). The mark only decides which eligible message the
// claim takes first (memoReserveAndClaim); it never makes a message eligible.
//
// Console only, like Run now: every session of the workspace holds the token face, so a run that
// read an injected message could otherwise move its own messages ahead of the member's.
func (a memoAPI) setRunNext(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	var in memoRunNextIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.RunNext == nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "runNext (true or false) is required"})
		return
	}
	id := r.PathValue("id")
	var out memoDTO
	err := a.store.MemoTx(r.Context(), mv.MembershipID, func(tx store.MemoTxOps) error {
		m, ok, err := tx.GetMemo(id)
		if err != nil {
			return err
		}
		if !ok {
			return memoTxFail(&apiError{http.StatusNotFound, "not_found", "memo not found"})
		}
		inQ, err := memoInQueue(tx, m.Repo, m.Category)
		if err != nil {
			return err
		}
		if !inQ {
			return memoTxFail(&apiError{http.StatusConflict, errCodeMemoInQueue, "this memo is not in a queue"})
		}
		won, err := tx.SetMemoRunNext(id, *in.RunNext)
		if err != nil {
			return err
		}
		if !won {
			return memoTxFail(&apiError{http.StatusConflict, errCodeMemoLocked, "only a waiting message can be marked to run next"})
		}
		m.RunNext = *in.RunNext
		out = memoToDTO(m)
		return nil
	})
	if aerr := memoTxResult(err); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type memoConfirmPrerequisiteIn struct {
	PrerequisiteID string `json:"prerequisiteId"`
	DeliveryID     string `json:"deliveryId"`
}

// confirmPrerequisite records the owner's confirmation against the run shown on an
// existing dependency. Console only, like release. It leaves the run and approvals alone.
func (a memoAPI) confirmPrerequisite(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	var in memoConfirmPrerequisiteIn
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.PrerequisiteID == "" || in.DeliveryID == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "prerequisiteId and deliveryId are required"})
		return
	}
	stale := &apiError{http.StatusConflict, "memo_prerequisite_changed", "this prerequisite or its run has changed"}
	err := a.store.MemoTx(r.Context(), mv.MembershipID, func(tx store.MemoTxOps) error {
		dep, found, err := tx.GetMemo(r.PathValue("id"))
		if err != nil {
			return err
		}
		if !found {
			return memoTxFail(&apiError{http.StatusNotFound, "not_found", "memo not found"})
		}
		_, inQueue, err := tx.QueueOf(dep.Repo, dep.Category)
		if err != nil {
			return err
		}
		if !inQueue {
			return memoTxFail(stale)
		}
		items, err := memoafter.Status(dep, memoafter.TxLookup(tx, nil, time.Now()))
		if err != nil {
			return err
		}
		for _, it := range items {
			if it.ID != in.PrerequisiteID || it.Delivery != in.DeliveryID {
				continue
			}
			if it.State == memoafter.Satisfied {
				return nil
			}
			if it.ConfirmDeliveryID == "" || (dep.State != store.MemoStateHeld && dep.State != store.MemoStatePending) {
				break
			}
			if confirmed, err := tx.ConfirmMemoDelivery(it.ID, it.ConfirmDeliveryID); err != nil || confirmed {
				return err
			}
			break
		}
		return memoTxFail(stale)
	})
	if aerr := memoTxResult(err); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
