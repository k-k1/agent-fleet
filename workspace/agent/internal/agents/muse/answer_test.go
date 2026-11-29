package muse

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
)

func userMsg(id string) msp.Item {
	it := item(msp.ItemKindUserMessage, id, 1)
	it.Text = sp("q " + id)
	return it
}

func agentMsg(id, text string, phase msp.MessagePhase, at string) msp.Item {
	it := item(msp.ItemKindAgentMessage, id, 1)
	it.Text = sp(text)
	if phase != "" {
		p := phase
		it.MessagePhase = &p
	}
	if at != "" {
		it.RecordedAt = sp(at)
	}
	return it
}

func answerToolItem(id string) msp.Item {
	it := item(msp.ItemKindToolCall, id, 1)
	it.Tool = sp("shell")
	return it
}

func TestLastAnswerOf(t *testing.T) {
	const (
		t1 = "2026-11-30T10:00:00Z"
		t2 = "2026-11-30T10:05:00Z"
	)
	inProgress := agentMsg("a-live", "streaming half", msp.MessagePhaseFinalAnswer, t2)
	inProgress.Status = msp.ItemStatusInProgress
	cancelled := agentMsg("a-cancel", "cancelled draft", msp.MessagePhaseFinalAnswer, t2)
	cancelled.Status = msp.ItemStatusCancelled
	cutOff := agentMsg("a-cut", "cut off mid-sentence", msp.MessagePhaseFinalAnswer, t2)
	cutOff.CutOff = new(bool)
	*cutOff.CutOff = true
	sub := agentMsg("a-sub", "the subagent said this", msp.MessagePhaseFinalAnswer, t2)
	sub.SubagentID = sp("child-1")
	turnErr := item(itemKindTurnError, "err", 1)

	tests := []struct {
		name  string
		items []msp.Item
		alive bool
		meta  map[string]itemMeta
		say   string
		at    string
		model string
	}{
		{name: "no items", items: nil},
		{
			name:  "final answer preferred to commentary of the same turn",
			items: []msp.Item{userMsg("u1"), agentMsg("c1", "let me look", msp.MessagePhaseCommentary, t1), answerToolItem("t1"), agentMsg("f1", "The fix is in.", msp.MessagePhaseFinalAnswer, t2)},
			alive: true, say: "The fix is in.", at: t2,
		},
		{
			name:  "commentary alone is not an answer",
			items: []msp.Item{userMsg("u1"), agentMsg("c1", "let me look", msp.MessagePhaseCommentary, t1)},
			alive: false,
		},
		{
			name:  "a newer in-flight message does not replace the previous answer",
			items: []msp.Item{userMsg("u1"), agentMsg("f1", "old answer", msp.MessagePhaseFinalAnswer, t1), userMsg("u2"), inProgress},
			alive: true, say: "old answer", at: t1,
		},
		{
			name:  "a cancelled or cut-off or subagent message never counts",
			items: []msp.Item{userMsg("u1"), agentMsg("f1", "old answer", msp.MessagePhaseFinalAnswer, t1), userMsg("u2"), cancelled, cutOff, sub},
			alive: false, say: "old answer", at: t1,
		},
		{
			name:  "a failed newer turn keeps the previous answer",
			items: []msp.Item{userMsg("u1"), agentMsg("f1", "old answer", msp.MessagePhaseFinalAnswer, t1), userMsg("u2"), agentMsg("p2", "trying", "", t2), turnErr},
			alive: false, say: "old answer", at: t1,
		},
		{
			name:  "legacy phase-less text before a tool call is not an answer",
			items: []msp.Item{userMsg("u1"), agentMsg("a1", "checking the file", "", t1), answerToolItem("t1")},
			alive: false,
		},
		{
			name:  "legacy phase-less last message of a closed turn is an answer",
			items: []msp.Item{userMsg("u1"), agentMsg("a1", "checking", "", t1), answerToolItem("t1"), agentMsg("a2", "all done", "", t2), userMsg("u2")},
			alive: true, say: "all done", at: t2,
		},
		{
			name:  "legacy phase-less message of a running open turn is not yet trusted",
			items: []msp.Item{userMsg("u1"), agentMsg("a1", "all done", "", t2)},
			alive: true,
		},
		{
			name:  "legacy phase-less message of a stopped open turn is trusted",
			items: []msp.Item{userMsg("u1"), agentMsg("a1", "all done", "", t2)},
			alive: false, say: "all done", at: t2,
		},
		{
			name:  "a legacy answer followed by a turn error is not trusted",
			items: []msp.Item{userMsg("u1"), agentMsg("a1", "all done", "", t2), turnErr},
			alive: false,
		},
		{
			name:  "a missing or malformed recorded time yields no age but keeps the line",
			items: []msp.Item{userMsg("u1"), agentMsg("f1", "answer", msp.MessagePhaseFinalAnswer, "yesterday")},
			alive: false, say: "answer",
		},
		{
			name:  "the model is the one stamped on the answer, not the latest one",
			items: []msp.Item{userMsg("u1"), agentMsg("f1", "first", msp.MessagePhaseFinalAnswer, t1), userMsg("u2"), agentMsg("f2", "second", msp.MessagePhaseFinalAnswer, t2), userMsg("u3")},
			meta:  map[string]itemMeta{"f1": {model: "model-a"}, "f2": {model: "model-b"}},
			alive: true, say: "second", at: t2, model: "model-b",
		},
		{
			name:  "an answer with no stamped model carries none",
			items: []msp.Item{userMsg("u1"), agentMsg("f1", "answer", msp.MessagePhaseFinalAnswer, t1)},
			meta:  map[string]itemMeta{"f1": {}},
			alive: false, say: "answer", at: t1,
		},
		{
			name:  "the line is folded to one capped line",
			items: []msp.Item{userMsg("u1"), agentMsg("f1", "line one\n\n  line   two "+strings.Repeat("x", 200), msp.MessagePhaseFinalAnswer, t1)},
			alive: false, say: "line one line two " + strings.Repeat("x", 102) + "…", at: t1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := lastAnswerOf(tc.items, tc.meta, tc.alive)
			if got.Say != tc.say || got.At != tc.at || got.Model != tc.model {
				t.Errorf("lastAnswerOf = {say %q, at %q, model %q}, want {say %q, at %q, model %q}",
					got.Say, got.At, got.Model, tc.say, tc.at, tc.model)
			}
		})
	}
}

