package sessionx

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// sendToOpencodePane starts a pane running script in a session of kind opencode, sends prompt
// to it through /input once the first frame is up, and returns how long the send took and the
// line the pane read.
func sendToOpencodePane(t *testing.T, name, script string) (time.Duration, string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("needs tmux")
	}
	testguard.IsolateTmux(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	got := filepath.Join(t.TempDir(), "got")
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindOpencode, Driver: session.DriverTUI})
	frames, err := filepath.Abs("../agents/opencode/testdata/boot")
	if err != nil {
		t.Fatal(err)
	}
	tn := session.TmuxName(name)
	out, err := tmuxx.CombinedOutput("new-session", "-d", "-s", tn, "-x", "200", "-y", "50",
		"-e", "FRAMES="+frames, "-e", "GOT="+got, "bash --norc -c "+session.ShellQuote(script+"; sleep 60"))
	if err != nil {
		t.Fatalf("tmux new-session: %v %s", err, out)
	}
	t.Cleanup(func() { _ = tmuxx.Run("kill-session", "-t", session.ExactTarget(tn)) })
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(tmuxx.CapturePane(tn), "╹▀"); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the pane never drew a frame:\n%s", tmuxx.CapturePane(tn))
		}
	}
	req := httptest.NewRequest("POST", "/sessions/"+name+"/input", strings.NewReader(`{"prompt":"reply OK"}`))
	req.SetPathValue("name", name)
	w := httptest.NewRecorder()
	start := time.Now()
	HandleSessionInput(w, req)
	took := time.Since(start)
	if w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s", w.Code, w.Body.String())
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		b, _ := os.ReadFile(got)
		if strings.HasSuffix(string(b), "\n") || time.Now().After(deadline) {
			return took, strings.TrimSpace(string(b))
		}
	}
}

// A send right after create reaches a TUI that is still starting and throws the input away
// (#6368): it must wait until the composer can take it.
func TestOpencodeSendWaitsOutTheBoot(t *testing.T) {
	_, got := sendToOpencodePane(t, "ocboot6368",
		`cat "$FRAMES/no-provider.txt"; timeout --foreground 3 cat >/dev/null; `+
			`clear; cat "$FRAMES/ready.txt"; read -r line; echo "$line" >"$GOT"`)
	if !strings.Contains(got, "reply OK") {
		t.Errorf("the pane read %q after its boot, want the prompt", got)
	}
}

// A running TUI PaneMode cannot read (here a dialog) is not booting: no wait.
func TestOpencodeSendDoesNotWaitOnAnUnreadableComposer(t *testing.T) {
	took, got := sendToOpencodePane(t, "ocdlg6368", `cat "$FRAMES/dialog-model.txt"; read -r line; echo "$line" >"$GOT"`)
	if !strings.Contains(got, "reply OK") || took > 8*time.Second {
		t.Errorf("read %q after %s, want the prompt without the 15s boot wait", got, took)
	}
}
