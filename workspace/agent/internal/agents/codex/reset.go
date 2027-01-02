package codex

// "Reset conversation" of a Managed coordinator (ADR 0158): a new thread takes the session's place
// of the old one. The old rollouts stay, and a ledger names them so that the mirror, the export,
// the search and the usage figures still have them.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"log"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

var (
	_ agents.ManagedResetter   = agentImpl{}
	_ agents.PastConversations = agentImpl{}
)

// leftThread is a thread the slot moved off.
type leftThread struct {
	ID string `json:"id"`
	At string `json:"at"` // RFC3339, when it was left
	// Span is how many Turn.Idx values it took when it was left. It keeps the numbers of what
	// follows when the log is gone.
	Span int `json:"span"`
}

var leftThreads = fstore.JSON[[]leftThread](paths.AgentStateDir, "codex-conversations", ".json")

// left is the threads that came before current. Callers read current once and the ledger after it: the
// ledger is written first, so the two are of one moment. Cutting at current also drops the entry a
// reset that stopped between its writes left behind.
func left(slot, current string) []leftThread {
	all, _, _ := loadLeft(slot)
	return before(all, current)
}

// loadLeft is a variable so that a test can make a read fail.
var loadLeft = leftThreads.Load

func before(all []leftThread, current string) []leftThread {
	if i := slices.IndexFunc(all, func(t leftThread) bool { return t.ID == current }); i >= 0 {
		return all[:i]
	}
	return all
}

// dropUnfinishedReset takes out of the ledger an entry for the thread the session is still recorded
// in: a reset wrote it and stopped before it recorded the next one.
func dropUnfinishedReset(slot string) error {
	all, found, err := loadLeft(slot)
	if !found || err != nil {
		return err
	}
	// Cut from this reading: a second one that failed would empty the ledger.
	if kept := before(all, sids.Read(slot)); len(kept) != len(all) {
		return leftThreads.Write(slot, kept)
	}
	return nil
}

// threadTurns reads one thread. local leaves out what it inherited from a fork. ok is false when a
// log that is there could not be read; path is "" when it is gone.
func threadTurns(id, slot string, local bool) (turns []transcript.Turn, path string, ok bool) {
	path = rolloutPath(id)
	if path == "" {
		return nil, "", true
	}
	_, ok = withRolloutFresh(path, slot, func(p *rolloutParser) {
		var prefix rolloutHistory
		if !local {
			prefix, _ = p.inherited(slot)
		}
		turns, _, _, _ = p.snapshotWithPrefix(time.Time{}, prefix.turns)
	})
	return turns, path, ok
}

func span(turns []transcript.Turn) int {
	n := 0
	for _, t := range turns {
		n = max(n, t.Idx+1)
	}
	return n
}

// WithPast implements agents.PastConversations: the threads left, each closed by a divider, ahead of
// td, in one numbering. Without a reset td comes back as it is.
func (agentImpl) WithPast(m session.Meta, td agents.TranscriptData) agents.TranscriptData {
	slot := session.UUID(m.Dir, m.Name)
	var past []transcript.Turn
	base := 0
	var placed strings.Builder
	lost := false
	// The thread td was read from, not the session's of now: a reset between the two readings must
	// not put one conversation on both sides of the divider.
	for _, t := range left(slot, td.Conversation) {
		turns, path, ok := threadTurns(t.ID, slot, false)
		fmt.Fprintf(&placed, "%s:%d ", t.ID, len(turns))
		lost = lost || path == "" || !ok
		for _, turn := range turns {
			turn.Idx += base
			turn.AnchorID = "" // a fork is cut out of the current thread
			past = append(past, turn)
		}
		base += t.Span
		gone := path == "" || !ok && len(turns) == 0
		past = append(past, transcript.Turn{Role: "system", Idx: base, TS: t.At, Reset: true, ResetGone: gone, Left: t.ID})
		base++
	}
	if base == 0 {
		return td
	}
	// A page position counts turns. While a log is missing or unreadable, which threads hold how many
	// names the numbering; with all of them read, it is the plain one.
	if lost {
		td.Numbering = 1 + int(crc32.ChecksumIEEE([]byte(placed.String()))%4095)
	}
	for _, turn := range td.Turns {
		turn.Idx += base
		past = append(past, turn)
	}
	td.Turns = past
	return td
}

// pastUsage is the own turns of the threads ts.
func pastUsage(slot string, ts []leftThread) (turns []transcript.Turn, ok bool) {
	ok = true
	for _, t := range ts {
		got, _, read := threadTurns(t.ID, slot, true)
		turns, ok = append(turns, got...), ok && read
	}
	return turns, ok
}

