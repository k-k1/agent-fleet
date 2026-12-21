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
	dir, err := activePiRegistrationDir(loginRoot())
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", agents.LoginAbsent
	}
	if err != nil {
		return nil, "", agents.LoginUnknown
	}
	id, err := readRegistration(dir)
	if err != nil {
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
		Login: chatGPTLoginSlot, Current: piLoginState,
		Remove: func(context.Context) error {
			return clearPiLogin(func() bool { return forbidden([]string{routes.RouteChatGPTSubscription}, "") })
		},
	}, binding, forbidden)
}

func clearPiLogin(admit func() bool) error {
	loginStore.Lock()
	defer loginStore.Unlock()
	// RemoveLogin can wait for its durable marker before calling here.
	if admit != nil && !admit() {
		return agents.ErrCredentialChanged
	}
	root := loginRoot()
	dir, _ := activePiRegistrationDir(root)
	err := os.Remove(filepath.Join(root, "auth.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	loginClaims.Lock()
	publishedLogin.id = ""
	loginClaims.Unlock()
	if dir != "" && dir != root {
		return os.RemoveAll(dir)
	}
	return nil
}
