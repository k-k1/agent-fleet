package sessionx

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// AskChoice is one option of a question, whole as the member reads it.
type AskChoice struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// AskOffer is a question that one press can answer (ADR 0159 decision 2). It is bound to the one time
// the question was put: the session's identity, the id of the asking, and everything the member read.
type AskOffer struct {
	Session string `json:"session"`
	// Created is the session's CreatedAt: a later session of the same name is another one.
	Created  string      `json:"created"`
	AskID    string      `json:"askId"`
	Header   string      `json:"header,omitempty"`
	Question string      `json:"question"`
	Choices  []AskChoice `json:"choices"`
}

// Same reports that both are the same asking with the same words.
func (o AskOffer) Same(p AskOffer) bool {
	return o.Session == p.Session && o.Created == p.Created && o.AskID == p.AskID && o.Header == p.Header &&
		o.Question == p.Question && slices.Equal(o.Choices, p.Choices)
}

// What a question may have at most to be answered beside others. A longer one is read in its session.
const (
	maxAskQuestion    = 1000
	maxAskLabel       = 200
	maxAskDescription = 500
	maxAskChoices     = 10
)

// AskOfferOf is the offer of a, false when the member has to open the session instead: a form, a
// question with several choices, one whose asking has no id or whose words cannot be shown whole, a
// tool approval, and a session that would have to be resumed. So does one in a terminal: keys go to
// whatever is on the screen when they arrive, which nothing read before can prove.
func AskOfferOf(m session.Meta, alive bool, a Ask) (AskOffer, bool) {
	if !alive || a.Kind != "question" || a.ID == "" || a.Permission || len(a.Questions) != 1 || m.CreatedAt == "" ||
		m.DriverKind() != session.DriverManaged {
		return AskOffer{}, false
	}
	q := a.Questions[0]
	if q.MultiSelect || len(q.Options) == 0 || len(q.Options) > maxAskChoices ||
		strings.TrimSpace(q.Question) == "" || !showable(q.Question, maxAskQuestion) || !showable(q.Header, maxAskLabel) {
		return AskOffer{}, false
	}
	o := AskOffer{Session: m.Name, Created: m.CreatedAt, AskID: a.ID, Header: q.Header, Question: q.Question}
	seen := map[string]bool{}
	for _, c := range q.Options {
		// Two labels that differ in spaces alone look the same.
		label := strings.Join(strings.Fields(c.Label), " ")
		if label == "" || seen[label] || c.Preview != "" || !showable(c.Label, maxAskLabel) || !showable(c.Description, maxAskDescription) {
			return AskOffer{}, false
		}
		seen[label] = true
		o.Choices = append(o.Choices, AskChoice{Label: c.Label, Description: c.Description})
	}
	return o, true
}

// showable reports that a member who reads s as plain text reads all of it: nothing in it is cut off,
// hidden or turned around.
func showable(s string, limit int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= limit && !strings.ContainsFunc(s, func(r rune) bool {
		if r == '\n' || r == '\t' || r == '\u200d' { // the last joins the parts of an emoji
			return false
		}
		return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
	})
}

// Errors of AnswerAsk. After the first two nothing was answered.
var (
	ErrAskStale   = errors.New("the question no longer waits as it was shown")
	ErrAskRefused = errors.New("the session took no answer")
	ErrAskUnknown = errors.New("it is not known whether the answer arrived")
)

// AnswerAsk gives the option choice (from 0) to the asking o, if that still waits exactly as o says.
// The comparison is made where the answer is delivered. It never resumes a session.
func AnswerAsk(ctx context.Context, o AskOffer, choice int) error {
	if !session.ValidName(o.Session) || o.AskID == "" || choice < 0 || choice >= len(o.Choices) {
		return ErrAskStale
	}
	lease, err := lifegate.Enter(ctx, o.Session)
	if err != nil {
		return refused(o, err)
	}
	defer lease.Release()
	m, ok := session.ReadMeta(o.Session)
	if !ok {
		return ErrAskStale
	}
	release, err := reserveLiveInput(m)
	if err != nil {
		return refused(o, err)
	}
	defer release()
	h, err := claimAsk(ctx, o)
	if err != nil {
		return err
	}
	sid := session.UUID(m.Dir, m.Name)
	before, had := status.Read(sid)
	if ctx.Err() != nil { // the member has long stopped waiting for this one
		return refused(o, ctx.Err())
	}
	// The runtime compares the id once more, and takes one reply for it.
	err = giveAnswer(m.Name, time.Time{}, func() error {
		return h.Respond(agents.InteractionReply{ID: o.AskID, Decision: agents.DecisionAnswer, Strict: true,
			Answers: []agents.InteractionAnswer{{Options: []int{choice}}}})
	})
	var paused *sendRefused
	switch {
	case errors.As(err, &paused):
		return refused(o, err)
	case errors.Is(err, agents.ErrInteractionNotPending):
		return ErrAskStale
	case errors.Is(err, agents.ErrReplyNotTaken):
		return refused(o, err)
	case err != nil:
		log.Printf("assistant answer: %s: %v", m.Name, err)
		return ErrAskUnknown
	}
	// The turn can have ended by now, or before the state was read, and its end must stand. A stopped
	// session has no state, and gets none.
	if had && !before.TurnEnd {
		status.PersistIf(sid, "working", before.Rev, had)
	}
	return nil
}

func refused(o AskOffer, err error) error {
	log.Printf("assistant answer: %s: %v", o.Session, err)
	return ErrAskRefused
}

// claimAsk is the running handle that waits on o. The press is recorded as the member's act under the
// retire gate, so that a retire comes before it or sees it. The gate is not held while the runtime is
// written to, which has no deadline.
func claimAsk(ctx context.Context, o AskOffer) (agents.ThreadHandle, error) {
	gate := retireGate(o.Session)
	for !gate.TryRLock() {
		if ctx.Err() != nil {
			return nil, refused(o, ctx.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
	defer gate.RUnlock()
	m, ok := session.ReadMeta(o.Session)
	if !ok || m.Archived || isRetired(m) || !managedAlive(m) {
		return nil, ErrAskStale
	}
	if err := liveInputRefusal(m); err != nil {
		return nil, refused(o, err)
	}
	h, ok := liveHandleOf(m)
	if !ok {
		return nil, ErrAskStale
	}
	a, ok := askOfHandle(h)
	if !ok {
		return nil, ErrAskStale
	}
	if now, ok := AskOfferOf(m, true, a); !ok || !now.Same(o) {
		return nil, ErrAskStale
	}
	if err := recordPersonAct(m.Name); err != nil {
		log.Printf("act mark: %s: the act could not be recorded: %v", m.Name, err)
	}
	return h, nil
}