// idle is why the handle's conversation cannot be replaced now, nil when it can. Caller holds h.mu.
func (h *threadHandle) idle() error {
	switch {
	case !h.alive:
		return agents.ErrResetStopped
	case h.pending() != nil:
		return agents.ErrResetAsking
	case h.running || h.turnID != "" || h.tq().Head() != nil:
		return agents.ErrResetBusy
	}
	return nil
}

// HasLeft implements agents.ManagedResetter: the ledger names it, ahead of the recorded thread.
func (agentImpl) HasLeft(m session.Meta, conversation string) bool {
	slot := session.UUID(m.Dir, m.Name)
	return slices.ContainsFunc(left(slot, sids.Read(slot)), func(t leftThread) bool { return t.ID == conversation })
}

// LastLeft implements agents.ConversationLeaver.
func (agentImpl) LastLeft(m session.Meta) string {
	slot := session.UUID(m.Dir, m.Name)
	if all := left(slot, sids.Read(slot)); len(all) > 0 {
		return all[len(all)-1].ID
	}
	return ""
}

// Unstarted implements agents.ManagedResetter: no message of the thread's own is the member's.
func (agentImpl) Unstarted(m session.Meta) bool {
	slot := session.UUID(m.Dir, m.Name)
	id := sids.Read(slot)
	if noRollout(id) {
		return true
	}
	turns, path, ok := threadTurns(id, slot, true)
	if path == "" || !ok || slices.ContainsFunc(turns, func(t transcript.Turn) bool { return t.Role == "user" }) {
		return false
	}
	raw, err := os.ReadFile(path)
	return err == nil && !bytes.Contains(raw, []byte("handover-note-text"))
}

// SendIfIdle implements agents.ManagedResetter. Every input and every queued turn enters the
// lifecycle gate, so holding it exclusively keeps the look true until the input is accepted.
func (agentImpl) SendIfIdle(m session.Meta, conversation, prompt string) error {
	h := handleFor(m.Name)
	if h == nil {
		return agents.ErrResetStopped
	}
	ctx, cancel := context.WithTimeout(context.Background(), resetLockWait)
	defer cancel()
	x, err := lifegate.Lock(ctx, m.Name)
	if err != nil {
		return agents.ErrResetBusy
	}
	defer x.Unlock()
	h.mu.Lock()
	err = h.idle()
	if err == nil && h.tid != conversation {
		err = agents.ErrResetChanged
	}
	h.mu.Unlock()
	if err != nil {
		return err
	}
	return h.Send(agents.TurnInput{Prompt: prompt})
}

// ResetState implements agents.ManagedResetter.
func (agentImpl) ResetState(m session.Meta) (agents.ResetState, error) {
	h := handleFor(m.Name)
	if h == nil {
		return agents.ResetState{}, agents.ErrResetStopped
	}
	h.mu.Lock()
	err := h.idle()
	st := agents.ResetState{Conversation: h.tid, Queued: h.tq().Len()}
	h.mu.Unlock()
	if err != nil {
		return st, err
	}
	if noRollout(st.Conversation) {
		st.Empty = true
		return st, nil
	}
	// What a fork inherited counts: it is in the model's context.
	turns, path, ok := threadTurns(st.Conversation, h.slotSid, false)
	if path == "" || !ok {
		return st, errors.New("the log of the thread could not be read")
	}
	st.Empty = !slices.ContainsFunc(turns, func(t transcript.Turn) bool { return t.Role == "user" })
	return st, nil
}

var (
	// resetLockWait bounds the wait for what is on its way into the session.
	resetLockWait = 5 * time.Second
	// resetBudget bounds everything up to the move. The Control Plane gives a relayed request 30s
	// and audits the answer, so a move after that would be reported as a failure and not audited.
	resetBudget = 20 * time.Second
)

