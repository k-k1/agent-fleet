package codex

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Codex's models_cache.json entries, trimmed to what the catalog parsers read.
const freshModelsJSON = `[
 {"slug":"gpt-new","visibility":"list","priority":1},
 {"slug":"gpt-old","visibility":"list","priority":2,"upgrade":{"model":"gpt-new","retirement_at":"2026-12-31"}},
 {"slug":"codex-auto-review","visibility":"hide","priority":3}
]`

func modelsCachePath() string { return filepath.Join(os.Getenv("CODEX_HOME"), "models_cache.json") }

// writeModelsCache writes $CODEX_HOME/models_cache.json the way codex-rs saves it.
func writeModelsCache(t *testing.T, fetchedAt time.Time, models string) {
	t.Helper()
	writeTree(t, modelsCachePath(),
		`{"fetched_at":"`+fetchedAt.UTC().Format(time.RFC3339Nano)+`","etag":"W/\"x\"","client_version":"0.177.4","identity":"id","models":`+models+`}`)
}

// servesCache is what the CLI prints when it serves its disk cache: the same catalog.
func servesCache() ([]byte, error) { return os.ReadFile(modelsCachePath()) }

// fallsBack is what it prints from its bundled list: a catalog, exit 0.
func fallsBack() ([]byte, error) {
	return []byte(`{"models":[{"slug":"gpt-bundled","visibility":"list"}]}`), nil
}

// stubCatalog stands in `codex debug models` with print (servesCache when nil) and counts runs.
// The run is waited out before the stub is removed, so it cannot reach a later test.
func stubCatalog(t *testing.T, print func() ([]byte, error)) *atomic.Int32 {
	t.Helper()
	if print == nil {
		print = servesCache
	}
	var calls atomic.Int32
	SetCatalogCommandForTest(t, func(context.Context) ([]byte, error) {
		calls.Add(1)
		return print()
	})
	t.Cleanup(func() {
		waitFor(t, func() bool { freshMu.Lock(); defer freshMu.Unlock(); return freshRun == nil })
	})
	return &calls
}

// The verdict is the catalog the CLI serves, and only when that is Codex's cache of a fetch within
// its TTL: the CLI's output alone cannot tell a fetch from its bundled fallback.
func TestFreshCatalogTakesOnlyAFetchCodexServes(t *testing.T) {
	launchHome(t)
	now := time.Now()
	fresh := func() { writeModelsCache(t, now.Add(-time.Minute), freshModelsJSON) }
	for _, tc := range []struct {
		name   string
		before func()                 // the cache file before the run
		print  func() ([]byte, error) // the run: what it does to the file and prints
		want   bool
	}{
		{name: "a fetch the run makes", print: func() ([]byte, error) {
			writeModelsCache(t, time.Now(), freshModelsJSON)
			return servesCache()
		}, want: true},
		{name: "a cache hit within the TTL", before: func() { writeModelsCache(t, now.Add(-4*time.Minute), freshModelsJSON) }, want: true},
		{name: "a failed fetch over a stale cache", before: func() { writeModelsCache(t, now.Add(-6*time.Minute), freshModelsJSON) }, print: fallsBack},
		// Another login's or another CLI version's cache stays on disk; the CLI does not serve it.
		{name: "a fresh cache the CLI does not serve", before: fresh, print: fallsBack},
		{name: "a served list without the cache's retirement notice", before: fresh, print: func() ([]byte, error) {
			return []byte(`{"models":[{"slug":"gpt-new","visibility":"list","priority":1},{"slug":"gpt-old","visibility":"list","priority":2}]}`), nil
		}},
		{name: "a fresh cache without notices the CLI does not serve", before: func() {
			writeModelsCache(t, now.Add(-time.Minute), `[{"slug":"gpt-new","visibility":"list"}]`)
		}, print: fallsBack},
		{name: "a CLI that prints the cache and then fails", before: fresh, print: func() ([]byte, error) {
			b, _ := servesCache()
			return b, errors.New("exit 1")
		}},
		{name: "no cache file", before: func() { _ = os.Remove(modelsCachePath()) }, print: fallsBack},
		{name: "a rejected login", before: func() { writeModelsCache(t, time.Time{}, `[]`) }},
		{name: "a fresh fetch that lists nothing", before: func() { writeModelsCache(t, now, `[{"slug":"x","visibility":"hide"}]`) }},
		{name: "a fetch dated 30 s ahead", before: func() { writeModelsCache(t, time.Now().Add(30*time.Second), freshModelsJSON) }},
		{name: "an unreadable cache", before: func() { writeTree(t, modelsCachePath(), "{") }, print: fallsBack},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.before != nil {
				tc.before()
			}
			calls := stubCatalog(t, tc.print)
			snap, ok := FreshCatalog(context.Background())
			if calls.Load() != 1 {
				t.Fatalf("CLI runs = %d; want 1", calls.Load())
			}
			if !tc.want {
				if ok || snap.List != nil {
					t.Fatalf("verdict without a fetch Codex serves: %+v %v", snap, ok)
				}
				return
			}
			if !ok || len(snap.List) != 2 || snap.List[0].ID != "gpt-new" || snap.FetchedAt.IsZero() {
				t.Fatalf("snapshot = %+v %v; want gpt-new first, hidden entries dropped", snap, ok)
			}
			if _, ok := snap.Retiring["gpt-old"]; !ok {
				t.Fatalf("retiring = %+v; want gpt-old", snap.Retiring)
			}
		})
	}
}

