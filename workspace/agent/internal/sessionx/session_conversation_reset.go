package sessionx

// "Reset conversation" of a project's coordinator (ADR 0158): the session stays, its conversation
// starts over. The member's own act only. It changes no live id itself: it types the CLI's command,
// and the CLI's hook records the change as for one typed by hand.

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// The outcomes of a reset, and why one is refused. The Console words them; a kind or execution
// method gets another answer here without the Console changing.
const (
	resetReady       = "ready" // of a check: pressing would type it
	resetDone        = "done"
	resetRefused     = "refused"
	resetUnconfirmed = "unconfirmed" // typed, and no report of it yet
	resetUnsupported = "unsupported"

	resetNotCoordinator = "not_coordinator"
	resetStopped        = "stopped"
	resetBusy           = "busy"        // a turn is running, or something is going in
	resetAsking         = "asking"      // a question, a plan or a permission waits
	resetDraft          = "draft"       // the input box is not empty
	resetOutdated       = "outdated"    // launched before a reset gave the block again
	resetNotReady       = "not_ready"   // anything else than an idle input box
	resetChanged        = "changed"     // not the conversation the member was asked about
	resetUseManaged     = "use_managed" // only the Managed execution method can reset this kind
	resetNoteTooLong    = "note_too_long"
)

type conversationResetReq struct {
	Session string `json:"session"`
	// Check asks whether it could be reset now, and changes nothing.
	Check bool `json:"check,omitempty"`
	// Conversation is what the check answered: a confirmation is of that conversation alone.
	Conversation string `json:"conversation,omitempty"`
	// Write asks for a handover note instead of resetting; Note is what the member resets with.
	Write bool   `json:"write,omitempty"`
	Note  string `json:"note,omitempty"`
}

