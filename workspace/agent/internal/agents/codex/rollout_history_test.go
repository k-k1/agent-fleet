package codex

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const (
	historyRoot  = "019f9830-aaaa-7b43-a606-f61767644baa"
	historyChild = "019f9830-bbbb-7b43-a606-f61767644bbb"
	historyLeaf  = "019f9830-cccc-7b43-a606-f61767644ccc"
)

func historyHeader(id, parent string, ordinal, offset int) []byte {
	return []byte(fmt.Sprintf(`{"ordinal":%d,"type":"session_meta","payload":{"id":%q,"history_mode":"paginated","history_base":{"thread_id":%q,"end_ordinal_exclusive":%d,"end_byte_offset":%d}}}`, ordinal, id, parent, ordinal, offset))
}

func TestPaginatedForkNestedHistory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Dir: t.TempDir(), Name: "fork", Kind: session.KindCodex, Driver: session.DriverManaged}
	root := [][]byte{
		[]byte(`{"type":"session_meta","payload":{"id":"` + historyRoot + `"}}`),
		taskStarted("", "A"), userSays("", "first"), taskComplete("", "A"),
		taskStarted("", "B"), userSays("", "second"), taskComplete("", "B"),
	}
	end := func(lines [][]byte) int { return len(bytes.Join(lines, []byte("\n"))) + 1 }
	child := [][]byte{
		historyHeader(historyChild, historyRoot, len(root), end(root)),
		taskStarted("", "D"), userSays("", "third"), taskComplete("", "D"),
	}
	writeSlotRollout(t, m, historyRoot, append(root, taskStarted("", "C"), userSays("", "excluded"))...)
	writeSlotRollout(t, m, historyChild, append(child, taskStarted("", "E"), userSays("", "excluded too"))...)
	writeSlotRollout(t, m, historyLeaf, historyHeader(historyLeaf, historyChild, len(root)+len(child), end(child)),
		taskStarted("", "F"), userSays("", "local"), askUser("", "ask", "Choose one"))

	a := agentImpl{}
	for _, tc := range []struct {
		anchor  string
		include bool
		want    string
	}{
		{"F", false, "D"}, {"D", false, "B"}, {"B", true, "B"}, {"B", false, "A"},
	} {
		got, err := a.ResolveForkAt(m, agents.ForkPoint{Anchor: tc.anchor, Include: tc.include})
		if err != nil || got != tc.want {
			t.Fatalf("fork at %+v: got %q, %v", tc, got, err)
		}
	}
	for _, excluded := range []string{"C", "E"} {
		if _, err := a.ResolveForkAt(m, agents.ForkPoint{Anchor: excluded, Include: true}); !errors.Is(err, agents.ErrForkPointNotFound) {
			t.Fatalf("excluded anchor %s: %v", excluded, err)
		}
	}
	for _, cold := range []bool{false, true} {
		if cold {
			rolloutCache.Delete(rolloutPath(historyLeaf))
		}
		td, _ := a.Transcript(m)
		var ids []string
		for i, turn := range td.Turns {
			if i > 0 && turn.Idx <= td.Turns[i-1].Idx {
				t.Fatalf("non-increasing index %d", turn.Idx)
			}
			ids = append(ids, turn.AnchorID)
		}
		if !slices.Equal(ids, []string{"A", "B", "D", "F"}) || len(td.Pending) != 1 || td.Pending[0].Question != "Choose one" {
			t.Fatalf("cold=%t turns=%v pending=%v", cold, ids, td.Pending)
		}
	}
}

func TestPaginatedForkRejectsInvalidBase(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Dir: t.TempDir(), Name: "child", Kind: session.KindCodex, Driver: session.DriverManaged}
	root := []byte(`{"type":"session_meta","payload":{"id":"` + historyRoot + `"}}`)
	msg := userSays("", "parent")
	n := len(root) + len(msg) + 2
	for _, tc := range []struct {
		name          string
		parent, child []byte
	}{
		{"cycle", historyHeader(historyRoot, historyChild, 1, 1), historyHeader(historyChild, historyRoot, 3, n)},
		{"wrong file", bytes.ReplaceAll(root, []byte(historyRoot), []byte(historyLeaf)), historyHeader(historyChild, historyRoot, 2, n)},
		{"truncated", root, historyHeader(historyChild, historyRoot, 2, n+1)},
		{"torn line", root, historyHeader(historyChild, historyRoot, 2, n-1)},
		{"wrong ordinal", root, historyHeader(historyChild, historyRoot, 1, n)},
		{"glob", root, historyHeader(historyChild, "*", 2, n)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeSlotRollout(t, m, historyRoot, tc.parent, msg)
			writeSlotRollout(t, m, historyChild, tc.child, taskStarted("", "D"), userSays("", "local"))
			rolloutCache.Delete(rolloutPath(historyChild))
			td, _ := readTranscript(m)
			if !td.MissingPrefix || len(td.Turns) != 1 || td.Turns[0].Text != "local" {
				t.Fatalf("bad base yielded %+v", td)
			}
		})
	}
}

func TestSelfContainedForkIgnoresProvenance(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Dir: t.TempDir(), Name: "legacy", Kind: session.KindCodex, Driver: session.DriverManaged, ForkFrom: historyRoot}
	writeSlotRollout(t, m, historyRoot, userSays("", "copied"), userSays("", "later"))
	writeSlotRollout(t, m, historyChild, []byte(`{"type":"session_meta","payload":{"forked_from_id":"`+historyRoot+`"}}`), userSays("", "copied"))
	if td, _ := readTranscript(m); td.MissingPrefix || len(td.Turns) != 1 || td.Turns[0].Text != "copied" {
		t.Fatalf("legacy fork: %+v", td)
	}
}
