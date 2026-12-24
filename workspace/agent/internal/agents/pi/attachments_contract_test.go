//go:build contract

package pi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

// The capability table says Pi takes images on all three routes. Each route has its own request
// adapter, so each is driven through the real CLI: the model asks to read the attached file, the
// call is approved, and the next request must carry the image's bytes.
func TestPiReadToolImageReachesEveryRoute(t *testing.T) {
	bin := os.Getenv("AGENT_PI_BIN")
	if bin == "" {
		t.Skip("set AGENT_PI_BIN to run the installed Pi attachment contract")
	}

	for _, route := range []struct {
		name, model string
		configure   func(*testing.T, *runtimeConfig)
		image       func(data string) string // The adapter's spelling of an image in a request.
	}{
		{
			name: routes.RouteOpenAIAPI, model: "openai/gpt-6-luna",
			configure: func(_ *testing.T, c *runtimeConfig) {
				c.MemberAPI = &memberAPIKey{Route: openAIAPI, Key: "fixture-openai-key"}
			},
			image: func(data string) string { return `"image_url":"data:image/png;base64,` + data },
		},
		{
			name: routes.RouteGeminiAPI, model: "google/gemini-4-hydrogen",
			configure: func(_ *testing.T, c *runtimeConfig) {
				c.MemberAPI = &memberAPIKey{Route: geminiAPI, Key: "fixture-gemini-key"}
			},
			image: func(data string) string { return `"inlineData":{"mimeType":"image/png","data":"` + data },
		},
		{
			name: routes.RouteChatGPTSubscription, model: "openai/gpt-6-luna",
			configure: func(t *testing.T, c *runtimeConfig) {
				authFile := filepath.Join(t.TempDir(), "auth.json")
				auth := fmt.Sprintf(`{"openai":{"type":"oauth","clientId":"fixture-client","access":"fixture-access","refresh":"fixture-refresh","expires":%d,"scopes":["chatgpt.tokens.use.direct"]}}`, time.Now().Add(time.Hour).UnixMilli())
				if err := os.WriteFile(authFile, []byte(auth), 0600); err != nil {
					t.Fatal(err)
				}
				c.ChatGPT = &chatGPTRegistration{authFile: authFile, bound: agents.RouteSelection{
					Route: routes.RouteChatGPTSubscription, Connection: "fixture-connection",
				}}
			},
			image: func(data string) string { return `"image_url":"data:image/png;base64,` + data },
		},
	} {
		t.Run(route.name, func(t *testing.T) {
			attachment, data := contractPNG(t)
			var requests []string
			received := make(chan string, 4)
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if r.Method != http.MethodPost || err != nil {
					http.NotFound(w, r)
					return
				}
				select {
				case received <- string(body):
				default:
					t.Error("unexpected extra model request")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				first := !strings.Contains(string(body), "fixture-call")
				if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
					writeGeminiFixture(w, first, attachment)
					return
				}
				writeResponsesFixture(w, first, attachment)
			}))
			t.Cleanup(provider.Close)

			config := runtimeConfig{
				Name: "pi-attachment-contract", Bin: redirectedPi(t, bin, provider.URL),
				Dir: t.TempDir(), AgentDir: t.TempDir(), SessionDir: t.TempDir(),
				Model: route.model, ApproveTools: true,
				// The dead proxy keeps a request the override missed from leaving the host.
				Env: []string{
					"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
					"HTTPS_PROXY=http://127.0.0.1:9", "NO_PROXY=127.0.0.1,localhost",
				},
			}
			route.configure(t, &config)
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			settled := make(chan struct{}, 1)
			child, err := startRuntime(ctx, config, func(kind string, _ json.RawMessage) {
				if kind == "agent_settled" {
					settled <- struct{}{}
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = child.stop() })
			message := promptMessage("What is in this picture?", []string{attachment})
			if err := child.rpc.call(ctx, rpcCommand{Type: "prompt", Message: &message}, nil); err != nil {
				t.Fatal(err)
			}
			approved := 0
			for done := false; !done; {
				select {
				case req := <-child.ui:
					inter := req.approval()
					if inter == nil || inter.Approval.Tool != "read" || !strings.Contains(inter.Prompt, attachment) {
						t.Fatalf("unexpected approval request %+v", req)
					}
					approved++
					reply := extensionUIResponse{Type: "extension_ui_response", ID: req.ID, Confirmed: true}
					if err := child.rpc.sendUIResponse(ctx, reply, func(write func() (bool, error)) error {
						_, err := write()
						return err
					}); err != nil {
						t.Fatal(err)
					}
				case <-settled:
					done = true
				case <-ctx.Done():
					t.Fatalf("Pi did not settle the turn (%d model requests)", len(received))
				}
			}
			for len(received) > 0 {
				requests = append(requests, <-received)
			}
			if approved != 1 || len(requests) != 2 {
				t.Fatalf("approvals = %d, model requests = %d", approved, len(requests))
			}
			if !strings.Contains(requests[0], attachmentInstruction) || strings.Contains(requests[0], data) {
				t.Fatal("the first request should name the file and carry no image yet")
			}
			if !strings.Contains(requests[1], route.image(data)) {
				t.Fatalf("the image did not reach the model: %s", strings.ReplaceAll(requests[1], data, "<image>"))
			}
		})
	}
}

