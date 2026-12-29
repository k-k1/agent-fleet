package muse

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp/msptest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestFinalAnswerOf(t *testing.T) {
	say := func(id, turn, text string, phase msp.MessagePhase) msp.Item {
		return inTurn(agentMsg(id, text, phase, "2026-12-29T03:00:00Z"), turn)
	}
	cut := say("a2", "t1", "Half", "")
	cut.CutOff = new(bool)
	*cut.CutOff = true
	short := say("a1", "t1", "The first part of", "")
	short.Truncated = new(bool)
	*short.Truncated = true
	untimed := say("a1", "t1", "When?", "")
	untimed.RecordedAt = nil
	steer := inTurn(userMsg("u1b"), "t1")
	steer.Steered = new(bool)
	*steer.Steered = true
	child := say("k1", "t9", "from the child", "")
	child.SubagentID = sp("child-1")
	delegated := inTurn(item(msp.ItemKindSubagent, "d1", 1), "t1")
	delegated.ChildSessionID = sp("child-1")

	done := []msp.Item{inTurn(userMsg("u1"), "t1"), say("c1", "t1", "Let me look", msp.MessagePhaseCommentary),
		inTurn(answerToolItem("x1"), "t1"), say("a1", "t1", "All done.", ""), ended("t1", msp.TurnTerminalCompleted)}
	with := func(more ...msp.Item) []msp.Item { return append(append([]msp.Item(nil), done...), more...) }
	turn := func(items ...msp.Item) []msp.Item { return append([]msp.Item{inTurn(userMsg("u1"), "t1")}, items...) }
	completed := ended("t1", msp.TurnTerminalCompleted)
	for _, c := range []struct {
		name  string
		items []msp.Item
		want  string
	}{
		{"completed", done, "All done."},
		{"a child speaks after the end", with(child), "All done."},
		{"a tool call of the turn arrives after its end", with(inTurn(answerToolItem("x0"), "t1")), ""},
		{"the next turn runs", with(inTurn(userMsg("u2"), "t2")), ""},
		{"the next turn was cancelled", with(inTurn(userMsg("u2"), "t2"), say("a3", "t2", "I will", ""), ended("t2", msp.TurnTerminalCancelled)), ""},
		{"the next turn's late items", append(turn(say("a1", "t1", "Old", "")), inTurn(userMsg("u2"), "t2"), completed), ""},
		{"an older turn's items arrive after the newest end", append([]msp.Item{inTurn(userMsg("u0"), "t0")}, with(say("a0", "t0", "Older.", ""))...), "All done."},
		{"no end on record", done[:4], ""},
		{"failed", turn(say("a1", "t1", "I will", ""), ended("t1", msp.TurnTerminalFailed)), ""},
		{"only commentary", turn(say("c1", "t1", "Let me look", msp.MessagePhaseCommentary), completed), ""},
		{"ended on a tool call", turn(say("a1", "t1", "I will", ""), inTurn(answerToolItem("x1"), "t1"), completed), ""},
		{"ended on work handed to a child", turn(say("a1", "t1", "I will", ""), delegated, completed), ""},
		{"steered after it spoke", turn(say("a1", "t1", "Old", ""), steer, completed), ""},
		{"cut off", turn(say("a1", "t1", "Old", ""), cut, completed), ""},
		{"shortened by the host", turn(short, completed), ""},
		{"without a time", turn(untimed, completed), ""},
		{"items lost after the end", with(item(msp.ItemKindDamagedRange, "dr", 1)), ""},
		{"nothing", nil, ""},
	} {
		if got, _ := finalAnswerOf(c.items); got.Text != c.want || (c.want != "") == got.At.IsZero() {
			t.Errorf("%s: %+v, want %q", c.name, got, c.want)
		}
	}
}

func TestFinalAnswerNeedsTheWholeTurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "sfinal", Dir: "/w"}
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "" {
		t.Errorf("a session that never started: %+v %v", ans, ok)
	}
	writeSession(slotSid(m), museSession{ID: "01a0c1d6-0000-7000-8000-0000000000a1"})
	if _, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Error("a conversation without a store was read")
	}
	st := openStore(slotSid(m))
	add := func(items ...msp.Item) {
		t.Helper()
		for _, it := range items {
			if err := st.Append(it); err != nil {
				t.Fatal(err)
			}
		}
	}
	tear := func() {
		t.Helper()
		f, err := os.OpenFile(st.Path(), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(`{"seen":"` + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	const at = "2026-12-29T03:00:00Z"
	add(inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("a1", "First", "", at), "t1"))
	tear() // the answer that followed
	add(ended("t1", msp.TurnTerminalCompleted))
	if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Errorf("answered over a lost item: %+v", ans)
	}
	// An older turn that a backfill brings back says nothing about where the loss was.
	add(inTurn(userMsg("u0"), "t0"))
	if err := st.appendRecord(record{Order: []string{"u0", "u1", "a1"}}); err != nil {
		t.Fatal(err)
	}
	if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Errorf("answered over a lost item after a backfill: %+v", ans)
	}
	// What was lost in an older turn takes nothing from this one.
	add(inTurn(userMsg("u2"), "t2"), inTurn(agentMsg("a2", "Second", "", at), "t2"), ended("t2", msp.TurnTerminalCompleted))
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "Second" {
		t.Errorf("%+v %v", ans, ok)
	}
	// The host lost that conversation and the slot went on with a new one. The clock was set back
	// meanwhile, so the times say nothing.
	writeSession(slotSid(m), museSession{ID: "01a0c1d6-0000-7000-8000-0000000000a2", MirrorFrom: st.end()})
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "" {
		t.Errorf("answered from the conversation before: %+v %v", ans, ok)
	}
	add(inTurn(userMsg("u3"), "t3"), inTurn(agentMsg("a3", "Third", "", "2026-12-29T02:00:00Z"), "t3"), ended("t3", msp.TurnTerminalCompleted))
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "Third" {
		t.Errorf("%+v %v", ans, ok)
	}
}

// A resume records the terminal of a turn that ended unseen with the time of the resume.
func TestFinalAnswerIsAsOldAsItsMessage(t *testing.T) {
	ans, _ := finalAnswerOf([]msp.Item{inTurn(userMsg("u1"), "t1"),
		inTurn(agentMsg("a1", "Days ago.", "", "2026-12-20T03:00:00Z"), "t1"), turnEndItem("t1", msp.TurnTerminalCompleted)})
	if want := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC); ans.Text == "" || !ans.At.Equal(want) {
		t.Errorf("%+v, want it at %v", ans, want)
	}
}

// lostHost answers a resume with "no such session", a start with id, and a fork with forked.
func lostHost(t *testing.T, h *threadHandle, id, forked string) *msptest.Host {
	t.Helper()
	host := newTestHandle(t, h)
	registerHandle(t, h.name, h)
	opened := func(id string) func(msptest.Message) (any, *msp.Error) {
		return func(msptest.Message) (any, *msp.Error) {
			return map[string]any{"session": map[string]any{"sessionId": id, "path": "/tmp/s.jsonl", "status": "idle", "createdAt": "", "updatedAt": "", "turnCount": 0}, "viewCursor": "c1"}, nil
		}
	}
	host.Handle(msp.MethodSessionResume, func(msptest.Message) (any, *msp.Error) {
		return nil, &msp.Error{Code: msp.ErrCodeSessionNotFound, Message: "gone"}
	})
	host.Handle(msp.MethodSessionStart, opened(id))
	host.Handle(msp.MethodSessionFork, opened(forked))
	return host
}

func storeAnswer(t *testing.T, sid, turn, text string) {
	t.Helper()
	for _, it := range []msp.Item{inTurn(userMsg("u"+turn), turn), inTurn(agentMsg("a"+turn, text, "", "2099-01-01T00:00:00Z"), turn), ended(turn, msp.TurnTerminalCompleted)} {
		if err := openStore(sid).Append(it); err != nil {
			t.Fatal(err)
		}
	}
}

