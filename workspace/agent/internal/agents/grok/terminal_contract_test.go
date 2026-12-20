//go:build contract

package grok

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// TestTerminalContract drives the pinned binary, real hooks, and mirror reader
// against a loopback model. It needs AGENT_GROK_BIN and a built Agent in AF_AGENT_INSTALLED_BIN.
func TestTerminalContract(t *testing.T) {
	if os.Getenv("AGENT_GROK_BIN") == "" || os.Getenv("AF_AGENT_INSTALLED_BIN") == "" {
		t.Skip("set AGENT_GROK_BIN and AF_AGENT_INSTALLED_BIN to run the Grok Terminal contract")
	}
	testguard.IsolateTmux(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"} {
		t.Setenv(key, filepath.Join(home, key))
	}
	t.Setenv("CURSOR_CONFIG_DIR", filepath.Join(home, "cursor-config"))
	t.Setenv("XAI_API_KEY", "")
	t.Setenv("CURSOR_API_KEY", "")
	t.Setenv("TERM", "xterm-256color")
	release := make(chan struct{})
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions" {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		serveFixtureModel(w, r)
	}))
	t.Cleanup(model.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf(`
[models]
default = "grok-fixture"
[model.grok-fixture]
model = "grok-fixture"
base_url = %q
api_backend = "chat_completions"
max_retries = 0
`, model.URL+"/v1")
	if err := os.WriteFile(filepath.Join(Home(), "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	a := New()
	m := session.Meta{Kind: Kind, Name: "s-grok-contract", Dir: t.TempDir(), Model: "grok-fixture"}
	if err := session.WriteMetaChecked(m); err != nil {
		t.Fatal(err)
	}
	tn := session.TmuxName(m.Name)
	start := func() {
		t.Helper()
		plan := launchForTest(t, a, m)
		args := []string{"new-session", "-d", "-s", tn, "-c", plan.Cwd, "-x", "120", "-y", "30", "-e", "AF_SESSION_NAME=" + m.Name}
		for _, entry := range plan.Env {
			args = append(args, "-e", entry)
		}
		args = append(args, plan.Program)
		runTmux(t, args...)
		awaitTerminal(t, tn, "composer", func() bool {
			return agentImpl{}.PaneMode(tmuxx.CapturePane(tn)) != ""
		})
	}
	start()
	slot := session.UUID(m.Dir, m.Name)
	runTmux(t, "send-keys", "-t", tn, "-l", "Reply with the fixture response")
	runTmux(t, "send-keys", "-t", tn, "Enter")
	awaitTerminal(t, tn, "working state from UserPromptSubmit hook", func() bool {
		return validID(sids.Read(slot)) && status.LiveState(slot) == "working"
	})
	close(release)
	awaitTerminal(t, tn, "turn end from Stop hook", func() bool {
		rec, _ := status.Read(slot)
		return validID(sids.Read(slot)) && rec.TurnEnd && rec.TurnEndReason == ""
	})
	awaitTerminal(t, tn, "assistant text in the mirror", func() bool {
		data, _ := a.Transcript(m)
		return len(data.Turns) == 2 && data.Turns[1].Text == "FIXTURE-PONG"
	})
	oldSID := sids.Read(slot)
	if !a.(agents.GracefulStopper).GracefulStop(m) {
		t.Fatalf("graceful stop did not close the pane\n%s", tmuxx.CapturePane(tn))
	}
	start()
	runTmux(t, "send-keys", "-t", tn, "-l", "Reply after resume")
	runTmux(t, "send-keys", "-t", tn, "Enter")
	awaitTerminal(t, tn, "second answer in the resumed conversation", func() bool {
		data, _ := a.Transcript(m)
		return sids.Read(slot) == oldSID && len(data.Turns) == 4 && data.Turns[3].Text == "FIXTURE-PONG"
	})
}

func serveFixtureModel(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"object":"list","data":[{"id":"grok-fixture","object":"model"}]}`)
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, chunk := range []string{
		`{"id":"fixture","object":"chat.completion.chunk","model":"grok-fixture","choices":[{"index":0,"delta":{"role":"assistant","content":"FIXTURE-PONG"},"finish_reason":null}]}`,
		`{"id":"fixture","object":"chat.completion.chunk","model":"grok-fixture","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":3,"total_tokens":15}}`,
		"[DONE]",
	} {
		fmt.Fprintf(w, "data: %s\n\n", chunk)
	}
}

func runTmux(t *testing.T, args ...string) {
	t.Helper()
	if out, err := tmuxx.Cmd(args...).CombinedOutput(); err != nil {
		t.Fatalf("tmux %s: %v: %s", args[0], err, out)
	}
}

func awaitTerminal(t *testing.T, tn, what string, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		if ready() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s\n%s", what, tmuxx.CapturePane(tn))
}
