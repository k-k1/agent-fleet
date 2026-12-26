package opencode

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// What a restricted launch on opencode.ai is judged on is read from the shared serve: whether an
// account is signed in (oauthCached), and for a launch that names no model what the directory
// offers (default_model.go). Neither read starts a serve, and under a restriction every launch
// that would start one is refused for want of those reads, so a Workspace that has just started
// could never launch again. PrepareLaunchEvidence is the step that breaks the circle: it starts the
// serve through the ordinary gate (Ensure) and waits until both reads can answer.

// prepareServe starts or reuses the shared serve and returns once the account view its start drops
// has been dropped, so a reading made afterwards stays current. A seam for tests.
var prepareServe = func(ctx context.Context) (addr string, err error) {
	addr, _, err = Serve().Ensure()
	if err != nil {
		return "", err
	}
	return addr, Serve().waitAccountDropped(ctx)
}

// accountPoll is the gap between two account reads while a serve that has just started registers
// its integrations. A variable for tests.
var accountPoll = 100 * time.Millisecond

// errAccountUnread is why a launch could not be prepared although the serve is up.
var errAccountUnread = errors.New("opencode serve did not report the state of the opencode.ai account in time")

var _ agents.LaunchEvidencePreparer = agentImpl{}

// PrepareLaunchEvidence implements agents.LaunchEvidencePreparer.
func (agentImpl) PrepareLaunchEvidence(ctx context.Context, m session.Meta) error {
	if !servePaysFor(m.Model) {
		return nil
	}
	settle := strings.TrimSpace(m.Model) == "" && m.Dir != "" && m.DriverKind() == session.DriverManaged
	if !settle && accountFresh() {
		return nil
	}
	real := ""
	if settle {
		var ok bool
		if real, ok = realDir(m.CWD()); !ok {
			return fmt.Errorf("the working directory %s cannot be read", m.CWD())
		}
	}
	// A demand while it is being read, like the launch record's own read (launch_hold.go).
	release := holdServeForLaunch()
	defer release()
	addr, err := prepareServe(ctx)
	if err != nil {
		return err
	}
	if settle {
		// The first request for a directory starts its instance, which outlasts the launch budget
		// on a cold serve: ResolveDefaultLaunch must find it settled.
		if err := waitDirectorySettled(ctx, addr, real); err != nil {
			return err
		}
	}
	// Last: the reading expires (oauthStatusTTL), and the judgement that follows needs it current.
	return waitAccountRead(ctx)
}

// servePaysFor reports whether the payer of a launch on model ("" for none named) is something
// only the serve can tell and the policy could allow: a model of opencode.ai's own providers, on a
// billing choice that uses them, under a policy that allows a route that model may run on.
// Anything else must not start a serve that could not change the answer, and with no restriction
// nothing is judged.
func servePaysFor(model string) bool {
	pref := UsagePref()
	p, restricted := policyRestriction()
	if !restricted || pref == UsageOff || pref == UsageOwn {
		return false
	}
	prov := ""
	if model = strings.TrimSpace(model); model != "" {
		var ok bool
		if prov, _, ok = splitModel(model); !ok || prov != "opencode" && prov != "opencode-go" {
			return false
		}
	}
	payers := []string{routes.RouteOpencodeAccount}
	if prov != "opencode-go" {
		payers = append(payers, routes.RouteOpencodeZen)
	}
	if prov != "opencode" && pref != UsageFree { // the free choice drops the key Go needs (keyEnv)
		payers = append(payers, routes.RouteOpencodeGo)
	}
	return slices.ContainsFunc(payers, p.Allows)
}

// accountMargin is how much life an account view needs left for the judgement that follows a
// preparation to still find it current (oauthCached): the launch budget and some scheduling.
const accountMargin = 2 * time.Second

// accountFresh reports whether the account view is known and outlives accountMargin. It starts no
// refresh.
func accountFresh() bool {
	oauthMu.Lock()
	defer oauthMu.Unlock()
	age, ok := accountAgeLocked()
	return ok && oauthCache.known && age < oauthStatusTTL-accountMargin
}

// waitAccountRead returns once the account view is fresh. A serve that has just started answers
// data:null until its integrations are registered, which is no reading (oauthStatus).
//
// A view about to expire is waited out, never invalidated: that says the account may have changed,
// and until the next reading input to a live session is then refused and a keyed serve looks stale
// (oauthHeld), which would disturb sessions that have nothing to do with this launch.
func waitAccountRead(ctx context.Context) error {
	for {
		if ctx.Err() != nil { // oauthStatus does not take ctx
			return errAccountUnread
		}
		oauthStatus()
		if accountFresh() {
			return nil
		}
		select {
		case <-ctx.Done():
			return errAccountUnread
		case <-time.After(accountPoll):
		}
	}
}

// waitAccountDropped returns once the daemon now up has expired the account view of the one before
// it (readAccountAfterPublish): a reading made earlier would be thrown away under the caller.
func (s *Supervisor) waitAccountDropped(ctx context.Context) error {
	s.mu.Lock()
	dropped := s.accountDropped
	s.mu.Unlock()
	if dropped == nil {
		return nil
	}
	select {
	case <-dropped:
		return nil
	case <-ctx.Done():
		return errAccountUnread
	}
}