// The host lost the conversation, so the slot starts a new one and says where in the mirror.
func TestALostConversationsAnswerIsNotTheNewOnes(t *testing.T) {
	const old, forked, fresh = "01a0c1d6-0000-7000-8000-0000000000b1", "01a0c1d6-0000-7000-8000-0000000000b2", "01a0c1d6-0000-7000-8000-0000000000b3"
	settings := agents.ThreadSettings{Model: "muse-spark-1.3"}
	for _, fork := range []bool{false, true} {
		t.Run(fmt.Sprintf("fork=%v", fork), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			m := session.Meta{Name: "slost", Dir: "/w"}
			h := &threadHandle{slotSid: slotSid(m)}
			lostHost(t, h, fresh, forked)
			if fork {
				h.forkFrom = "00000000-0000-5000-8000-0000000000b0"
				writeSession(h.forkFrom, museSession{ID: old})
				storeAnswer(t, h.forkFrom, "t0", "Of the source.")
				if err := h.openSession(h.cl, settings); err != nil {
					t.Fatal(err)
				}
			} else {
				writeSession(h.slotSid, museSession{ID: old})
			}
			storeAnswer(t, h.slotSid, "t1", "Its own.")
			if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "Its own." {
				t.Fatalf("%+v %v", ans, ok)
			}
			before := agentImpl{}.Conversation(m)
			if err := h.openSession(h.cl, settings); err != nil {
				t.Fatal(err)
			}
			if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "" {
				t.Errorf("answered from the lost conversation: %+v %v", ans, ok)
			}
			if got := (agentImpl{}).Conversation(m); !strings.HasPrefix(got, fresh+"@") || got == before {
				t.Errorf("conversation %q after %q", got, before)
			}
		})
	}
}

// Neither record of a new conversation lets the old one pass for it when it cannot be written.
func TestAnUnrecordedConversationHidesTheOldAnswer(t *testing.T) {
	for _, when := range []string{"before the start", "after the start"} {
		t.Run(when, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			m := session.Meta{Name: "sunrecorded", Dir: "/w"}
			h := &threadHandle{slotSid: slotSid(m)}
			host := lostHost(t, h, "01a0c1d6-0000-7000-8000-0000000000d2", "")
			writeSession(h.slotSid, museSession{ID: "01a0c1d6-0000-7000-8000-0000000000d1"})
			storeAnswer(t, h.slotSid, "t1", "Old.")
			// A file where the staging directory belongs: records can be read and not written.
			block := func() {
				staging := filepath.Join(sessions.Dir(), fstore.StagingSubdir)
				if err := os.RemoveAll(staging); err != nil {
					t.Error(err)
				}
				if err := os.WriteFile(staging, nil, 0o600); err != nil {
					t.Error(err)
				}
			}
			before := agentImpl{}.Conversation(m)
			started := false
			host.Handle(msp.MethodSessionStart, func(msptest.Message) (any, *msp.Error) {
				started = true
				block()
				return map[string]any{"session": map[string]any{"sessionId": "01a0c1d6-0000-7000-8000-0000000000d2", "path": "/tmp/s.jsonl", "status": "idle", "createdAt": "", "updatedAt": "", "turnCount": 0}, "viewCursor": "c1"}, nil
			})
			early := when == "before the start"
			if early {
				block()
			}
			err := h.openSession(h.cl, agents.ThreadSettings{Model: "muse-spark-1.3"})
			if early != (err != nil) || early == started {
				t.Fatalf("openSession: %v, started %v", err, started)
			}
			if ans, ok := (agentImpl{}).FinalAnswer(m); !early && (ok || ans.Text != "") {
				t.Errorf("answered from the lost conversation: %+v %v", ans, ok)
			}
			if early {
				return
			}
			if after := (agentImpl{}).Conversation(m); after == before {
				t.Errorf("an answer read before the loss still passes for current: %q", after)
			}
			// Records can be written again: the next item stores the new conversation, and not a
			// place for the old one.
			if err := os.Remove(filepath.Join(sessions.Dir(), fstore.StagingSubdir)); err != nil {
				t.Fatal(err)
			}
			for _, it := range []msp.Item{inTurn(userMsg("u2"), "t2"), inTurn(agentMsg("a2", "New.", "", "2026-12-29T03:00:00Z"), "t2"), ended("t2", msp.TurnTerminalCompleted)} {
				h.onItem(it)
			}
			if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "New." {
				t.Errorf("after the recovery: %+v %v", ans, ok)
			}
			if got, _ := readSession(h.slotSid); got.ID != "01a0c1d6-0000-7000-8000-0000000000d2" {
				t.Errorf("recorded %+v", got)
			}
		})
	}
}

