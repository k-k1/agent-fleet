//go:build contract

package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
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

	var holdStream atomic.Bool
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"fixture reply\"},\"finish_reason\":null}]}\n\n")
		w.(http.Flusher).Flush()
		if holdStream.Load() {
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":3,\"total_tokens\":15}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(fixture.Close)

	agentDir := t.TempDir()
	sessions := t.TempDir()
	models := fmt.Sprintf(`{"providers":{"fixture":{"baseUrl":%q,"api":"openai-completions","apiKey":"loopback-fixture","models":[{"id":"echo","name":"fixture","contextWindow":12000,"maxTokens":1024}]}}}`, fixture.URL+"/v1")
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), []byte(models), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(`{"defaultProjectTrust":"never","enableInstallTelemetry":false}`), 0600); err != nil {
		t.Fatal(err)
	}

	home, dir := t.TempDir(), t.TempDir()
	start := func(resumeFile string) (*rpcClient, <-chan string, func()) {
		args := []string{"--mode", "rpc", "--model", "fixture/echo", "--no-tools", "--no-approve", "--session-dir", sessions}
		if resumeFile != "" {
			args = append(args, "--session", resumeFile)
		}
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + filepath.Dir(node) + ":/usr/bin:/bin", "HOME=" + home,
			"PI_CODING_AGENT_DIR=" + agentDir, "PI_SKIP_VERSION_CHECK=1", "PI_TELEMETRY=0",
		}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			_ = stdin.Close()
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			_ = stdin.Close()
			_ = stdout.Close()
			t.Fatal(err)
		}
		events := make(chan string, 32)
		client := newRPCClient(stdin, stdout, func(kind string, _ json.RawMessage) {
			select {
			case events <- kind:
			default:
			}
		})
		stopped := false
		stop := func() {
			if !stopped {
				stopped = true
				_ = stdin.Close()
				if err := cmd.Wait(); err != nil {
					t.Errorf("stop pi: %v", err)
				}
				client.close()
			}
		}
		t.Cleanup(stop)
		return client, events, stop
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
		SessionID   string
		SessionFile string
		Tokens      struct{ Total int }
	}
	stats := func(client *rpcClient) statsReply {
		t.Helper()
		var reply statsReply
		if err := client.call(ctx, rpcCommand{Type: "get_session_stats"}, &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}

	client, events, stop := start("")
	prompt(client, "first turn")
	readUntil(events, "agent_settled")
	first := stats(client)
	if first.SessionID == "" || first.SessionFile == "" || first.Tokens.Total != 15 {
		t.Fatalf("first turn stats = %+v", first)
	}
	native, err := os.Open(first.SessionFile)
	if err != nil {
		t.Fatal(err)
	}
	usage, err := readSessionUsage(native)
	_ = native.Close()
	if err != nil || len(usage) != 1 || usage[0].Tokens != (sessionTokens{Input: 12, Output: 3}) {
		t.Fatalf("usage from the native session = %+v, %v", usage, err)
	}
	stop()

	client, events, stop = start(first.SessionFile)
	resumed := stats(client)
	if resumed != first {
		t.Fatalf("reopened stats = %+v, want %+v", resumed, first)
	}
	holdStream.Store(true)
	prompt(client, "interrupt this turn")
	readUntil(events, "message_update")
	if err := client.call(ctx, rpcCommand{Type: "abort"}, nil); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case event := <-events:
			if event == "agent_settled" {
				stop()
				return
			}
		default:
			t.Fatal("abort replied before agent_settled")
		}
	}
}