// The picker's cache is neither read nor written, and its reads never wait on the CLI run.
// Callers share one run at a time; a caller that is already gone starts none, and one that
// leaves while waiting returns at once without cutting the run short for the rest.
func TestFreshCatalogSharesOneRunAndLeavesThePickerAlone(t *testing.T) {
	launchHome(t)
	writeModelsCache(t, time.Now(), freshModelsJSON)
	gate := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(gate) }) }
	var primed atomic.Bool
	calls := stubCatalog(t, nil)
	t.Cleanup(open) // runs before the stub's cleanup, which waits for the run to end
	catalogCommand = func(context.Context) ([]byte, error) {
		if !primed.Load() {
			return []byte(`{"models":[{"slug":"gpt-cached","visibility":"list"}]}`), nil
		}
		calls.Add(1)
		<-gate
		return servesCache()
	}
	if got := Models(); len(got) != 1 || got[0].ID != "gpt-cached" {
		t.Fatalf("priming read = %+v", got)
	}
	primed.Store(true)

	var joined atomic.Int32
	prevJoined := freshJoined
	freshJoined = func() { joined.Add(1) }
	t.Cleanup(func() { freshJoined = prevJoined })

	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := FreshCatalog(gone); ok || joined.Load() != 0 {
		t.Fatalf("a caller already gone got a verdict or joined a run (ok=%v joined=%d)", ok, joined.Load())
	}

	const n = 4
	results := make(chan bool, n)
	for range n {
		go func() {
			_, ok := FreshCatalog(context.Background())
			results <- ok
		}()
	}
	leaving, leave := context.WithCancel(context.Background())
	left := make(chan bool, 1)
	go func() {
		_, ok := FreshCatalog(leaving)
		left <- ok
	}()
	waitFor(t, func() bool { return joined.Load() == n+1 })

	picker := make(chan struct{})
	go func() {
		Models()
		Retiring("gpt-old")
		close(picker)
	}()
	recv(t, picker)
	leave()
	if recv(t, left) {
		t.Fatal("a caller that left got a verdict")
	}

	open()
	for range n {
		if !recv(t, results) {
			t.Fatal("a caller sharing the run got no verdict")
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("CLI runs = %d; want 1 shared by %d callers", calls.Load(), n+1)
	}
	if got := Models(); len(got) != 1 || got[0].ID != "gpt-cached" || Retiring("gpt-old") {
		t.Fatalf("picker cache = %+v; the fresh read must not touch it", got)
	}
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

func TestLaunchDefaultsCheckJudgesEachNamedModel(t *testing.T) {
	launchHome(t)
	previous := RememberLaunchDefaults
	t.Cleanup(func() { RememberLaunchDefaults = previous })
	RememberLaunchDefaults = func() bool { return true }
	prevDep := ModelDeprecated
	t.Cleanup(func() { ModelDeprecated = prevDep })
	ModelDeprecated = func(id string) bool { return id == "gpt-dep" || id == "gpt-new-dep" }

	// Codex fetches after the layers are saved, unless a case says otherwise.
	fetch := func(at time.Time) {
		writeModelsCache(t, at, `[
 {"slug":"gpt-new","visibility":"list","priority":1},
 {"slug":"gpt-new-dep","visibility":"list","priority":2},
 {"slug":"gpt-old","visibility":"list","priority":3,"upgrade":{"model":"gpt-new"}},
 {"slug":"codex-auto-review","visibility":"hide","priority":4}
]`)
	}
	calls := stubCatalog(t, nil)
	repo := launchRepo(t, "app")
	user := func(model string) { writeTree(t, codexConfigPath(), "model = '"+model+"'\n") }
	pin := func(model string) {
		writeTree(t, filepath.Join(repo, ".codex", "config.toml"), "model = '"+model+"'\n")
	}
	verdict := func(v *catalogVerdict) string {
		if v == nil {
			return "none"
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	check := url.Values{"repo": {"app"}, "check": {"1"}}

	for _, tc := range []struct{ model, want string }{
		{"gpt-new", `{"listed":true,"retiring":false}`},
		{"gpt-old", `{"listed":true,"retiring":true}`},
		{"gpt-new-dep", `{"listed":true,"retiring":true}`},
		{"gpt-gone", `{"listed":false,"retiring":false}`},
		{"gpt-dep", `{"listed":false,"retiring":true}`},
		{"codex-auto-review", `{"listed":false,"retiring":false}`},
	} {
		user(tc.model)
		pin(tc.model)
		fetch(time.Now())
		body := launchAnswer(t, check)
		if got := verdict(body.ModelCatalog); got != tc.want {
			t.Errorf("user %s: verdict = %s; want %s", tc.model, got, tc.want)
		}
		if got := verdict(body.ProjectModelCatalog); got != tc.want {
			t.Errorf("project %s: verdict = %s; want %s", tc.model, got, tc.want)
		}
	}

	// Different models in the two layers: each verdict is about its own value.
	user("gpt-gone")
	pin("gpt-old")
	fetch(time.Now())
	body := launchAnswer(t, check)
	if body.Model != "gpt-gone" || verdict(body.ModelCatalog) != `{"listed":false,"retiring":false}` ||
		body.ProjectModel != "gpt-old" || verdict(body.ProjectModelCatalog) != `{"listed":true,"retiring":true}` {
		t.Fatalf("two layers = %+v / %s / %s", body, verdict(body.ModelCatalog), verdict(body.ProjectModelCatalog))
	}
	// A user model saved after the fetch may be newer than the catalog: no verdict on it.
	fetch(time.Now().Add(-time.Minute))
	user("gpt-brand-new")
	if body := launchAnswer(t, check); body.Model != "gpt-brand-new" || body.ModelCatalog != nil || body.ProjectModelCatalog == nil {
		t.Fatalf("user model saved after the fetch = %+v / %s", body, verdict(body.ModelCatalog))
	}
	// The date is the read file's: a link moved to an older file while the CLI runs does not
	// lend its date to the model read before.
	cfg := codexConfigPath()
	older := cfg + ".b"
	writeTree(t, older, "model = 'gpt-gone'\n")
	fetch(time.Now().Add(-time.Minute))
	writeTree(t, cfg+".a", "model = 'gpt-brand-new'\n")
	if err := os.Chtimes(older, time.Now().Add(-2*time.Minute), time.Now().Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cfg+".a", cfg); err != nil {
		t.Fatal(err)
	}
	catalogCommand = func(context.Context) ([]byte, error) {
		calls.Add(1)
		_ = os.Remove(cfg)
		if err := os.Symlink(older, cfg); err != nil {
			return nil, err
		}
		return servesCache()
	}
	if body := launchAnswer(t, check); body.Model != "gpt-brand-new" || body.ModelCatalog != nil || body.ProjectModelCatalog == nil {
		t.Fatalf("model read before the link moved = %+v / %s", body, verdict(body.ModelCatalog))
	}
	if target, err := os.Readlink(cfg); err != nil || target != older {
		t.Fatalf("the link was not moved: %q %v", target, err)
	}
	catalogCommand = func(context.Context) ([]byte, error) { calls.Add(1); return servesCache() }
	_ = os.Remove(cfg)
	user("gpt-gone")
	fetch(time.Now())

	// A date that cannot be read costs the user layer its verdict, not the answer.
	t.Run("unreadable date", func(t *testing.T) {
		prevStat := statConfig
		t.Cleanup(func() { statConfig = prevStat })
		statConfig = func(*os.File) (os.FileInfo, error) { return nil, errors.New("EIO") }
		for _, q := range []url.Values{{"repo": {"app"}}, check} {
			body := launchAnswer(t, q)
			if body.Model != "gpt-gone" || body.ModelCatalog != nil {
				t.Fatalf("%s with no date = %+v / %s", q.Encode(), body, verdict(body.ModelCatalog))
			}
			if q.Get("check") == "1" && body.ProjectModelCatalog == nil {
				t.Fatalf("project verdict lost with the user date = %+v", body)
			}
		}
	})

	// Only the layer that names a model gets a verdict.
	if err := os.Remove(filepath.Join(repo, ".codex", "config.toml")); err != nil {
		t.Fatal(err)
	}
	if body := launchAnswer(t, check); body.ModelCatalog == nil || body.ProjectModelCatalog != nil {
		t.Fatalf("user layer only = %+v", body)
	}

	// Without check=1, with nothing named, or under a legacy profile, no CLI run is made.
	calls.Store(0)
	if body := launchAnswer(t, url.Values{"repo": {"app"}}); body.ModelCatalog != nil {
		t.Errorf("unasked verdict = %s", verdict(body.ModelCatalog))
	}
	writeTree(t, codexConfigPath(), "approval_policy = 'never'\n")
	if body := launchAnswer(t, check); body.ModelCatalog != nil || body.ProjectModelCatalog != nil {
		t.Errorf("verdict with nothing named = %+v", body)
	}
	writeTree(t, codexConfigPath(), "profile = 'p'\nmodel = 'gpt-gone'\n")
	if body := launchAnswer(t, check); body.ModelCatalog != nil || body.Unknown != unknownProfile {
		t.Errorf("verdict under a profile = %+v", body)
	}
	if calls.Load() != 0 {
		t.Fatalf("CLI runs = %d; want none", calls.Load())
	}

	// A cache Codex no longer serves as current gives no verdict rather than a guess.
	user("gpt-gone")
	writeModelsCache(t, time.Now().Add(-6*time.Minute), freshModelsJSON)
	if body := launchAnswer(t, check); body.ModelCatalog != nil {
		t.Errorf("verdict from a stale cache = %s", verdict(body.ModelCatalog))
	}
}