// A conversation reopened with its place in the mirror still unknown gets it with the next item.
func TestAResumeSettlesTheStartInTheMirror(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "sresumed", Dir: "/w"}
	h := &threadHandle{slotSid: slotSid(m)}
	const id = "01a0c1d6-0000-7000-8000-0000000000f1"
	host := lostHost(t, h, "", "")
	host.Handle(msp.MethodSessionResume, func(msptest.Message) (any, *msp.Error) {
		return map[string]any{"session": map[string]any{"sessionId": id, "path": "/tmp/s.jsonl", "status": "idle", "createdAt": "", "updatedAt": "", "turnCount": 0}, "viewCursor": "c1"}, nil
	})
	writeSession(h.slotSid, museSession{ID: id, MirrorFrom: mirrorUnknown})
	if err := h.openSession(h.cl, agents.ThreadSettings{Model: "muse-spark-1.3"}); err != nil {
		t.Fatal(err)
	}
	for _, it := range []msp.Item{inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("a1", "New.", "", "2026-12-29T03:00:00Z"), "t1"), ended("t1", msp.TurnTerminalCompleted)} {
		h.onItem(it)
	}
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "New." {
		t.Errorf("%+v %v", ans, ok)
	}
}

// A record that cannot be read now may be readable later, so nothing is started over it.
func TestAnUnreadableRecordStartsNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "sunreadable", Dir: "/w"}
	h := &threadHandle{slotSid: slotSid(m)}
	host := lostHost(t, h, "", "")
	host.Handle(msp.MethodSessionStart, func(msptest.Message) (any, *msp.Error) {
		t.Error("a conversation was started")
		return nil, &msp.Error{Code: -32603, Message: "no"}
	})
	if err := os.MkdirAll(sessions.Path(h.slotSid), 0o700); err != nil { // a directory does not read
		t.Fatal(err)
	}
	if err := h.openSession(h.cl, agents.ThreadSettings{Model: "muse-spark-1.3"}); err == nil {
		t.Error("opened without knowing the stored conversation")
	}
}

// Items held during a resume are the first ones written, so the start is settled before them.
func TestHeldItemsSettleTheStartInTheMirror(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "sheld", Dir: "/w"}
	h := &threadHandle{slotSid: slotSid(m)}
	newTestHandle(t, h)
	registerHandle(t, h.name, h)
	writeSession(h.slotSid, museSession{ID: "01a0c1d6-0000-7000-8000-0000000000e1", MirrorFrom: mirrorUnknown})
	h.unsettled.Store(&museSession{ID: "01a0c1d6-0000-7000-8000-0000000000e1", MirrorFrom: mirrorUnknown})
	h.holdItems()
	h.onItem(inTurn(userMsg("u1"), "t1"))
	h.onItem(inTurn(agentMsg("a1", "New.", "", "2026-12-29T03:00:00Z"), "t1"))
	h.onItem(ended("t1", msp.TurnTerminalCompleted))
	h.releaseItems()
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "New." {
		t.Errorf("%+v %v", ans, ok)
	}
}

// A mirror that cannot be read when the conversation starts holds the answers back only until the
// next item is written.
func TestTheStartInTheMirrorIsSettledLater(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "sunsettled", Dir: "/w"}
	h := &threadHandle{slotSid: slotSid(m)}
	lostHost(t, h, "01a0c1d6-0000-7000-8000-0000000000c1", "")
	if err := os.MkdirAll(filepath.Dir(storeDir()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storeDir(), nil, 0o600); err != nil { // a file where the directory belongs
		t.Fatal(err)
	}
	if err := h.openSession(h.cl, agents.ThreadSettings{Model: "muse-spark-1.3"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(storeDir()); err != nil {
		t.Fatal(err)
	}
	storeAnswer(t, h.slotSid, "t0", "From before.")
	if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Errorf("answered without knowing where the conversation begins: %+v", ans)
	}
	h.onItem(inTurn(userMsg("u1"), "t1"))
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "" {
		t.Errorf("%+v %v", ans, ok)
	}
	h.onItem(inTurn(agentMsg("a1", "New.", "", "2026-12-29T03:00:00Z"), "t1"))
	h.onItem(ended("t1", msp.TurnTerminalCompleted))
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "New." {
		t.Errorf("%+v %v", ans, ok)
	}
}
