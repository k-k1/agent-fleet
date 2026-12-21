package pi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/modelfallback"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

const executable = "/usr/local/lib/agent-fleet/pi/node_modules/.bin/pi"
const geminiModel = modelfallback.PiGeminiPreview
const previewEnv = "AF_PI_GEMINI_PREVIEW"

type agentImpl struct{}

func New() agents.Agent { return agentImpl{} }

func (agentImpl) Kind() string { return session.KindPi }
func (agentImpl) Caps() agents.Caps {
	return agents.Caps{ManagedOnly: true, CanTranscript: true, MCPClient: agents.TriNo}
}

func (agentImpl) BuildLaunch(session.Meta, agents.LaunchOpts) (agents.LaunchPlan, error) {
	return agents.LaunchPlan{}, errors.New("Pi requires a Managed session")
}

func (agentImpl) WireLive(m session.Meta, alive bool) agents.LiveInfo {
	li := agents.LiveInfo{Resumable: session.DirExists(m.CWD())}
	if alive {
		sid := session.UUID(m.Dir, m.Name)
		li.State = status.EffectiveModal(sid, status.LiveState(sid))
	}
	return li
}

func (agentImpl) ClearResume(sid string) {
	if dir, ok := slotDir(sid); ok {
		_ = os.Remove(filepath.Join(dir, "conversation.json"))
	}
}

func (agentImpl) PurgeSlot(m session.Meta, trashed []session.Meta) {
	store := openStore(m)
	for _, other := range trashed {
		if openStore(other) == store {
			return
		}
	}
	_ = os.RemoveAll(store.dir)
}

func (agentImpl) Transcript(m session.Meta) (agents.TranscriptData, bool) {
	t, _ := openStore(m).readTurns(false)
	t.DurableQueue = true
	if h, ok := lifecycle.Get(m.Name); ok {
		h.mu.Lock()
		t.QueuedItems, t.Discards = h.queueItemsLocked(), h.q.Discards()
		h.mu.Unlock()
	} else {
		t.QueuedItems = agents.DurableQueueItems(m.Name)
	}
	for _, item := range t.QueuedItems {
		t.Queued = append(t.Queued, item.Text)
	}
	return t, true
}

func (agentImpl) UsageTurns(m session.Meta) []transcript.Turn {
	t, _ := (agentImpl{}).SettleUsage(m)
	return t
}

func (agentImpl) SettleUsage(m session.Meta) ([]transcript.Turn, bool) {
	t, err := openStore(m).readTurns(true)
	return t.Turns, err == nil || errors.Is(err, os.ErrNotExist)
}

func (a agentImpl) UsageSource(m session.Meta) (agents.UsageSource, bool) {
	return agents.UsageSource{Turns: func() ([]transcript.Turn, bool) { return a.SettleUsage(m) }}, true
}

func (agentImpl) UsageMeasured() string { return usagex.MeasuredExact }
func (agentImpl) NoHeadlessChat()       {}

func (agentImpl) InstructionsUnsupported() string { return "not_wired" }

func (agentImpl) MigratesPositionalUsage() {}

// MoveTarget refuses a handoff while the Managed runtime disables file tools.
func (agentImpl) MoveTarget() agents.MoveTargetState { return agents.MoveTargetCannotRead }

func (agentImpl) Routes() []string       { return []string{routes.RouteGeminiAPI} }
func (agentImpl) RequiresExplicitRoute() {}

func (a agentImpl) OfferedRoutes() []string {
	if !previewEnabled() {
		return nil
	}
	return a.Routes()
}

func previewEnabled() bool { return os.Getenv(previewEnv) == "1" }

func (agentImpl) RouteOwnsModels(route string) bool {
	return route == routes.RouteGeminiAPI
}

func (agentImpl) ListModels(agents.ModelQuery) agents.ModelListing {
	if !previewEnabled() {
		return agents.ModelListing{Enumerated: -1}
	}
	return agents.ModelListing{Models: []agents.ModelChoice{
		{ID: geminiModel, Label: "Gemini 4 Hydrogen", Provider: "google"},
	}, Enumerated: -1}
}

func (agentImpl) UsableRoutes() []string {
	if _, err := os.Stat(executable); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, err := selectedKey(ctx, agents.RouteSelection{Route: routes.RouteGeminiAPI}); err == nil {
			return []string{routes.RouteGeminiAPI}
		}
	}
	return nil
}

