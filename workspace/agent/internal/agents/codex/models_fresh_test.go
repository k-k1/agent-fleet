package codex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

const freshCatalogJSON = `{"models":[
 {"slug":"gpt-new","visibility":"list","priority":1},
 {"slug":"gpt-old","visibility":"list","priority":2,"upgrade":{"model":"gpt-new","retirement_at":"2026-12-31"}},
 {"slug":"codex-auto-review","visibility":"hide","priority":3}
]}`

// A verdict read must not wait on, or be answered from, the picker's cache; and only a good read
// newer than the cache may replace it.
func TestFreshCatalogReadsPastTheCacheAndKeepsAGoodOne(t *testing.T) {
	var calls atomic.Int32
	answer := func(out string, err error) func(context.Context) ([]byte, error) {
		return func(context.Context) ([]byte, error) {
			calls.Add(1)
			return []byte(out), err
		}
	}
	SetCatalogCommandForTest(t, answer(`{"models":[{"slug":"gpt-cached","visibility":"list"}]}`, nil))
	if got := Models(); len(got) != 1 || got[0].ID != "gpt-cached" {
		t.Fatalf("priming read = %+v", got)
	}

	// A fresh read runs even though the cache is a second old, and its answer refreshes the cache.
	catalogCommand = answer(freshCatalogJSON, nil)
	list, retiring, ok := FreshCatalog(context.Background(), time.Now())
	if !ok || len(list) != 2 || list[0].ID != "gpt-new" {
		t.Fatalf("fresh read = %+v %v", list, ok)
	}
	if _, ok := retiring["gpt-old"]; !ok {
		t.Fatalf("retiring = %+v; want gpt-old", retiring)
	}
	if got := Models(); len(got) != 2 || !Retiring("gpt-old") {
		t.Fatalf("cache after a good fresh read = %+v", got)
	}

	// A failed or empty read gives no verdict and leaves the picker's list alone.
	for _, bad := range []func(context.Context) ([]byte, error){
		answer("", errors.New("signed out")),
		answer(`{"models":[]}`, nil),
		answer(`{"models":[{"slug":"x","visibility":"hide"}]}`, nil),
		answer("not json", nil),
	} {
		catalogCommand = bad
		if list, _, ok := FreshCatalog(context.Background(), time.Now()); ok || list != nil {
			t.Fatalf("bad read gave a verdict: %+v %v", list, ok)
		}
		if got := Models(); len(got) != 2 {
			t.Fatalf("bad read changed the picker's list: %+v", got)
		}
	}
	if calls.Load() != 6 {
		t.Fatalf("CLI runs = %d; want 6 (each fresh read runs, Models stays cached)", calls.Load())
	}
}

// The CLI run happens outside modelsMu: picker reads answer from their cache meanwhile, and
// callers that overlap share one run only when it began late enough for them.
func TestFreshCatalogDoesNotHoldThePickerAndSharesARun(t *testing.T) {
	release, open := gate(t)
	var calls atomic.Int32
	SetCatalogCommandForTest(t, func(context.Context) ([]byte, error) {
		if calls.Add(1) > 1 {
			<-release
		}
		return []byte(freshCatalogJSON), nil
	})
	t.Cleanup(open) // before the cache reset above, which waits on a run holding modelsMu
	if len(Models()) != 2 {
		t.Fatal("priming read failed")
	}

	before := time.Now()
	first := make(chan bool)
	go func() {
		_, _, ok := FreshCatalog(context.Background(), before)
		first <- ok
	}()
	waitFor(t, func() bool { return calls.Load() == 2 })

	picker := make(chan struct{})
	go func() {
		Models()
		Retiring("gpt-old")
		close(picker)
	}()
	select {
	case <-picker:
	case <-time.After(5 * time.Second):
		t.Fatal("picker reads waited on a fresh catalog read")
	}

	// Asked about a moment before the running read began: it joins that run.
	second := make(chan bool)
	go func() {
		_, _, ok := FreshCatalog(context.Background(), before)
		second <- ok
	}()
	// Asked about a moment after it began: that run may predate a value just read, so it starts its own.
	third := make(chan bool)
	go func() {
		_, _, ok := FreshCatalog(context.Background(), time.Now().Add(time.Millisecond))
		third <- ok
	}()
	waitFor(t, func() bool { return calls.Load() == 3 })
	open()
	if !recv(t, first) || !recv(t, second) || !recv(t, third) {
		t.Fatal("a shared read gave no verdict")
	}
	if calls.Load() != 3 {
		t.Fatalf("CLI runs = %d; want 3", calls.Load())
	}

	// A caller that leaves gets no verdict; it does not wait out the run.
	block, unblock := gate(t)
	catalogCommand = func(context.Context) ([]byte, error) { <-block; return []byte(freshCatalogJSON), nil }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	left := make(chan bool)
	go func() {
		_, _, ok := FreshCatalog(ctx, time.Now())
		left <- ok
	}()
	if recv(t, left) {
		t.Fatal("a cancelled caller got a verdict")
	}
	unblock()
	waitFor(t, func() bool { freshMu.Lock(); defer freshMu.Unlock(); return freshRead == nil })
}

