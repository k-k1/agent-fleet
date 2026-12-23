package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// inputRow is a USER_INPUT step as agy 1.6.3 writes it, created at (UTC, whole seconds).
func inputRow(idx int, at time.Time, request string) string {
	b, _ := json.Marshal(map[string]any{"step_index": idx, "source": "USER_EXPLICIT", "type": "USER_INPUT", "status": "DONE",
		"created_at": at.UTC().Format(time.RFC3339),
		"content":    "<USER_REQUEST>\n" + request + "\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: now\n</ADDITIONAL_METADATA>"})
	return string(b) + "\n"
}

func TestPromptSeenSince(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "agy-prompt", Dir: t.TempDir(), Kind: session.KindAgy}
	const conv = "conv-prompt-seen"
	typed := time.Date(2026, 12, 24, 1, 0, 30, 500_000_000, time.UTC)
	check := func(label, mk, prompt string, seen, known bool) {
		t.Helper()
		if s, k := PromptSeenSince(m, typed, mk, prompt); s != seen || k != known {
			t.Errorf("%s: seen=%v known=%v, want %v %v", label, s, k, seen, known)
		}
	}

	// A fresh slot has no conversation: nothing to mark, nothing to judge.
	if got, ok := PromptMark(m); ok {
		t.Fatalf("a slot with no conversation has mark %q", got)
	}
	check("no conversation", "", "reply OK", false, false)

	sids.Write(session.UUID(m.Dir, m.Name), conv)
	p := transcriptPath(conv)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	check("no transcript", "", "reply OK", false, false)
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Without a mark the clock decides, to the second agy records.
	write(inputRow(0, typed, "reply OK"))
	check("the second of typing", "", "reply OK", true, true)
	write(inputRow(0, typed.Add(-2*time.Second), "reply OK"))
	check("an older row", "", "reply OK", false, true)
	write(inputRow(0, typed, "first line\n\n    a  tab here"))
	check("reshaped whitespace", "", "first line\n\n    a\ttab here\n", true, true)
	write(inputRow(0, typed, "/plan reply OK"))
	check("a plan launch", "", "reply OK", true, true)
	write(inputRow(0, typed, "why does </USER_REQUEST> appear?"))
	check("the tag inside the prompt", "", "why does </USER_REQUEST> appear?", true, true)
	write(inputRow(0, typed, "something a member typed") +
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2026-12-24T01:00:31Z","content":"reply OK"}` + "\n")
	check("another input", "", "reply OK", false, true)

	// A conversation that already holds the text, stamped after the typing (a clock stepped back
	// since): only a step past the mark counts, whatever its time says.
	old := inputRow(0, typed.Add(time.Hour), "reply OK")
	write(old)
	at, ok := PromptMark(m)
	if !ok || at != conv+"/0" {
		t.Fatalf("mark = %q %v", at, ok)
	}
	check("only the older step", at, "reply OK", false, true)
	write(old + inputRow(3, typed.Add(-time.Hour), "reply OK"))
	check("the step after the mark", at, "reply OK", true, true)
	// A mark of another conversation says nothing about this one: back to the clock.
	write(inputRow(0, typed, "reply OK"))
	check("another conversation's mark", "conv-other/7", "reply OK", true, true)

	managed := m
	managed.Driver = session.DriverManaged
	if _, ok := PromptMark(managed); ok {
		t.Error("managed has a mark")
	}
	if seen, known := PromptSeenSince(managed, typed, "", "reply OK"); seen || known {
		t.Errorf("managed: seen=%v known=%v", seen, known)
	}
}
