package pi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

func TestPiChatGPTCatalogKeepsOnlyVisibleNativeModelsInServerOrder(t *testing.T) {
	catalog := []chatGPTModelEntry{
		{Slug: "vendor-unsupported", DisplayName: "Unsupported", Visibility: "list"},
		{Slug: "second", DisplayName: "Server's first choice", Visibility: "list"},
		{Slug: "hidden", DisplayName: "Hidden", Visibility: "hidden"},
		{Slug: "first", Visibility: "list"},
		{Slug: "second", DisplayName: "Duplicate", Visibility: "list"},
		{Slug: "other/provider", Visibility: "list"},
	}
	supported := map[string]bool{"openai/first": true, "openai/second": true, "openai/hidden": true, "openai/other/provider": true}
	want := []agents.ModelChoice{
		{ID: "openai/second", Label: "Server's first choice", Provider: "openai"},
		{ID: "openai/first", Label: "first", Provider: "openai"},
	}
	if got := selectedChatGPTModels(catalog, supported); !reflect.DeepEqual(got, want) {
		t.Fatalf("catalog = %+v, want %+v", got, want)
	}
}

func TestPiChatGPTCatalogCannotReopenAReplacedRegistration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := loginRoot()
	registration := func(name string) chatGPTRegistration {
		return chatGPTRegistration{
			authFile: filepath.Join(root, name, "auth.json"),
			bound:    agents.RouteSelection{Route: routes.RouteChatGPTSubscription, Connection: name},
		}
	}
	first, second := registration("first"), registration("second")
	beginChatGPTChange(root)(first, nil)
	firstOwner := chatGPTCurrent.catalogCtx
	change := beginChatGPTChange(root)
	select {
	case <-firstOwner.Done():
	default:
		t.Fatal("the old catalog work was not cancelled at the start of the registration change")
	}
	change(second, nil)
	t.Cleanup(func() { beginChatGPTChange(root)(chatGPTRegistration{}, os.ErrNotExist) })
	chatGPTModelCache.Lock()
	chatGPTModelCache.login, chatGPTModelCache.owner = second, chatGPTCurrent.catalogCtx
	chatGPTModelCache.retryAt = time.Now().Add(time.Minute)
	chatGPTModelCache.Unlock()
	if _, _, err := chatGPTModelFlight(first); !errors.Is(err, errChatGPTCatalogChanged) {
		t.Fatalf("old registration catalog admission: %v", err)
	}
	if ready, owner, err := chatGPTModelFlight(second); ready != nil || owner != chatGPTCurrent.catalogCtx || err != nil {
		t.Fatalf("the new catalog was replaced: %v", err)
	}
}

func TestPiCatalogCancellationLetsNativeTokenSaveFinish(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := loginRoot()
	login := chatGPTRegistration{authFile: filepath.Join(root, "registration", "auth.json"), bound: agents.RouteSelection{
		Route: routes.RouteChatGPTSubscription, Connection: "fixture",
	}}
	beginChatGPTChange(root)(login, nil)
	t.Cleanup(func() { beginChatGPTChange(root)(chatGPTRegistration{}, os.ErrNotExist) })
	dir := t.TempDir()
	bin := filepath.Join(dir, "pi-fixture")
	script := `#!/bin/sh
printf R >&3
[ "$(head -c 1 <&4)" = Y ] || exit 1
touch started
while [ ! -e finish ]; do sleep 0.01; done
touch persisted
printf '%s\n' fixture-access
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	finish := func() { _ = os.WriteFile(filepath.Join(dir, "finish"), nil, 0600) }
	t.Cleanup(finish)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	resolved := make(chan error, 1)
	go func() {
		_, err := resolveChatGPTAccess(ctx, login, bin, dir, dir)
		resolved <- err
	}()
	deadline := time.After(3 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("native refresh did not start")
		}
	}
	cancel()
	finish()
	select {
	case err := <-resolved:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled catalog got a token or the wrong error: %v", err)
		}
	case <-deadline:
		t.Fatal("native refresh did not settle")
	}
	if _, err := os.Stat(filepath.Join(dir, "persisted")); err != nil {
		t.Fatalf("cancel interrupted the native credential save: %v", err)
	}
}

func TestPiCatalogDoesNotAdmitARefreshAfterRegistrationChanges(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := loginRoot()
	login := chatGPTRegistration{authFile: filepath.Join(root, "registration", "auth.json")}
	beginChatGPTChange(root)(login, nil)
	t.Cleanup(func() { beginChatGPTChange(root)(chatGPTRegistration{}, os.ErrNotExist) })

	requests, requestFD, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer requests.Close()
	defer requestFD.Close()
	answerFD, answers, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer answerFD.Close()
	defer answers.Close()

	// A child can already be running while it waits for Pi's auth lock.
	var started atomic.Bool
	done := make(chan error, 1)
	go func() { done <- waitForCatalogRefresh(t.Context(), login, requests, answers, &started) }()
	beginChatGPTChange(root)(chatGPTRegistration{}, os.ErrNotExist)
	if _, err := requestFD.Write([]byte{'R'}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, errChatGPTCatalogChanged) || started.Load() {
		t.Fatalf("old registration refresh was admitted: %v", err)
	}
}

func TestPiCatalogStopsOfferingModelsWhileAnOldSaveIsUnconfirmed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(chatGPTPreviewEnv, "1")
	root := loginRoot()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := publishPiLogin(t.Context(), makePiStagedCredential(t), os.Rename); err != nil {
		t.Fatal(err)
	}
	login, err := readChatGPTRegistration(root)
	if err != nil {
		t.Fatal(err)
	}
	originalOwner := chatGPTCurrent.catalogCtx
	t.Cleanup(func() { beginChatGPTChange(root)(chatGPTRegistration{}, os.ErrNotExist) })
	stalled := &chatGPTCatalogFlight{started: time.Now().Add(-chatGPTSaveGrace), ready: make(chan struct{})}
	chatGPTModelCache.Lock()
	chatGPTModelCache.login, chatGPTModelCache.owner = login, originalOwner
	chatGPTModelCache.flights[login] = stalled
	chatGPTModelCache.models = []agents.ModelChoice{{ID: "openai/fixture"}}
	chatGPTModelCache.loaded, chatGPTModelCache.lastOK = true, time.Now()
	chatGPTModelCache.Unlock()
	t.Cleanup(func() {
		chatGPTModelCache.Lock()
		defer chatGPTModelCache.Unlock()
		delete(chatGPTModelCache.flights, login)
	})

	query := agents.ModelQuery{Ctx: t.Context(), Selection: &login.bound}
	assertReconnect := func() {
		t.Helper()
		got := (agentImpl{}).ListModels(query)
		if len(got.Models) > 0 || got.CatalogRefusal == nil || got.CatalogRefusal.Code != "model_catalog_reconnect_required" {
			t.Fatalf("stalled save offered models or hid the reconnect action: %+v", got)
		}
		chatGPTModelCache.Lock()
		defer chatGPTModelCache.Unlock()
		if chatGPTModelCache.flights[login] != stalled {
			t.Fatal("a second lookup replaced a refresh that could still save")
		}
	}
	assertReconnect()

	renameErr := errors.New("fixture publish failed before changing the active link")
	if err := publishPiLogin(t.Context(), makePiStagedCredential(t), func(string, string) error {
		return renameErr
	}); !errors.Is(err, renameErr) {
		t.Fatalf("expected a failed reconnect: %v", err)
	}
	if chatGPTCurrent.catalogCtx == originalOwner {
		t.Fatal("failed reconnect did not renew the active authorization context")
	}
	assertReconnect()
}
