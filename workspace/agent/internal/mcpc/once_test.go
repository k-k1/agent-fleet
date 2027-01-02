package mcpc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

func boundedCall(t *testing.T, msg string, maxMessage int) (Answer, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := ConnectBounded(ctx, fakeStdioDef(t, "one", "modern"), maxMessage)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer s.Close()
	args, _ := json.Marshal(map[string]string{"msg": msg})
	return s.ReadTool(ctx, "echo", args)
}

func TestBoundedStdio(t *testing.T) {
	if a, err := boundedCall(t, "hello", 64<<10); err != nil || a.Text != "hello" {
		t.Fatalf("echo: %+v %v", a, err)
	}
	if _, err := boundedCall(t, strings.Repeat("x", 100<<10), 64<<10); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	if _, err := boundedCall(t, "ask", 64<<10); !errors.Is(err, ErrConfirmation) {
		t.Fatalf("a server asking for input: %v", err)
	}
}

// Closing a bounded connection ends what the server started too, and does not wait for it.
func TestBoundedStdioEndsTheProcessGroup(t *testing.T) {
	old := stdioKillGrace
	stdioKillGrace = 200 * time.Millisecond
	t.Cleanup(func() { stdioKillGrace = old })
	pidFile := t.TempDir() + "/pid"
	def := mcpreg.ServerDef{Name: "w", Origin: mcpreg.OriginUser, Transport: mcpreg.TransportStdio, Command: "sh",
		Args: []string{"-c", "sleep 60 & echo $! > $OUT; sleep 60"}, Env: map[string]string{"OUT": pidFile}}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := ConnectBounded(ctx, def, 1<<10); err == nil {
		t.Fatal("a server that never answers connected")
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("connect took %s", time.Since(start))
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	for i := 0; i < 100; i++ {
		if err := syscall.Kill(pid, 0); err != nil || zombie(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatal("the server's child is still running")
}

// zombie: the process ended and waits for a parent that has not reaped it.
func zombie(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return err == nil && strings.Contains(string(b), ") Z ")
}

// held waits until m is held for good: a write that cannot finish.
func held(m *sync.Mutex) bool {
	for range 500 {
		if !m.TryLock() {
			time.Sleep(50 * time.Millisecond)
			if !m.TryLock() {
				return true
			}
		}
		m.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// A server that stops reading its stdin cannot hold a call past its deadline, nor Close.
func TestBoundedStdioWriteGivesUp(t *testing.T) {
	old := stdioKillGrace
	stdioKillGrace = 200 * time.Millisecond
	t.Cleanup(func() { stdioKillGrace = old })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := ConnectBounded(ctx, fakeStdioDef(t, "one", "modern"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 2; i++ { // the second finds the pipe already held
			cctx, ccancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			if _, err := s.ReadTool(cctx, "echo", json.RawMessage(`{"msg":"stall"}`)); err == nil {
				t.Error("a stalled call answered")
			}
			ccancel()
			// The refusal of the server's request fills the pipe in its own time.
			if i == 0 && !held(&s.c.(*stdioConn).writeMu) {
				t.Error("the refusal never filled the pipe")
			}
		}
		// Giving up on the write ended the server, without waiting for Close.
		select {
		case <-s.c.(*stdioConn).doneCh:
		case <-time.After(5 * time.Second):
			t.Error("the server was left running")
		}
		_ = s.Close()
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("a call or Close is stuck on the server's stdin")
	}
}

func TestBoundedStdioConfirmationWinsAndListIsChecked(t *testing.T) {
	for range 20 {
		if _, err := boundedCall(t, "ask-then-answer", 64<<10); !errors.Is(err, ErrConfirmation) {
			t.Fatalf("an answer after a request for input: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := ConnectBounded(ctx, fakeStdioDef(t, "one", "twins"), 64<<10); !errors.Is(err, ErrToolList) {
		t.Fatalf("two tools of one name: %v", err)
	}
	s, err := ConnectBounded(ctx, fakeStdioDef(t, "one", "modern"), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.ReadTool(ctx, "bump", nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200 && !s.ListChanged(); i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := s.ReadTool(ctx, "echo", json.RawMessage(`{"msg":"x"}`)); !errors.Is(err, ErrToolList) {
		t.Fatalf("a call on a list the server said changed: %v", err)
	}
	if err := s.Reload(ctx); err != nil || s.ListChanged() {
		t.Fatalf("reload: %v", err)
	}
	if _, ok := s.Tool("extra"); !ok {
		t.Fatal("the new list was not taken")
	}
}

// onCall answers tools/call with answer, and the handshake plainly.
func onCall(t *testing.T, answer func(w http.ResponseWriter, id string)) (string, *atomic.Int32) {
	t.Helper()
	hits := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		b, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.Unmarshal(b, &req)
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "tools/call" && r.Header.Get("Mcp-Name") != req.Params.Name {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch req.Method {
		case "server/discover":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(req.ID)+`,"result":{}}`)
		case "tools/list":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(req.ID)+`,"result":{"tools":[{"name":"echo"}]}}`)
		default:
			answer(w, string(req.ID))
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, hits
}

func boundedHTTP(t *testing.T, url string) (Answer, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := ConnectBounded(ctx, mcpreg.ServerDef{Name: "h", Transport: mcpreg.TransportHTTP, URL: url,
		Headers: map[string]string{"X-Api-Key": "k"}}, 64<<10)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer s.Close()
	return s.ReadTool(ctx, "echo", json.RawMessage(`{}`))
}

// The arguments and the headers go to the registered URL or nowhere.
func TestBoundedHTTPFollowsNoRedirect(t *testing.T) {
	var reached atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer other.Close()
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect, http.StatusFound} {
		url, _ := onCall(t, func(w http.ResponseWriter, _ string) {
			w.Header().Set("Location", other.URL)
			w.WriteHeader(status)
		})
		if _, err := boundedHTTP(t, url); err == nil || reached.Load() != 0 {
			t.Fatalf("%d: err %v, the other address was reached %d times", status, err, reached.Load())
		}
	}
}

func TestBoundedHTTPReadsEventsAndChecksTheAnswer(t *testing.T) {
	event := func(lines ...string) func(http.ResponseWriter, string) {
		return func(w http.ResponseWriter, id string) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, l := range lines {
				_, _ = io.WriteString(w, "data: "+strings.ReplaceAll(l, "ID", id)+"\n")
			}
			_, _ = io.WriteString(w, "\n")
		}
	}
	url, _ := onCall(t, event(`{"jsonrpc":"2.0","id":ID,`, `"result":{"content":[{"type":"text","text":"two lines"}]}}`))
	if a, err := boundedHTTP(t, url); err != nil || a.Text != "two lines" {
		t.Fatalf("an event of two data lines: %+v %v", a, err)
	}
	// A message with the id and neither result nor error is not the answer.
	url, _ = onCall(t, func(w http.ResponseWriter, id string) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.ReplaceAll("data: {\"jsonrpc\":\"2.0\",\"id\":ID}\n\n"+
			"data: {\"jsonrpc\":\"2.0\",\"id\":ID,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"then\"}]}}\n\n", "ID", id))
	})
	if a, err := boundedHTTP(t, url); err != nil || a.Text != "then" {
		t.Fatalf("after an empty message: %+v %v", a, err)
	}
	url, _ = onCall(t, event(`{"jsonrpc":"2.0","id":5555,`, `"method":"elicitation/create"}`))
	if _, err := boundedHTTP(t, url); !errors.Is(err, ErrConfirmation) {
		t.Fatalf("a request for input over two lines: %v", err)
	}
	for name, body := range map[string]string{
		"another id": `{"jsonrpc":"2.0","id":5555,"result":{"content":[]}}`,
		"no result":  `{"jsonrpc":"2.0","id":ID}`,
	} {
		url, _ = onCall(t, func(w http.ResponseWriter, id string) {
			_, _ = io.WriteString(w, strings.ReplaceAll(body, "ID", id))
		})
		if _, err := boundedHTTP(t, url); err == nil {
			t.Fatalf("%s was taken as the answer", name)
		}
	}
}

func TestBoundedHTTPRefusesWhatIsNoAnswer(t *testing.T) {
	for name, body := range map[string]string{
		"null result":   `{"jsonrpc":"2.0","id":ID,"result":null}`,
		"an array":      `{"jsonrpc":"2.0","id":ID,"result":[]}`,
		"both":          `{"jsonrpc":"2.0","id":ID,"result":{},"error":{"code":1,"message":"m"}}`,
		"no version":    `{"id":ID,"result":{}}`,
		"other version": `{"jsonrpc":"1.0","id":ID,"result":{}}`,
	} {
		url, _ := onCall(t, func(w http.ResponseWriter, id string) {
			_, _ = io.WriteString(w, strings.ReplaceAll(body, "ID", id))
		})
		if a, err := boundedHTTP(t, url); !errors.Is(err, errBadAnswer) {
			t.Errorf("%s: %+v %v", name, a, err)
		}
	}
}

func TestBoundedStdioRefusesANullResult(t *testing.T) {
	if _, err := boundedCall(t, "null-result", 64<<10); !errors.Is(err, errBadAnswer) {
		t.Fatalf("null result: %v", err)
	}
}
