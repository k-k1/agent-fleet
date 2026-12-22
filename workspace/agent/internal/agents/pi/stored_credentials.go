package pi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/credbind"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

const piDisconnectPrefix = "disconnect-"

func retiringPiLoginPath(dir string) string {
	return filepath.Join(filepath.Dir(dir), piDisconnectPrefix+filepath.Base(dir))
}

func retiringPiLoginExists(dir string) bool {
	info, err := os.Lstat(dir)
	return err == nil && info.IsDir() && info.Mode().Perm()&0077 == 0
}

func piLoginState(context.Context) ([]string, string, agents.LoginState) {
	root := loginRoot()
	dir, err := activePiRegistrationDir(root)
	if dir == "" && errors.Is(err, os.ErrNotExist) {
		return nil, "", agents.LoginAbsent
	}
	if dir != "" && errors.Is(err, os.ErrNotExist) {
		retiring := retiringPiLoginPath(dir)
		if retiringPiLoginExists(retiring) {
			stamp, readErr := os.ReadFile(filepath.Join(retiring, registrationBindingFile))
			if readErr == nil && strings.HasPrefix(string(stamp), chatGPTLoginSlot+"@") {
				return []string{routes.RouteChatGPTSubscription}, string(stamp), agents.LoginPresent
			}
		}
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
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	retiring := ""
	if dir != "" && dir != root {
		retiring = retiringPiLoginPath(dir)
		if err == nil {
			if retiringPiLoginExists(retiring) {
				return errors.New("both the active and retiring Pi registrations are present")
			}
			if err := preservePiRemovalBinding(dir, admit != nil); err != nil {
				return err
			}
		} else if !retiringPiLoginExists(retiring) {
			return err // A lost mount is not evidence of a completed deletion.
		}
	}
	// The binding stamp may block on storage. Recheck policy after preparing
	// it and before the rename commits the removal.
	if admit != nil && !admit() {
		return agents.ErrCredentialChanged
	}
	finish := beginChatGPTChange(root)
	defer func() { finish(readChatGPTRegistration(root)) }()
	if retiring != "" {
		if err == nil {
			// The move prevents old workers from reopening the credential.
			if err := os.Rename(dir, retiring); err != nil {
				return err
			}
		}
		entries, err := os.ReadDir(retiring)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.Name() == registrationBindingFile {
				continue // Retain the non-secret binding for D14a retries.
			}
			if err := remove(filepath.Join(retiring, entry.Name())); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(filepath.Join(root, "auth.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if retiring != "" {
		_ = os.RemoveAll(retiring)
	}
	loginClaims.Lock()
	publishedLogin.id = ""
	loginClaims.Unlock()
	return nil
}

func preservePiRemovalBinding(dir string, checked bool) error {
	stamp := filepath.Join(dir, registrationBindingFile)
	if _, err := os.Lstat(stamp); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// A pre-stamp registration can be identified from its OAuth record until
	// removal. Preserve that binding before deleting the last readable copy.
	id, err := readRegistration(dir)
	if err != nil {
		if checked {
			return err
		}
		return nil // An explicit disconnect can also remove a corrupt credential.
	}
	return agents.WriteFileAtomic(stamp, []byte(credbind.Account(chatGPTLoginSlot, id)), 0600)
}
