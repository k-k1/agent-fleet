package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

const wholeModel = `{"id":"kimi-k3","providerID":"opencode-go","status":"active"}`

func TestWholeModels(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ClearPendingRestart()
	serve := &bootingServe{}
	serve.start(t)
	useListing(t, 3, nil)
	none := func(what string) {
		t.Helper()
		if cat, ok := WholeModels(context.Background()); ok || cat.IDs != nil {
			t.Errorf("%s: %+v was vouched for", what, cat)
		}
	}

	serve.set(`[]`, `[`+wholeModel+`]`)
	none("a booting serve")
	serve.set(bootPlugins, `[`+wholeModel+`,{"id":"old","providerID":"opencode","status":"deprecated"}]`)
	cat, ok := WholeModels(context.Background())
	if !ok || !reflect.DeepEqual(cat.IDs, []string{"opencode-go/kimi-k3"}) || !cat.Retired["opencode/old"] || len(cat.Retired) != 1 {
		t.Fatalf("WholeModels = %+v, %v", cat, ok)
	}
	NotePendingRestart("key")
	none("a serve that waits for a restart")
	ClearPendingRestart()
	serve.set(bootPlugins, `[]`)
	none("an empty listing")
	serve.set(bootPlugins, `[`+wholeModel+`]`)
	useServe(t, 3, true, true)
	none("a serve that is being stopped")
	useServe(t, 3, false, false)
	none("no serve")
}

// The list Models cached from an earlier serve is no answer for the serve that is live now.
func TestWholeModelsReadsTheLiveServe(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ClearPendingRestart()
	serve := &bootingServe{}
	serve.start(t)
	useListing(t, 3, nil)
	serve.set(bootPlugins, `[`+bootBuiltin+`]`)
	if ids := Models(); len(ids) != 1 {
		t.Fatalf("Models = %v", ids)
	}
	useServe(t, 4, true, false) // restarted at the same address, with another provider
	serve.set(bootPlugins, `[`+bootBuiltin+`,`+wholeModel+`]`)
	if held, known := HeldModels(); !known || len(held) != 1 {
		t.Fatalf("control: the old list is not cached: %v, %v", held, known)
	}
	if cat, ok := WholeModels(context.Background()); !ok || len(cat.IDs) != 2 {
		t.Fatalf("WholeModels = %+v, %v; want the new serve's two models", cat, ok)
	}
}

// A serve replaced, or a catalogue invalidated, while the listing is read: the read is dropped.
func TestWholeModelsDropsAReadThatWasOvertaken(t *testing.T) {
	for name, overtake := range map[string]func(){
		"restart":    func() { supervisor.mu.Lock(); supervisor.gen++; supervisor.mu.Unlock() },
		"invalidate": InvalidateModels,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			ClearPendingRestart()
			during := func() {}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/model" {
					during()
					_, _ = w.Write([]byte(`{"data":[` + wholeModel + `]}`))
					return
				}
				_, _ = w.Write([]byte(`{"data":` + bootPlugins + `}`))
			}))
			defer srv.Close()
			orig := oauthProbe
			oauthProbe = func() (string, bool) { return srv.URL, true }
			t.Cleanup(func() { oauthProbe = orig })
			useListing(t, 3, nil)
			if _, ok := WholeModels(context.Background()); !ok {
				t.Fatal("control: an undisturbed read was not vouched for")
			}
			during = overtake
			if cat, ok := WholeModels(context.Background()); ok {
				t.Fatalf("%+v was vouched for", cat)
			}
		})
	}
}

// A serve that is healthy but does not answer its listing costs the caller its deadline and
// nothing else: no CLI run, and Models' lock stays free.
func TestWholeModelsEndsWithItsCaller(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ClearPendingRestart()
	ran := filepath.Join(t.TempDir(), "ran")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte("#!/bin/sh\necho x > "+ran+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	asked, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/model" {
			close(asked)
			<-release
			return
		}
		_, _ = w.Write([]byte(`{"data":` + bootPlugins + `}`))
	}))
	defer srv.Close()
	defer close(release)
	orig := oauthProbe
	oauthProbe = func() (string, bool) { return srv.URL, true }
	t.Cleanup(func() { oauthProbe = orig })
	useListing(t, 3, nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { _, ok := WholeModels(ctx); done <- ok }()
	<-asked
	if _, known := HeldModels(); !known {
		t.Error("the read holds Models' lock")
	}
	cancel()
	select {
	case ok := <-done:
		if ok {
			t.Error("a cancelled read was vouched for")
		}
	case <-time.After(5 * time.Second): // oauthClient alone would give up after 15 s
		t.Fatal("the read outlived its caller")
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the CLI ran")
	}
}

func TestHeldModels(t *testing.T) {
	modelsMu.Lock()
	wasList, wasAt := modelsList, modelsAt
	modelsList, modelsAt = []string{"a/b"}, time.Now()
	modelsMu.Unlock()
	t.Cleanup(func() { modelsMu.Lock(); modelsList, modelsAt = wasList, wasAt; modelsMu.Unlock() })
	if ids, known := HeldModels(); !known || len(ids) != 1 {
		t.Errorf("fresh: %v, %v", ids, known)
	}
	modelsMu.Lock()
	modelsAt = time.Now().Add(-time.Minute)
	if ids, known := HeldModels(); known || ids != nil {
		t.Errorf("during a read: %v, %v", ids, known)
	}
	modelsMu.Unlock()
	if ids, known := HeldModels(); !known || ids != nil {
		t.Errorf("expired: %v, %v", ids, known)
	}
}
