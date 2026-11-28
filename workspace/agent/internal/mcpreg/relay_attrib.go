package mcpreg

import (
	"context"
	"net"
	"net/http"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/listenports"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// CallerPID finds the process holding the CLI's end of a relayed connection: local is the
// relay's end, remote the CLI's. main sets it, because the lookup (routegw) lives in a package
// that imports this one; nil attributes nothing.
var CallerPID func(local, remote *net.TCPAddr) (int, bool)

// OpenCodeSessionIDMetaKey is OpenCode 2's per-call native session ID in params._meta.
const OpenCodeSessionIDMetaKey = "ai.opencode/sessionID"

// SharedOpenCodeCaller resolves a native ID for the peer PID against the Agent's slot mapping.
// Like CallerPID, it is set by main before the relay starts.
var SharedOpenCodeCaller func(ctx context.Context, pid int, id string) string

// SessionHoldsPID reports whether pid belongs to the runtime of the live session name (the
// process tree under its launch pane). main sets it; nil verifies nothing.
var SessionHoldsPID func(name string, pid int) bool

// procRoot is where callerSession reads a process's environment; a test points it elsewhere.
var procRoot = "/proc"

// attribSlots bounds the attribution lookups in flight. Each one scans /proc/net/tcp{,6} and
// every process's fd table, and the calls that reach it are already admitted (a slot in the held
// list), so a burst of them must not become a burst of scans: past the bound a call goes
// unattributed rather than waiting.
var attribSlots = make(chan struct{}, 4)

// callerSession names where a held call is shown, and says whether the Agent could vouch for
// that name. The CLI's process environment is preferred; the shared OpenCode daemon has no
// AF_SESSION_NAME, so its native ID is a lookup key for the Agent's own mapping.
//
// An environment name is the caller's claim: every session runs as the same user and can put any
// name there. It is verified only when the caller's process is in that live session's own
// process tree; an OpenCode name comes from the Agent's slot mapping and is verified already.
// Neither decides whether a call may be answered: that is the member's signed request alone (the
// answer route requires the member-origin mark).
func callerSession(r *http.Request, openCodeID string) (name string, verified bool) {
	if CallerPID == nil || r == nil {
		return "", false
	}
	select {
	case attribSlots <- struct{}{}:
		defer func() { <-attribSlots }()
	default:
		return "", false
	}
	local, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	remote, err := net.ResolveTCPAddr("tcp", r.RemoteAddr)
	if local == nil || err != nil {
		return "", false
	}
	pid, ok := CallerPID(local, remote)
	if !ok {
		return "", false
	}
	if name := listenports.SessionOfPID(procRoot, pid); session.ValidName(name) {
		return name, SessionHoldsPID != nil && SessionHoldsPID(name, pid)
	}
	if openCodeID != "" && SharedOpenCodeCaller != nil {
		name := SharedOpenCodeCaller(r.Context(), pid, openCodeID)
		return name, name != ""
	}
	return "", false
}
