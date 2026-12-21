package pi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/credbind"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/modelfallback"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

type chatGPTRegistration struct {
	authFile string
	bound    agents.RouteSelection
}

const registrationBindingFile = "binding"

var errChatGPTChanging = errors.New("Pi ChatGPT sign-in is changing")

// Only Agent login operations switch registrations. Pi refreshes auth.json in
// place, so reading it on the dispatch path would race with ordinary refresh.
var chatGPTCurrent struct {
	sync.RWMutex
	root    string
	login   chatGPTRegistration
	err     error
	changed chan struct{}
}

func readChatGPTRegistration(root string) (chatGPTRegistration, error) {
	dir, err := activePiRegistrationDir(root)
	if err != nil {
		return chatGPTRegistration{}, err
	}
	if dir == root {
		return chatGPTRegistration{}, errors.New("sign in again to Pi ChatGPT to enable Managed sessions")
	}
	return readChatGPTRegistrationDir(dir)
}

func readChatGPTRegistrationDir(dir string) (chatGPTRegistration, error) {
	authFile := filepath.Join(dir, "auth.json")
	info, err := os.Lstat(authFile)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return chatGPTRegistration{}, errors.New("Pi's ChatGPT registration is unavailable")
	}
	stamp, err := os.ReadFile(filepath.Join(dir, registrationBindingFile))
	if errors.Is(err, os.ErrNotExist) {
		// Previews with a registration directory predate the binding file.
		// Inspect the OAuth record once, before starting any Managed worker.
		id, err := readRegistration(dir)
		if err != nil {
			return chatGPTRegistration{}, err
		}
		stamp = []byte(credbind.Account(chatGPTLoginSlot, id))
	} else if err != nil {
		return chatGPTRegistration{}, err
	}
	binding := string(stamp)
	if !strings.HasPrefix(binding, chatGPTLoginSlot+"@") {
		return chatGPTRegistration{}, errors.New("missing Pi ChatGPT registration binding")
	}
	return chatGPTRegistration{authFile: authFile, bound: agents.RouteSelection{
		Route: routes.RouteChatGPTSubscription, Connection: binding,
	}}, nil
}

// beginChatGPTChange keeps authorization closed during disk mutations. The
// storage mutex serializes callers, but dispatch only takes the state lock.
func beginChatGPTChange(root string) func(chatGPTRegistration, error) {
	chatGPTCurrent.Lock()
	if chatGPTCurrent.root != root {
		chatGPTCurrent.root = root
		chatGPTCurrent.login = chatGPTRegistration{}
		chatGPTCurrent.err = nil
	}
	changed := make(chan struct{})
	chatGPTCurrent.changed = changed
	chatGPTCurrent.Unlock()
	return func(login chatGPTRegistration, err error) {
		chatGPTCurrent.Lock()
		chatGPTCurrent.login, chatGPTCurrent.err = login, err
		chatGPTCurrent.changed = nil
		close(changed)
		chatGPTCurrent.Unlock()
	}
}

func loadChatGPTRegistration(ctx context.Context) error {
	root := loginRoot()
	chatGPTCurrent.RLock()
	loaded := chatGPTCurrent.root == root
	chatGPTCurrent.RUnlock()
	if loaded {
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !loginStore.TryLock() {
		return errChatGPTChanging
	}
	chatGPTCurrent.RLock()
	loaded = chatGPTCurrent.root == root
	chatGPTCurrent.RUnlock()
	if loaded {
		loginStore.Unlock()
		return ctx.Err()
	}
	// One cold read may outlive its caller if the shared volume stalls.
	finish := beginChatGPTChange(root)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer loginStore.Unlock()
		finish(readChatGPTRegistration(root))
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return ctx.Err()
}

func checkChatGPTRoute(ctx context.Context, sel agents.RouteSelection, model string) (chatGPTRegistration, *agents.RouteRefusal) {
	if chatGPTPreviewEnabled() {
		if err := loadChatGPTRegistration(ctx); err != nil {
			return chatGPTRegistration{}, &agents.RouteRefusal{Status: http.StatusServiceUnavailable, Code: routes.CodeRouteUnavailable, Message: "Pi's ChatGPT registration is not available"}
		}
	}
	chatGPTCurrent.RLock()
	defer chatGPTCurrent.RUnlock()
	if chatGPTCurrent.changed != nil {
		return chatGPTRegistration{}, &agents.RouteRefusal{Status: http.StatusServiceUnavailable, Code: routes.CodeRouteUnavailable, Message: errChatGPTChanging.Error()}
	}
	return checkChatGPTRouteLocked(sel, model)
}

func checkChatGPTRouteLocked(sel agents.RouteSelection, model string) (chatGPTRegistration, *agents.RouteRefusal) {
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
	login, err := chatGPTCurrent.login, chatGPTCurrent.err
	if errors.Is(err, os.ErrNotExist) || (err == nil && login.authFile == "") {
		return refuse("Sign in to Pi ChatGPT in Settings → Connections")
	}
	if err != nil {
		return refuse("Sign in again to Pi ChatGPT to enable Managed sessions")
	}
	if sel.Connection != "" && sel.Connection != login.bound.Connection {
		return refuse("Pi's ChatGPT registration changed; start a new session on the current connection")
	}
	return login, nil
}
