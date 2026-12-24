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
	"math/rand/v2"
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
// adapter, so each is driven through the real CLI: the model asks to read the attached file, and
// the next request must carry the image's bytes once the call is approved and not before or
// instead. The file holds the picture only from the moment of the answer, so a read that did not
// wait for it sends something else.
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
		for _, allow := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/allow=%v", route.name, allow), func(t *testing.T) {
				attachment, data := contractPNG(t)
				picture, err := base64.StdEncoding.DecodeString(data)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(attachment, []byte("not approved yet"), 0600); err != nil {
					t.Fatal(err)
				}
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
					var reads []string
					if !strings.Contains(string(body), "fixture-call") {
						reads = []string{attachment}
					}
					if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
						writeGeminiFixture(w, reads)
						return
					}
					writeResponsesFixture(w, reads)
				}))
				t.Cleanup(provider.Close)

				child, settled, ctx := startContractPi(t, redirectedPi(t, bin, provider.URL), route.model, route.configure)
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
						if len(received) != 1 {
							t.Fatalf("Pi went on before the approval was answered (%d model requests)", len(received))
						}
						if err := os.WriteFile(attachment, picture, 0600); err != nil {
							t.Fatal(err)
						}
						answerContractApproval(t, ctx, child, req.ID, allow)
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
				if allow && !strings.Contains(requests[1], route.image(data)) {
					t.Fatalf("the image did not reach the model: %s", strings.ReplaceAll(requests[1], data, "<image>"))
				}
				if !allow && strings.Contains(requests[1], data) {
					t.Fatal("a denied read still sent the image to the model")
				}
			})
		}
	}
}

// Pi ends a turn with events that repeat every tool result, so a turn that read a few images is
// far past the RPC frame limit. The settle behind them still has to arrive.
func TestPiTurnWithSeveralLargeImagesSettles(t *testing.T) {
	bin := os.Getenv("AGENT_PI_BIN")
	if bin == "" {
		t.Skip("set AGENT_PI_BIN to run the installed Pi attachment contract")
	}
	var files []string
	for i := range 5 {
		files = append(files, contractNoisePNG(t, i))
	}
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
		var reads []string
		if !strings.Contains(string(body), "fixture-call") {
			reads = files
		}
		writeGeminiFixture(w, reads)
	}))
	t.Cleanup(provider.Close)

	child, settled, ctx := startContractPi(t, redirectedPi(t, bin, provider.URL), "google/gemini-4-hydrogen",
		func(_ *testing.T, c *runtimeConfig) {
			c.MemberAPI = &memberAPIKey{Route: geminiAPI, Key: "fixture-gemini-key"}
		})
	message := promptMessage("Compare these pictures.", files)
	if err := child.rpc.call(ctx, rpcCommand{Type: "prompt", Message: &message}, nil); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case req := <-child.ui:
			answerContractApproval(t, ctx, child, req.ID, true)
		case <-settled:
			if len(received) != 2 {
				t.Fatalf("model requests = %d", len(received))
			}
			<-received
			// Without all five pictures the turn's events may never pass the frame limit.
			results := <-received
			if images := strings.Count(results, `"inlineData"`); images != len(files) || len(results) <= maxRPCLine {
				t.Fatalf("images = %d in %d bytes, too few to cross the frame limit", images, len(results))
			}
			return
		case <-child.rpc.done:
			t.Fatalf("the RPC stream closed mid-turn: %v", child.rpc.err)
		case <-ctx.Done():
			t.Fatal("Pi did not settle the turn")
		}
	}
}

func startContractPi(t *testing.T, bin, model string, configure func(*testing.T, *runtimeConfig)) (*piRuntime, <-chan struct{}, context.Context) {
	t.Helper()
	config := runtimeConfig{
		Name: "pi-attachment-contract", Bin: bin,
		Dir: t.TempDir(), AgentDir: t.TempDir(), SessionDir: t.TempDir(),
		Model: model, ApproveTools: true,
		// The dead proxy keeps a request the override missed from leaving the host.
		Env: []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
			"HTTPS_PROXY=http://127.0.0.1:9", "NO_PROXY=127.0.0.1,localhost",
		},
	}
	configure(t, &config)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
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
	return child, settled, ctx
}

func answerContractApproval(t *testing.T, ctx context.Context, child *piRuntime, id string, allow bool) {
	t.Helper()
	reply := extensionUIResponse{Type: "extension_ui_response", ID: id, Confirmed: allow}
	if err := child.rpc.sendUIResponse(ctx, reply, func(write func() (bool, error)) error {
		_, err := write()
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// contractNoisePNG writes a picture that does not compress and is small enough for Pi to send as
// is: about 3 MB, so five of them exceed the frame limit.
func contractNoisePNG(t *testing.T, seed int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1000, 1000))
	noise := rand.NewChaCha8([32]byte{byte(seed)})
	if _, err := noise.Read(img.Pix); err != nil {
		t.Fatal(err)
	}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "paste-1.png")
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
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

func writeResponsesFixture(w io.Writer, reads []string) {
	item := `{"type":"message","role":"assistant","id":"msg_fixture","status":"completed","content":[{"type":"output_text","text":"fixture answer","annotations":[]}]}`
	if len(reads) > 0 {
		args, _ := json.Marshal(map[string]string{"path": reads[0]})
		quoted, _ := json.Marshal(string(args))
		item = `{"type":"function_call","id":"fc_fixture","call_id":"fixture-call","name":"read","status":"completed","arguments":` + string(quoted) + `}`
		fmt.Fprint(w, "event: response.output_item.added\ndata: "+`{"type":"response.output_item.added","output_index":0,"item":`+item+"}\n\n")
	}
	fmt.Fprint(w, "event: response.output_item.done\ndata: "+`{"type":"response.output_item.done","output_index":0,"item":`+item+"}\n\n")
	fmt.Fprint(w, "event: response.completed\ndata: "+`{"type":"response.completed","response":{"id":"resp_fixture","status":"completed","usage":{"input_tokens":12,"output_tokens":3,"total_tokens":15}}}`+"\n\n")
}

func writeGeminiFixture(w io.Writer, reads []string) {
	parts := []any{map[string]any{"text": "fixture answer"}}
	if len(reads) > 0 {
		parts = nil
		for i, path := range reads {
			parts = append(parts, map[string]any{"functionCall": map[string]any{
				"id": fmt.Sprintf("fixture-call-%d", i), "name": "read", "args": map[string]string{"path": path},
			}})
		}
	}
	chunk, _ := json.Marshal(map[string]any{
		"candidates":    []any{map[string]any{"content": map[string]any{"role": "model", "parts": parts}, "finishReason": "STOP"}},
		"usageMetadata": map[string]int{"promptTokenCount": 12, "candidatesTokenCount": 3, "totalTokenCount": 15},
	})
	fmt.Fprintf(w, "data: %s\n\n", chunk)
}
