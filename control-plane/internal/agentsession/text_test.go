package agentsession

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
)

type stubRT struct {
	runtime.Runtime
	url string
}

func (s stubRT) Endpoint() string { return s.url }
func (s stubRT) Token() string    { return "tok" }

func TestTextWhole(t *testing.T) {
	status, answer := http.StatusOK, ""
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	get := func() (string, bool, error) {
		return TextWhole(context.Background(), srv.Client(), stubRT{url: srv.URL}, http.MethodGet, "/p", nil)
	}
	answer = `{"a":1}`
	if text, whole, err := get(); text != answer || !whole || err != nil || auth != "Bearer tok" {
		t.Errorf("small = %q %v %v, auth %q", text, whole, err, auth)
	}
	// A body that fills the bound may have gone on.
	answer = strings.Repeat("x", textMax)
	if text, whole, err := get(); len(text) != textMax || whole || err != nil {
		t.Errorf("at the bound = %d bytes, whole %v, %v", len(text), whole, err)
	}
	status, answer = http.StatusConflict, " busy\n"
	var he *HTTPError
	if _, _, err := get(); !errors.As(err, &he) || he.Status != http.StatusConflict || he.Body != "busy" {
		t.Errorf("refusal = %v", err)
	}
	// The error reaches a model, so it does not name the workspace's internal address.
	srv.Close()
	if _, _, err := get(); err == nil || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("unreachable = %v", err)
	}
}
