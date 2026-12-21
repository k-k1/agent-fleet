package awsx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// A shell that arrived over Workspace SSH has none of the Agent's variables: sshd builds the
// session environment from scratch (PATH, HOME, LANG and its own), so af-aws-exec there has no
// CP address and no bridge token, and Sync answers ErrBridgeOff. That left the member's
// Settings profiles unknown (every profile then needs --account) and the Console unasked.
//
// The running Agent holds the bridge and its authenticated pull. It serves one request on a
// Unix socket in the state directory: "run Sync and tell me the result". No token and no CP
// address leave the Agent, and the result is the non-secret profile list af-aws-exec already
// uses. The socket is owner-only (0600 in the owner's directory) and the server checks the
// connecting uid with SO_PEERCRED, so the only callers are processes of this user, the same
// ones that can read ~/.aws and the state directory anyway. It is not a boundary between
// sessions of that user, and nothing here is described as one.

// localSyncSocket is the socket's file name under paths.AgentStateDir().
const localSyncSocket = "aws-sync.sock"

// maxSocketPath is the room sockaddr_un leaves for a path on Linux (108 bytes with the NUL).
const maxSocketPath = 107

// LocalSyncSocketPath is where the Agent serves LocalSync.
func LocalSyncSocketPath() string { return filepath.Join(paths.AgentStateDir(), localSyncSocket) }

// localSyncAnswer is the body of GET /sync: SyncResult and Sync's error, as text, because the
// caller only needs to tell "the bridge is off" from the rest.
type localSyncAnswer struct {
	Result    SyncResult `json:"result"`
	Error     string     `json:"error,omitempty"`
	BridgeOff bool       `json:"bridgeOff,omitempty"`
}

type peerUIDKey struct{}

// ServeLocalSync serves Sync on LocalSyncSocketPath until stop is called. A deployment with
// no bridge serves nothing (a stale socket from an earlier run is removed), so a caller finds
// no Agent to ask and keeps its own answer.
func ServeLocalSync() (stop func(), err error) {
	path := LocalSyncSocketPath()
	if !bridge.Configured() {
		removeStaleSocket(path)
		return func() {}, nil
	}
	if len(path) > maxSocketPath {
		return nil, fmt.Errorf("socket path is %d bytes, longer than a Unix socket allows: %s", len(path), path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := removeStaleSocket(path); err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /sync", handleLocalSync)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, peerUIDKey{}, peerUID(c))
		},
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("aws local sync: %v", err)
		}
	}()
	return func() {
		_ = srv.Close()
		_ = os.Remove(path)
	}, nil
}

// removeStaleSocket removes what an earlier Agent left at path. Only a socket is removed:
// anything else there is not ours to delete.
func removeStaleSocket(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil
	}
	if fi.Mode()&fs.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket", path)
	}
	return os.Remove(path)
}

// peerUID is the uid of the process at the other end of c, as the kernel recorded it at
// connect time; -1 when it cannot be read.
func peerUID(c net.Conn) int {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return -1
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return -1
	}
	uid := -1
	_ = raw.Control(func(fd uintptr) {
		if cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); err == nil {
			uid = int(cred.Uid)
		}
	})
	return uid
}

// localSyncTimeout bounds one request for the profiles: a CP call of ten seconds behind the one
// sync the slot admits. A variable for tests.
var localSyncTimeout = 30 * time.Second

// localSyncSlot admits one local sync at a time. Sync holds the config lock across a CP call, so
// every sync a socket client started and then abandoned (Ctrl-C, a timeout) would otherwise stay
// queued in the Agent for the lock; a later, good caller would wait behind them and give up.
// A caller still in the queue when its request ends leaves it at once.
var localSyncSlot = make(chan struct{}, 1)

// agentSyncFailed is what a socket client is told when Sync failed in the Agent. The detail
// (a CP address and the transport's own words, say) stays in the Agent's log: the answer ends up
// on the SSH shell's stderr.
const agentSyncFailed = "the Agent could not pull the profiles from Settings (the reason is in the Agent's log)"

func handleLocalSync(w http.ResponseWriter, r *http.Request) {
	if uid, _ := r.Context().Value(peerUIDKey{}).(int); uid != os.Getuid() {
		http.Error(w, "not this user", http.StatusForbidden)
		return
	}
	select {
	case localSyncSlot <- struct{}{}:
		defer func() { <-localSyncSlot }()
	case <-r.Context().Done():
		return
	}
	res, err := SyncContext(r.Context())
	if r.Context().Err() != nil {
		return // nobody is waiting for the answer
	}
	ans := localSyncAnswer{Result: res, BridgeOff: errors.Is(err, ErrBridgeOff)}
	if err != nil && !ans.BridgeOff {
		log.Printf("aws local sync: %v", err)
		ans.Error = agentSyncFailed
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ans)
}

// ErrAgentNoAnswer is SyncViaAgent's error when an Agent is there but did not answer in time or
// answered with something unusable. It is not "no bridge": the caller must not treat the
// Settings as absent.
var ErrAgentNoAnswer = errors.New("the Agent did not answer the request for the profiles from Settings in time")

// SyncViaAgent is Sync asked of the running Agent, for a process that has no bridge of its own
// (a shell that arrived over Workspace SSH). ok is false only when there is no Agent to ask: no
// socket, one that is not this user's, or nobody listening; the caller then keeps Sync's own
// answer. When ok is true, err is what Sync returned in the Agent (ErrBridgeOff included), or
// ErrAgentNoAnswer when the Agent was reached and did not answer, which is not the same as no
// bridge.
func SyncViaAgent() (res SyncResult, ok bool, err error) {
	path := LocalSyncSocketPath()
	fi, lerr := os.Lstat(path)
	if lerr != nil || fi.Mode()&fs.ModeSocket == 0 || fi.Mode().Perm()&0o077 != 0 {
		return SyncResult{}, false, nil
	}
	if st, isStat := fi.Sys().(*syscall.Stat_t); !isStat || int(st.Uid) != os.Getuid() {
		return SyncResult{}, false, nil
	}
	var connected atomic.Bool
	client := &http.Client{
		Timeout: localSyncTimeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				c, derr := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", path)
				if derr == nil {
					connected.Store(true)
				}
				return c, derr
			},
			DisableKeepAlives: true,
		},
	}
	resp, rerr := client.Get("http://agent/sync")
	if rerr != nil {
		if !connected.Load() {
			return SyncResult{}, false, nil
		}
		return SyncResult{}, true, ErrAgentNoAnswer
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		return SyncResult{}, false, nil
	}
	var ans localSyncAnswer
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&ans) != nil {
		return SyncResult{}, true, ErrAgentNoAnswer
	}
	switch {
	case ans.BridgeOff:
		err = ErrBridgeOff
	case ans.Error != "":
		err = errors.New(ans.Error)
	}
	return ans.Result, true, err
}
