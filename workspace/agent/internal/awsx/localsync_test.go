package awsx

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// localSyncRig is a short HOME (the socket path has to fit sockaddr_un), a CP that lists one
// profile and this process's bridge environment.
func localSyncRig(t *testing.T) (cpURL string) {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "afls")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(profilesVersionHeader, profilesVersion)
		json.NewEncoder(w).Encode(map[string]any{"profiles": []Profile{prof("prod")}})
	}))
	t.Cleanup(cp.Close)
	t.Setenv("AF_CP_BASE_URL", cp.URL)
	t.Setenv("AF_AWS_PROFILES_TOKEN", "tok")
	return cp.URL
}

// A caller gets the Agent's Sync over the socket: the profiles, and neither a token nor the CP's
// address.
func TestLocalSyncAnswersOverTheSocket(t *testing.T) {
	localSyncRig(t)
	stop, err := ServeLocalSync()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	fi, err := os.Stat(LocalSyncSocketPath())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket = %v, %v; want mode 0600", fi, err)
	}
	// The caller here shares the Agent's environment; the one that lacks it is the wrapper process
	// of aws_exec_ssh_test.go in the main package.
	res, ok, err := SyncViaAgent()
	if !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if _, listed := res.Settings["prod"]; !listed || !res.Fetched || len(res.Exported) != 1 {
		t.Fatalf("result = %+v", res)
	}
	stop()
	if _, err := os.Lstat(LocalSyncSocketPath()); err == nil {
		t.Fatal("the socket outlived the Agent's stop")
	}
	if _, ok, _ := SyncViaAgent(); ok {
		t.Fatal("an Agent answered after it stopped")
	}
}

// With no bridge in the Agent either, nothing is served and a stale socket is removed, so a
// caller keeps ErrBridgeOff instead of waiting on a dead one.
func TestLocalSyncServesNothingWithoutABridge(t *testing.T) {
	localSyncRig(t)
	path := LocalSyncSocketPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	stale, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	stale.Close() // leaves the socket file behind
	t.Setenv("AF_AWS_PROFILES_TOKEN", "")
	stop, err := ServeLocalSync()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err := os.Lstat(path); err == nil {
		t.Fatal("a stale socket was left in place")
	}
	if _, ok, _ := SyncViaAgent(); ok {
		t.Fatal("an Agent answered with no bridge")
	}
}

// The answer is only taken from a socket that is this user's alone.
func TestSyncViaAgentRefusesASocketOthersCouldHaveMade(t *testing.T) {
	localSyncRig(t)
	stop, err := ServeLocalSync()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for name, mode := range map[string]os.FileMode{"group-writable": 0o660, "world-readable": 0o644} {
		if err := os.Chmod(LocalSyncSocketPath(), mode); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := SyncViaAgent(); ok {
			t.Errorf("%s socket was trusted", name)
		}
	}
	if err := os.Chmod(LocalSyncSocketPath(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := SyncViaAgent(); !ok {
		t.Fatal("the Agent's own socket was refused")
	}
}

// Something that is not a socket at the path is not the Agent's to delete.
func TestServeLocalSyncKeepsAFileThatIsNotASocket(t *testing.T) {
	localSyncRig(t)
	path := LocalSyncSocketPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ServeLocalSync(); err == nil {
		t.Fatal("served over a regular file")
	}
	if b, _ := os.ReadFile(path); string(b) != "mine" {
		t.Fatalf("the file was changed: %q", b)
	}
}

// What the Agent could not do is reported, not hidden: the caller prints it as it prints its own.
func TestSyncViaAgentCarriesTheAgentsError(t *testing.T) {
	localSyncRig(t)
	t.Setenv("AF_CP_BASE_URL", "http://127.0.0.1:1") // nothing listens, and no cache yet
	stop, err := ServeLocalSync()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	res, ok, err := SyncViaAgent()
	if !ok || err == nil || errors.Is(err, ErrBridgeOff) || res.Fetched {
		t.Fatalf("ok=%v err=%v res.Fetched=%v", ok, err, res.Fetched)
	}
}
