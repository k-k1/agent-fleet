package sessionx

import (
	"log"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// launchResolveBudget bounds how long a create, fork or recreate waits for its launch record
// (routes.Observe): past it the session is recorded as unresolved and starts as it always did.
var launchResolveBudget = routes.ObserveBudget

// withinBudget is routes.Observe under launchResolveBudget.
func withinBudget(what string, f func() routes.Launch) (routes.Launch, bool) {
	return routes.Observe(launchResolveBudget, what, f)
}

// launchRouteOf is the launch-time record of a session being created now (ADR 0138 D11): the
// route it runs on and the binding of the credential behind it. An explicit selection is its own
// record (launchOfSelection); with none, the kind resolves its current login mode
// (agents.CredentialResolver). nil for a kind that runs no model (shell, ssm).
//
// Called at create, fork and recreate, and moved by a consented route switch. A resume never
// re-resolves: re-reading today's credential for an existing session could change who pays
// (D11), so a session created before the record existed keeps none.
//
// The check, nil for most records, goes to confirmLaunchRecord once the session has started.
func launchRouteOf(m session.Meta) (*routes.Launch, agents.LaunchCheck) {
	a, ok := RegisteredAgent(NormalizeKind(m.Kind))
	if m.Route != nil {
		return launchOfSelection(a, *m.Route.Normalize()), nil
	}
	if !ok {
		return nil, nil
	}
	if cr, ok := a.(agents.CredentialResolver); ok {
		start := time.Now() // the one budget both resolvers share
		var check agents.LaunchCheck
		l, answered := withinBudget(m.Kind+" ResolveLaunch", func() routes.Launch {
			l := cr.ResolveLaunch(m)
			if dr, ok := a.(agents.DefaultLaunchResolver); ok && l.Route == "" && strings.TrimSpace(m.Model) == "" {
				l, check = dr.ResolveDefaultLaunch(m, start)
			}
			return l
		})
		if !answered {
			return &l, nil // the late worker may still be writing check
		}
		return &l, check
	}
	return nil, nil
}

// judgedOr is the launch record of m: judged, the resolution the credential policy judged it on,
// when it resolved one, else launchRouteOf. A record that differed from what was judged would let a
// login changed in between pass under the old one's permission. check is judged's own, ignored
// when judged is nil.
func judgedOr(judged *routes.Launch, check agents.LaunchCheck, m session.Meta) (*routes.Launch, agents.LaunchCheck) {
	if judged != nil {
		l := *judged
		return &l, check
	}
	return launchRouteOf(m)
}

// confirmLaunchRecord runs after m's Managed session has started and before m is published or
// sent anything. A check that no longer holds drops the record to "cannot tell": it was read from
// something the session is not known to have started on, and under a restriction that leaves
// nothing that proves the route. The policy is read again either way, since it can have changed
// while the session started. A refusal means the caller stops the session. nil check: nothing to
// confirm.
func confirmLaunchRecord(m *session.Meta, check agents.LaunchCheck) *agents.RouteRefusal {
	if check == nil {
		return nil
	}
	held := check()
	if !held {
		log.Printf("launch route: %s: could not confirm that the %s server its record was read from is the one it started on; recorded as unresolved", m.Name, m.Kind)
		m.LaunchRoute = &routes.Launch{}
	}
	if ref := policyGate(); ref != nil {
		return ref
	}
	p, restricted := restrictingPolicy()
	switch {
	case !restricted:
		return nil
	case !held:
		return requiredRefusal(m.Kind, p, "the server its default model was proven on could not be confirmed after it started; try again")
	case !p.Allows(m.LaunchRoute.Route):
		return forbiddenRefusal(m.Kind, m.LaunchRoute.Route, p)
	}
	return nil
}

// launchOfSelection is the record of an explicit selection: its route, and the binding the
// kind's agents.LaunchBinder gives it when it handles the route (authoritative, "" included),
// else the bound connection BindRoute stored. A binder past the budget leaves the binding
// unproven: the stored connection may be the very form it exists to replace.
func launchOfSelection(a agents.Agent, sel routes.Selection) *routes.Launch {
	l := &routes.Launch{Route: sel.Route, Binding: sel.Connection}
	lb, ok := a.(agents.LaunchBinder)
	if !ok {
		return l
	}
	type answer struct {
		binding string
		handled bool
	}
	ch := make(chan answer, 1)
	go func() {
		b, h := lb.LaunchBinding(sel)
		ch <- answer{b, h}
	}()
	t := time.NewTimer(launchResolveBudget)
	defer t.Stop()
	select {
	case got := <-ch:
		if got.handled {
			l.Binding = got.binding
		}
	case <-t.C:
		log.Printf("launch route: %s LaunchBinding did not answer within %v; binding recorded as unproven", sel.Route, launchResolveBudget)
		l.Binding = ""
	}
	return l
}
