package sessionx

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/copilot"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// receiptEnv is childCopyEnv with a reviewer "rev" let into impl's copy, whose notice an Agent
// queued and then died: the record is on disk and the loop's memory is empty. say writes impl's
// claude conversation, one jsonl row per argument.
func receiptEnv(t *testing.T) (sends *[]noticeSend, notice string, say func(rows ...string)) {
	t.Helper()
	env, wt, _, _, sends := childCopyEnv(t)
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	childFixture(env, "rev", wt)
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl"})
	resetNoticeMemory()
	say = func(rows ...string) {
		writeFile(t, filepath.Join(cfg, "projects", "p", session.UUID(wt, "impl")+".jsonl"), strings.Join(rows, "\n")+"\n")
	}
	return sends, sharedCopyNoticeText("parent1", "rev", wt), say
}

func claudeRow(role, text string) string {
	b, _ := json.Marshal(map[string]any{"type": role, "timestamp": "2026-12-24T10:00:00Z",
		"message": map[string]any{"role": role, "content": []map[string]any{{"type": "text", "text": text}}}})
	return string(b)
}

// The Agent died after the sibling took the notice and before the record was updated: the next
// Agent finds the notice in the sibling's own conversation and does not send it again.
func TestSharedCopyNoticeNotRepeatedAfterACrash(t *testing.T) {
	enqueue := func(text string) string {
		b, _ := json.Marshal(map[string]any{"type": "queue-operation", "operation": "enqueue", "content": text})
		return string(b)
	}
	for name, tc := range map[string]struct {
		rows func(notice string) []string
		sent int
	}{
		"received": {func(n string) []string {
			return []string{claudeRow("user", "go"), claudeRow("user", n), claudeRow("assistant", "ok")}
		}, 0},
		"received, then more than the mirror's tail": {func(n string) []string {
			return []string{claudeRow("user", n), claudeRow("assistant", strings.Repeat("x", 1<<20+4096))}
		}, 0},
		"waiting in the CLI's queue": {func(n string) []string {
			return []string{claudeRow("user", "go"), enqueue(n)}
		}, 0},
		"never arrived": {func(string) []string {
			return []string{claudeRow("user", "go"), claudeRow("assistant", "ok")}
		}, 1},
		"another child's notice": {func(string) []string {
			return []string{claudeRow("user", sharedCopyNoticeText("parent1", "rev2", "/x"))}
		}, 1},
		"only the tag, quoted by the member": {func(string) []string {
			return []string{claudeRow("user", "a [agent-fleet:shared-working-copy id=rev] notice is coming")}
		}, 1},
		"only the tag, quoted in the queue": {func(string) []string {
			return []string{claudeRow("user", "go"), enqueue("watch for [agent-fleet:shared-working-copy id=rev]")}
		}, 1},
		"only quoted by the agent": {func(n string) []string {
			return []string{claudeRow("user", "go"), claudeRow("assistant", n)}
		}, 1},
		"no conversation yet": {func(string) []string { return nil }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			sends, notice, say := receiptEnv(t)
			if rows := tc.rows(notice); rows != nil {
				say(rows...)
			}
			if left := steps(2); left != 0 {
				t.Fatalf("records left = %d, want 0", left)
			}
			if len(*sends) != tc.sent {
				t.Fatalf("sends = %+v, want %d", *sends, tc.sent)
			}
		})
	}
}

// Two siblings, one told before the crash: only the other one is told after it.
func TestSharedCopyNoticeAfterACrashTellsTheRest(t *testing.T) {
	env, wt, alive, _, sends := childCopyEnv(t)
	for _, n := range []string{"rev", "impl2"} {
		childFixture(env, n, wt)
		alive[n] = true
	}
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl", "impl2"})
	resetNoticeMemory()
	prev := sharedCopyNoticeReceipt
	t.Cleanup(func() { sharedCopyNoticeReceipt = prev })
	sharedCopyNoticeReceipt = func(m session.Meta, opening string) receipt {
		if !strings.HasPrefix(opening, "[agent-fleet:shared-working-copy id=rev] ") || !strings.HasPrefix(sharedCopyNoticeText("parent1", "rev", "/x"), opening) {
			t.Errorf("asked for %q", opening)
		}
		if m.Name == "impl" {
			return receiptFound
		}
		return receiptAbsent
	}
	if left := steps(2); left != 0 || len(*sends) != 1 || (*sends)[0].sibling != "impl2" {
		t.Fatalf("left=%d sends=%+v, want impl2 alone told", left, *sends)
	}
}

// A conversation that does not read holds the notice back for a bounded number of looks, and
// a record this Agent queued itself is sent without reading any.
func TestSharedCopyNoticeUnreadableConversation(t *testing.T) {
	sends, _, _ := receiptEnv(t)
	prev := sharedCopyNoticeReceipt
	t.Cleanup(func() { sharedCopyNoticeReceipt = prev })
	asked := 0
	sharedCopyNoticeReceipt = func(session.Meta, string) receipt { asked++; return receiptUnreadable }
	// Every ask takes two ready looks.
	if left := steps(2 * (sharedCopyNoticeReceiptReads - 1)); left != 1 || len(*sends) != 0 {
		t.Fatalf("left=%d sends=%+v, want the notice held while the conversation does not read", left, *sends)
	}
	if left := steps(2); left != 0 || len(*sends) != 1 || asked != sharedCopyNoticeReceiptReads {
		t.Fatalf("left=%d sends=%+v asked=%d, want it sent after %d reads", left, *sends, asked, sharedCopyNoticeReceiptReads)
	}

	asked = 0
	m, _ := session.ReadMeta("rev")
	queueSharedCopyNotice("parent1", "rev", m.Dir, []string{"impl"})
	if left := steps(2); left != 0 || len(*sends) != 2 || asked != 0 {
		t.Fatalf("own record: left=%d sends=%d asked=%d, want it sent without asking", left, len(*sends), asked)
	}
}

