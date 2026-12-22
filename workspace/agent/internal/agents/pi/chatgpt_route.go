package pi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/credbind"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

type chatGPTRegistration struct {
	authFile string
	bound    agents.RouteSelection
}

const registrationBindingFile = "binding"

var (
	errChatGPTChanging = errors.New("Pi ChatGPT registration is being checked")
	errChatGPTLegacy   = errors.New("sign in again to Pi ChatGPT to enable Managed sessions")
)

const chatGPTReadRetry = 300 * time.Millisecond

// Only Agent login operations switch registrations. Pi refreshes auth.json in
// place, so reading it on the dispatch path would race with ordinary refresh.
var chatGPTCurrent struct {
	sync.RWMutex
	root          string
	login         chatGPTRegistration
	err           error
	changed       chan struct{}
	retryAt       time.Time
	catalogCtx    context.Context
	cancelCatalog context.CancelFunc
}

func retryChatGPTRead(err error) bool {
	return err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errChatGPTLegacy)
}

func chatGPTUnconfirmedLocked() bool {
	return chatGPTCurrent.changed != nil || retryChatGPTRead(chatGPTCurrent.err)
}

func readChatGPTRegistration(root string) (chatGPTRegistration, error) {
	dir, err := activePiRegistrationDir(root)
	if err != nil {
		if dir != "" && errors.Is(err, os.ErrNotExist) {
			// An active pointer is still on disk. Its target can become
			// readable again without a new sign-in.
			return chatGPTRegistration{}, errors.New("Pi's active ChatGPT registration directory is unavailable")
		}
		return chatGPTRegistration{}, err
	}
	if dir == root {
		return chatGPTRegistration{}, errChatGPTLegacy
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
			return chatGPTRegistration{}, errors.New("Pi could not read the previous registration layout")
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
	if chatGPTCurrent.cancelCatalog != nil {
		chatGPTCurrent.cancelCatalog()
		chatGPTCurrent.catalogCtx, chatGPTCurrent.cancelCatalog = nil, nil
	}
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
		if err == nil && login.authFile != "" {
			chatGPTCurrent.catalogCtx, chatGPTCurrent.cancelCatalog = context.WithCancel(context.Background())
		}
		chatGPTCurrent.retryAt = time.Time{}
		if retryChatGPTRead(err) {
			chatGPTCurrent.retryAt = time.Now().Add(chatGPTReadRetry)
		}
		close(changed)
		chatGPTCurrent.Unlock()
	}
}

func chatGPTReadState(root string) (read bool, changed <-chan struct{}, retryAfter time.Duration) {
	chatGPTCurrent.RLock()
	defer chatGPTCurrent.RUnlock()
	if chatGPTCurrent.changed != nil {
		return false, chatGPTCurrent.changed, 0
	}
	if chatGPTCurrent.root != root {
		return true, nil, 0
	}
	if retryChatGPTRead(chatGPTCurrent.err) {
		if delay := time.Until(chatGPTCurrent.retryAt); delay > 0 {
			return false, nil, delay
		}
		return true, nil, 0
	}
	return false, nil, 0
}

// startChatGPTRead is also safe from the route sweep and from a queue pump
// holding its session lock. Neither waits for a read or for the login writer.
func startChatGPTRead() (<-chan struct{}, time.Duration) {
	root := loginRoot()
	read, changed, delay := chatGPTReadState(root)
	if !read {
		return changed, delay
	}
	if !loginStore.TryLock() {
		return nil, chatGPTReadRetry
	}
	read, changed, delay = chatGPTReadState(root)
	if !read {
		loginStore.Unlock()
		return changed, delay
	}
	finish := beginChatGPTChange(root)
	_, changed, _ = chatGPTReadState(root)
	go func() {
		defer loginStore.Unlock()
		finish(readChatGPTRegistration(root))
	}()
	return changed, 0
}

func checkChatGPTRoute(ctx context.Context, sel agents.RouteSelection, model string) (chatGPTRegistration, *agents.RouteRefusal) {
	if chatGPTPreviewEnabled() {
		if changed, _ := startChatGPTRead(); changed != nil {
			wait, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			select {
			case <-changed:
			case <-wait.Done():
			}
		}
	}
	chatGPTCurrent.RLock()
	defer chatGPTCurrent.RUnlock()
	if ctx.Err() != nil || (chatGPTPreviewEnabled() && (chatGPTCurrent.root != loginRoot() || chatGPTUnconfirmedLocked())) {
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
	if model != "" && !piOpenAIModelID.MatchString(model) {
		return chatGPTRegistration{}, &agents.RouteRefusal{
			Status: http.StatusBadRequest, Code: routes.CodeRouteModel, Message: "Select an OpenAI model on the Pi ChatGPT route",
		}
	}
	login, err := chatGPTCurrent.login, chatGPTCurrent.err
	if errors.Is(err, os.ErrNotExist) || (err == nil && login.authFile == "") {
		return refuse("Sign in to Pi ChatGPT in Settings → Connections")
	}
	if errors.Is(err, errChatGPTLegacy) {
		return refuse("Sign in again to Pi ChatGPT to enable Managed sessions")
	}
	if sel.Connection != "" && sel.Connection != login.bound.Connection {
		return refuse("Pi's ChatGPT registration changed; start a new session on the current connection")
	}
	return login, nil
}
