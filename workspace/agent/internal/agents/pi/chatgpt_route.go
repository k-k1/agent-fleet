package pi

import (
	"context"
	"net/http"
	"path/filepath"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/credbind"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/modelfallback"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

type chatGPTRegistration struct {
	authFile string
	bound    agents.RouteSelection
}

func checkChatGPTRoute(ctx context.Context, sel agents.RouteSelection, model string) (chatGPTRegistration, *agents.RouteRefusal) {
	refuse := func(message string) (chatGPTRegistration, *agents.RouteRefusal) {
		return chatGPTRegistration{}, &agents.RouteRefusal{
			Status: http.StatusConflict, Code: routes.CodeRouteUnavailable, Message: message,
		}
	}
	if !chatGPTPreviewEnabled() {
		return refuse("The Pi ChatGPT preview is disabled on this workspace")
	}
	if model != modelfallback.PiOpenAIPreview {
		return chatGPTRegistration{}, &agents.RouteRefusal{
			Status: http.StatusBadRequest, Code: routes.CodeRouteModel, Message: "Select GPT-6 Luna for this Pi route",
		}
	}
	if ctx.Err() != nil {
		return refuse("Pi's ChatGPT registration is not available")
	}
	root := loginRoot()
	dir, err := activePiRegistrationDir(root)
	if err != nil {
		return refuse("Sign in to Pi ChatGPT in Settings → Connections")
	}
	if dir == root {
		return refuse("Sign in again to Pi ChatGPT to enable Managed sessions")
	}
	id, err := readRegistration(dir)
	if err != nil || ctx.Err() != nil {
		return refuse("Pi's ChatGPT registration is not available")
	}
	binding := credbind.Account(chatGPTLoginSlot, id)
	if binding == "" || (sel.Connection != "" && sel.Connection != binding) {
		return refuse("Pi's ChatGPT registration changed; start a new session on the current connection")
	}
	return chatGPTRegistration{
		authFile: filepath.Join(dir, "auth.json"),
		bound:    agents.RouteSelection{Route: routes.RouteChatGPTSubscription, Connection: binding},
	}, nil
}
