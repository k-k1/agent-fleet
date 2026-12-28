package agentsignin

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
)

type stubRT struct {
	runtime.Runtime
	url, token string
}

func (s stubRT) Endpoint() string { return s.url }
func (s stubRT) Token() string    { return s.token }

func TestWriteErrorPassesOnlyTheEnvelope(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		raw    string
		want   int
		body   string
	}{
		"kept": {409, `{"error":{"code":"client_id_needed","message":"m","issuer":"https://as","extra":"x"},"token":"t"}`,
			409, `{"error":{"code":"client_id_needed","message":"m","issuer":"https://as"}}`},
		"a success status is not an answer": {200, `{"error":{"code":"c","message":"m"}}`, 502, `{"error":{"code":"c","message":"m"}}`},
		"not an envelope": {404, `<html>`, 502,
			`{"error":{"code":"agent_error","message":"the workspace agent could not prepare the sign-in"}}`},
	} {
		w := httptest.NewRecorder()
		WriteError(w, c.status, []byte(c.raw))
		if got := strings.TrimSpace(w.Body.String()); w.Code != c.want || got != c.body || w.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s: %d %s, want %d %s", name, w.Code, got, c.want, c.body)
		}
	}
}

func TestCallSendsTheTokenAndBoundsTheAnswer(t *testing.T) {
	var got *http.Request
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, body = r, string(b)
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write(make([]byte, 1<<17))
	}))
	defer srv.Close()
	status, raw, err := Call(context.Background(), srv.Client(), stubRT{url: srv.URL, token: "tok"}, http.MethodPost, "/p", []byte(`{}`), map[string]string{"X-Mark": "m"})
	if err != nil || status != http.StatusTeapot || len(raw) != 1<<16 {
		t.Fatalf("Call = %d, %d bytes, %v", status, len(raw), err)
	}
	if got.Header.Get("Authorization") != "Bearer tok" || got.Header.Get("X-Mark") != "m" || got.Header.Get("Content-Type") != "application/json" || got.URL.Path != "/p" || body != `{}` {
		t.Errorf("request = %v %v %q", got.URL, got.Header, body)
	}
	// Without a body or a token neither header is sent.
	if _, _, err := Call(context.Background(), srv.Client(), stubRT{url: srv.URL}, http.MethodGet, "/p", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got.Header.Get("Authorization") != "" || got.Header.Get("Content-Type") != "" {
		t.Errorf("headers without a body and a token = %v", got.Header)
	}
}
