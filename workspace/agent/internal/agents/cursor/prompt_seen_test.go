package cursor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// promptRow is a user row as cursor 2026.12.15 writes it.
func promptRow(text string) string {
	b, _ := json.Marshal(map[string]any{"role": "user", "message": map[string]any{"content": []map[string]any{
		{"type": "text", "text": "<timestamp>Thursday, Dec 24, 2026, 1:54 AM (UTC+9)</timestamp>\n<user_query>\n" + text + "\n</user_query>"},
	}}})
	return string(b) + "\n"
}

const (
	answerRow = `{"role":"assistant","message":{"content":[{"type":"text","text":"reply OK"}]}}` + "\n"
	endedRow  = `{"type":"turn_ended","status":"success"}` + "\n"
	// A turn the server never took writes this and no user row.
	refusedRow = `{"type":"turn_ended","status":"error","error":"[internal] server error"}` + "\n"
)

func TestPromptSeenSince(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "cu-prompt", Dir: t.TempDir(), Kind: session.KindCursor}
	const chat = "11111111-1111-4111-8111-111111111114"
	sids.Write(session.UUID(m.Dir, m.Name), chat)
	p := transcriptPath(m.Dir, chat)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mark := func() string {
		t.Helper()
		got, ok := PromptMark(m)
		if !ok {
			t.Fatal("no mark")
		}
		return got
	}
	check := func(label, mk, prompt string, seen, known bool) {
		t.Helper()
		if s, k := PromptSeenSince(m, time.Now(), mk, prompt); s != seen || k != known {
			t.Errorf("%s: seen=%v known=%v, want %v %v", label, s, k, seen, known)
		}
	}

	// A fresh launch: no file yet.
	fresh := mark()
	check("no file", fresh, "reply OK", false, true)
	write(promptRow("reply OK"))
	check("the launch prompt", fresh, "reply OK", true, true)
	// A pasted tab comes back as spaces.
	write(promptRow("first line\n\n    a  tab here"))
	check("reshaped whitespace", fresh, "first line\n\n    a\ttab here\n", true, true)
	write(promptRow("why does </user_query> appear?"))
	check("the tags inside the prompt", fresh, "why does </user_query> appear?", true, true)
	write(promptRow("something a member typed") + answerRow + endedRow)
	check("another input", fresh, "reply OK", false, true)
	write(refusedRow)
	check("a refused turn", fresh, "reply OK", false, true)

	// A row whose content does not decode whole matches nothing, and keeps its place.
	partly := `{"role":"user","message":{"content":[{"type":"text","text":"reply OK"},{"type":"text","text":42}]}}` + "\n"
	write(partly)
	check("a content decoded in part", fresh, "reply OK", false, true)
	write(partly + promptRow("next"))
	check("the row after it", chat+"/1", "next", true, true)

	// A chat that already holds the same text. The next turn drops the turn_ended line, so its
	// user row starts before where the file ended at the mark.
	before := promptRow("reply OK") + answerRow
	write(before + endedRow)
	at := mark()
	check("only the older row", at, "reply OK", false, true)
	write(before + promptRow("reply OK"))
	check("the new row after the rewrite", at, "reply OK", true, true)

	// Without a mark for this chat the older row would pass for the prompt.
	check("no mark", "", "reply OK", false, false)
	check("another chat's mark", "11111111-1111-4111-8111-111111111199/0", "reply OK", false, false)
	check("a negative count", chat+"/-1", "reply OK", false, false)
	check("an empty prompt", fresh, " ", false, false)

	// A transcript that cannot be read gives no mark and judges nothing.
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, ok := PromptMark(m); ok {
		t.Errorf("an unreadable transcript has mark %q", got)
	}
	check("unreadable", fresh, "reply OK", false, false)
	// Nor does one whose open fails for another reason than that it is not there yet.
	chatDir := filepath.Dir(p)
	if err := os.RemoveAll(chatDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(chatDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := PromptMark(m); ok {
		t.Errorf("an unopenable transcript has mark %q", got)
	}
	check("unopenable", fresh, "reply OK", false, false)

	noChat := session.Meta{Name: "cu-nochat", Dir: t.TempDir(), Kind: session.KindCursor}
	if got, ok := PromptMark(noChat); ok {
		t.Errorf("a slot with no chat id has mark %q", got)
	}
	if seen, known := PromptSeenSince(noChat, time.Now(), "/0", "reply OK"); seen || known {
		t.Errorf("no chat id: seen=%v known=%v", seen, known)
	}

	managed := m
	managed.Driver = session.DriverManaged
	if _, ok := PromptMark(managed); ok {
		t.Error("managed has a mark")
	}
	if seen, known := PromptSeenSince(managed, time.Now(), fresh, "reply OK"); seen || known {
		t.Errorf("managed: seen=%v known=%v", seen, known)
	}
}
