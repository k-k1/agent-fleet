package sessionx

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// enterLookPane installs a tmux stub for pane %7 that logs every call, and returns the log and a
// probe telling whether the prompt's text has gone in (literal keys or a paste).
func enterLookPane(t *testing.T) (logged func() string, typed func() bool) {
	t.Helper()
	withTempHome(t)
	bin := t.TempDir()
	logPath := filepath.Join(bin, "tmux.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
case "$1" in
  has-session) exit 0 ;;
  list-panes) printf '1 %%7\n' ;;
  capture-pane) printf '\n' ;;
  load-buffer) /bin/cat > /dev/null ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMUX_TEST_LOG", logPath)
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	prevBlocker, prevCapture, prevLook := enterBlocker, captureBootPane, enterLookTimeout
	t.Cleanup(func() { enterBlocker, captureBootPane, enterLookTimeout = prevBlocker, prevCapture, prevLook })
	logged = func() string {
		b, _ := os.ReadFile(logPath)
		return string(b)
	}
	typed = func() bool {
		l := logged()
		return strings.Contains(l, "send-keys -t %7 -l") || strings.Contains(l, "paste-buffer")
	}
	return logged, typed
}

const enterKey = "send-keys -t %7 Enter"

// A dialog the stored state reports only once the text is in (a background subagent's permission
// prompt) gets no Enter: the send answers prompt_left_in_box, not the dialog's code, since the
// text was typed and may wait behind it.
func TestSendSkipsTheEnterForADialogOpenedWhileTyping(t *testing.T) {
	for _, dialog := range []bool{true, false} {
		name := map[bool]string{true: "enterlook_dialog", false: "enterlook_free"}[dialog]
		t.Run(name, func(t *testing.T) {
			logged, typed := enterLookPane(t)
			session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
			looks := 0
			enterBlocker = func(string) string {
				looks++
				if dialog && typed() {
					return "permission"
				}
				return ""
			}
			rec := postInput(t, name, `{"prompt":"a reply"}`)
			if !typed() {
				t.Fatalf("the text was not typed: %q", logged())
			}
			if looks == 0 {
				t.Fatal("the stored state was not read again before the Enter")
			}
			if !dialog {
				if rec.Code != http.StatusOK || !strings.Contains(logged(), enterKey) {
					t.Fatalf("a free composer: %d %s, tmux %q; want 200 and an Enter", rec.Code, rec.Body.String(), logged())
				}
				return
			}
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "prompt_left_in_box") {
				t.Fatalf("status = %d, body = %s, want 409 prompt_left_in_box", rec.Code, rec.Body.String())
			}
			if strings.Contains(logged(), enterKey) {
				t.Fatalf("an Enter went to the dialog: %q", logged())
			}
		})
	}
}

// A kind whose modal is drawn only on the pane (opencode's permission prompt) is read there too.
func TestSendSkipsTheEnterForAPaneDialogOpenedWhileTyping(t *testing.T) {
	logged, typed := enterLookPane(t)
	const name = "enterlook_oc"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindOpencode})
	idle, err := os.ReadFile("../agents/opencode/testdata/pane-idle.txt")
	if err != nil {
		t.Fatal(err)
	}
	perm, err := os.ReadFile("../agents/opencode/testdata/pane-permission.txt")
	if err != nil {
		t.Fatal(err)
	}
	enterBlocker = func(string) string { return "" }
	captureBootPane = func(context.Context, string) (string, error) {
		if typed() {
			return string(perm), nil
		}
		return string(idle), nil
	}
	rec := postInput(t, name, `{"prompt":"a reply"}`)
	if !typed() {
		t.Fatalf("the text was not typed: %d %s, tmux %q", rec.Code, rec.Body.String(), logged())
	}
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "prompt_left_in_box") {
		t.Fatalf("status = %d, body = %s, want 409 prompt_left_in_box", rec.Code, rec.Body.String())
	}
	if strings.Contains(logged(), enterKey) {
		t.Fatalf("an Enter went to the dialog: %q", logged())
	}
}

// injectSessionPrompt reports such a send as typed (errInjectTyped), never as retryable: a retry
// would put a second copy after the first.
func TestInjectSessionPromptSkipsTheEnterForADialogOpenedWhileTyping(t *testing.T) {
	logged, typed := enterLookPane(t)
	const name = "enterlook_inject"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	enterBlocker = func(string) string {
		if typed() {
			return "permission"
		}
		return ""
	}
	err := injectSessionPrompt(name, "a reply", agents.Origin{})
	if !typed() {
		t.Fatalf("the text was not typed: %v, tmux %q", err, logged())
	}
	if !errors.Is(err, errInjectTyped) || errors.Is(err, errPromptNotTyped) {
		t.Fatalf("inject = %v, want errInjectTyped and not errPromptNotTyped", err)
	}
	if strings.Contains(logged(), enterKey) {
		t.Fatalf("an Enter went to the dialog: %q", logged())
	}
}

// A stored state that does not answer in time is no evidence of a dialog: the Enter goes, as it
// did before the look existed, and the look waits no longer than its bound.
func TestSendPressesTheEnterWhenTheLookDoesNotAnswer(t *testing.T) {
	logged, typed := enterLookPane(t)
	const name = "enterlook_slow"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	enterLookTimeout = 50 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	enterBlocker = func(string) string {
		if typed() {
			// Answers long after the bound, so that a look that waited for it fails here
			// rather than hangs.
			select {
			case <-release:
			case <-time.After(2 * time.Second):
			}
			return "permission"
		}
		return ""
	}
	start := time.Now()
	rec := postInput(t, name, `{"prompt":"a reply"}`)
	if rec.Code != http.StatusOK || !strings.Contains(logged(), enterKey) {
		t.Fatalf("a look that never answered: %d %s, tmux %q; want 200 and an Enter", rec.Code, rec.Body.String(), logged())
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the send took %v; the look's bound is %v", took, enterLookTimeout)
	}
}
