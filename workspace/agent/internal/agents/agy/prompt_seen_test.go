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

	if got, ok := PromptMark(m); ok {
		t.Fatalf("a missing transcript has mark %q", got)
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
	write(inputRow(0, typed, "/planreply OK"))
	check("text that only starts like the plan prefix", "", "reply OK", false, true)
	check("an empty prompt", "", " ", false, false)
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

// The slot of a fresh create has adopted nothing until somebody looks: both reads adopt the
// conversation themselves, without waiting for a list poll to have run.
func TestPromptReadsAdoptTheConversation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	typed := time.Now()
	for name, read := range map[string]func(m session.Meta, conv string){
		"mark": func(m session.Meta, conv string) {
			if got, ok := PromptMark(m); !ok || got != conv+"/0" {
				t.Errorf("mark = %q %v", got, ok)
			}
		},
		"seen": func(m session.Meta, conv string) {
			if seen, known := PromptSeenSince(m, typed, "", "reply OK"); !seen || !known {
				t.Errorf("seen=%v known=%v", seen, known)
			}
		},
	} {
		m := session.Meta{Name: "agy-adopt-" + name, Dir: t.TempDir(), Kind: session.KindAgy}
		conv := "conv-adopt-" + name
		p := transcriptPath(conv)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(inputRow(0, typed, "reply OK")), 0o600); err != nil {
			t.Fatal(err)
		}
		writeLastConversations(t, map[string]string{m.Dir: conv})
		read(m, conv)
	}
}

// A transcript longer than the read window is read from its tail: the newest step still marks it
// and a new prompt is found, but a prompt not found is not a known negative.
func TestPromptSeenSinceOfAnOversizedTranscript(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "agy-prompt-big", Dir: t.TempDir(), Kind: session.KindAgy}
	const conv = "conv-prompt-big"
	sids.Write(session.UUID(m.Dir, m.Name), conv)
	p := transcriptPath(conv)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(promptSeenWindow + 1<<20); err != nil { // a sparse file of zero bytes, one long line
		t.Fatal(err)
	}
	add := func(rows string) {
		t.Helper()
		fi, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt([]byte(rows), fi.Size()); err != nil {
			t.Fatal(err)
		}
	}
	// No step in the window yet: nothing to mark from.
	if got, ok := PromptMark(m); ok {
		t.Errorf("a window without a step has mark %q", got)
	}
	typed := time.Now()
	add("\n" + inputRow(7, typed, "reply OK"))
	at, ok := PromptMark(m)
	if !ok || at != conv+"/7" {
		t.Fatalf("mark = %q %v", at, ok)
	}
	if seen, known := PromptSeenSince(m, typed, at, "reply OK"); seen || known {
		t.Errorf("seen=%v known=%v, want nothing known past a cut read", seen, known)
	}
	add(inputRow(9, typed, "reply OK"))
	if seen, known := PromptSeenSince(m, typed, at, "reply OK"); !seen || !known {
		t.Errorf("seen=%v known=%v, want the new step", seen, known)
	}
}
