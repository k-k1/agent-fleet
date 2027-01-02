// Package assistsrc is the Assistant's MCP sources (ADR 0159 decision 7): a server, a tool and
// fixed arguments the member ran once by hand and saved, which the Agent reads again without a
// model. A model chooses a server's tools and arguments only in a reading plan (plan.go), from
// the server's definitions and the member's words. What a server answers is
// untrusted text that stays on the Agent: nothing of it goes into a log, an error or a
// notification. The limits are those of ADR 0133 §8.
package assistsrc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpc"
)

// Budget of ADR 0133 §8, fixed.
const (
	maxResult  = 256 << 10 // bytes of one result: its text and its structured form together
	maxMessage = 4 << 20   // bytes of one message of the handshake (tools/list included)
	// maxCallMessage bounds what is read for a tools/call: a result at its limit with every byte
	// escaped as JSON may spell it (\u003c, six for one), and the envelope.
	maxCallMessage = 6*maxResult + 64<<10
	maxFailures    = 5
	minInterval    = time.Minute
	maxRecords     = 20
	maxSources     = 10
)

// callTimeout bounds the handshake, and again the call. A var for the tests, as switchPoll is.
var callTimeout = 10 * time.Second

// switchPoll is how often a call in flight looks at the tenant switch. A var for the tests.
var switchPoll = 500 * time.Millisecond

// The reasons a call, a save or a source can end on. They are the only words about a server that
// leave this package: its own messages are never passed on.
const (
	ReasonTenantOff   = "tenant_off"
	ReasonUnavailable = "server_unavailable" // removed, disabled, not offered to assistants or not signed in
	ReasonServer      = "server_changed"
	ReasonSignIn      = "signin_changed"
	ReasonTool        = "tool_changed"
	ReasonNoTool      = "tool_missing"
	ReasonWrites      = "tool_writes"
	ReasonUndeclared  = "read_only_not_stated"
	ReasonConfirm     = "confirmation"
	ReasonTimeout     = "timeout"
	ReasonTooLarge    = "too_large"
	ReasonToolError   = "tool_error"
	ReasonFailed      = "call_failed"
	ReasonPaused      = "paused"
	ReasonTooSoon     = "too_soon"
	ReasonBusy        = "busy"
	ReasonLocal       = "local_server"
	ReasonHeaderKey   = "key_in_header"
	ReasonDailyPaused = "assistant_paused" // the member paused what the Assistant starts by itself
)

// Failure is an error made of one of the reasons above and nothing else.
type Failure string

func (f Failure) Error() string { return "assistant source: " + string(f) }

func reasonOf(err error) string {
	var f Failure
	switch {
	case errors.As(err, &f):
		return string(f)
	case errors.Is(err, mcpc.ErrConfirmation):
		return ReasonConfirm
	case errors.Is(err, mcpc.ErrToolList):
		return ReasonTool
	case errors.Is(err, mcpc.ErrTooLarge):
		return ReasonTooLarge
	case errors.Is(err, context.DeadlineExceeded):
		return ReasonTimeout
	}
	return ReasonFailed
}

func digest(parts ...[]byte) string {
	h := sha256.New()
	for _, p := range parts {
		var n [8]byte
		for i, l := 0, len(p); i < 8; i, l = i+1, l>>8 {
			n[i] = byte(l)
		}
		h.Write(n[:])
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// identity names one saved call, so that the same id under another one is another record.
func identity(serverID, tool string, args json.RawMessage) string {
	return digest([]byte(serverID), []byte(tool), args)
}

// canonical is v re-marshalled with sorted keys, numbers kept as written.
func canonical(raw json.RawMessage) ([]byte, error) {
	v, err := decode(raw)
	if err != nil {
		return nil, err
	}
	return encode(v)
}