// LastAnswer reads the store the handle writes: the model stamped at the time, a switch after
// the answer leaving the earlier answer's model alone, and a re-read only when the file moved.
func TestLastAnswerReadsTheStoreAndKeepsTheAnsweringModel(t *testing.T) {
	newStore(t)
	m := metaFor(t, "muse-answer")
	h := &threadHandle{name: m.Name, slotSid: slotSid(m)}
	switchTo := func(model string) {
		h.onNotify(msp.NotificationSessionModelChanged, []byte(`{"sessionId":"s","modelId":"`+model+`","source":"user","sourceRange":{},"viewCursor":"c"}`))
	}
	ans := func(alive bool) (string, string, string) {
		a, ok := (agentImpl{}).LastAnswer(m, alive)
		if !ok {
			t.Fatal("LastAnswer not ok")
		}
		return a.Say, a.At, a.Model
	}

	if say, at, model := ans(true); say != "" || at != "" || model != "" {
		t.Fatalf("before any item: %q %q %q, want all empty", say, at, model)
	}

	switchTo("model-a")
	h.onItem(userMsg("u1"))
	h.onItem(agentMsg("f1", "first answer", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z"))
	say, at, model := ans(true)
	if say != "first answer" || at != "2026-11-30T10:00:00Z" || model != "model-a" {
		t.Fatalf("after first answer: %q %q %q", say, at, model)
	}

	// A model switch with no new answer must not relabel the earlier answer.
	switchTo("model-b")
	if _, _, model := ans(true); model != "model-a" {
		t.Errorf("model after a bare switch = %q, want model-a", model)
	}

	// A new prompt starts: the answer stays and keeps its own time.
	h.onItem(userMsg("u2"))
	live := agentMsg("f2", "stream", msp.MessagePhaseFinalAnswer, "2026-11-30T10:09:00Z")
	live.Status = msp.ItemStatusInProgress
	h.onItem(live)
	if say, at, model := ans(true); say != "first answer" || at != "2026-11-30T10:00:00Z" || model != "model-a" {
		t.Errorf("during the next turn: %q %q %q, want the first answer unchanged", say, at, model)
	}

	// The next turn completes: now the line, time and model move together.
	done := agentMsg("f2", "second answer", msp.MessagePhaseFinalAnswer, "2026-11-30T10:10:00Z")
	done.Revision = 2
	h.onItem(done)
	if say, at, model := ans(true); say != "second answer" || at != "2026-11-30T10:10:00Z" || model != "model-b" {
		t.Errorf("after the second answer: %q %q %q", say, at, model)
	}
}

// An unreadable store is a failed read (the caller keeps what it had), not an empty answer.
func TestLastAnswerFailsOnAnUnreadableStore(t *testing.T) {
	st := newStore(t)
	m := metaFor(t, "muse-unreadable")
	// A directory where the file should be: Stat succeeds, the read fails.
	if err := os.MkdirAll(openStore(slotSid(m)).Path(), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = st
	if _, ok := (agentImpl{}).LastAnswer(m, false); ok {
		t.Error("LastAnswer ok on an unreadable store, want a failed read")
	}
}

// The parse is skipped while the file has not moved.
func TestLastAnswerReparsesOnlyWhenTheStoreMoved(t *testing.T) {
	newStore(t)
	m := metaFor(t, "muse-cache")
	st := openStore(slotSid(m))
	if err := st.Append(userMsg("u1")); err != nil {
		t.Fatal(err)
	}
	if err := st.Append(agentMsg("f1", "one", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z")); err != nil {
		t.Fatal(err)
	}
	r := agentImpl{}
	if a, _ := r.LastAnswer(m, false); a.Say != "one" {
		t.Fatalf("first read = %q", a.Say)
	}
	// Poison the cache entry: an unchanged store must be served from it.
	answerCacheMu.Lock()
	e := answerCache[st.sid]
	e.ans.Say = "cached"
	answerCache[st.sid] = e
	answerCacheMu.Unlock()
	if a, _ := r.LastAnswer(m, false); a.Say != "cached" {
		t.Errorf("an unchanged store was parsed again (%q)", a.Say)
	}
	// A write moves size and mtime; make the mtime unambiguous on coarse clocks.
	if err := st.Append(userMsg("u2")); err != nil {
		t.Fatal(err)
	}
	if err := st.Append(agentMsg("f2", "two", msp.MessagePhaseFinalAnswer, "2026-11-30T10:01:00Z")); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(st.Path(), time.Now().Add(time.Second), time.Now().Add(time.Second))
	if a, _ := r.LastAnswer(m, false); a.Say != "two" {
		t.Errorf("a moved store was not parsed again (%q)", a.Say)
	}
}
