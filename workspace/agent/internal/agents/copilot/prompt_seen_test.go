package copilot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// userMessage is an events.jsonl user.message line: data.content is the text as typed,
// transformedContent the same behind injected context.
func userMessage(t *testing.T, at time.Time, content string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": "user.message", "timestamp": at.UTC().Format("2006-01-02T15:04:05.000Z"),
		"data": map[string]any{"content": content, "transformedContent": "<current_datetime>x</current_datetime>\n" + content},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func TestPromptSeenSince(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("COPILOT_HOME", filepath.Join(t.TempDir(), ".copilot"))
	m := session.Meta{Name: "co-prompt", Dir: t.TempDir(), Kind: session.KindCopilot}
	if _, err := (agentImpl{}).BuildLaunch(m, agents.LaunchOpts{}); err != nil {
		t.Fatal(err)
	}
	p := EventsPath(SessionID(m))
	write := func(s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Now().Add(-time.Minute)
	later, earlier := since.Add(time.Second), since.Add(-time.Hour)
	const prompt = "line one\nline two"

	if _, known := PromptSeenSince(m, since, prompt); known {
		t.Fatal("a file that is not there was read")
	}
	for _, c := range []struct {
		name, file string
		seen       bool
	}{
		{"the prompt", userMessage(t, later, prompt), true},
		{"reshaped by the terminal", userMessage(t, later, "line one\r\n  line two "), true},
		{"after other lines", `{"type":"session.start"}` + "\n" + userMessage(t, later, "hello") + userMessage(t, later, prompt), true},
		{"another input", userMessage(t, later, "something else"), false},
		{"a longer input that contains it", userMessage(t, later, prompt+" and more"), false},
		{"from before the keys went in", userMessage(t, earlier, prompt), false},
		{"only in the transformed text", `{"type":"user.message","timestamp":"` + later.UTC().Format("2006-01-02T15:04:05.000Z") + `","data":{"content":"x","transformedContent":"` + "line one line two" + `"}}` + "\n", false},
		{"not a user message", strings.Replace(userMessage(t, later, prompt), "user.message", "assistant.message", 1), false},
		{"nothing", "", false},
	} {
		write(c.file)
		seen, known := PromptSeenSince(m, since, prompt)
		if seen != c.seen || !known {
			t.Errorf("%s: seen=%v known=%v, want seen=%v known=true", c.name, seen, known, c.seen)
		}
	}
	write(userMessage(t, later, prompt))
	if seen, known := PromptSeenSince(m, since, " \n"); seen || known {
		t.Errorf("an empty prompt: seen=%v known=%v, want neither", seen, known)
	}
	m.Driver = session.DriverManaged
	if seen, known := PromptSeenSince(m, since, prompt); seen || known {
		t.Errorf("a Managed session: seen=%v known=%v, want neither", seen, known)
	}
}

// The stamp has millisecond precision and the clock before the keys has more: a message written
// in the same millisecond is not from before them.
func TestPromptSeenSinceToleratesTheStampsPrecision(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("COPILOT_HOME", filepath.Join(t.TempDir(), ".copilot"))
	m := session.Meta{Name: "co-prompt-ms", Dir: t.TempDir(), Kind: session.KindCopilot}
	if _, err := (agentImpl{}).BuildLaunch(m, agents.LaunchOpts{}); err != nil {
		t.Fatal(err)
	}
	p := EventsPath(SessionID(m))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Truncate(time.Millisecond)
	if err := os.WriteFile(p, []byte(userMessage(t, at, "reply OK")), 0o600); err != nil {
		t.Fatal(err)
	}
	if seen, known := PromptSeenSince(m, at.Add(700*time.Microsecond), "reply OK"); !seen || !known {
		t.Errorf("seen=%v known=%v, want a message stamped in the same millisecond as the keys", seen, known)
	}
	// Only the stamp's own precision is forgiven, not a whole millisecond more.
	if err := os.WriteFile(p, []byte(userMessage(t, at.Add(-time.Millisecond), "reply OK")), 0o600); err != nil {
		t.Fatal(err)
	}
	if seen, known := PromptSeenSince(m, at.Add(700*time.Microsecond), "reply OK"); seen || !known {
		t.Errorf("seen=%v known=%v, want a message from the millisecond before the keys not to count", seen, known)
	}
}

// A file longer than the read window is read from its tail: a prompt not found there is not a known
// negative.
func TestPromptSeenSinceOfAnOversizedFileIsNoKnownNegative(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("COPILOT_HOME", filepath.Join(t.TempDir(), ".copilot"))
	m := session.Meta{Name: "co-prompt-big", Dir: t.TempDir(), Kind: session.KindCopilot}
	if _, err := (agentImpl{}).BuildLaunch(m, agents.LaunchOpts{}); err != nil {
		t.Fatal(err)
	}
	p := EventsPath(SessionID(m))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(promptSeenWindow + 1<<20); err != nil { // a sparse file of zero bytes, one long line
		t.Fatal(err)
	}
	f.Close()
	if seen, known := PromptSeenSince(m, time.Now().Add(-time.Minute), "reply OK"); seen || known {
		t.Errorf("seen=%v known=%v, want neither for a file read only from its tail", seen, known)
	}
}