// contractPNG writes a small image and returns its path and the base64 Pi would send.
func contractPNG(t *testing.T) (string, string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := range 8 {
		for y := range 8 {
			img.Set(x, y, color.RGBA{R: uint8(30 * x), G: uint8(30 * y), B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "paste-1.png")
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path, base64.StdEncoding.EncodeToString(buf.Bytes())
}

// redirectedPi wraps bin so both providers point at the fixture. The member routes build a
// private agent directory at launch, so the override can only be written from inside the launch.
func redirectedPi(t *testing.T, bin, url string) string {
	t.Helper()
	wrapper := filepath.Join(t.TempDir(), "pi")
	models := fmt.Sprintf(`{"providers":{"openai":{"baseUrl":"%[1]s/v1"},"google":{"baseUrl":"%[1]s/v1beta"}}}`, url)
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s' '%s' > \"$PI_CODING_AGENT_DIR/models.json\"\nexec %s \"$@\"\n", models, bin)
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

func writeResponsesFixture(w io.Writer, call bool, path string) {
	item := `{"type":"message","role":"assistant","id":"msg_fixture","status":"completed","content":[{"type":"output_text","text":"fixture answer","annotations":[]}]}`
	if call {
		args, _ := json.Marshal(map[string]string{"path": path})
		quoted, _ := json.Marshal(string(args))
		item = `{"type":"function_call","id":"fc_fixture","call_id":"fixture-call","name":"read","status":"completed","arguments":` + string(quoted) + `}`
		fmt.Fprint(w, "event: response.output_item.added\ndata: "+`{"type":"response.output_item.added","output_index":0,"item":`+item+"}\n\n")
	}
	fmt.Fprint(w, "event: response.output_item.done\ndata: "+`{"type":"response.output_item.done","output_index":0,"item":`+item+"}\n\n")
	fmt.Fprint(w, "event: response.completed\ndata: "+`{"type":"response.completed","response":{"id":"resp_fixture","status":"completed","usage":{"input_tokens":12,"output_tokens":3,"total_tokens":15}}}`+"\n\n")
}

func writeGeminiFixture(w io.Writer, call bool, path string) {
	part := map[string]any{"text": "fixture answer"}
	if call {
		part = map[string]any{"functionCall": map[string]any{"id": "fixture-call", "name": "read", "args": map[string]string{"path": path}}}
	}
	chunk, _ := json.Marshal(map[string]any{
		"candidates":    []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{part}}, "finishReason": "STOP"}},
		"usageMetadata": map[string]int{"promptTokenCount": 12, "candidatesTokenCount": 3, "totalTokenCount": 15},
	})
	fmt.Fprintf(w, "data: %s\n\n", chunk)
}