func (agentImpl) ConnectionStatus(in agents.StatusInputs) map[string]any {
	_, err := os.Stat(executable)
	_, variable := geminiAPI.provider()
	supported := err == nil && previewEnabled()
	connected := supported && in.Secrets != nil && strings.TrimSpace(in.Secrets.Opencode[variable]) != ""
	return map[string]any{"supported": supported, "connected": connected}
}

// Pi requires an explicit selection. ResolveLaunch therefore has no implicit route to report.
func (agentImpl) ResolveLaunch(session.Meta) routes.Launch { return routes.Launch{} }

func selectedKey(ctx context.Context, sel agents.RouteSelection) (memberAPIKey, error) {
	if sel.Route != routes.RouteGeminiAPI {
		return memberAPIKey{}, &agents.RouteRefusal{
			Status: http.StatusBadRequest, Code: routes.CodePolicyRequired, Message: "Select the Gemini API route for Pi",
		}
	}
	if !previewEnabled() {
		return memberAPIKey{}, &agents.RouteRefusal{
			Status: http.StatusConflict, Code: routes.CodeRouteUnavailable,
			Message: "Pi's Gemini API preview is disabled on this workspace",
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	stored, err := secrets.LoadContext(ctx)
	if err != nil {
		return memberAPIKey{}, errors.New("Pi could not read the Gemini connection")
	}
	return keyFromStore(stored, sel)
}

func keyFromStore(stored *secrets.Data, sel agents.RouteSelection) (memberAPIKey, error) {
	_, variable := geminiAPI.provider()
	if strings.TrimSpace(stored.Opencode[variable]) == "" {
		return memberAPIKey{}, &agents.RouteRefusal{
			Status: http.StatusConflict, Code: routes.CodeRouteUnavailable, Message: "Add a Gemini API key in Settings → Connections",
		}
	}
	return memberAPIKey{Route: geminiAPI, Key: strings.TrimSpace(stored.Opencode[variable]), BoundConnection: sel.Connection}, nil
}

func checkedKey(ctx context.Context, sel agents.RouteSelection, model string) (memberAPIKey, agents.RouteSelection, *agents.RouteRefusal) {
	key, err := selectedKey(ctx, sel)
	if err != nil {
		var refusal *agents.RouteRefusal
		if !errors.As(err, &refusal) {
			refusal = &agents.RouteRefusal{Status: http.StatusConflict, Code: routes.CodeRouteUnavailable, Message: err.Error()}
		}
		return memberAPIKey{}, sel, refusal
	}
	if model != geminiModel {
		return memberAPIKey{}, sel, &agents.RouteRefusal{
			Status: http.StatusBadRequest, Code: routes.CodeRouteModel, Message: "Select Gemini 4 Hydrogen for Pi",
		}
	}
	bound, err := key.bind(model, false)
	if err != nil {
		return memberAPIKey{}, sel, &agents.RouteRefusal{
			Status: http.StatusConflict, Code: routes.CodeRouteUnavailable, Message: err.Error(),
		}
	}
	return key, bound, nil
}

func (agentImpl) CheckRoute(ctx context.Context, sel agents.RouteSelection, model string) *agents.RouteRefusal {
	_, _, ref := checkedKey(ctx, sel, model)
	if ref != nil {
		return ref
	}
	if _, err := os.Stat(executable); err != nil {
		return &agents.RouteRefusal{
			Status: http.StatusConflict, Code: routes.CodeRouteUnavailable,
			Message: "Pi is not installed in this workspace image",
		}
	}
	return nil
}

func (agentImpl) BindRoute(sel agents.RouteSelection) (agents.RouteSelection, *agents.RouteRefusal) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, bound, refusal := checkedKey(ctx, sel, geminiModel)
	return bound, refusal
}

func (agentImpl) ApplyRoute(m session.Meta, sel agents.RouteSelection) (agents.RoutePlan, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if ref := (agentImpl{}).CheckRoute(ctx, sel, m.Model); ref != nil {
		return agents.RoutePlan{}, ref
	}
	// The runtime passes the key directly to its own child.
	return agents.RoutePlan{}, nil
}

func (agentImpl) ResolveRoute(session.Meta, agents.TurnInfo) agents.ResolvedRoute {
	// UsageTurns reads the immutable route captured when the native child launched.
	return agents.ResolvedRoute{}
}

func (agentImpl) RouteHeld(m session.Meta) *agents.RouteRefusal {
	if m.Route == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return (agentImpl{}).CheckRoute(ctx, *m.Route, m.Model)
}
