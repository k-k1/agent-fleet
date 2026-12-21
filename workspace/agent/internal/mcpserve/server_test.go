package mcpserve

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

// A call that waits for a person: the client hears that it is alive, can cancel it, and is still
// served meanwhile.
func TestConcurrentCalls(t *testing.T) {
	old := progressEvery
	progressEvery = 10 * time.Millisecond
	defer func() { progressEvery = old }()
	ended := make(chan string, 2)
	s := Server{Name: "x", Timeout: time.Minute, Concurrent: true,
		Tools: []map[string]any{{"name": "wait"}},
		Call: func(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
			<-ctx.Done()
			ended <- "ended"
			return "", ctx.Err()
		}}
	inR, in := io.Pipe()
	outR, out := io.Pipe()
	done := make(chan struct{})
	go func() { s.Serve(context.Background(), inR, out); out.Close(); close(done) }()
	lines := make(chan string, 1000)
	go func() {
		for sc := bufio.NewScanner(outR); sc.Scan(); {
			lines <- sc.Text()
		}
		close(lines)
	}()
	put := func(m string) { _, _ = io.WriteString(in, m+"\n") }
	next := func(part string) {
		t.Helper()
		for {
			select {
			case l, ok := <-lines:
				if strings.Contains(l, `"id":1`) || !ok {
					t.Fatalf("got %q while waiting for %s", l, part)
				}
				if strings.Contains(l, part) {
					return
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("no %s", part)
			}
		}
	}
	put(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wait","_meta":{"progressToken":"p"}}}`)
	next(`"progressToken":"p","progress":2`)
	put(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	next(`"id":2`)
	put(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled call goes on")
	}
	put(`{"jsonrpc":"2.0","id":3,"method":"ping"}`)
	next(`"id":3`)
	put(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"wait"}}`)
	in.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a call outlives the conversation")
	}
}

// A client that stopped reading ends the server, though it keeps the input open.
func TestServeEndsWhenNothingCanBeWritten(t *testing.T) {
	old := progressEvery
	progressEvery = 10 * time.Millisecond
	defer func() { progressEvery = old }()
	s := Server{Name: "x", Timeout: time.Minute, Concurrent: true, Tools: []map[string]any{{"name": "wait"}},
		Call: func(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		}}
	inR, in := io.Pipe()
	defer in.Close()
	outR, out := io.Pipe()
	outR.Close()
	done := make(chan struct{})
	go func() { s.Serve(context.Background(), inR, out); close(done) }()
	_, _ = io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wait","_meta":{"progressToken":"p"}}}`+"\n")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the server waits for input nobody will send")
	}
}
