// Package sessionlimit is the Agent's copy of the member's concurrent-session limit.
//
//	Agent ──(AF_SESSION_LIMIT_TOKEN)──▶ CP GET /internal/session-limit   (every minute)
//
// The Control Plane owns the number (the member's own, else the tenant's; 0 where none applies,
// the native runtime included). The Agent judges with it because only the Agent sees the starts
// that sessions make.
//
// Unknown is no limit: a Control Plane from before this endpoint, one that cannot be reached, and
// a deployment with no bridge all leave starts as they were, as the Control Plane's own check
// does when it cannot count. A failed pull keeps the last answer.
package sessionlimit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cpurl"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
)

// EnvToken is the bridge credential the CP injects.
const EnvToken = "AF_SESSION_LIMIT_TOKEN"

const bridgePath = "/internal/session-limit"

var (
	pollInterval = time.Minute
	pullTimeout  = 3 * time.Second
	// retryAfter spaces the pulls a start asks for, so a CP that does not answer costs one
	// start its timeout and not every one.
	retryAfter = 10 * time.Second
)

var errBridgeOff = errors.New("no session limit bridge in this deployment")

// pullMu lets one pull run at a time: a start that finds one under way waits for its answer, and an
// older answer cannot land after a newer one.
var pullMu sync.Mutex

var state struct {
	mu        sync.Mutex
	token     string
	limit     int
	known     bool
	attempted time.Time
}

// captureToken takes the token out of the environment: no CLI the Agent starts has a use for it.
func captureToken() string {
	state.mu.Lock()
	defer state.mu.Unlock()
	if v := os.Getenv(EnvToken); v != "" {
		state.token = v
		_ = os.Unsetenv(EnvToken)
	}
	return state.token
}

// Start pulls at boot and every minute. The first pull is in the goroutine too: boot must not
// wait on the CP.
func Start() {
	captureToken()
	go func() {
		pullIf("agent boot", nil)
		for range time.Tick(pollInterval) {
			pullIf("poll", nil)
		}
	}()
}

// pullIf pulls unless want says there is no need, asked once no other pull is under way.
func pullIf(why string, want func() bool) {
	pullMu.Lock()
	defer pullMu.Unlock()
	if want != nil && !want() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), pullTimeout)
	defer cancel()
	if err := refreshLocked(ctx); err != nil && !errors.Is(err, errBridgeOff) {
		log.Printf("session limit (%s): %v (keeping the last answer)", why, err)
	}
}

func snapshot() (limit int, known bool, sinceAttempt time.Duration) {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.limit, state.known, time.Since(state.attempted)
}

// Refresh asks the CP once. An error leaves the copy untouched.
func Refresh(ctx context.Context) error {
	pullMu.Lock()
	defer pullMu.Unlock()
	return refreshLocked(ctx)
}

func refreshLocked(ctx context.Context) error {
	base, token := cpurl.Request(), captureToken()
	if base == "" || token == "" {
		return errBridgeOff
	}
	state.mu.Lock()
	state.attempted = time.Now()
	state.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+bridgePath, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := redirectpolicy.Client(0).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// The body of a refusal is not quoted: an older CP's or a proxy's page does not belong in the
	// Agent's log.
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("CP session limit answered %d", resp.StatusCode)
	}
	// A body cut off in transit can still parse up to the cut, so a read error keeps the copy.
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return fmt.Errorf("CP session limit response was not read: %w", err)
	}
	var wire struct {
		Limit *int `json:"limit"`
	}
	// A body without the number is not "no limit": a proxy's page must not lift one.
	if err := json.Unmarshal(body, &wire); err != nil || wire.Limit == nil || *wire.Limit < 0 {
		return errors.New("CP session limit response has no limit")
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.limit, state.known = *wire.Limit, true
	return nil
}

// Current is the limit to judge a start by, 0 for none or unknown. An Agent that has no answer
// yet (just started) asks now, or waits for the pull that is under way.
func Current() int {
	if limit, known, _ := snapshot(); known {
		return limit
	}
	pullIf("first start", func() bool {
		_, known, since := snapshot()
		return !known && since >= retryAfter
	})
	limit, _, _ := snapshot()
	return limit
}

// Latest is Current after asking again, for a start about to be refused: a limit raised a moment
// ago must not refuse it.
func Latest() int {
	pullIf("refusal", func() bool {
		_, _, since := snapshot()
		return since >= time.Second
	})
	limit, _, _ := snapshot()
	return limit
}

// Reset forgets the copy and the token, for tests.
func Reset() {
	state.mu.Lock()
	defer state.mu.Unlock()
	state.token, state.limit, state.known, state.attempted = "", 0, false, time.Time{}
}