// ResetConversation implements agents.ManagedResetter: it starts a thread, gives it the project's
// block and only then moves the session to it. Until that move the old thread stays the
// conversation, whatever fails. Input waits on the lifecycle gate meanwhile, and what is queued goes
// to the new thread.
func (agentImpl) ResetConversation(m session.Meta, from string) error {
	h := handleFor(m.Name)
	if h == nil {
		return agents.ErrResetStopped
	}
	deadline := time.Now().Add(resetBudget)
	// within is the time a call may take of what is left.
	within := func(most time.Duration) (time.Duration, error) {
		if d := min(most, time.Until(deadline)); d > 0 {
			return d, nil
		}
		return 0, errors.New("the reset ran out of time")
	}
	ctx, cancel := context.WithTimeout(context.Background(), resetLockWait)
	defer cancel()
	x, err := lifegate.Lock(ctx, m.Name)
	if err != nil {
		return agents.ErrResetBusy
	}
	defer x.Unlock()
	h.resumeMu.Lock()
	defer h.resumeMu.Unlock()

	h.mu.Lock()
	err = h.idle()
	if err == nil && h.tid != from {
		err = agents.ErrResetChanged
	}
	cl, cwd, settings, cur := h.client, h.dir, h.settings, h.curModel
	h.mu.Unlock()
	if err != nil {
		return err
	}
	old, path, ok := threadTurns(from, h.slotSid, false)
	if path == "" || !ok {
		return errors.New("the log of the thread could not be read")
	}
	block := ""
	if agents.ResetBlock != nil {
		if block, err = agents.ResetBlock(m.Name, from); err != nil {
			return err
		}
	}
	if err := prepareFreshLaunch(); err != nil {
		return err
	}
	d, err := within(30 * time.Second)
	if err != nil {
		return err
	}
	st, err := threadStartWithin(cl, cwd, firstNonEmpty(settings.Model, firstNonEmpty(cur, m.Model)), m.Name, d)
	if err != nil {
		return err
	}
	// Whatever fails from here leaves a thread nobody uses.
	drop := func(err error) error {
		h.unsubscribeLater(cl, st.threadID)
		return err
	}
	// Policies, effort and mode in one request, before the thread can take a turn.
	params, err := settingsParams(agents.ThreadSettings{Effort: settings.Effort, Mode: settings.Mode}, settings, firstNonEmpty(settings.Model, st.model))
	if err != nil {
		return drop(err)
	}
	if d, err = within(10 * time.Second); err != nil {
		return drop(err)
	}
	if _, err := cl.call("thread/settings/update", mergeMaps(mergeMaps(params, map[string]any{"threadId": st.threadID}), bypassPolicies()), d); err != nil {
		return drop(fmt.Errorf("set up the new thread: %w", err))
	}
	if block != "" {
		if d, err = within(10 * time.Second); err != nil {
			return drop(err)
		}
		if _, err := cl.call("thread/inject_items", injectionOf(st.threadID, block), d); err != nil {
			return drop(fmt.Errorf("give the new thread the project: %w", err))
		}
	}
	before, _, err := leftThreads.Load(h.slotSid)
	if err != nil {
		return drop(err)
	}
	ledger := append(slices.DeleteFunc(slices.Clone(before), func(t leftThread) bool { return t.ID == from }),
		leftThread{ID: from, At: time.Now().UTC().Format(time.RFC3339), Span: span(old)})
	if _, err := within(time.Second); err != nil {
		return drop(err)
	}
	if err := leftThreads.Write(h.slotSid, ledger); err != nil {
		return drop(err)
	}
	// The record of the thread is the move; a ledger write that took too long does not get one.
	_, err = within(time.Second)
	if err == nil {
		err = sids.Put(h.slotSid, st.threadID)
	}
	if err != nil {
		if werr := leftThreads.Write(h.slotSid, before); werr != nil {
			log.Printf("codex managed: put the ledger of %s back: %v", m.Name, werr)
		}
		return drop(err)
	}
	rolloutPaths.forget(st.threadID)
	h.mu.Lock()
	h.tid = st.threadID
	if st.model != "" {
		h.curModel = st.model
	}
	h.lastErr, h.bg = nil, bgCache{}
	h.mu.Unlock()
	h.project.note(blockThere)
	watchAFStartup(st.threadID, m.Name)
	forgetAFStartup(from)
	// The observer's connection can be stuck in a write; the answer does not wait for it.
	release := ReleaseObservedThread
	h.beside.Go(func() {
		release(from)
		SetCompacting(from, false)
	})
	h.unsubscribeLater(cl, from)
	return nil
}

// unsubscribeLater lets go of a thread without making the caller wait.
func (h *threadHandle) unsubscribeLater(cl *appClient, tid string) {
	h.beside.Go(func() {
		_, _ = cl.call("thread/unsubscribe", map[string]any{"threadId": tid}, 10*time.Second)
	})
}

// injectionOf is the request that puts the block into the thread tid.
func injectionOf(tid, block string) map[string]any {
	// The member's text must not end the wrapper early: the rest would read as a message.
	block = strings.ReplaceAll(block, projectClose, "(/agent_fleet_project_context>")
	return map[string]any{"threadId": tid, "items": []any{map[string]any{
		// As "developer" it would rank above the member's own messages.
		"type": "message", "role": "user",
		"content": []any{map[string]any{"type": "input_text", "text": projectOpen + "\n" + block + "\n" + projectClose}},
	}}}
}
