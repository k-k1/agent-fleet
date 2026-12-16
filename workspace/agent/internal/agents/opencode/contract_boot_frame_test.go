//go:build contract

// The words the composer of a REAL opencode 2 TUI writes while it has no provider, which PaneMode
// and PaneBooting key on (#6368), and that both still read a composer with one. No model is called.
//
//	PATH=<dir with opencode 2>:$PATH go test -tags contract -run V2BootFrame ./internal/agents/opencode/
package opencode

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

func TestContractV2BootFrame(t *testing.T) {
	requireOpencode(t)
	if installedMajor() < 2 {
		skipUnlessV2Required(t, "needs opencode 2")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		skipUnlessV2Required(t, "needs tmux")
	}
	testguard.IsolateTmux(t)

	// frame launches a --standalone TUI whose only enabled provider is cfg's and returns the
	// pane once it shows want.
	frame := func(name string, cfg map[string]any, want string) string {
		t.Helper()
		home := t.TempDir()
		b, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		cmd := []string{"new-session", "-d", "-s", name, "-x", "140", "-y", "40", "-c", t.TempDir()}
		for _, kv := range append(envWithHome(home), "TERM=xterm-256color", "OPENCODE_CONFIG_CONTENT="+string(b),
			"AWS_BEARER_TOKEN_BEDROCK=contract-placeholder", "AWS_REGION=eu-west-1") {
			cmd = append(cmd, "-e", kv)
		}
		cmd = append(cmd, "opencode --standalone --auto")
		if out, err := tmuxx.Cmd(cmd...).CombinedOutput(); err != nil {
			t.Fatalf("tmux new-session: %v %s", err, out)
		}
		t.Cleanup(func() { _ = tmuxx.Cmd("kill-session", "-t", session.ExactTarget(name)).Run() })
		for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(300 * time.Millisecond) {
			s := tmuxx.CapturePane(name)
			if strings.Contains(s, want) {
				return s
			}
			if time.Now().After(deadline) {
				t.Fatalf("the TUI never showed %q (PATH %s):\n%s", want, os.Getenv("PATH"), s)
			}
		}
	}

	none := frame("ocnoprov", map[string]any{"enabled_providers": []string{"af-contract-none"}}, noProviderLabel)
	if PaneMode(none) != "" || !PaneBooting(none) {
		t.Errorf("no provider: PaneMode = %q, PaneBooting = %v\n%s", PaneMode(none), PaneBooting(none), none)
	}
	ready := frame("ocready", map[string]any{"enabled_providers": []string{bedrockProvider},
		"model": bedrockProvider + "/anthropic.claude-haiku-4-5-20251001-v1:0"}, "Amazon Bedrock")
	if PaneMode(ready) != "Build" || PaneBooting(ready) {
		t.Errorf("with a provider: PaneMode = %q, PaneBooting = %v\n%s", PaneMode(ready), PaneBooting(ready), ready)
	}
}
