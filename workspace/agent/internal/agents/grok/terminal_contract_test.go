//go:build contract

package grok

import (
	"encoding/json"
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
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// TestTerminalContract drives the pinned binary, real hooks, and mirror reader
// against a loopback model. It needs AGENT_GROK_BIN and a built Agent in AF_AGENT_INSTALLED_BIN.
func TestTerminalContract(t *testing.T) {
	if os.Getenv("AGENT_GROK_BIN") == "" || os.Getenv("AF_AGENT_INSTALLED_BIN") == "" {
		t.Skip("set AGENT_GROK_BIN and AF_AGENT_INSTALLED_BIN to run the Grok Terminal contract")
	}
	testguard.IsolateTmux(t)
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
	setupFixtureHome(t, model.URL)
	t.Setenv("AF_USAGE_RECORD", "1")
	a := New()
	m := session.Meta{Kind: Kind, Name: "s-grok-contract", Dir: t.TempDir(), Model: "grok-fixture"}
	if err := session.WriteMetaChecked(m); err != nil {
		t.Fatal(err)
	}
	tn := session.TmuxName(m.Name)
	t.Cleanup(func() { _ = tmuxx.Cmd("kill-session", "-t", tn).Run() })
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
		return validID(sids.Read(slot)) && TerminalLiveState(m) == "working"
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
	awaitTerminal(t, tn, "first turn usage", func() bool {
		rows := usagex.ReadRows()
		return len(rows) == 1 && rows[0].Key == "grok-terminal:"+oldSID+":1" &&
			rows[0].Ref == m.Name && rows[0].In == 12 && rows[0].Out == 3
	})
	if !a.(agents.GracefulStopper).GracefulStop(m) {
		t.Fatalf("graceful stop did not close the pane\n%s", tmuxx.CapturePane(tn))
	}
	start()
	previous, _ := status.Read(slot)
	runTmux(t, "send-keys", "-t", tn, "-l", "Reply after resume")
	runTmux(t, "send-keys", "-t", tn, "Enter")
	awaitTerminal(t, tn, "second answer in the resumed conversation", func() bool {
		data, _ := a.Transcript(m)
		rec, _ := status.Read(slot)
		return rec.TurnEnd && rec.TurnEndAt != previous.TurnEndAt &&
			sids.Read(slot) == oldSID && len(data.Turns) == 4 && data.Turns[3].Text == "FIXTURE-PONG"
	})
	awaitTerminal(t, tn, "second turn usage", func() bool {
		rows := usagex.ReadRows()
		return len(rows) == 2 && rows[1].Key == "grok-terminal:"+oldSID+":2" &&
			rows[1].Ref == m.Name && rows[1].In == 12 && rows[1].Out == 3
	})
	status.Persist(slot, "working")
	if !a.(agents.GracefulStopper).GracefulStop(m) {
		t.Fatalf("graceful stop refused a settled launch with stale hook status\n%s", tmuxx.CapturePane(tn))
	}
}

func TestManagedContract(t *testing.T) {
	if os.Getenv("AGENT_GROK_BIN") == "" {
		t.Skip("set AGENT_GROK_BIN to run the Grok Managed contract")
	}
	model := httptest.NewServer(http.HandlerFunc(serveFixtureModel))
	t.Cleanup(model.Close)
	setupFixtureHome(t, model.URL)

	if models, ok := probeModelCatalog(); !ok || len(models) != 1 || models[0].ID != "grok-fixture" {
		t.Fatalf("pinned CLI model catalogue = %+v, ok = %v", models, ok)
	}
	t.Setenv("AF_USAGE_RECORD", "1")
	t.Setenv(routeEnv, "must-not-reach-managed")
	m := session.Meta{Kind: Kind, Driver: session.DriverManaged, Name: "s-grok-acp", Dir: t.TempDir(), Model: "grok-fixture"}
	d := NewDriver()
	slot := session.UUID(m.Dir, m.Name)
	t.Cleanup(func() { detachForTest(t, m.Name) })
	start := func() agents.ThreadHandle {
		t.Helper()
		h, err := d.Resume(m)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := start()
	original := sids.Read(slot)
	if !validID(original) {
		t.Fatalf("Grok ACP did not supply an ID: %q", original)
	}
	if err := h.Send(agents.TurnInput{Prompt: "Send the fixture response", ClientMessageID: "grok-contract"}); err != nil {
		t.Fatal(err)
	}
	waitManaged(t, m, 2)
	detachForTest(t, m.Name)
	start()
	waitManaged(t, m, 2)
	if got := sids.Read(slot); got != original {
		t.Fatalf("a resumed conversation got a different ID: %s", got)
	}
	files, err := filepath.Glob(filepath.Join(usagex.RawDir(), "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one usage ledger file, found %v: %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var row usagex.Record
	if err := json.Unmarshal(data, &row); err != nil || row.ModelRaw != "grok-fixture" ||
		row.In != 12 || row.Out != 3 || row.Ref != m.Name {
		t.Fatalf("expected one fixture turn's usage, got %s: %v", data, err)
	}
}

func TestDeviceApprovalContract(t *testing.T) {
	if os.Getenv("AGENT_GROK_BIN") == "" || os.Getenv("AF_GROK_DEVICE_PROBE") != "1" {
		t.Skip("set AGENT_GROK_BIN and AF_GROK_DEVICE_PROBE=1 to check the real device approval URL")
	}
	t.Setenv("HOME", t.TempDir())
	st, ok := probeSignIn(t.TempDir())
	if !ok || st.Authenticated {
		t.Fatal("Grok did not report an unauthenticated staging home")
	}
	flow, _, err := startDeviceFlow()
	if err != nil {
		t.Fatal(err)
	}
	flow.Close()
}

func TestHostedManagedContract(t *testing.T) {
	auth := os.Getenv("AF_GROK_CONTRACT_AUTH_FILE")
	if auth == "" || os.Getenv("AGENT_GROK_BIN") == "" {
		t.Skip("set AGENT_GROK_BIN and AF_GROK_CONTRACT_AUTH_FILE to run a hosted Grok turn")
	}
	isolateGrokHome(t)
	t.Setenv("AF_USAGE_RECORD", "0")
	if err := agents.InstallFile(auth, filepath.Join(Home(), "auth.json"), 0o600); err != nil {
		t.Fatal("could not stage the dedicated Grok credential")
	}
	if st, err := readSignInStatus(""); err != nil || !st.Authenticated {
		if err != nil {
			t.Log(err)
		}
		data, _ := os.ReadFile(filepath.Join(Home(), "auth.json"))
		var envelope map[string]json.RawMessage
		object := json.Unmarshal(data, &envelope) == nil && envelope != nil
		_, cursorSession := envelope["cursor::session"]
		t.Fatalf("dedicated Grok credential was refused (status readable=%t, JSON object=%t, Cursor session=%t, access token detected=%t, refresh token detected=%t)",
			err == nil, object, cursorSession, st.HasAccessToken, st.HasRefreshToken)
	}
	m := session.Meta{Kind: Kind, Driver: session.DriverManaged, Name: "s-grok-hosted", Dir: t.TempDir()}
	t.Cleanup(func() { detachForTest(t, m.Name) })
	h, err := NewDriver().Resume(m)
	if err != nil {
		t.Fatal("could not start a hosted Grok ACP conversation")
	}
	if err := h.Send(agents.TurnInput{Prompt: "What is 2 + 2? Please answer briefly.", ClientMessageID: "hosted-contract"}); err != nil {
		t.Fatal("the hosted Grok turn could not be submitted")
	}
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); {
		data, _ := New().Transcript(m)
		if rec, _ := status.Read(session.UUID(m.Dir, m.Name)); rec.TurnEnd {
			if rec.TurnEndReason != "" || len(data.Turns) < 2 {
				t.Fatal("the hosted Grok turn ended without an answer")
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("the hosted Grok turn did not end")
}

func detachForTest(t *testing.T, name string) {
	t.Helper()
	if h, ok := lifecycle.Take(name); ok {
		select {
		case <-h.Detach():
		case <-time.After(10 * time.Second):
			t.Error("Grok ACP child did not exit")
		}
	}
}

func waitManaged(t *testing.T, m session.Meta, count int) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
		data, _ := New().Transcript(m)
		rec, _ := status.Read(session.UUID(m.Dir, m.Name))
		if rec.TurnEnd && len(data.Turns) == count && data.Turns[count-1].Text == "FIXTURE-PONG" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("Grok ACP did not render the fixture response")
}

func setupFixtureHome(t *testing.T, modelURL string) {
	t.Helper()
	isolateGrokHome(t)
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
`, modelURL+"/v1")
	if err := os.WriteFile(filepath.Join(Home(), "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}

func isolateGrokHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"} {
		t.Setenv(key, filepath.Join(home, key))
	}
	t.Setenv("CURSOR_CONFIG_DIR", filepath.Join(home, "cursor-config"))
	t.Setenv("XAI_API_KEY", "")
	t.Setenv("CURSOR_API_KEY", "")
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
