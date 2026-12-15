package opencode

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestParseModels(t *testing.T) {
	out := `opencode/big-pickle
opencode/deepseek-v4-flash-free

anthropic/claude-sonnet-4-5
WARN some warning line
  opencode/hy3-free
not-a-model
`
	got := parseModels(out)
	want := []string{
		"opencode/big-pickle",
		"opencode/deepseek-v4-flash-free",
		"anthropic/claude-sonnet-4-5",
		"opencode/hy3-free",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseModels = %v, want %v", got, want)
	}
}

func TestParseModelsEmpty(t *testing.T) {
	if got := parseModels(""); len(got) != 0 {
		t.Fatalf("parseModels(empty) = %v, want []", got)
	}
}

func TestMergeCommandEnv(t *testing.T) {
	got := mergeCommandEnv(
		[]string{"PATH=/usr/bin", "OPENCODE_API_KEY=old", "KEEP=yes"},
		[]string{"OPENCODE_API_KEY=stored", "ANTHROPIC_API_KEY=anthropic", "invalid"},
	)
	want := []string{
		"PATH=/usr/bin",
		"OPENCODE_API_KEY=stored",
		"KEEP=yes",
		"ANTHROPIC_API_KEY=anthropic",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mergeCommandEnv = %v, want %v", got, want)
	}
}

// The daemon's listing includes deprecated entries (measured: 31 of 110). They must be
// dropped to line up with the CLI's output (79), otherwise retired models show up in the
// launch list.
func TestFilterDaemonModels(t *testing.T) {
	no, yes := false, true
	got := filterDaemonModels([]daemonModel{
		{ID: "gpt-5.6-luna", ProviderID: "opencode-go", Status: "active"},
		{ID: "hy3-free", ProviderID: "opencode", Status: "deprecated"},
		{ID: "kimi-k3", ProviderID: "opencode-go", Status: "active", Enabled: &yes},
		{ID: "paid-locked", ProviderID: "opencode", Status: "active", Enabled: &no},
		{ID: "", ProviderID: "opencode", Status: "active"},
		{ID: "orphan", ProviderID: "", Status: "active"},
	})
	want := []string{"opencode-go/gpt-5.6-luna", "opencode-go/kimi-k3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("filterDaemonModels = %v, want %v", got, want)
	}
}

// A running daemon is authoritative: a one-shot `opencode models` does not see the Console
// account's login (measured without a key: 8 entries from the CLI, 86 from serve).
func TestModelsPrefersRunningDaemon(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/model" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"location":{},"data":[
			{"id":"kimi-k3","providerID":"opencode-go","status":"active"},
			{"id":"hy3-free","providerID":"opencode","status":"deprecated"}]}`))
	}))
	defer srv.Close()
	orig := oauthProbe
	oauthProbe = func() (string, bool) { return srv.URL, true }
	defer func() { oauthProbe = orig }()

	modelsMu.Lock()
	modelsList, modelsAt = nil, time.Time{}
	modelsMu.Unlock()
	defer InvalidateModels()

	if got := Models(); !reflect.DeepEqual(got, []string{"opencode-go/kimi-k3"}) {
		t.Fatalf("Models = %v, want [opencode-go/kimi-k3]", got)
	}
}

// With no daemon present it falls back to the CLI as before; it never starts one to fetch.
func TestModelsFallsBackWithoutDaemon(t *testing.T) {
	orig := oauthProbe
	oauthProbe = func() (string, bool) { return "", false }
	defer func() { oauthProbe = orig }()
	if got := modelsFromDaemon(); got.ids != nil || got.up {
		t.Fatalf("no daemon present, yet got %+v", got)
	}
}

// bootingServe is a stub `opencode serve` whose answers can be moved through the 2.4 boot steps:
// GET /api/plugin and GET /api/model each answer what was last set (a 404 for an empty string).
type bootingServe struct {
	mu              sync.Mutex
	plugins, models string
}

func (b *bootingServe) set(plugins, models string) {
	b.mu.Lock()
	b.plugins, b.models = plugins, models
	b.mu.Unlock()
}

func (b *bootingServe) start(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		body := map[string]string{"/api/plugin": b.plugins, "/api/model": b.models}[r.URL.Path]
		b.mu.Unlock()
		if body == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"location":{"directory":"/w"},"data":` + body + `}`))
	}))
	t.Cleanup(srv.Close)
	orig := oauthProbe
	oauthProbe = func() (string, bool) { return srv.URL, true }
	t.Cleanup(func() { oauthProbe = orig })
	InvalidateModels()
	t.Cleanup(InvalidateModels)
}

