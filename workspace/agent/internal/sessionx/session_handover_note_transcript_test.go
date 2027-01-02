package sessionx

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

func jsonl(t *testing.T, records ...map[string]any) []byte {
	t.Helper()
	var b strings.Builder
	for _, r := range records {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// askForNote sends the request through the reset route, with only the send to the CLI replaced.
func askForNote(t *testing.T, e *resetEnv) (request, id string) {
	t.Helper()
	old := sendNoteRequest
	t.Cleanup(func() { sendNoteRequest = old })
	sendNoteRequest = func(_ session.Meta, _, prompt string) error { request = prompt; return nil }
	res := resetForMember(e.m, conversationResetReq{Session: e.m.Name, Write: true, Conversation: conversationOf(e.m)})
	if res.HandoverNote == nil || res.HandoverNote.State != noteWriting {
		t.Fatalf("request: %+v", res)
	}
	return request, regexp.MustCompile(`id="([0-9a-f]+)"`).FindStringSubmatch(request)[1]
}

// The note of a Claude Code coordinator is read from the log claude writes: one record per content
// block, with a compaction and a CLI warning among them.
func TestAClaudeNoteIsReadFromItsTranscript(t *testing.T) {
	e := newResetEnv(t)
	// A live Terminal session: a tmux that has it. (fakeTmuxAlwaysAlive would move HOME too.)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	sid := conversationOf(e.m)
	request, id := askForNote(t, e)
	user := func(uuid, text string) map[string]any {
		return map[string]any{"type": "user", "uuid": uuid, "timestamp": "2027-01-02T00:00:00Z",
			"message": map[string]any{"role": "user", "content": text}}
	}
	block := func(uuid string, b map[string]any) map[string]any {
		return map[string]any{"type": "assistant", "uuid": uuid, "requestId": "req_note", "timestamp": "2027-01-02T00:00:01Z",
			"message": map[string]any{"role": "assistant", "content": []any{b}}}
	}
	text := func(uuid, s string) map[string]any { return block(uuid, map[string]any{"type": "text", "text": s}) }
	compact := user("u-compact", "This session is being continued: <handover-note id=\""+id+"\">summary</handover-note>")
	compact["isCompactSummary"] = true
	log := jsonl(t,
		user("u0", "hello"),
		user("u1", request),
		map[string]any{"type": "system", "subtype": "compact_boundary", "content": "Conversation compacted", "timestamp": "2027-01-02T00:00:00Z"},
		compact,
		block("a0", map[string]any{"type": "thinking", "thinking": "what was decided"}),
		text("a1", "<handover-note id=\""+id+"\">\nwaiting for #1"),
		text("a2", "and for child s2\n</handover-note>"),
		map[string]any{"type": "system", "subtype": "informational", "level": "warning", "content": "something", "timestamp": "2027-01-02T00:00:02Z"},
	)
	if err := os.WriteFile(filepath.Join(e.cfg, "projects", "-tmp-repo", sid+".jsonl"), log, 0o600); err != nil {
		t.Fatal(err)
	}
	status.Persist(session.UUID(e.m.Dir, e.m.Name), "idle")
	got := noteStatus(e.m, sid)
	if got.State != noteReady || got.Text != "waiting for #1\nand for child s2" || got.Stale {
		t.Fatalf("%+v", got)
	}
}

// After /clear the log left behind is not where a note is looked for.
func TestAClaudeNoteIsNotReadFromTheConversationLeft(t *testing.T) {
	e := newResetEnv(t)
	from := conversationOf(e.m)
	turns := func() int { got, _ := currentTurns(e.m); return len(got) }
	if turns() != 1 {
		t.Fatalf("before: %d turns", turns())
	}
	if res := resetForMember(e.m, conversationResetReq{Session: e.m.Name, Conversation: from}); res.Outcome != resetDone {
		t.Fatalf("%+v", res)
	}
	if n := turns(); n != 0 {
		t.Errorf("after the reset: %d turns", n)
	}
}

// A Codex coordinator's note is read from its rollout.
func TestACodexNoteIsReadFromItsRollout(t *testing.T) {
	e := newResetEnv(t)
	t.Setenv("HOME", t.TempDir())
	const thread = "01a0ee31-0000-7000-8000-000000000077"
	m := session.Meta{Name: "cxnote", Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged}
	session.WriteMeta(m)
	codex.RememberSid(session.UUID(m.Dir, m.Name), thread)
	e.m = m
	id := "0123456789abcdef"
	if err := updateNotes(m.Name, func(n *handoverNotes) { n.Draft = &noteDraft{Conversation: thread, ID: id} }); err != nil {
		t.Fatal(err)
	}
	message := func(role, kind, text string) map[string]any {
		return map[string]any{"timestamp": "2027-01-02T00:00:00Z", "type": "response_item", "payload": map[string]any{
			"type": "message", "role": role, "content": []any{map[string]any{"type": kind, "text": text}}}}
	}
	// No runtime holds the thread here, so the turn is over only once another input follows.
	writeCodexRollout(t, thread, string(jsonl(t,
		message("user", "input_text", noteRequest(id)),
		message("assistant", "output_text", "<handover-note id=\""+id+"\">waiting for #2</handover-note>"),
		message("user", "input_text", "one more thing"),
	)))
	if got := noteStatus(m, thread); got.State != noteReady || got.Text != "waiting for #2" || !got.Stale {
		t.Fatalf("%+v", got)
	}
}
