package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const wholeModel = `{"id":"kimi-k3","providerID":"opencode-go","status":"active"}`

// wholeAt makes addr the shared serve's address, for both ways of reaching it.
func wholeAt(t *testing.T, addr string) {
	t.Helper()
	t.Setenv(serveAddrEnv, addr)
	orig := oauthProbe
	oauthProbe = func() (string, bool) { return addr, true }
	t.Cleanup(func() { oauthProbe = orig })
}

func TestWholeModels(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ClearPendingRestart()
	serve := &bootingServe{}
	serve.start(t)
	wholeAt(t, serve.addr)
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
	wholeAt(t, serve.addr)
	useListing(t, 3, nil)
	serve.set(bootPlugins, `[`+bootBuiltin+`]`)
	if ids := Models(); len(ids) != 1 {
		t.Fatalf("Models = %v", ids)
	}
	useServe(t, 4, true, false) // restarted at the same address, with another provider
	serve.set(bootPlugins, `[`+bootBuiltin+`,`+wholeModel+`]`)
	if ids, held, known := HeldModels(); !known || !held || len(ids) != 1 {
		t.Fatalf("control: the old list is not cached: %v, %v, %v", ids, held, known)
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
			wholeAt(t, srv.URL)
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

// A serve that leaves one of its endpoints unanswered costs the caller its deadline and nothing
// else: no CLI run, and Models' lock stays free.
func TestWholeModelsEndsWithItsCaller(t *testing.T) {
	for _, hangs := range []string{"/api/plugin", "/api/model"} {
		t.Run(hangs, func(t *testing.T) {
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
				if r.URL.Path == hangs {
					close(asked)
					<-release
					return
				}
				_, _ = w.Write([]byte(`{"data":` + bootPlugins + `}`))
			}))
			defer srv.Close()
			defer close(release)
			wholeAt(t, srv.URL)
			useListing(t, 3, nil)

			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan bool, 1)
			go func() { _, ok := WholeModels(ctx); done <- ok }()
			<-asked
			if _, _, known := HeldModels(); !known {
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
		})
	}
}

// An answer that was cut off, or whose end does not come, is no answer, although its JSON parses.
func TestWholeModelsNeedsWholeBodies(t *testing.T) {
	bodies := map[string]string{"/api/plugin": `{"data":` + bootPlugins + `}`, "/api/model": `{"data":[` + wholeModel + `]}`}
	for _, path := range []string{"", "/api/plugin", "/api/model"} {
		for _, how := range []string{"cut", "open"} {
			t.Run(how+path, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				ClearPendingRestart()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body := bodies[r.URL.Path]
					if r.URL.Path == path && how == "cut" {
						w.Header().Set("Content-Length", strconv.Itoa(len(body)+10))
					}
					_, _ = w.Write([]byte(body))
					if r.URL.Path == path && how == "open" {
						w.(http.Flusher).Flush()
						<-r.Context().Done()
					}
				}))
				defer srv.Close()
				wholeAt(t, srv.URL)
				useListing(t, 3, nil)
				wait := 10 * time.Second
				if how == "open" && path != "" {
					wait = 200 * time.Millisecond
				}
				ctx, cancel := context.WithTimeout(context.Background(), wait)
				defer cancel()
				if cat, ok := WholeModels(ctx); ok != (path == "") {
					t.Errorf("WholeModels = %+v, %v", cat, ok)
				}
			})
		}
	}
}

