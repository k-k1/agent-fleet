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
	root := loginRoot()
	dir, err := activePiRegistrationDir(root)
	if dir == "" && errors.Is(err, os.ErrNotExist) {
		return nil, "", agents.LoginAbsent
	}
	if err != nil {
		return nil, "", agents.LoginUnknown
	}
	if dir != root {
		login, err := readChatGPTRegistrationDir(dir)
		if err != nil {
			return nil, "", agents.LoginUnknown
		}
		return []string{routes.RouteChatGPTSubscription}, login.bound.Connection, agents.LoginPresent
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
	return clearPiLoginWith(admit, os.RemoveAll)
}

func clearPiLoginWith(admit func() bool, remove func(string) error) error {
	loginStore.Lock()
	defer loginStore.Unlock()
	root := loginRoot()
	dir, err := activePiRegistrationDir(root)
	if err != nil && (dir != "" || !errors.Is(err, os.ErrNotExist)) {
		return err
	}
	// RemoveLogin can wait for its durable marker before calling here.
	if admit != nil && !admit() {
		return agents.ErrCredentialChanged
	}
	finish := beginChatGPTChange(root)
	defer func() { finish(readChatGPTRegistration(root)) }()
	// Keep the active pointer until the credential has been removed. If storage
	// fails or the Agent exits during removal, a retry can still find the directory.
	if dir != "" && dir != root {
		if err := remove(dir); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(root, "auth.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	loginClaims.Lock()
	publishedLogin.id = ""
	loginClaims.Unlock()
	return nil
}
