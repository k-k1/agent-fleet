package copilot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func signinFrame(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "signin", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Every frame is a capture of copilot 1.0.128: signed out, a rejected token, a token whose
// account gh cannot name (model list and submit fail), and a healthy reply quoting the messages.
func TestSignInFrames(t *testing.T) {
	cases := []struct {
		frame                      string
		signedOut, stuck, doubtful bool
		draft                      string
	}{
		{frame: "signed-out", signedOut: true},
		{frame: "signed-out-narrow", signedOut: true},
		{frame: "rejected-token", signedOut: true},
		{frame: "list-failed", doubtful: true},
		{frame: "load-failed", stuck: true, doubtful: true, draft: "reply OK"},
		{frame: "load-failed-narrow", stuck: true, doubtful: true, draft: "reply OK"},
		{frame: "healthy-quoting"},
		{frame: "healthy-wide"},
	}
	var a agentImpl
	for _, c := range cases {
		t.Run(c.frame, func(t *testing.T) {
			s := signinFrame(t, c.frame)
			if got := a.SignedOut(s); got != c.signedOut {
				t.Errorf("SignedOut = %v, want %v", got, c.signedOut)
			}
			if got := a.PromptStuck(s); got != c.stuck {
				t.Errorf("PromptStuck = %v, want %v", got, c.stuck)
			}
			if got := a.SubmitDoubtful(s); got != c.doubtful {
				t.Errorf("SubmitDoubtful = %v, want %v", got, c.doubtful)
			}
			if draft, ok := a.ComposerDraft(s); !ok || draft != c.draft {
				t.Errorf("ComposerDraft = %q, %v; want %q", draft, ok, c.draft)
			}
		})
	}
}

// What must not count: the same words where they are not copilot's own report of this moment.
func TestSignInIgnoresLookalikes(t *testing.T) {
	var a agentImpl
	healthy := signinFrame(t, "healthy-quoting")
	draftAndQuote := strings.Replace(healthy, "\n❯", "\n❯ my own draft", 1)
	if a.PromptStuck(draftAndQuote) {
		t.Error("PromptStuck on a draft under a reply that only resembles the failure")
	}
	failed := signinFrame(t, "load-failed")
	empty := strings.Replace(failed, "❯ reply OK", "❯", 1)
	if a.PromptStuck(empty) {
		t.Error("PromptStuck with an empty composer")
	}
	if !a.SubmitDoubtful(empty) {
		t.Error("SubmitDoubtful = false after a failed load: the next submit goes unchecked")
	}
	// Recovered in the pane: a turn came after the failure rows, which are still on screen.
	recovered := strings.Replace(failed, "\n /home/dev/work", "\n ❯ hello\n\n hi\n\n /home/dev/work", 1)
	if recovered == failed {
		t.Fatal("the frame has no directory row to put a turn over")
	}
	if a.PromptStuck(recovered) || a.SubmitDoubtful(recovered) {
		t.Error("a failure that a turn followed still counts")
	}
	listed := signinFrame(t, "list-failed")
	if a.SubmitDoubtful(strings.Replace(listed, "\n /home/dev/work", "\n ❯ hello\n\n hi\n\n /home/dev/work", 1)) {
		t.Error("SubmitDoubtful on a model-list warning that a turn followed")
	}
	// copilot's own notices use "● " and can follow a failure at any time.
	if !a.PromptStuck(strings.Replace(failed, "\n /home/dev/work", "\n ● Environment loaded\n\n /home/dev/work", 1)) {
		t.Error("a notice after the failure hid it")
	}
	// A reply quoting the message right over some other status line: only column 0 is the status.
	above := "  " + signedOutLine + "\nAnother status line\n /home/dev/work\n"
	rule := strings.Repeat("─", 40)
	if a.SignedOut(above + rule + "\n❯\n" + rule + "\n") {
		t.Error("SignedOut on a quoted message over another status line")
	}
	// The sign-in message typed into the composer is not the status line.
	typed := strings.Replace(healthy, "\n❯", "\n❯ "+signedOutLine, 1)
	if a.SignedOut(typed) {
		t.Error("SignedOut on the composer's own text")
	}
	for _, s := range []string{"", "no composer here", signedOutLine} {
		if a.SignedOut(s) || a.PromptStuck(s) || a.SubmitDoubtful(s) {
			t.Errorf("a screen without a composer judged: %q", s)
		}
		if _, ok := a.ComposerDraft(s); ok {
			t.Errorf("ComposerDraft read a composer off %q", s)
		}
	}
}

// copilot's screen suggests /login; the refusal must not, since /login offers to save the token in
// plain text. Both halves of the message have to carry the remedy instead.
func TestSubmitRefusalDoesNotAdviseLogin(t *testing.T) {
	_, msg := agentImpl{}.SubmitRefusal()
	if strings.Contains(msg, "/login") {
		t.Errorf("refusal advises /login: %q", msg)
	}
	for _, want := range []string{
		"GitHub 接続", "Copilot のプラン", "停止して再開",
		"GitHub connection", "Copilot plan", "stop and resume",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal lacks %q: %q", want, msg)
		}
	}
	for _, p := range [][2]string{{"コピー", "停止して再開"}, {"copy", "stop and resume"}} {
		if c := strings.Index(msg, p[0]); c < 0 || c > strings.Index(msg, p[1]) {
			t.Errorf("refusal does not say to %q before %q: %q", p[0], p[1], msg)
		}
	}
}
