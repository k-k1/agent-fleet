//go:build contract

package pi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"golang.org/x/sys/unix"
)

func TestPiRPCContract(t *testing.T) {
	bin := os.Getenv("AGENT_PI_BIN")
	if bin == "" {
		t.Skip("set AGENT_PI_BIN to run the installed pi RPC contract")
	}
	if !filepath.IsAbs(bin) {
		t.Fatal("AGENT_PI_BIN must name the installed binary by absolute path")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()

	systems := make(chan string, 32)
	userMessages := make(chan string, 1)
	var runTool, capturedTool atomic.Bool
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var payload struct {
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		captureSystem := !runTool.Load() || !capturedTool.Swap(true)
		for _, message := range payload.Messages {
			if message.Role == "user" && !runTool.Load() {
				select {
				case userMessages <- string(message.Content):
				default:
					t.Error("too many user messages")
				}
			}
			if message.Role == "system" && captureSystem {
				var system string
				if err := json.Unmarshal(message.Content, &system); err != nil {
					t.Error(err)
					continue
				}
				select {
				case systems <- system:
				default:
					t.Error("too many system messages")
				}
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if runTool.Load() {
			arguments, _ := json.Marshal(map[string]string{
				"command": "printf '%s\\n' \"$$\" > tool.pid; exec /bin/sleep 60",
			})
			fmt.Fprintf(w, "data: {\"id\":\"tool-fixture\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"fixture_tool\",\"type\":\"function\",\"function\":{\"name\":\"bash\",\"arguments\":%q}}]},\"finish_reason\":null}]}\n\n", arguments)
			fmt.Fprint(w, "data: {\"id\":\"tool-fixture\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"fixture reply\"},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":3,\"total_tokens\":15}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(fixture.Close)

	agentDir := t.TempDir()
	const fleetMarker = "fleet-guide-contract-marker"
	const firstMemberMarker = "first-member-contract-marker"
	const nextMemberMarker = "updated-member-contract-marker"
	instructionFixture(t, fleetMarker)
	topics := t.TempDir()
	t.Setenv("AF_WORKSPACE_NOTES_DIR", topics)
	const skillBody = "fixture-native-skill-body"
	if err := os.WriteFile(filepath.Join(topics, "probe.md"), []byte("---\nname: af-probe\ndescription: Fixture topic\n---\n"+skillBody+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	writePiInstructions(t, firstMemberMarker)
	checkSystem := func(want []string, absent ...string) {
		t.Helper()
		select {
		case system := <-systems:
			last := -1
			for _, marker := range want {
				at := strings.Index(system, marker)
				if strings.Count(system, marker) != 1 || at <= last {
					t.Fatalf("system instructions missing, duplicated, or out of order for %q", marker)
				}
				last = at
			}
			for _, marker := range absent {
				if strings.Contains(system, marker) {
					t.Fatalf("system instructions retained %q", marker)
				}
			}
		case <-ctx.Done():
			t.Fatal("provider did not receive system instructions")
		}
	}

	sessions := t.TempDir()
	models := fmt.Sprintf(`{"providers":{"fixture":{"baseUrl":%q,"api":"openai-completions","apiKey":"loopback-fixture","models":[{"id":"echo","name":"fixture","contextWindow":12000,"maxTokens":1024}]}}}`, fixture.URL+"/v1")
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), []byte(models), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(`{"defaultProjectTrust":"never","enableInstallTelemetry":false}`), 0600); err != nil {
		t.Fatal(err)
	}

	home, dir := os.Getenv("HOME"), t.TempDir()
	for _, root := range []string{
		filepath.Join(home, ".agents", "skills", "member-skill"),
		filepath.Join(home, ".agents", "skills", ".hidden-skill"),
		filepath.Join(home, ".agents", "skills", "node_modules"),
		filepath.Join(home, ".agents", "skills", "ignored-skill"),
		filepath.Join(home, ".pi", "agent", "skills", "ambient-skill"),
		filepath.Join(dir, ".pi", "skills", "project-skill"),
	} {
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		body := "---\nname: " + filepath.Base(root) + "\ndescription: Fixture topic\n---\n"
		if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".agents", "skills", ".gitignore"), []byte("ignored-skill/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	start := func(resume *conversation) (*piRuntime, <-chan string) {
		t.Helper()
		events := make(chan string, 32)
		launchCtx, cancelLaunch := context.WithCancel(ctx)
		child, err := startRuntime(launchCtx, runtimeConfig{
			Name: "pi-contract", Bin: bin, Dir: dir, AgentDir: agentDir, SessionDir: sessions,
			Model: "fixture/echo", Resume: resume, ManagedInstructions: true,
			Env: []string{"PATH=" + filepath.Dir(node) + ":/usr/bin:/bin", "HOME=" + home},
		}, func(kind string, _ json.RawMessage) {
			select {
			case events <- kind:
			default:
			}
		})
		cancelLaunch()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := child.stop(); err != nil {
				t.Error(err)
			}
		})
		return child, events
	}
	stop := func(child *piRuntime) {
		t.Helper()
		if err := child.stop(); err != nil {
			t.Fatal(err)
		}
		if child.waitErr != nil {
			t.Fatalf("pi shutdown was not graceful: %v", child.waitErr)
		}
	}

	prompt := func(client *rpcClient, message string) {
		t.Helper()
		var reply struct{ Disposition string }
		if err := client.call(ctx, rpcCommand{Type: "prompt", Message: &message}, &reply); err != nil || reply.Disposition != "started" {
			t.Fatalf("prompt = %+v, %v", reply, err)
		}
	}
	readUntil := func(events <-chan string, want string) {
		t.Helper()
		for {
			select {
			case event := <-events:
				if event == want {
					return
				}
			case <-ctx.Done():
				t.Fatalf("no %s event: %v", want, ctx.Err())
			}
		}
	}
	type statsReply struct {
		SessionID    string
		SessionFile  string
		Tokens       struct{ Total int }
		ContextUsage struct {
			Tokens        *int
			ContextWindow int
			Percent       *float64
		}
	}
	stats := func(client *rpcClient) statsReply {
		t.Helper()
		var reply statsReply
		if err := client.call(ctx, rpcCommand{Type: "get_session_stats"}, &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}

	child, events := start(nil)
	if child.modelWindow != 12000 {
		t.Fatalf("get_state model window = %d, want 12000", child.modelWindow)
	}
	var available struct {
		Commands []struct{ Name, Source string }
	}
	if err := child.rpc.call(ctx, rpcCommand{Type: "get_commands"}, &available); err != nil {
		t.Fatal(err)
	}
	skills := make(map[string]bool)
	for _, row := range available.Commands {
		if row.Source == "skill" {
			skills[row.Name] = true
		}
	}
	if len(skills) != 2 || !skills["skill:af-probe"] || !skills["skill:member-skill"] {
		t.Fatalf("Pi loaded unexpected skills: %v", skills)
	}
	prompt(child.rpc, "/skill:af-probe fixture-arguments")
	readUntil(events, "agent_settled")
	select {
	case msg := <-userMessages:
		if !strings.Contains(msg, skillBody) || !strings.Contains(msg, "fixture-arguments") {
			t.Fatal("Pi did not expand the native skill and its arguments")
		}
	case <-ctx.Done():
		t.Fatal("provider did not receive the selected skill")
	}
	checkSystem([]string{fleetMarker, firstMemberMarker}, "<!-- agent-fleet:memory-guide -->")
	first := stats(child.rpc)
	if first.SessionID == "" || first.SessionFile == "" || first.Tokens.Total != 15 {
		t.Fatalf("first turn stats = %+v", first)
	}
	if c := first.ContextUsage; c.Tokens == nil || *c.Tokens < 15 || c.ContextWindow != 12000 || c.Percent == nil || *c.Percent <= 0 {
		t.Fatalf("first turn context = %+v", c)
	}
	native, err := os.ReadFile(first.SessionFile)
	if err != nil {
		t.Fatal(err)
	}
	var original, expanded, savedPrompt string
	if scanErr := scanSession(bytes.NewReader(native), func(_ int, row sessionUsageLine) error {
		if row.Type == "custom" && row.CustomType == "af-skill-input" {
			var receipt struct{ Original, Expanded string }
			if err := json.Unmarshal(row.Data, &receipt); err != nil {
				return err
			}
			original, expanded = receipt.Original, receipt.Expanded
		}
		if row.Type == "message" && row.Message.Role == "user" {
			savedPrompt, _ = readContent(row.Message.Content)
		}
		return nil
	}, nil); scanErr != nil {
		t.Fatal(scanErr)
	}
	if original != fmt.Sprintf("%x", sha256.Sum256([]byte("/skill:af-probe fixture-arguments"))) ||
		expanded != fmt.Sprintf("%x", sha256.Sum256([]byte(savedPrompt))) || !strings.Contains(savedPrompt, skillBody) {
		t.Fatal("Pi did not persist a receipt for the actual expanded user input")
	}
	usage, err := readSessionUsage(bytes.NewReader(native))
	if err != nil || len(usage) != 1 || usage[0].Tokens != (sessionTokens{Input: 12, Output: 3, Total: 15}) {
		t.Fatalf("usage from the native session = %+v, %v", usage, err)
	}
	turns, err := readTurns(bytes.NewReader(native), storedConversation{
		Identity: child.conversation, Model: "fixture/echo", ModelWindow: optionalContextNumber(child.modelWindow),
	}, false)
	if c := transcript.LatestContextSnapshot(turns); err != nil || c == nil || c.Unknown || c.Tokens != 15 || c.Window != 12000 {
		t.Fatalf("context from the native session = %+v, %v", c, err)
	}
	if first.SessionID != child.conversation.ID || first.SessionFile != filepath.Join(sessions, child.conversation.File) {
		t.Fatalf("startup identity %+v did not match persisted state %+v", child.conversation, first)
	}
	stop(child)

	writePiInstructions(t, nextMemberMarker)
	child, events = start(&child.conversation)
	resumed := stats(child.rpc)
	if !reflect.DeepEqual(resumed, first) {
		t.Fatalf("reopened stats = %+v, want %+v", resumed, first)
	}
	runTool.Store(true)
	prompt(child.rpc, "interrupt this turn")
	readUntil(events, "tool_execution_start")
	checkSystem([]string{fleetMarker, nextMemberMarker}, firstMemberMarker, "<!-- agent-fleet:memory-guide -->")
	tool := openContractTool(t, ctx, filepath.Join(dir, "tool.pid"))
	if err := child.interrupt(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case event := <-events:
			if event == "agent_settled" {
				poll := []unix.PollFd{{Fd: int32(tool), Events: unix.POLLIN}}
				if n, err := unix.Poll(poll, 2000); err != nil || n != 1 || poll[0].Revents&unix.POLLIN == 0 {
					t.Fatalf("the interrupted pi tool did not exit: %v, %v", poll, err)
				}
				stop(child)
				return
			}
		default:
			t.Fatal("abort replied before agent_settled")
		}
	}
}

func TestPiMemberAPIContract(t *testing.T) {
	bin := os.Getenv("AGENT_PI_BIN")
	if bin == "" {
		t.Skip("set AGENT_PI_BIN to run the installed pi API route contract")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	instructionFixture(t, "probe must not receive this fleet guide")
	writePiInstructions(t, "probe must not receive member notes")
	for _, tt := range []struct {
		route    memberAPIRoute
		provider string
		model    string
	}{
		{openAIAPI, "openai", "gpt-6-luna"},
		{geminiAPI, "google", "gemini-4-hydrogen"},
	} {
		t.Run(string(tt.route), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			config := runtimeConfig{
				Name: "pi-contract-" + string(tt.route), Bin: bin, Dir: t.TempDir(),
				AgentDir: t.TempDir(), SessionDir: t.TempDir(),
				Model: tt.provider + "/" + tt.model, NoTools: true,
				Env: []string{"PATH=" + filepath.Dir(node) + ":/usr/bin:/bin", "HOME=" + os.Getenv("HOME"),
					"GEMINI_API_KEY=ambient-fixture", "OPENAI_API_KEY=ambient-fixture",
					"ANTHROPIC_API_KEY=ambient-fixture", "PI_CODING_AGENT_DIR=/foreign"},
				MemberAPI: &memberAPIKey{Route: tt.route, Key: "selected-fixture"},
			}
			child, err := startRuntime(ctx, config, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = child.stop() })
			if !agents.ManagedChildRunning(config.Name) {
				t.Fatal("the live pi child is missing from the session registry")
			}
			dirs, err := filepath.Glob(filepath.Join(config.AgentDir, "run-*"))
			if err != nil || len(dirs) != 1 {
				t.Fatalf("expected a private probe directory: %v, %v", dirs, err)
			}
			if _, err := os.Stat(filepath.Join(dirs[0], "af-instructions.json")); !os.IsNotExist(err) {
				t.Fatalf("the model catalog probe received instructions: %v", err)
			}
			var reply struct {
				Models []struct{ Provider, ID string }
			}
			if err := child.rpc.call(ctx, rpcCommand{Type: "get_available_models"}, &reply); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, model := range reply.Models {
				if model.Provider != tt.provider {
					t.Fatalf("pi also enabled provider %q", model.Provider)
				}
				found = found || model.ID == tt.model
			}
			if !found {
				t.Fatalf("pi did not offer the selected model %s", config.Model)
			}
			if err := child.stop(); err != nil {
				t.Fatal(err)
			}
			if child.waitErr != nil || agents.ManagedChildRunning(config.Name) {
				t.Fatalf("pi failed to exit and unregister: %v", child.waitErr)
			}
			entries, err := os.ReadDir(config.AgentDir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("pi left its private agent directory behind: %v, %v", entries, err)
			}
		})
	}
}

func TestPiApprovalRPCContract(t *testing.T) {
	bin := os.Getenv("AGENT_PI_BIN")
	if bin == "" {
		t.Skip("set AGENT_PI_BIN to run the installed Pi approval contract")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	var target atomic.Value
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Messages []struct{ Role string } }
		if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Messages) == 0 {
			http.Error(w, "unexpected fixture request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if body.Messages[len(body.Messages)-1].Role == "tool" {
			fmt.Fprint(w, "data: {\"id\":\"done\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"fixture done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		name := target.Load().(string)
		args, _ := json.Marshal(map[string]string{"path": name, "content": "fixture\n"})
		fmt.Fprintf(w, "data: {\"id\":\"approval\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":%q,\"type\":\"function\",\"function\":{\"name\":\"write\",\"arguments\":%q}}]},\"finish_reason\":null}]}\n\n", name, args)
		fmt.Fprint(w, "data: {\"id\":\"approval\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(fixture.Close)
	agentDir, dir := t.TempDir(), t.TempDir()
	models := fmt.Sprintf(`{"providers":{"fixture":{"baseUrl":%q,"api":"openai-completions","apiKey":"loopback-fixture","models":[{"id":"echo","name":"fixture","contextWindow":12000,"maxTokens":1024}]}}}`, fixture.URL+"/v1")
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), []byte(models), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(`{"defaultProjectTrust":"never","enableInstallTelemetry":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	settled := make(chan struct{}, 1)
	child, err := startRuntime(ctx, runtimeConfig{
		Name: "pi-approval-contract", Bin: bin, Dir: dir, AgentDir: agentDir, SessionDir: t.TempDir(),
		Model: "fixture/echo", ApproveTools: true,
		Env: []string{"PATH=" + filepath.Dir(node) + ":/usr/bin:/bin", "HOME=" + t.TempDir()},
	}, func(kind string, _ json.RawMessage) {
		if kind == "agent_settled" {
			settled <- struct{}{}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.stop() })
	for _, tt := range []struct {
		name     string
		decision agents.Decision
	}{
		{"denied.txt", agents.DecisionDeny},
		{"allowed.txt", agents.DecisionAllow},
		{"interrupted.txt", agents.DecisionCancel},
	} {
		target.Store(tt.name)
		message := "fixture write " + tt.name
		if err := child.rpc.call(ctx, rpcCommand{Type: "prompt", Message: &message}, nil); err != nil {
			t.Fatal(err)
		}
		var req extensionUIRequest
		select {
		case req = <-child.ui:
		case <-ctx.Done():
			t.Fatal("Pi did not ask before the tool ran")
		}
		if approval := req.approval(); approval == nil || approval.Approval.Summary != "write "+tt.name {
			t.Fatalf("unexpected approval: %+v", approval)
		}
		path := filepath.Join(dir, tt.name)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("tool ran before the decision")
		}
		if tt.decision == agents.DecisionCancel {
			if err := child.interrupt(ctx); err != nil {
				t.Fatal(err)
			}
		} else {
			frame := extensionUIResponse{Type: "extension_ui_response", ID: req.ID, Confirmed: tt.decision == agents.DecisionAllow}
			if err := child.rpc.sendUIResponse(ctx, frame, nil); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case <-settled:
		case <-ctx.Done():
			t.Fatal("Pi did not settle after the decision")
		}
		_, err := os.Stat(path)
		if (tt.decision == agents.DecisionAllow && err != nil) || (tt.decision != agents.DecisionAllow && !os.IsNotExist(err)) {
			t.Fatalf("fixture file after %s: %v", tt.decision, err)
		}
	}
}

func openContractTool(t *testing.T, ctx context.Context, pidFile string) int {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		raw, err := os.ReadFile(pidFile)
		if err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				fd, err := unix.PidfdOpen(pid, 0)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
					_ = unix.Close(fd)
				})
				return fd
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("pi's bash tool did not start: %v", ctx.Err())
		case <-tick.C:
		}
	}
}