type conversationResetWire struct {
	Session string `json:"session"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
	// Queued is how many messages from other sessions wait; they go to the new conversation.
	Queued int `json:"queued,omitempty"`
	// Conversation names the one asked about, for the request that confirms it.
	Conversation string `json:"conversation,omitempty"`
	// Typed: this request did it (typed the command, or replaced the thread). The Control Plane audits those.
	Typed bool `json:"typed,omitempty"`
	// HandoverNote is the note of the conversation, on a check and on a request for one.
	HandoverNote *handoverNoteWire `json:"handoverNote,omitempty"`
}

var (
	// resetConfirmWait is how long the answer waits for the CLI to report the new conversation.
	resetConfirmWait = 15 * time.Second
	resetConfirmPoll = 200 * time.Millisecond
	// resetLocks holds one lock per session name: one reset at a time.
	resetLocks sync.Map
)

// armFunc keeps what has to be on disk before the Enter; disarm takes it back when the Enter is not
// pressed after all.
type armFunc func() (disarm func(), err error)

// resetPane is the terminal a reset looks at and types into; a test seam.
var resetPane = struct {
	alive func(m session.Meta) bool
	// blocker is why nothing may be typed now, "" when the session waits at an empty input box.
	blocker func(m session.Meta) string
	// typeIn runs arm as the last step before the Enter.
	typeIn func(m session.Meta, command string, same func() bool, arm armFunc) (typed bool, err error)
	state  func(m session.Meta) string
}{alive: SessionAlive, blocker: resetBlocker, typeIn: typeReset, state: func(m session.Meta) string { return DriveState(m, true, false) }}

// HandleProjectResetConversation is POST /projects/reset-conversation, signed as the member's.
func HandleProjectResetConversation(w http.ResponseWriter, r *http.Request) {
	var q conversationResetReq
	if !httpx.DecodeJSON(w, r, &q) {
		return
	}
	if !session.ValidName(q.Session) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	m, st := readMetaDecide(q.Session)
	switch {
	case st == session.MetaUnreadable:
		writeStartMetaUnreadable(w, false)
		return
	case st == session.MetaAbsent:
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+q.Session)
		return
	case m.Archived:
		httpx.WriteErr(w, http.StatusConflict, errCodeSessionArchived, errSessionArchived.Error())
		return
	}
	is, err := isCoordinator(m)
	if err != nil {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "projects_unavailable", err.Error())
		return
	}
	res := conversationResetWire{Session: m.Name, Outcome: resetRefused, Reason: resetNotCoordinator}
	if is {
		res = resetForMember(m, q)
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

// resetForMember answers one request of the member's: a look, a handover note, or the reset.
func resetForMember(m session.Meta, q conversationResetReq) conversationResetWire {
	note := strings.TrimSpace(q.Note)
	if noteLength(note) > maxHandoverNote {
		return conversationResetWire{Session: m.Name, Outcome: resetRefused, Reason: resetNoteTooLong}
	}
	if !q.Check && !q.Write {
		return resetConversation(m, false, q.Conversation, note)
	}
	l, _ := resetLocks.LoadOrStore(m.Name, &sync.Mutex{})
	var res conversationResetWire
	locked := l.(*sync.Mutex).TryLock()
	if locked {
		defer l.(*sync.Mutex).Unlock()
		res = resetLocked(m, true, "", "")
	} else {
		res = conversationResetWire{Session: m.Name, Outcome: resetRefused, Reason: resetBusy}
	}
	if res.Outcome == resetUnsupported || res.Reason == resetUseManaged {
		return res
	}
	conversation := res.Conversation
	if conversation == "" {
		conversation = conversationOf(m)
	}
	var w handoverNoteWire
	switch {
	case q.Write && res.Outcome == resetReady && q.Conversation != conversation:
		res = conversationResetWire{Session: m.Name, Outcome: resetRefused, Reason: resetChanged}
		w = noteStatus(m, conversation)
	case q.Write && res.Outcome == resetReady && !notesDeliverable(m):
		res = conversationResetWire{Session: m.Name, Outcome: resetRefused, Reason: resetOutdated}
		w = noteStatus(m, conversation)
	case q.Write && res.Outcome == resetReady:
		w = requestNote(m, conversation)
	default:
		// Also while a reset is refused: a note being written is what keeps the session busy.
		w = noteStatus(m, conversation)
	}
	res.HandoverNote = &w
	return res
}

// notesDeliverable: the running process can be given a note after a reset.
func notesDeliverable(m session.Meta) bool {
	if m.DriverKind() == session.DriverManaged {
		return true
	}
	a, ok := AgentOf(m.Kind).(agents.TerminalResetter)
	return ok && a.NoteReported(m)
}

// conversationOf is the conversation the session is recorded in.
func conversationOf(m session.Meta) string {
	if a, ok := AgentOf(m.Kind).(agents.TerminalResetter); ok && m.DriverKind() != session.DriverManaged {
		return a.ConversationID(m)
	}
	if a, ok := AgentOf(m.Kind).(agents.ManagedResetter); ok {
		st, _ := a.ResetState(m) // it names the conversation also when it refuses
		return st.Conversation
	}
	return ""
}

func resetConversation(m session.Meta, check bool, confirmed, note string) conversationResetWire {
	l, _ := resetLocks.LoadOrStore(m.Name, &sync.Mutex{})
	if !l.(*sync.Mutex).TryLock() {
		return conversationResetWire{Session: m.Name, Outcome: resetRefused, Reason: resetBusy}
	}
	defer l.(*sync.Mutex).Unlock()
	return resetLocked(m, check, confirmed, note)
}

// resetLocked is resetConversation under the session's reset lock.
func resetLocked(m session.Meta, check bool, confirmed, note string) conversationResetWire {
	res := conversationResetWire{Session: m.Name, Outcome: resetRefused}
	refuse := func(reason string) conversationResetWire { res.Reason = reason; return res }
	managed, isManaged := AgentOf(m.Kind).(agents.ManagedResetter)
	agent, ok := AgentOf(m.Kind).(agents.TerminalResetter)
	switch {
	case m.DriverKind() == session.DriverManaged && !isManaged,
		m.DriverKind() != session.DriverManaged && !ok && !isManaged:
		res.Outcome = resetUnsupported
		return res
	case m.DriverKind() != session.DriverManaged && !ok:
		return refuse(resetUseManaged)
	}
	if !resetPane.alive(m) {
		return refuse(resetStopped)
	}
	if m.DriverKind() == session.DriverManaged {
		return resetManaged(m, managed, check, confirmed, note)
	}
	if !agent.ResetReported(m) {
		return refuse(resetOutdated)
	}
	// The terminal lock is held until the CLI has reported the change: every other send waits, so
	// that none goes to the conversation being left.
	unlock, err := lockSend(m.Name)
	if err != nil {
		return refuse(resetBusy)
	}
	defer unlock()
	before := agent.ConversationID(m)
	// Typed before and not reported: it may still take, and a second one would reset twice.
	noted, err := agent.ResetTyped(m)
	if err != nil {
		log.Printf("reset the conversation of %s: %v", m.Name, err)
		return refuse(resetNotReady)
	}
	if noted == before {
		res.Outcome = resetUnconfirmed
		return res
	}
	if reason := resetPane.blocker(m); reason != "" {
		return refuse(reason)
	}
	res.Queued = len(agents.PendingPeers(m.Name))
	if check {
		res.Outcome, res.Conversation = resetReady, before
		return res
	}
	empty, known := agent.ConversationEmpty(m)
	// A command typed by hand can be reported at any moment: what was just read may be the next one.
	same := func() bool { return agent.ConversationID(m) == before }
	switch {
	case !known:
		return refuse(resetNotReady)
	case !same():
		return refuse(resetChanged)
	case empty:
		// A second press, or another tab's: the first one did it.
		res.Outcome = resetDone
		return res
	case confirmed != before:
		return refuse(resetChanged)
	}
	if note != "" && !agent.NoteReported(m) {
		return refuse(resetOutdated)
	}
	// Kept as the Enter goes in, not before: a command never sent leaves nothing for a later /clear.
	arm := func() (func(), error) {
		if note == "" {
			return func() {}, dropGivenNote(m.Name, before)
		}
		disarm := func() {
			if err := dropGivenNote(m.Name, before); err != nil {
				log.Printf("handover note of %s: %v", m.Name, err)
			}
		}
		return disarm, setGivenNote(m.Name, before, note)
	}
	// Noted before the keys, and on disk: an Agent that restarts between them must not type it again.
	if err := agent.NoteResetTyped(m, before); err != nil {
		log.Printf("reset the conversation of %s: %v", m.Name, err)
		return refuse(resetNotReady)
	}
	typed, err := resetPane.typeIn(m, agent.ResetCommand(), same, arm)
	if err != nil {
		log.Printf("reset the conversation of %s: %v", m.Name, err)
		if !typed {
			_ = agent.NoteResetTyped(m, "")
			if errors.Is(err, errResetChanged) {
				return refuse(resetChanged)
			}
			return refuse(resetNotReady)
		}
	}
	res.Typed = true
	for deadline := time.Now().Add(resetConfirmWait); ; time.Sleep(resetConfirmPoll) {
		if agent.ConversationID(m) != before {
			_ = agent.NoteResetTyped(m, "")
			res.Outcome = resetDone
			return res
		}
		if !time.Now().Before(deadline) {
			res.Outcome = resetUnconfirmed
			return res
		}
	}
}

// resetManaged replaces the conversation of a Managed session. The move is the Agent's own write,
// so it is never unconfirmed.
func resetManaged(m session.Meta, agent agents.ManagedResetter, check bool, confirmed, note string) conversationResetWire {
	res := conversationResetWire{Session: m.Name, Outcome: resetRefused}
	refuse := func(err error) conversationResetWire {
		switch {
		case errors.Is(err, agents.ErrResetStopped):
			res.Reason = resetStopped
		case errors.Is(err, agents.ErrResetBusy):
			res.Reason = resetBusy
		case errors.Is(err, agents.ErrResetAsking):
			res.Reason = resetAsking
		case errors.Is(err, agents.ErrResetChanged):
			res.Reason = resetChanged
		default:
			log.Printf("reset the conversation of %s: %v", m.Name, err)
			res.Reason = resetNotReady
		}
		return res
	}
	st, err := agent.ResetState(m)
	if err != nil {
		return refuse(err)
	}
	res.Queued = st.Queued + len(agents.PendingPeers(m.Name))
	switch {
	case check:
		res.Outcome, res.Conversation = resetReady, st.Conversation
	case st.Empty:
		res.Outcome = resetDone
	case confirmed != st.Conversation:
		return refuse(agents.ErrResetChanged)
	default:
		// Kept first: the new thread is given it before the session moves.
		keep := func() error { return dropGivenNote(m.Name, confirmed) }
		if note != "" {
			keep = func() error { return setGivenNote(m.Name, confirmed, note) }
		}
		if err := keep(); err != nil {
			return refuse(err)
		}
		if err := agent.ResetConversation(m, confirmed); err != nil {
			if derr := dropGivenNote(m.Name, confirmed); derr != nil {
				log.Printf("handover note of %s: %v", m.Name, derr)
			}
			return refuse(err)
		}
		if note != "" {
			if err := bindNote(m.Name, confirmed, conversationOf(m)); err != nil {
				log.Printf("handover note of %s: %v", m.Name, err)
			}
		}
		res.Outcome, res.Typed = resetDone, true
	}
	return res
}

// resetBlocker is terminalResetBlocker of the session's active pane.
func resetBlocker(m session.Meta) string {
	return terminalResetBlocker(m, tmuxx.SessionPaneID(session.TmuxName(m.Name)))
}

func terminalResetBlocker(m session.Meta, pane string) string {
	switch state := DriveState(m, true, false); {
	case state == "question" || state == "plan" || state == "permission":
		return resetAsking
	case state == "working" || submitInFlight(m.Name):
		return resetBusy
	case state != "idle":
		return resetNotReady
	}
	if pane == "" || !tmuxx.ClaudeMainComposer(tmuxx.CapturePaneID(pane)) {
		return resetNotReady
	}
	// Text a stop left, or somebody typed and did not send, would be joined to the command.
	if composerBlocks(m.Name, pane, false) {
		return resetDraft
	}
	if empty, reads := boxEmpty(m.Name, pane); !reads || !empty {
		return resetDraft
	}
	return ""
}

// typingGates hold the member's raw keys (the terminal's, and the mirror's named keys) out while a
// reset's command sits in the box: one RWMutex a session name, shared by the keys.
var typingGates sync.Map

func typingGate(name string) *sync.RWMutex {
	g, _ := typingGates.LoadOrStore(name, &sync.RWMutex{})
	return g.(*sync.RWMutex)
}

// HoldTyping is held around one write of raw keys into name's terminal.
func HoldTyping(name string) (release func()) {
	g := typingGate(name)
	g.RLock()
	return g.RUnlock
}

var (
	errResetBlocked = errors.New("the session no longer waits at an empty input box")
	errResetChanged = errors.New("the conversation changed while the reset was typed")
)

// resetKeys is what a reset does to a pane; a test seam.
var resetKeys = struct {
	pane         func(name string) string
	screen       func(pane string) (string, bool)
	text         func(pane, s string) error
	enter, erase func(pane string) error
	blocker      func(m session.Meta, pane string) string
	state        func(m session.Meta) string
	pause        func(name string)
}{
	pane:   func(name string) string { return tmuxx.SessionPaneID(session.TmuxName(name)) },
	screen: gatePane,
	text: func(pane, s string) error {
		_, err := tmuxx.CombinedOutput("send-keys", "-t", pane, "-l", "--", s)
		return err
	},
	enter: func(pane string) error { _, err := tmuxx.CombinedOutput("send-keys", "-t", pane, "Enter"); return err },
	erase: func(pane string) error { _, err := tmuxx.CombinedOutput("send-keys", "-t", pane, "C-u"); return err },

	blocker: terminalResetBlocker,
	state:   func(m session.Meta) string { return DriveState(m, true, false) },
	pause:   func(name string) { submitPause(inputSubmitDelay(name)) },
}

// typeReset types command and Enter. typed is false when certainly no Enter went in. Unlike an
// ordinary send it presses no key it is not sure about: a screen it cannot read, a dialog that
// opened or anything else in the box leaves the Enter unpressed and the box as it is. same says the
// session is still in the conversation the member confirmed.
func typeReset(m session.Meta, command string, same func() bool, arm armFunc) (typed bool, err error) {
	g := typingGate(m.Name)
	g.Lock()
	defer g.Unlock()
	defer holdBox(m.Name)()
	// Chosen under the gate, and the one pane that is looked at and typed into.
	pane := resetKeys.pane(m.Name)
	if pane == "" || resetKeys.blocker(m, pane) != "" {
		return false, errResetBlocked
	}
	if !same() {
		return false, errResetChanged
	}
	if err := resetKeys.text(pane, command); err != nil {
		return false, err
	}
	resetKeys.pause(m.Name)
	// look says whether the Enter may still go in: asked again after arm, which can wait on a lock
	// or a disk while a dialog opens or a command typed by hand is reported.
	look := func() error {
		screen, read := resetKeys.screen(pane)
		draft, _, box := claudeBox(screen)
		state := resetKeys.state(m)
		if !read || !box || squashSpace(draft) != squashSpace(command) || !tmuxx.ClaudeMainComposer(screen) ||
			state == "question" || state == "plan" || state == "permission" {
			// No key at all: nothing shows that the input box is what would get it.
			return errResetBlocked
		}
		if !same() {
			// The box takes keys and holds the command alone: it is taken out.
			if err := resetKeys.erase(pane); err != nil {
				log.Printf("reset the conversation of %s: take the command out: %v", m.Name, err)
			}
			return errResetChanged
		}
		return nil
	}
	if err := look(); err != nil {
		return false, err
	}
	disarm, err := arm()
	if err != nil {
		// A dialog can have opened while arm waited: the command is taken out only of a box that
		// still shows it alone. look has erased it already when the conversation changed.
		if look() == nil {
			if eerr := resetKeys.erase(pane); eerr != nil {
				log.Printf("reset the conversation of %s: take the command out: %v", m.Name, eerr)
			}
		}
		return false, err
	}
	if err := look(); err != nil {
		disarm()
		return false, err
	}
	return true, resetKeys.enter(pane)
}
