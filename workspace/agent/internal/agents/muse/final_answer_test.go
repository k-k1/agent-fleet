package muse

import (
	"os"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestFinalAnswerOf(t *testing.T) {
	say := func(id, turn, text string, phase msp.MessagePhase) msp.Item {
		return inTurn(agentMsg(id, text, phase, "2026-12-29T03:00:00Z"), turn)
	}
	cut := say("a2", "t1", "Half", "")
	cut.CutOff = new(bool)
	*cut.CutOff = true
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
		{"an old turn's item arrives late", with(inTurn(answerToolItem("x0"), "t1")), ""},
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
		{"items lost after the end", with(item(msp.ItemKindDamagedRange, "dr", 1)), ""},
		{"nothing", nil, ""},
	} {
		if got := finalAnswerOf(c.items); got.Text != c.want || (c.want != "") == got.At.IsZero() {
			t.Errorf("%s: %+v, want %q", c.name, got, c.want)
		}
	}
}

func TestFinalAnswerNeedsTheWholeTurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "sfinal", Dir: "/w"}
	if _, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Error("a session without a store was read")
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
	add(inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("a1", "First", "", ""), "t1"))
	tear() // the answer that followed
	add(ended("t1", msp.TurnTerminalCompleted))
	if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Errorf("answered over a lost item: %+v", ans)
	}
	// What was lost in an older turn takes nothing from this one.
	add(inTurn(userMsg("u2"), "t2"), inTurn(agentMsg("a2", "Second", "", ""), "t2"), ended("t2", msp.TurnTerminalCompleted))
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "Second" {
		t.Errorf("%+v %v", ans, ok)
	}
}