// The 2.4 boot steps, as measured on 2.4.1 (daemonSettled): opencode's own models alone, then the
// configured providers and the Console login's models together with the plugin list.
const (
	bootBuiltin = `{"id":"tidepool-alpha-free","providerID":"opencode","status":"active","cost":[{"input":0}]}`
	bootLogin   = `{"id":"gpt-5.6-luna","providerID":"opencode-go","status":"active","cost":[{"input":1}]}`
	bootPlugins = `[{"id":"opencode.provider.opencode","source":{},"features":{},"state":{"status":"active"}}]`
)

func cliModels(t *testing.T, ids ...string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n"
	for _, id := range ids {
		script += "echo " + id + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "opencode"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// From opencode 2.4.0 a booting serve answers GET /api/model with 200 and an empty list (about
// 3 s on 2.4.0 and 2.4.1), where 2.3.x held the request. That answer is not "this account has no
// models": the picker falls back to the CLI, and that stand-in is not cached, because the CLI
// cannot see a Console login's models and caching it would hide them for a minute after the
// daemon is ready.
func TestModelsFallsBackOnAnActivatingDaemon(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cliModels(t, "opencode/tidepool-alpha-free")
	var serve bootingServe
	serve.set(`[]`, `[]`)
	serve.start(t)

	if got := Models(); !reflect.DeepEqual(got, []string{"opencode/tidepool-alpha-free"}) {
		t.Fatalf("Models with an activating daemon = %v, want the CLI's list", got)
	}
	serve.set(bootPlugins, `[`+bootBuiltin+`,`+bootLogin+`]`)
	want := []string{"opencode/tidepool-alpha-free", "opencode-go/gpt-5.6-luna"}
	if got := Models(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Models right after the daemon finished activating = %v, want %v", got, want)
	}
}

// The step after the empty one: opencode's own models are listed, the configured providers and the
// Console login's are not yet, and no plugin is listed. That partial listing is what Models()
// answers then, but it must not be cached, or the login's models stay out of the picker and the
// launch check for a minute after the serve is ready.
func TestModelsDoesNotCacheAPartialBootListing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cliModels(t, "opencode/from-cli")
	var serve bootingServe
	serve.set(`[]`, `[`+bootBuiltin+`]`)
	serve.start(t)

	if got := Models(); !reflect.DeepEqual(got, []string{"opencode/tidepool-alpha-free"}) {
		t.Fatalf("Models during the partial step = %v, want the daemon's partial listing", got)
	}
	serve.set(bootPlugins, `[`+bootBuiltin+`,`+bootLogin+`]`)
	want := []string{"opencode/tidepool-alpha-free", "opencode-go/gpt-5.6-luna"}
	if got := Models(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Models right after the serve settled = %v, want %v", got, want)
	}
}

// A settled listing keeps its minute of cache, and so does one from a serve with no /api/plugin
// at all (no signal; 2.3.x holds GET /api/model until it is whole anyway).
func TestModelsCachesASettledListing(t *testing.T) {
	for _, c := range []struct {
		name    string
		plugins string
	}{
		{"plugins listed", bootPlugins},
		{"no plugin endpoint", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			cliModels(t, "opencode/from-cli")
			var serve bootingServe
			serve.set(c.plugins, `[`+bootBuiltin+`]`)
			serve.start(t)
			if got := Models(); !reflect.DeepEqual(got, []string{"opencode/tidepool-alpha-free"}) {
				t.Fatalf("first read = %v", got)
			}
			serve.set(c.plugins, `[`+bootBuiltin+`,`+bootLogin+`]`)
			if got := Models(); !reflect.DeepEqual(got, []string{"opencode/tidepool-alpha-free"}) {
				t.Fatalf("second read within the minute = %v, want the cached listing", got)
			}
		})
	}
}

// What daemonSettled makes of each answer GET /api/plugin gave on a real serve, plus the ones that
// must not read as settled.
func TestDaemonSettled(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"2.4 booting: 503", http.StatusServiceUnavailable, `{"_tag":"ServiceUnavailableError"}`, false},
		{"2.4 booting: empty", http.StatusOK, `{"location":{"directory":"/w"},"data":[]}`, false},
		{"settled", http.StatusOK, `{"location":{"directory":"/w"},"data":` + bootPlugins + `}`, true},
		{"no endpoint", http.StatusNotFound, ``, true},
		{"unreadable", http.StatusOK, `{"data":`, false},
		{"auth refused", http.StatusUnauthorized, `{"_tag":"UnauthorizedError"}`, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		if got := daemonSettled(srv.URL); got != c.want {
			t.Errorf("%s: daemonSettled = %v, want %v", c.name, got, c.want)
		}
		srv.Close()
	}
}

