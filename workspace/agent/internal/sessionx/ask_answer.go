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
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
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
// tool approval, and a session that would have to be resumed or that takes no answer bound to an id.
func AskOfferOf(m session.Meta, alive bool, a Ask) (AskOffer, bool) {
	if !alive || a.Kind != "question" || a.ID == "" || a.Permission || len(a.Questions) != 1 || m.CreatedAt == "" ||
		m.DriverKind() != session.DriverManaged && !answersPendingQuestion(m.Kind) {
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
	ErrAskScreen  = errors.New("the question could not be found on the session's screen")
	ErrAskUnknown = errors.New("it is not known whether the answer arrived")
)

// askAnswerWait bounds one answer to a terminal. It holds what keeps other keys out meanwhile.
const askAnswerWait = 6 * time.Second

// AnswerAsk gives the option choice (from 0) to the asking o, if that still waits exactly as o says.
// The comparison is made where the answer is delivered. It never resumes a session.
func AnswerAsk(ctx context.Context, o AskOffer, choice int) error {
	if !session.ValidName(o.Session) || o.AskID == "" || choice < 0 || choice >= len(o.Choices) {
		return ErrAskStale
	}
	lease, err := lifegate.Enter(ctx, o.Session)
	if err != nil {
		log.Printf("assistant answer: %s takes no input: %v", o.Session, err)
		return ErrAskStale
	}
	defer lease.Release()
	m, ok := session.ReadMeta(o.Session)
	if !ok || m.Archived || isRetired(m) {
		return ErrAskStale
	}
	if m.DriverKind() == session.DriverManaged {
		err = answerManagedAsk(m, o, choice)
	} else {
		err = answerTerminalAsk(ctx, m, o, choice)
	}
	if err != nil {
		if errors.Is(err, ErrAskUnknown) {
			notePersonAct(m.Name)
		}
		return err
	}
	notePersonAct(m.Name)
	markSessionWorking(m.Name)
	clearBridgeAnswer(m.Name)
	return nil
}

func answerManagedAsk(m session.Meta, o AskOffer, choice int) error {
	h, ok := liveHandleOf(m)
	if !ok {
		return ErrAskStale
	}
	a, ok := askOfHandle(h)
	if !ok {
		return ErrAskStale
	}
	if now, ok := AskOfferOf(m, true, a); !ok || !now.Same(o) {
		return ErrAskStale
	}
	// The runtime compares the id once more.
	err := h.Respond(agents.InteractionReply{ID: o.AskID, Decision: agents.DecisionAnswer,
		Answers: []agents.InteractionAnswer{{Options: []int{choice}}}})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, agents.ErrInteractionNotPending):
		return ErrAskStale
	}
	log.Printf("assistant answer: %s: %v", m.Name, err)
	return ErrAskUnknown
}

// answerTerminalAsk types the answer into claude's dialog. The recorded question alone does not prove
// that its dialog is still up, and a key too many would go to the composer or to another dialog. So
// Enter goes out only while the screen shows this question with the chosen option highlighted.
func answerTerminalAsk(ctx context.Context, m session.Meta, o AskOffer, choice int) error {
	defer planRespondLock(m.Name)()
	release, ok := holdPlanKeysOut(m.Name)
	if !ok {
		return ErrAskScreen
	}
	defer release()
	bridgeAnswerMu.Lock() // a click in the chat types into the same dialog
	defer bridgeAnswerMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, askAnswerWait)
	defer cancel()

	labels := make([]string, len(o.Choices))
	for i, c := range o.Choices {
		labels[i] = c.Label
	}
	pane, ok := tmuxx.FindLaunchPane(ctx, m.Name)
	if !ok || pane.InMode { // keys go to tmux's copy mode, not to claude
		return ErrAskScreen
	}
	row := func() (int, bool) {
		screen, err := tmuxx.CapturePaneIDContext(ctx, pane.ID)
		if err != nil {
			return 0, false
		}
		return claude.QuestionRow(screen, o.Question, labels)
	}
	waits := func() bool {
		a, ok := hookAsk(session.UUID(m.Dir, m.Name))
		if !ok {
			return false
		}
		now, ok := AskOfferOf(m, true, a)
		return ok && now.Same(o)
	}

	at, ok := row()
	if !waits() {
		return ErrAskStale
	}
	if !ok {
		return ErrAskScreen
	}
	if at != choice {
		key := "Down"
		if at > choice {
			key = "Up"
		}
		if err := sendNamedKeys(pane.ID, slices.Repeat([]string{key}, max(at-choice, choice-at))); err != nil {
			return ErrAskScreen
		}
		if !until(ctx, time.Second, func() bool { at, ok = row(); return ok && at == choice }) {
			return ErrAskScreen
		}
		if !waits() {
			return ErrAskStale
		}
	}
	if err := sendNamedKeys(pane.ID, []string{"Enter"}); err != nil {
		if errors.Is(err, tmuxx.ErrNotStarted) {
			return ErrAskScreen
		}
		log.Printf("assistant answer: %s: %v", m.Name, err)
		return ErrAskUnknown
	}
	// A dialog that stays did not take the key, or has not read it yet. The screen has to be readable:
	// a failed look is no evidence that the dialog went.
	if !until(ctx, 2*time.Second, func() bool {
		screen, err := tmuxx.CapturePaneIDContext(ctx, pane.ID)
		if err != nil {
			return false
		}
		_, up := claude.QuestionRow(screen, o.Question, labels)
		return !up
	}) {
		return ErrAskUnknown
	}
	return nil
}

// until looks again every 50 ms for as long as wait and ctx allow.
func until(ctx context.Context, wait time.Duration, done func() bool) bool {
	for end := time.Now().Add(wait); ; {
		if done() {
			return true
		}
		if ctx.Err() != nil || time.Now().After(end) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}
