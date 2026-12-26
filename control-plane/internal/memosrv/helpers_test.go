package memosrv

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	storetest.Cleanup()
	os.Exit(code)
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %d %s: %v", rec.Code, rec.Body.String(), err)
	}
	return v
}

type errResp struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type stubRuntime struct {
	endpoint string
	token    string
	state    string // "" = running
}

func (s stubRuntime) Start(context.Context) error { return nil }
func (s stubRuntime) Stop(context.Context) error  { return nil }
func (s stubRuntime) State(context.Context) string {
	if s.state != "" {
		return s.state
	}
	return "running"
}
func (s stubRuntime) Endpoint() string { return s.endpoint }
func (s stubRuntime) Token() string    { return s.token }
func (s stubRuntime) Name() string     { return "stub" }

// capturingAgent is an Agent on a socket that confirms every prompt and keeps it.
type capturingAgent struct {
	mu      sync.Mutex
	prompts []string
	srv     *httptest.Server
}

func newCapturingAgent(t *testing.T) *capturingAgent {
	c := &capturingAgent{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/turn"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			p, _ := body["prompt"].(string)
			c.mu.Lock()
			c.prompts = append(c.prompts, p)
			c.mu.Unlock()
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/sessions/"), "/turn")
			_ = json.NewEncoder(w).Encode(map[string]any{"sent": name, "op": "start", "submit_confirmed": true})
		case r.Method == "GET" && r.URL.Path == "/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"sessions": []any{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(c.srv.Close)
	return c
}