// A fresh read that began before the cache was last filled does not overwrite it.
func TestFreshCatalogDoesNotOverwriteANewerCache(t *testing.T) {
	release, open := gate(t)
	SetCatalogCommandForTest(t, func(context.Context) ([]byte, error) {
		<-release
		return []byte(freshCatalogJSON), nil
	})
	done := make(chan struct{})
	go func() {
		FreshCatalog(context.Background(), time.Now())
		close(done)
	}()
	waitFor(t, func() bool { freshMu.Lock(); defer freshMu.Unlock(); return freshRead != nil })
	time.Sleep(2 * time.Millisecond)
	modelsMu.Lock()
	modelsList, modelsAt = []agents.ModelChoice{{ID: "gpt-newer"}}, time.Now()
	modelsMu.Unlock()
	open()
	recv(t, done)
	if got := Models(); len(got) != 1 || got[0].ID != "gpt-newer" {
		t.Fatalf("cache = %+v; an older read replaced a newer cache", got)
	}
}

// gate is a channel a fake CLI run blocks on; the test's end opens it too, so a failing test
// leaves no run hanging into the next one.
func gate(t *testing.T) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(open)
	return ch, open
}

func recv[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("no answer within 5s")
		panic("unreachable")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLaunchDefaultsCheckJudgesTheNamedModels(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	previous := RememberLaunchDefaults
	t.Cleanup(func() { RememberLaunchDefaults = previous })
	RememberLaunchDefaults = func() bool { return true }
	prevDep := ModelDeprecated
	t.Cleanup(func() { ModelDeprecated = prevDep })
	ModelDeprecated = func(id string) bool { return id == "gpt-dep" }

	var calls atomic.Int32
	SetCatalogCommandForTest(t, func(context.Context) ([]byte, error) {
		calls.Add(1)
		return []byte(freshCatalogJSON), nil
	})
	path := codexConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	get := func(t *testing.T, cfg, query string) launchDefaultsBody {
		t.Helper()
		if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		HandleLaunchDefaultsGet(rec, httptest.NewRequest(http.MethodGet, "/codex/launch-defaults"+query, nil))
		var body launchDefaultsBody
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
			t.Fatalf("GET = %d %s", rec.Code, rec.Body.String())
		}
		return body
	}
	verdict := func(v *catalogVerdict) string {
		if v == nil {
			return "none"
		}
		b, _ := json.Marshal(v)
		return string(b)
	}

	for _, tc := range []struct {
		model, want string
	}{
		{"gpt-new", `{"listed":true,"retiring":false}`},
		{"gpt-old", `{"listed":true,"retiring":true}`},
		{"gpt-gone", `{"listed":false,"retiring":false}`},
		{"gpt-dep", `{"listed":false,"retiring":true}`},
		{"codex-auto-review", `{"listed":false,"retiring":false}`},
	} {
		body := get(t, "model = '"+tc.model+"'\n", "?check=1")
		if got := verdict(body.ModelCatalog); got != tc.want || body.ProjectModelCatalog != nil {
			t.Errorf("%s: verdict = %s / %s; want %s", tc.model, got, verdict(body.ProjectModelCatalog), tc.want)
		}
	}

	// Without check=1, with nothing named, or under a legacy profile, no CLI run is made.
	calls.Store(0)
	if body := get(t, "model = 'gpt-gone'\n", ""); body.ModelCatalog != nil {
		t.Errorf("unasked verdict = %s", verdict(body.ModelCatalog))
	}
	if body := get(t, "approval_policy = 'never'\n", "?check=1"); body.ModelCatalog != nil || body.ProjectModelCatalog != nil {
		t.Errorf("verdict with nothing named = %+v", body)
	}
	if body := get(t, "profile = 'p'\nmodel = 'gpt-gone'\n", "?check=1"); body.ModelCatalog != nil || body.Unknown != unknownProfile {
		t.Errorf("verdict under a profile = %+v", body)
	}
	if calls.Load() != 0 {
		t.Fatalf("CLI runs = %d; want none", calls.Load())
	}

	// A read that fails gives no verdict rather than a guess from the cache.
	catalogCommand = func(context.Context) ([]byte, error) { return nil, errors.New("signed out") }
	if body := get(t, "model = 'gpt-gone'\n", "?check=1"); body.ModelCatalog != nil {
		t.Errorf("verdict from a failed read = %s", verdict(body.ModelCatalog))
	}
}