// Near the end of the TTL a conversation that does not read no longer holds the notice back: the
// next look would find the record expired and the sibling would never be told.
func TestSharedCopyNoticeUnreadableNearExpiry(t *testing.T) {
	sends, _, _ := receiptEnv(t)
	prev, now := sharedCopyNoticeReceipt, sharedCopyNoticeNow
	t.Cleanup(func() { sharedCopyNoticeReceipt, sharedCopyNoticeNow = prev, now })
	sharedCopyNoticeReceipt = func(session.Meta, string) receipt { return receiptUnreadable }
	sharedCopyNoticeNow = func() time.Time { return time.Now().Add(sharedCopyNoticeTTL - time.Minute) }
	if left := steps(2); left != 0 || len(*sends) != 1 {
		t.Fatalf("left=%d sends=%+v, want it sent before the record expires", left, *sends)
	}
}

// A turn that starts while the conversation is read keeps the notice waiting, so it does not land
// behind that turn in a Managed runtime's queue.
func TestSharedCopyNoticeSiblingBusyDuringTheRead(t *testing.T) {
	sends, _, _ := receiptEnv(t)
	prev, busy := sharedCopyNoticeReceipt, true
	t.Cleanup(func() { sharedCopyNoticeReceipt = prev })
	reading := false
	sharedCopyNoticeReceipt = func(session.Meta, string) receipt { reading = true; return receiptAbsent }
	sharedCopyNoticeReady = func(session.Meta) bool { return !reading || !busy }
	if left := steps(3); left != 1 || len(*sends) != 0 {
		t.Fatalf("left=%d sends=%+v, want the notice kept while the sibling is busy", left, *sends)
	}
	busy = false
	if left := steps(2); left != 0 || len(*sends) != 1 {
		t.Fatalf("left=%d sends=%+v, want it told once the turn ended", left, *sends)
	}
}

// A kind's parser stops at a line past its buffer; the notice after it is still found.
func TestNoticeReceiptPastAnOversizedLine(t *testing.T) {
	isolateAgentConfigDirs(t)
	m := session.Meta{Name: "cop", Kind: session.KindCopilot, Dir: t.TempDir()}
	const sid = "01990000-0000-7000-8000-000000000002"
	agents.NewSidStore("copilot-sid").Write(session.UUID(m.Dir, m.Name), sid)
	row := func(typ, text string) string {
		b, _ := json.Marshal(map[string]any{"type": typ, "id": "e", "timestamp": "2026-12-24T10:00:00Z",
			"data": map[string]any{"content": text}})
		return string(b)
	}
	opening, big := sharedCopyNoticeOpening("parent1", "rev"), row("tool.execution_complete", strings.Repeat("x", 9<<20))
	path := copilot.EventsPath(sid)
	writeFile(t, path, row("user.message", "go")+"\n"+big+"\n")
	if got := noticeReceipt(m, opening); got != receiptAbsent {
		t.Fatalf("without the notice = %v, want absent", got)
	}
	writeFile(t, path, row("user.message", "go")+"\n"+big+"\n"+row("user.message", sharedCopyNoticeText("parent1", "rev", m.Dir))+"\n")
	if td, _ := AgentOf(m.Kind).Transcript(m); len(td.Turns) != 1 {
		t.Fatalf("turns = %d: the parser reads past the line now, so this no longer tests the fallback", len(td.Turns))
	}
	if got := noticeReceipt(m, opening); got != receiptFound {
		t.Fatalf("after an oversized line = %v, want found", got)
	}
}

// The kinds read through Transcript: the user turns of a codex rollout, and the input a pi session
// still has queued on disk.
func TestNoticeReceiptGenericKinds(t *testing.T) {
	isolateAgentConfigDirs(t)
	dir := t.TempDir()
	opening := sharedCopyNoticeOpening("parent1", "rev")

	cx := session.Meta{Name: "cx", Kind: session.KindCodex, Dir: dir}
	const id = "01990000-0000-7000-8000-000000000001"
	agents.NewSidStore("codex-sid").Write(session.UUID(cx.Dir, cx.Name), id)
	row := func(role, text string) string {
		b, _ := json.Marshal(map[string]any{"type": "response_item", "timestamp": "2026-12-24T10:00:00Z",
			"payload": map[string]any{"type": "message", "role": role,
				"content": []map[string]any{{"type": "input_text", "text": text}}}})
		return string(b)
	}
	writeCodexRollout(t, id, row("user", "go"))
	if got := noticeReceipt(cx, opening); got != receiptAbsent {
		t.Fatalf("codex without the notice = %v, want absent", got)
	}
	writeCodexRollout(t, id, row("user", "go"), row("user", sharedCopyNoticeText("parent1", "rev", dir)))
	if got := noticeReceipt(cx, opening); got != receiptFound {
		t.Fatalf("codex with the notice = %v, want found", got)
	}

	pi := session.Meta{Name: "pisib", Kind: session.KindPi, Dir: dir}
	if got := noticeReceipt(pi, opening); got != receiptAbsent {
		t.Fatalf("pi with nothing queued = %v, want absent", got)
	}
	q := agents.NewTurnQueue(pi.Name, nil, agents.LedgerAtTake)
	q.PersistAllInputs()
	q.Accept(agents.TurnInput{Prompt: sharedCopyNoticeText("parent1", "rev", dir), Origin: agents.Origin{Kind: agents.OriginNotice}})
	if got := noticeReceipt(pi, opening); got != receiptFound {
		t.Fatalf("pi with the notice queued = %v, want found", got)
	}
}
