package codex

// "Reset conversation" of a Managed coordinator (ADR 0158): a new thread takes the session's place
// of the old one. The old rollouts stay, and a ledger names them so that the mirror, the export,
// the search and the usage figures still have them.

import (
	"context"
	"errors"
	"fmt"
	"log"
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

// left is the slot's ledger without the thread it is in: a reset that stopped between its two
// writes leaves that one in both.
func left(slot, current string) []leftThread {
	all, _ := leftThreads.Read(slot)
	return slices.DeleteFunc(all, func(t leftThread) bool { return t.ID == current })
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
	for _, t := range left(slot, sids.Read(slot)) {
		turns, path, _ := threadTurns(t.ID, slot, false)
		for _, turn := range turns {
			turn.Idx += base
			turn.AnchorID = "" // a fork is cut out of the current thread
			past = append(past, turn)
		}
		base += t.Span
		past = append(past, transcript.Turn{Role: "system", Idx: base, TS: t.At, Reset: true, ResetGone: path == ""})
		base++
	}
	if base == 0 {
		return td
	}
	for _, turn := range td.Turns {
		turn.Idx += base
		past = append(past, turn)
	}
	td.Turns = past
	return td
}

// pastUsage is the left threads' own turns.
func pastUsage(slot, current string) (turns []transcript.Turn, ok bool) {
	ok = true
	for _, t := range left(slot, current) {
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

// resetLockWait bounds the wait for what is on its way into the session.
var resetLockWait = 5 * time.Second

// ResetConversation implements agents.ManagedResetter: it starts a thread, gives it the project's
// block and only then moves the session to it. Until that move the old thread stays the
// conversation, whatever fails. Input waits on the lifecycle gate meanwhile, and what is queued goes
// to the new thread.
func (agentImpl) ResetConversation(m session.Meta, from string) error {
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
	h.resumeMu.Lock()
	defer h.resumeMu.Unlock()

	h.mu.Lock()
	err = h.idle()
	if err == nil && h.tid != from {
		err = agents.ErrResetChanged
	}
	cl, cwd, settings, model := h.client, h.dir, h.settings, firstNonEmpty(h.settings.Model, firstNonEmpty(h.curModel, m.Model))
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
		if block, err = agents.ResetBlock(m.Name); err != nil {
			return err
		}
	}
	if err := prepareFreshLaunch(); err != nil {
		return err
	}
	st, err := threadStart(cl, cwd, model, m.Name)
	if err != nil {
		return err
	}
	// Whatever fails from here leaves a thread nobody uses.
	drop := func(err error) error {
		_, _ = cl.call("thread/unsubscribe", map[string]any{"threadId": st.threadID}, 10*time.Second)
		return err
	}
	if _, err := cl.call("thread/settings/update", mergeMaps(map[string]any{"threadId": st.threadID}, bypassPolicies()), 10*time.Second); err != nil {
		log.Printf("codex managed: policy of the new thread of %s: %v", m.Name, err)
	}
	if block != "" {
		if _, err := cl.call("thread/inject_items", injectionOf(st.threadID, block), 10*time.Second); err != nil {
			return drop(fmt.Errorf("give the new thread the project: %w", err))
		}
	}
	ledger, _, err := leftThreads.Load(h.slotSid)
	if err != nil {
		return drop(err)
	}
	ledger = append(slices.DeleteFunc(ledger, func(t leftThread) bool { return t.ID == from }),
		leftThread{ID: from, At: time.Now().UTC().Format(time.RFC3339), Span: span(old)})
	if err := leftThreads.Write(h.slotSid, ledger); err != nil {
		return drop(err)
	}
	if err := sids.Put(h.slotSid, st.threadID); err != nil {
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
	ReleaseObservedThread(from)
	SetCompacting(from, false)
	_, _ = cl.call("thread/unsubscribe", map[string]any{"threadId": from}, 10*time.Second)
	// thread/start takes the model alone.
	if settings.Effort != "" || settings.Mode != "" {
		if err := h.UpdateSettings(settings); err != nil {
			log.Printf("codex managed: settings of the new thread of %s: %v", m.Name, err)
		}
	}
	return nil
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
