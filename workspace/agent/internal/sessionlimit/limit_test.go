package sessionlimit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
)

func TestMain(m *testing.M) { os.Exit(testguard.Run(m, nil)) }

// bridge points the package at a CP whose answer the test sets.
func bridge(t *testing.T) (status *int, body *string) {
	t.Helper()
	code, answer := http.StatusOK, `{"limit":3}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != bridgePath || r.Header.Get("Authorization") != "Bearer afl_t" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AF_CP_BASE_URL", srv.URL)
	t.Setenv("AF_CP_INTERNAL_URL", "")
	t.Setenv(EnvToken, "afl_t")
	Reset()
	t.Cleanup(Reset)
	return &code, &answer
}

func TestAJustStartedAgentAsks(t *testing.T) {
	bridge(t)
	if got := Current(); got != 3 {
		t.Fatalf("Current = %d, want 3", got)
	}
	if v, ok := os.LookupEnv(EnvToken); ok {
		t.Errorf("the token is still in the environment: %q", v)
	}
}

func TestAChangedLimitReachesTheAgent(t *testing.T) {
	_, body := bridge(t)
	Current()
	*body = `{"limit":5}`
	if err := Refresh(context.Background()); err != nil || Current() != 5 {
		t.Fatalf("Current = %d, err %v; want 5", Current(), err)
	}
	*body = `{"limit":0}` // the limit is taken off
	if err := Refresh(context.Background()); err != nil || Current() != 0 {
		t.Fatalf("Current = %d, err %v; want 0", Current(), err)
	}
}

// A CP that fails or answers something else neither lifts a known limit nor invents one.
func TestAFailedPullKeepsTheLastAnswer(t *testing.T) {
	status, body := bridge(t)
	Current()
	for _, c := range []struct {
		status int
		body   string
	}{
		{http.StatusInternalServerError, `{"limit":0}`},
		{http.StatusOK, `{}`},
		{http.StatusOK, `<html>proxy</html>`},
		{http.StatusOK, `{"limit":-1}`},
		{http.StatusNotFound, `404 page not found`},
	} {
		*status, *body = c.status, c.body
		if err := Refresh(context.Background()); err == nil {
			t.Errorf("%d %s: no error", c.status, c.body)
		}
		if got := Current(); got != 3 {
			t.Errorf("%d %s: Current = %d, want the last answer 3", c.status, c.body, got)
		}
	}
}

// An older Control Plane and a deployment without the bridge leave starts as they were.
func TestUnknownIsNoLimit(t *testing.T) {
	status, _ := bridge(t)
	*status = http.StatusNotFound
	if got := Current(); got != 0 {
		t.Errorf("older CP: Current = %d, want 0", got)
	}
	Reset()
	t.Setenv(EnvToken, "")
	if got := Current(); got != 0 {
		t.Errorf("no bridge: Current = %d, want 0", got)
	}
}

// A start that arrives while the boot pull is still under way waits for its answer: it is not
// "unknown" until a pull has failed.
func TestStartsWaitForThePullUnderWay(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-release
		_, _ = w.Write([]byte(`{"limit":3}`))
	}))
	t.Cleanup(srv.Close)
	open := sync.OnceFunc(func() { close(release) })
	t.Cleanup(open) // before srv.Close, which waits for the handler: a failing test must not hang
	t.Setenv("AF_CP_BASE_URL", srv.URL)
	t.Setenv("AF_CP_INTERNAL_URL", "")
	t.Setenv(EnvToken, "afl_t")
	Reset()
	t.Cleanup(Reset)

	boot := make(chan struct{})
	go func() { defer close(boot); pullIf("agent boot", nil) }()
	<-entered
	got := make(chan int, 2)
	go func() { got <- Current() }()
	go func() { got <- Latest() }()
	select {
	case n := <-got:
		t.Fatalf("answered %d before the pull did", n)
	case <-time.After(100 * time.Millisecond):
	}
	open()
	<-boot
	for i := 0; i < 2; i++ {
		if n := <-got; n != 3 {
			t.Errorf("limit = %d, want 3", n)
		}
	}
}

// A refusal's page does not reach the log, and a body cut off in transit does not set the limit,
// however much of it parses.
func TestAPullThatFailsHalfway(t *testing.T) {
	status, body := bridge(t)
	Current()
	*status, *body = http.StatusBadGateway, `<html>request headers: secret-looking</html>`
	if err := Refresh(context.Background()); err == nil || strings.Contains(err.Error(), "secret-looking") {
		t.Errorf("err = %v, want the status alone", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100") // more than is sent
		_, _ = w.Write([]byte(`{"limit":9}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AF_CP_BASE_URL", srv.URL)
	if err := Refresh(context.Background()); err == nil {
		t.Error("a truncated answer: no error")
	}
	if got := Current(); got != 3 {
		t.Errorf("Current = %d, want the last answer 3", got)
	}
}
