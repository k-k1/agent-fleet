//go:build contract

// The client layer (serveapi.go) against the REAL opencode binary on PATH. No model turn is sent.
//
//	go test -tags contract -run ServeAPI ./internal/agents/opencode/
package opencode

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestContractServeAPI(t *testing.T) {
	requireOpencode(t)
	home := t.TempDir()
	port := freePort(t)
	addr := "http://127.0.0.1:" + port
	t.Setenv(serveAddrEnv, addr)
	t.Setenv("HOME", home)
	password, err := newServePassword()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resetServeAuth("") })

	cmd := exec.Command("opencode", "serve", "--hostname", "127.0.0.1", "--port", port)
	cmd.Env = append(envWithHome(home), "OPENCODE_SERVER_USERNAME="+serveUser, "OPENCODE_SERVER_PASSWORD="+password)
	cmd.Dir = home
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	deadline := time.Now().Add(30 * time.Second)
	for !healthy(addr) {
		if time.Now().After(deadline) {
			t.Fatal("serve never became healthy through the production probe")
		}
		time.Sleep(300 * time.Millisecond)
	}
	// Every API request needs the password. (Paths it does not serve answer the web UI's static
	// HTML without auth, so only its own routes are asserted.)
	for _, p := range []string{"/api/info", "/api/event", "/api/session/active"} {
		res, err := http.Get(addr + p)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("unauthenticated GET %s = %d, want 401", p, res.StatusCode)
		}
	}

	dir := t.TempDir()
	id, err := serveCreateSession(addr, dir, "contract")
	if err != nil {
		t.Fatal(err)
	}
	if !serveSessionExists(addr, id) {
		t.Error("created session not found")
	}
	if serveSessionExists(addr, "ses_doesnotexist") {
		t.Error("a missing session reported as existing")
	}
	m, err := activeSessions(addr)
	if err != nil || len(m) != 0 {
		t.Errorf("idle daemon active list = %v, %v; want empty", m, err)
	}
	if serveSessionBusy(addr, id) {
		t.Error("idle session reported busy")
	}
	if err := serveAbort(addr, id); err != nil {
		t.Error(err)
	}

	// The event stream connects with auth and says hello.
	req, _ := http.NewRequest("GET", eventURL(addr), nil)
	res, err := sseClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("event stream = %d", res.StatusCode)
	}

	_ = os.Remove(servePasswordFile())
}

// The discard of a routed launch deletes its conversation after that server is gone
// (deleteConversationOffline): `session delete --standalone` has to work with no server running,
// and to say "Session not found" about a conversation that is not there.
func TestContractServeAPIOfflineDelete(t *testing.T) {
	requireOpencode(t)
	home := t.TempDir()
	for _, kv := range envWithHome(home) {
		if k, v, _ := strings.Cut(kv, "="); k == "HOME" || strings.HasPrefix(k, "XDG_") {
			t.Setenv(k, v)
		}
	}
	port := freePort(t)
	addr := "http://127.0.0.1:" + port
	t.Setenv(serveAddrEnv, addr)
	password, err := newServePassword()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resetServeAuth("") })
	cmd := exec.Command("opencode", "serve", "--hostname", "127.0.0.1", "--port", port)
	cmd.Env = append(os.Environ(), "OPENCODE_SERVER_USERNAME="+serveUser, "OPENCODE_SERVER_PASSWORD="+password)
	cmd.Dir = home
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	}
	t.Cleanup(stop)
	deadline := time.Now().Add(60 * time.Second)
	for !healthy(addr) {
		if time.Now().After(deadline) {
			t.Fatal("serve never became healthy")
		}
		time.Sleep(300 * time.Millisecond)
	}
	dir := t.TempDir()
	gone, err := serveCreateSession(addr, dir, "discard me")
	if err != nil {
		t.Fatal(err)
	}
	kept, err := serveCreateSession(addr, dir, "keep me")
	if err != nil {
		t.Fatal(err)
	}
	stop()

	began := time.Now()
	if err := deleteConversationOffline(gone); err != nil {
		t.Fatalf("opencode %s: %v", opencodeVersion(t), err)
	}
	t.Logf("offline delete took %v", time.Since(began).Round(100*time.Millisecond))
	if info, err := storeSessionByID(gone); !errors.Is(err, statusError(http.StatusNotFound)) {
		t.Errorf("the deleted conversation is still in the store: %+v, %v", info, err)
	}
	if info, err := storeSessionByID(kept); err != nil || info == nil {
		t.Errorf("the other conversation: %+v, %v", info, err)
	}
	if err := deleteConversationOffline(gone); err != nil {
		t.Errorf("opencode %s: a conversation that is gone must count as deleted: %v", opencodeVersion(t), err)
	}
}
