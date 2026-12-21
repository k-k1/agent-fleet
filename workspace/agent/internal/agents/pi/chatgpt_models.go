package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/modelfallback"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

const chatGPTModelsURL = "https://api.openai.com/v1/models"

var errChatGPTCatalogUnauthorized = errors.New("Pi ChatGPT model catalog rejected the credential")
var errChatGPTCatalogChanged = errors.New("Pi's ChatGPT registration changed while listing models")
var piOpenAIModelID = regexp.MustCompile(`^openai/[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

var chatGPTModelsClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type chatGPTModelEntry struct {
	Slug        string `json:"slug"`
	DisplayName string `json:"display_name"`
	Visibility  string `json:"visibility"`
}

func queryChatGPTModels(ctx context.Context, url, access string, client *http.Client) ([]chatGPTModelEntry, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+access)
	response, err := client.Do(request)
	if err != nil {
		return nil, errors.New("Pi could not reach the ChatGPT model catalog")
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errChatGPTCatalogUnauthorized
	case http.StatusOK:
	default:
		return nil, fmt.Errorf("Pi ChatGPT model catalog returned HTTP %d", response.StatusCode)
	}
	var data struct{ Models []chatGPTModelEntry }
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&data); err != nil || data.Models == nil {
		return nil, errors.New("Pi ChatGPT model catalog returned an invalid model list")
	}
	return data.Models, nil
}

func selectedChatGPTModels(catalog []chatGPTModelEntry, supported map[string]bool) []agents.ModelChoice {
	seen := make(map[string]bool, len(supported))
	var models []agents.ModelChoice
	for _, entry := range catalog {
		id := "openai/" + entry.Slug
		if entry.Visibility != "list" || !piOpenAIModelID.MatchString(id) || !supported[id] || seen[id] {
			continue
		}
		seen[id] = true
		label := strings.TrimSpace(entry.DisplayName)
		if label == "" {
			label = entry.Slug
		}
		models = append(models, agents.ModelChoice{ID: id, Label: label, Provider: "openai"})
	}
	return models
}

func admitChatGPTCatalog(ctx context.Context, expected chatGPTRegistration) error {
	return routepolicy.Dispatch(ctx, routes.RouteChatGPTSubscription, func() error {
		chatGPTCurrent.RLock()
		defer chatGPTCurrent.RUnlock()
		if chatGPTUnconfirmedLocked() || chatGPTCurrent.login != expected {
			return errChatGPTCatalogChanged
		}
		return nil
	})
}

func resolveChatGPTAccess(ctx context.Context, login chatGPTRegistration, bin, dir, authDir string) (string, error) {
	// Pi bounds the native OAuth exchange and saves the rotated token before
	// releasing its lock. Once admitted, let that save finish even when the
	// catalog caller or credential policy has already cancelled the request.
	cmd := exec.Command(bin, "auth", "print-bearer-token", "--provider", "openai")
	cmd.Dir, cmd.Env = dir, piLoginEnvironment(authDir)
	var output bytes.Buffer
	cmd.Stdout = &output
	if err := admitChatGPTCatalog(ctx, login); err != nil {
		return "", err
	}
	// Starting the child can wait for its working directory. Keep it outside
	// both locks; the child can only read the admitted registration's auth.
	if err := cmd.Start(); err != nil {
		return "", err
	}
	if err := cmd.Wait(); err != nil {
		return "", errChatGPTCatalogUnauthorized
	}
	if err := admitChatGPTCatalog(ctx, login); err != nil {
		return "", err
	}
	access := strings.TrimSpace(output.String())
	if access == "" || strings.ContainsAny(access, "\r\n") {
		return "", errChatGPTCatalogUnauthorized
	}
	return access, nil
}

func loadChatGPTModelChoices(ctx context.Context, login chatGPTRegistration, bin, endpoint string, client *http.Client) ([]agents.ModelChoice, error) {
	ctx, call := routepolicy.Track(ctx, routes.RouteChatGPTSubscription)
	defer call.Done()
	if err := admitChatGPTCatalog(ctx, login); err != nil {
		return nil, err
	}
	root := paths.AgentStateDir()
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(root, "pi-models-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	authDir, cleanup, err := privatePiAgentDir(dir, login.authFile)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	access, err := resolveChatGPTAccess(ctx, login, bin, dir, authDir)
	if err != nil {
		return nil, err
	}
	catalog, err := queryChatGPTModels(ctx, endpoint, access, client)
	if err != nil {
		return nil, err
	}
	if err := admitChatGPTCatalog(ctx, login); err != nil {
		return nil, err
	}
	// The launch sentinel establishes the pinned CLI's local registry. A
	// listed account slug is offered only if Pi has a matching chat model.
	child, err := startRuntime(ctx, runtimeConfig{
		Bin: bin, Dir: dir, AgentDir: dir, SessionDir: dir, Model: modelfallback.PiOpenAIPreview,
		Env: os.Environ(), ChatGPT: &login, NoTools: true,
	}, nil)
	if err != nil {
		return nil, errors.New("Pi could not enumerate its OpenAI models")
	}
	defer child.stop()
	var reply struct {
		Models []struct{ Provider, ID string }
	}
	if err := child.rpc.call(ctx, rpcCommand{Type: "get_available_models"}, &reply); err != nil {
		return nil, errors.New("Pi could not enumerate its OpenAI models")
	}
	native := make(map[string]bool, len(reply.Models))
	for _, model := range reply.Models {
		if model.Provider == "openai" {
			native["openai/"+model.ID] = true
		}
	}
	return selectedChatGPTModels(catalog, native), nil
}

var chatGPTModelCache struct {
	sync.Mutex
	login   chatGPTRegistration
	owner   context.Context
	models  []agents.ModelChoice
	err     error
	retryAt time.Time
	loaded  bool
	loading chan struct{}
	lastOK  time.Time
}

func chatGPTModelChoices(ctx context.Context, login chatGPTRegistration) ([]agents.ModelChoice, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err := admitChatGPTCatalog(ctx, login); err != nil {
		return nil, err
	}
	ready, owner, err := chatGPTModelFlight(login)
	if err != nil {
		return nil, err
	}
	if ready != nil {
		select {
		case <-ready:
		case <-owner.Done():
			return nil, errChatGPTCatalogChanged
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := admitChatGPTCatalog(ctx, login); err != nil {
		return nil, err
	}
	chatGPTCurrent.RLock()
	defer chatGPTCurrent.RUnlock()
	chatGPTModelCache.Lock()
	defer chatGPTModelCache.Unlock()
	if chatGPTCurrent.catalogCtx != owner || chatGPTModelCache.owner != owner {
		return nil, errChatGPTCatalogChanged
	}
	if chatGPTModelCache.loaded && time.Since(chatGPTModelCache.lastOK) < 5*time.Minute {
		return slices.Clone(chatGPTModelCache.models), nil
	}
	return nil, chatGPTModelCache.err
}

// A login change and catalog admission share the same state lock. An old
// request cannot start a flight or replace the current registration's cache.
func chatGPTModelFlight(login chatGPTRegistration) (<-chan struct{}, context.Context, error) {
	chatGPTCurrent.RLock()
	defer chatGPTCurrent.RUnlock()
	owner := chatGPTCurrent.catalogCtx
	if chatGPTUnconfirmedLocked() || chatGPTCurrent.login != login || owner == nil {
		return nil, nil, errChatGPTCatalogChanged
	}
	chatGPTModelCache.Lock()
	defer chatGPTModelCache.Unlock()
	if chatGPTModelCache.login != login || chatGPTModelCache.owner != owner {
		chatGPTModelCache.login = login
		chatGPTModelCache.owner = owner
		chatGPTModelCache.models, chatGPTModelCache.err, chatGPTModelCache.loading = nil, nil, nil
		chatGPTModelCache.loaded = false
		chatGPTModelCache.lastOK = time.Time{}
		chatGPTModelCache.retryAt = time.Time{}
	}
	if chatGPTModelCache.loading == nil && !time.Now().Before(chatGPTModelCache.retryAt) {
		ready := make(chan struct{})
		chatGPTModelCache.loading = ready
		go refreshChatGPTModelChoices(owner, login, ready)
	}
	return chatGPTModelCache.loading, owner, nil
}

func refreshChatGPTModelChoices(owner context.Context, login chatGPTRegistration, ready chan struct{}) {
	ctx, cancel := context.WithTimeout(owner, 8*time.Second)
	defer cancel()
	models, err := loadChatGPTModelChoices(ctx, login, executable, chatGPTModelsURL, chatGPTModelsClient)
	if err == nil {
		err = admitChatGPTCatalog(ctx, login)
	}
	chatGPTModelCache.Lock()
	defer chatGPTModelCache.Unlock()
	defer close(ready)
	if chatGPTModelCache.loading != ready {
		return // A newer registration has its own flight and cache.
	}
	chatGPTModelCache.loading, chatGPTModelCache.err = nil, err
	if err == nil {
		chatGPTModelCache.models, chatGPTModelCache.loaded = models, true
		chatGPTModelCache.lastOK = time.Now()
		chatGPTModelCache.retryAt = chatGPTModelCache.lastOK.Add(time.Minute)
		return
	}
	if errors.Is(err, errChatGPTCatalogUnauthorized) || errors.Is(err, errChatGPTCatalogChanged) {
		chatGPTModelCache.models, chatGPTModelCache.loaded = nil, false
	}
	chatGPTModelCache.retryAt = time.Now().Add(5 * time.Second)
}