// Without a daemon the CLI list is the whole answer and keeps its minute of cache: the launch
// modal fetches on every open, and each `opencode models` costs about a second.
func TestModelsCachesTheCLIListWithoutDaemon(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	orig := oauthProbe
	oauthProbe = func() (string, bool) { return "", false }
	defer func() { oauthProbe = orig }()
	dir := t.TempDir()
	bin := filepath.Join(dir, "opencode")
	write := func(id string) {
		if err := os.WriteFile(bin, []byte("#!/bin/sh\necho "+id+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("opencode/first")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	InvalidateModels()
	defer InvalidateModels()

	if got := Models(); !reflect.DeepEqual(got, []string{"opencode/first"}) {
		t.Fatalf("first read = %v", got)
	}
	write("opencode/second")
	if got := Models(); !reflect.DeepEqual(got, []string{"opencode/first"}) {
		t.Fatalf("second read within the minute = %v, want the cached CLI list", got)
	}
}

// An id dropped from the catalog keeps its name on record: if the launch guard cannot tell
// a typo from a retired model, the user doubts a correct id and keeps re-entering it.
// Measured: opencode-go/ox-alpha-free was published on 2026-08-21, went deprecated within a
// week, and launches failed with "not available".
func TestRetiredRemembersDroppedIDs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"location":{},"data":[
			{"id":"kimi-k3","providerID":"opencode-go","status":"active"},
			{"id":"ox-alpha-free","providerID":"opencode-go","status":"deprecated","cost":[{"input":0}]},
			{"id":"paid-locked","providerID":"opencode","status":"active","enabled":false}]}`))
	}))
	defer srv.Close()
	orig := oauthProbe
	oauthProbe = func() (string, bool) { return srv.URL, true }
	defer func() { oauthProbe = orig }()

	modelsMu.Lock()
	modelsList, modelsAt, retiredIDs = nil, time.Time{}, nil
	modelsMu.Unlock()
	defer InvalidateModels()

	if got := Models(); !reflect.DeepEqual(got, []string{"opencode-go/kimi-k3"}) {
		t.Fatalf("Models = %v, want [opencode-go/kimi-k3]", got)
	}
	if !Retired("opencode-go/ox-alpha-free") {
		t.Fatal("a deprecated id was not remembered as retired")
	}
	if !Retired("opencode/paid-locked") {
		t.Fatal("an enabled:false id was not remembered as retired")
	}
	// A live id, and an id that was never in the catalog at all, are not retired. Getting
	// this wrong labels a typo as "no longer available".
	if Retired("opencode-go/kimi-k3") || Retired("opencode-go/typo") {
		t.Fatal("a live / nonexistent id was judged retired")
	}
}

// The catalog command must not let the AWS credential chain resolve. opencode turns its
// built-in `amazon-bedrock` provider on whenever it does, and every ECS task carries
// AWS_CONTAINER_CREDENTIALS_RELATIVE_URI — measured on the production deployment, that made
// `opencode models` take 45 seconds against a 10-second budget, so it was killed every time
// and the launch picker showed "default only" (docs/log/64 §64.43.8).
func TestWithoutAWSCredentialChain(t *testing.T) {
	t.Setenv("AF_OPENCODE_SHOW_BEDROCK", "")
	got := withoutAWSCredentialChain([]string{
		"PATH=/usr/bin",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI=/v2/credentials/abc",
		"AWS_ACCESS_KEY_ID=AKIAEXAMPLE",
		"AWS_SECRET_ACCESS_KEY=secret",
		"AWS_SESSION_TOKEN=token",
		"AWS_PROFILE=default",
		"AWS_REGION=ap-northeast-1",
		"OPENCODE_API_KEY=stored",
	})
	want := []string{
		"PATH=/usr/bin",
		// AWS_REGION stays: it names a region, it does not authenticate. Dropping it would
		// change behaviour for anything that legitimately reads it.
		"AWS_REGION=ap-northeast-1",
		"OPENCODE_API_KEY=stored",
		"AWS_EC2_METADATA_DISABLED=true",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("withoutAWSCredentialChain = %v, want %v", got, want)
	}
}

// IMDS is not an environment variable, and on ecs-ec2 the slot's instance profile answers it.
// Dropping the container variables alone would therefore leave the chain resolvable.
func TestWithoutAWSCredentialChainClosesIMDS(t *testing.T) {
	t.Setenv("AF_OPENCODE_SHOW_BEDROCK", "")
	got := withoutAWSCredentialChain([]string{"PATH=/usr/bin"})
	if len(got) == 0 || got[len(got)-1] != "AWS_EC2_METADATA_DISABLED=true" {
		t.Fatalf("IMDS not disabled: %v", got)
	}
}

// The escape hatch has to be honoured here as well as in keepInMenu. Honouring it in only one
// of the two would mean the flag puts amazon-bedrock/* back in the menu while this function
// has already made the command unable to see it.
func TestWithoutAWSCredentialChainRespectsShowBedrock(t *testing.T) {
	t.Setenv("AF_OPENCODE_SHOW_BEDROCK", "1")
	in := []string{"PATH=/usr/bin", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI=/v2/credentials/abc"}
	got := withoutAWSCredentialChain(in)
	if !reflect.DeepEqual(got, in) {
		t.Fatalf("AF_OPENCODE_SHOW_BEDROCK=1 must leave the chain alone: %v", got)
	}
}

func TestFirstLine(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"   \n  ", ""},
		{"boom", ": boom"},
		{"first\nsecond", ": first"},
	} {
		if got := firstLine(tc.in); got != tc.want {
			t.Fatalf("firstLine(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// The price table belongs to the daemon read it came from. When the daemon goes away and the
// list comes from the CLI instead, keeping it lets the free-route verdict be made from a
// PREVIOUS catalog: a model opencode offers for free today is judged "paid" because an older
// snapshot did not price it at zero. What the user sees is the free menu losing models — and
// when that empties it, Catalog's rescue replacing the whole menu with the metered route.
func TestCLIListDropsThePreviousDaemonsPriceTable(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no stored keys, so env() is stable across both reads
	prev := UsagePref
	t.Cleanup(func() { UsagePref = prev })
	UsagePref = func() string { return UsageFree }

	// 1. A daemon read prices one catalog…
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"location":{},"data":[
			{"id":"nemotron-3-ultra-free","providerID":"opencode","status":"active","cost":[{"input":0}]}]}`))
	}))
	defer srv.Close()
	probe := oauthProbe
	oauthProbe = func() (string, bool) { return srv.URL, true }
	InvalidateModels()
	if got := Models(); len(got) != 1 {
		t.Fatalf("daemon read = %v, want one id", got)
	}
	modelsMu.Lock()
	seeded := len(freeIDs)
	modelsMu.Unlock()
	if seeded == 0 {
		t.Fatal("the daemon read left no price table — the rest of this test would pass vacuously")
	}

	// 2. …then the daemon is gone and the CLI answers with a model that snapshot never saw.
	oauthProbe = func() (string, bool) { return "", false }
	t.Cleanup(func() { oauthProbe = probe })
	dir := t.TempDir()
	script := "#!/bin/sh\necho opencode/muse-spark-1.3-contributor-free\n"
	if err := os.WriteFile(filepath.Join(dir, "opencode"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	InvalidateModels()

	ids := Models()
	if !reflect.DeepEqual(ids, []string{"opencode/muse-spark-1.3-contributor-free"}) {
		t.Fatalf("CLI read = %v", ids)
	}
	modelsMu.Lock()
	left := len(freeIDs)
	modelsMu.Unlock()
	if left != 0 {
		t.Errorf("the previous daemon's price table survived a CLI read (%d entries)", left)
	}
	// The observable half: the free route keeps the model and stays the free route. With the
	// stale table in place the id counts as paid, the menu empties, and the rescue hands back
	// the metered route instead.
	list, route := CatalogWithRoute(ids, UsageFree)
	if len(list) != 1 || route != UsageFree {
		t.Errorf("free route = %v (route=%s), want the CLI's id on the free route", idsOf(list), route)
	}
}

// WholeModels vouches only for a list read from a settled daemon: not for one taken while the serve
// boots, not for the CLI's stand-in, and never without a daemon (which must not run the CLI).
func TestWholeModels(t *testing.T) {
	const model = `[{"id":"kimi-k3","providerID":"opencode-go","status":"active"}]`
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // no opencode to fall back to
	serve := &bootingServe{}
	serve.start(t)

	serve.set(`[]`, model)
	if ids, ok := WholeModels(); ok {
		t.Fatalf("a booting serve's list %v was vouched for", ids)
	}
	serve.set(`[{"id":"p"}]`, model)
	for _, read := range []string{"fresh", "cached"} {
		if ids, ok := WholeModels(); !ok || !reflect.DeepEqual(ids, []string{"opencode-go/kimi-k3"}) {
			t.Fatalf("%s: WholeModels = %v, %v", read, ids, ok)
		}
	}
	// The daemon stops listing: what is left is the expired list, still offered by Models.
	InvalidateModels()
	serve.set(`[{"id":"p"}]`, `[]`)
	if ids, ok := WholeModels(); ok {
		t.Fatalf("a list kept after a failed read (%v) was vouched for", ids)
	}
	oauthProbe = func() (string, bool) { return "", false } // serve.start's cleanup puts it back
	if ids, ok := WholeModels(); ok || ids != nil {
		t.Fatalf("no daemon: WholeModels = %v, %v", ids, ok)
	}
}