// A body is read up to a limit, so a serve that never stops sending cannot fill the memory.
func TestWholeModelsBoundsABody(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ClearPendingRestart()
	serve := &bootingServe{}
	serve.start(t)
	wholeAt(t, serve.addr)
	useListing(t, 3, nil)
	serve.set(bootPlugins, `[`+wholeModel+`]`)
	res, err := http.Get(serve.addr + "/api/model")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	room := wholeBodyMax - int(res.ContentLength)
	for pad, want := range map[int]bool{room: true, room + 1: false} {
		serve.set(bootPlugins, `[`+wholeModel+strings.Repeat(" ", pad)+`]`) // the JSON stays valid
		if cat, ok := WholeModels(context.Background()); ok != want {
			t.Errorf("a body %d bytes from the limit: %+v, %v", pad-room, cat, ok)
		}
	}

	var sent atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/model" {
			_, _ = w.Write([]byte(`{"data":` + bootPlugins + `}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[` + wholeModel + `]}`))
		for chunk := make([]byte, 1<<20); sent.Load() < 8*wholeBodyMax; {
			n, err := w.Write(chunk)
			if sent.Add(int64(n)); err != nil {
				return
			}
		}
	}))
	wholeAt(t, srv.URL)
	if cat, ok := WholeModels(context.Background()); ok {
		t.Errorf("an endless body was vouched for: %+v", cat)
	}
	srv.Close() // waits for the handler
	if n := sent.Load(); n >= 8*wholeBodyMax {
		t.Errorf("read on for %d bytes", n)
	}
}

// A serve without the plugin endpoint gives no signal to wait for (daemonSettled).
func TestWholeModelsWithoutThePluginEndpoint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ClearPendingRestart()
	serve := &bootingServe{}
	serve.start(t)
	wholeAt(t, serve.addr)
	useListing(t, 3, nil)
	serve.set("", `[`+wholeModel+`]`) // "" answers 404
	if cat, ok := WholeModels(context.Background()); !ok || len(cat.IDs) != 1 {
		t.Fatalf("WholeModels = %+v, %v", cat, ok)
	}
}

// The health probe has a timeout of its own, longer than the caller's: an /api/info that hangs is
// not waited for.
func TestWholeModelsNeedsNoHealthProbe(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ClearPendingRestart()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/info":
			t.Error("the serve was probed")
		case "/api/model":
			_, _ = w.Write([]byte(`{"data":[` + wholeModel + `]}`))
		default:
			_, _ = w.Write([]byte(`{"data":` + bootPlugins + `}`))
		}
	}))
	defer srv.Close()
	t.Setenv(serveAddrEnv, srv.URL) // oauthProbe stays the real one
	useListing(t, 3, nil)
	if cat, ok := WholeModels(context.Background()); !ok || len(cat.IDs) != 1 {
		t.Fatalf("WholeModels = %+v, %v", cat, ok)
	}
}

// What the check reads is not recorded: an odd answer would replace the listing launch_ready
// reports from, and nothing asks again for the same serve.
func TestWholeModelsLeavesLaunchReady(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ClearPendingRestart()
	serve := &bootingServe{}
	serve.start(t)
	wholeAt(t, serve.addr)
	useListing(t, 3, []string{"opencode-go/kimi-k3"})
	for _, listing := range []string{`[]`, `null`, `[` + bootBuiltin + `]`} {
		serve.set(bootPlugins, listing)
		WholeModels(context.Background())
		if ids, ok := currentListing(3); !ok || !reflect.DeepEqual(ids, []string{"opencode-go/kimi-k3"}) {
			t.Errorf("after a listing of %s: %v, %v", listing, ids, ok)
		}
	}
}

func TestHeldModels(t *testing.T) {
	modelsMu.Lock()
	wasList, wasAt := modelsList, modelsAt
	modelsList, modelsAt = []string{"a/b"}, time.Now()
	modelsMu.Unlock()
	t.Cleanup(func() { modelsMu.Lock(); modelsList, modelsAt = wasList, wasAt; modelsMu.Unlock() })
	if ids, held, known := HeldModels(); !known || !held || len(ids) != 1 {
		t.Errorf("fresh: %v, %v, %v", ids, held, known)
	}
	modelsMu.Lock()
	modelsList = modelsList[:0]
	modelsMu.Unlock()
	if ids, held, known := HeldModels(); !known || !held || len(ids) != 0 {
		t.Errorf("fresh and empty: %v, %v, %v", ids, held, known)
	}
	modelsMu.Lock()
	modelsAt = time.Now().Add(-time.Minute)
	if _, held, known := HeldModels(); known || held {
		t.Errorf("during a read: %v, %v", held, known)
	}
	modelsMu.Unlock()
	if _, held, known := HeldModels(); !known || held {
		t.Errorf("expired: %v, %v", held, known)
	}
}
