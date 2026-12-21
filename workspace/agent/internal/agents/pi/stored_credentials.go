package pi

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/credbind"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

func piLoginState(context.Context) ([]string, string, agents.LoginState) {
	id, err := readRegistration(loginRoot())
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, "", agents.LoginAbsent
	case err != nil:
		return nil, "", agents.LoginUnknown
	}
	return []string{routes.RouteChatGPTSubscription}, credbind.Account(chatGPTLoginSlot, id), agents.LoginPresent
}

func (agentImpl) StoredCredentials(ctx context.Context) []agents.StoredCredential {
	routeIDs, binding, state := piLoginState(ctx)
	if state != agents.LoginPresent {
		return nil
	}
	return []agents.StoredCredential{{ID: "login", Routes: routeIDs, Binding: binding}}
}

func (agentImpl) RemoveCredential(ctx context.Context, id, binding string, forbidden agents.Forbidden) error {
	if id != "login" {
		return agents.ErrUnknownCredential
	}
	return agents.RemoveLogin(ctx, agents.LoginRemoval{
		Login: chatGPTLoginSlot, Current: piLoginState, Remove: clearPiLogin,
	}, binding, forbidden)
}

func clearPiLogin(context.Context) error {
	loginStore.Lock()
	err := os.Remove(filepath.Join(loginRoot(), "auth.json"))
	loginStore.Unlock()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	loginClaims.Lock()
	publishedLogin.id = ""
	loginClaims.Unlock()
	return nil
}
