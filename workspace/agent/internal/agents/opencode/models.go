package opencode

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Models enumerates the models opencode can use RIGHT NOW (`opencode models`).
// The list reflects the user's connected providers — free-tier only shows the
// bundled opencode/* models; connecting a provider grows it — so it must be read
// live rather than hardcoded (unlike codex, whose catalog is fixed per CLI release
// and kept Console-side). Returns nil when the CLI is absent or errors; the launch
// picker then just offers the default.
//
// Cached briefly: the Console fetches on every launch-modal open, and the CLI call
// costs ~1s. Failures are not cached, so a transient error heals on the next open.
var modelsMu sync.Mutex
var modelsAt time.Time
var modelsList []string
var modelsEnvKey [sha256.Size]byte

// modelsWhole says modelsList is a settled daemon listing: every model this login can run. A CLI
// list, a listing taken while the serve boots and an expired one kept after an error are not.
var modelsWhole bool

func Models() []string {
	modelsMu.Lock()
	defer modelsMu.Unlock()
	return readModels()
}

// WholeModels is Models when the answer is known to be whole: a settled daemon is running and the
// list came from it. ok is false otherwise, and the caller then has no verdict on a model the list
// lacks. No daemon means no CLI run either, since that list could not be vouched for.
func WholeModels() (ids []string, ok bool) {
	if _, up := oauthProbe(); !up {
		return nil, false
	}
	modelsMu.Lock()
	defer modelsMu.Unlock()
	ids = readModels()
	return ids, modelsWhole && len(ids) > 0
}

// readModels is Models' read. Called with modelsMu held.
func readModels() []string {
	// The Agent itself does not inherit provider credentials: they live in the
	// encrypted connection store and are normally injected only into launched
	// sessions. Give the catalog command the same environment, otherwise an
	// OpenCode Go user sees only the zero-auth FREE models in the launch picker.
	spec := CurrentLaunch()
	providerEnv := spec.Env()
	envKey := sha256.Sum256([]byte(strings.Join(providerEnv, "\x00")))
	if modelsList != nil && modelsEnvKey == envKey && time.Since(modelsAt) < time.Minute {
		return modelsList
	}
	modelsWhole = false
	// Prefer the running daemon: `opencode models` is a one-shot process that does NOT
	// see a Console-account login — measured with a Console credential and no
	// OPENCODE_API_KEY, the CLI printed the 8 zero-auth models while a serve reading the
	// same store offered 86（docs/log/54）. So an OAuth-only user would get a free-tier-only
	// launch picker while their managed sessions could use the full catalog. The daemon
	// is started with the same injected env, so its list also covers the API-key case.
	read := modelsFromDaemon()
	daemonUp := read.up
	if len(read.ids) > 0 {
		modelsList = read.ids
		// A listing taken before the serve settled lacks the configured providers and the
		// Console login's models (daemonSettled). It is still the best answer now, but it is
		// not cached, so the next read asks again.
		modelsAt = time.Now()
		if !read.settled {
			modelsAt = time.Time{}
		}
		modelsEnvKey = envKey
		modelsWhole = read.settled
		return modelsList
	}
	if err := PrepareStart(spec); err != nil {
		log.Printf("opencode models: %v", err)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, spec.Bin, "models")
	cmd.Env = withoutAWSCredentialChain(mergeCommandEnv(os.Environ(), providerEnv))
	// Keep stderr. `cmd.Output()` throws it away, and this call fails silently in every other
	// respect too — the error path returns a nil list, which the picker renders exactly like
	// "this account has no models". Measured cost of that silence: a production deployment
	// where the menu was empty for hours and the operator was sent to check the connection and
	// the plan, neither of which had anything to do with it (docs/log/64 §64.43.8).
	var errb strings.Builder
	cmd.Stderr = &errb
	started := time.Now()
	out, err := cmd.Output()
	if err != nil {
		log.Printf("opencode: listing models failed after %s: %v%s", time.Since(started).Round(time.Millisecond), err, firstLine(errb.String()))
		return modelsList // stale-if-error: an expired cache still beats an empty picker
	}
	modelsList = parseModels(string(out))
	// The price and retirement tables belong to the daemon snapshot they were read from, and
	// this list did not come from it. Keeping them would let the free-route verdict be made
	// from a PREVIOUS catalog: a model the CLI offers now would be judged "paid" because an
	// older daemon read did not price it at zero, which is the opposite of what isFreeModel
	// documents ("price unknown ⇒ free"). Dropping current free models from the free menu is
	// the visible half; the other half is Catalog's rescue then replacing the whole menu.
	freeIDs, retiredIDs = nil, nil
	// A daemon that is up but listed nothing is usually a serve still booting (from 2.4.0 its
	// instance answers 200 with an empty list for about 3 s), and this CLI list is only its
	// stand-in: it lacks every model a Console login brings. Caching it would hide those for a
	// minute after the daemon is ready, so it is kept for stale-if-error but not as fresh.
	modelsAt = time.Now()
	if daemonUp {
		modelsAt = time.Time{}
	}
	modelsEnvKey = envKey
	return modelsList
}

// daemonModel is one entry of GET /api/model (measured against the live OpenAPI).
type daemonModel struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Status     string `json:"status"`  // "active" | "deprecated"
	Enabled    *bool  `json:"enabled"` // pointer, so a missing field is distinguishable from false
	// Cost is the per-tier price table. The free/paid verdict borrows opencode's own rule
	// (its plugin treats `cost.some(c => c.input > 0)` as paid and disables those without auth).
	Cost []struct {
		Input float64 `json:"input"`
	} `json:"cost"`
}

// freeIDs is the set of zero-cost model ids from the last daemon read - the material for the
// free-tier (UsageFree) verdict. A CLI-derived list carries no prices, so it stays empty.
var freeIDs map[string]bool

// retiredIDs is the set of ids the last daemon read reported as gone (status
// "deprecated" / enabled:false). They are dropped from the catalog by
// filterDaemonModels — opencode's own `opencode models` drops them too — but keeping
// the NAMES lets a launch that asks for one say why, instead of a bare "unavailable".
//
// Measured (2026-08-27): deprecated does not mean "merely hidden from the list", it means the
// model is gone. The auth-free models split cleanly along that line: running the deprecated
// glm-5-free / kimi-k2.5-free / minimax-m3-free made the gateway return a server error, while
// the unmarked nemotron-3-ultra-free / mimo-v2.5-free went through.
var retiredIDs map[string]bool

// Retired reports whether id was in the live catalog but is no longer usable. Always
// false when the catalog came from the CLI: `opencode models` never prints a retired
// id, so there is nothing to tell apart from a typo — the caller falls back to its
// generic "unavailable" message.
func Retired(id string) bool {
	modelsMu.Lock()
	defer modelsMu.Unlock()
	return retiredIDs[strings.TrimSpace(id)]
}

// isFreeModel reports whether id is billed at zero. When the price is unknown (nothing came
// from the daemon, i.e. the list is CLI-derived) it answers true: the free tier gets no
// OPENCODE_API_KEY injected, so the opencode.ai list that CLI returns holds free-tier models
// only anyway (measured). Answering false here empties the free-tier menu and the guard falls
// back to showing everything.
func isFreeModel(id string) bool {
	modelsMu.Lock()
	defer modelsMu.Unlock()
	if len(freeIDs) == 0 {
		return true
	}
	return freeIDs[id]
}

// daemonRead is one catalog read from a running serve.
type daemonRead struct {
	ids []string
	// up says whether a daemon was there at all: a CLI list read while one was up is only its
	// stand-in and is not cached.
	up bool
	// settled says whether the listing was taken after the serve finished loading its plugins
	// (daemonSettled); a listing from before may be partial.
	settled bool
}

// modelsFromDaemon reads the catalog from a serve that is ALREADY running (starting one
// for a picker refresh would be a surprise). nil ids mean there is no daemon or it could not
// answer, so the caller falls back to the CLI. Called with modelsMu held (it refreshes freeIDs).
var modelsFromDaemon = func() daemonRead {
	gen, _ := Serve().liveGen() // not live: noteServeListing drops the read
	epoch := listingStart()
	addr, up := oauthProbe()
	if !up {
		return daemonRead{}
	}
	// Asked before the listing, so a settled answer vouches for the listing read after it.
	settled := daemonSettled(addr)
	var env envelope[[]daemonModel]
	if err := daemonJSON("GET", addr, "/api/model", nil, &env); err != nil {
		return daemonRead{up: true}
	}
	ids := filterDaemonModels(env.Data)
	if settled {
		noteServeListing(gen, epoch, ids) // Status's launch_ready (launch_ready.go)
	}
	// Refresh the zero-cost set from the same read, so the free-tier verdict and the list come
	// from one snapshot.
	free := make(map[string]bool, len(ids))
	retired := make(map[string]bool)
	for _, m := range env.Data {
		if m.ID == "" || m.ProviderID == "" {
			continue
		}
		id := m.ProviderID + "/" + m.ID
		if freeCost(m.Cost) {
			free[id] = true
		}
		if m.Status == "deprecated" || (m.Enabled != nil && !*m.Enabled) {
			retired[id] = true
		}
	}
	// caller (Models) already holds modelsMu - do not lock twice
	freeIDs, retiredIDs = free, retired
	return daemonRead{ids: ids, up: true, settled: settled}
}

// daemonSettled reports whether the serve has finished loading its plugins, which is when its
// model listing becomes whole. From 2.4.0 GET /api/model answers while the serve boots, and
// its documentation says the snapshot "may precede initial plugin settlement": measured on
// 2.4.1, it lists nothing, then opencode's own models alone for 0.3-1 s, then the configured
// providers. GET /api/plugin answers 503 or an empty list over that whole window and lists
// every plugin from the step the configured providers appear (measured over 10 boots, the
// plugins read first: never a listed plugin with the configured provider missing). 2.3.x holds
// both requests until the serve has settled.
//
// When in doubt this answers false, which costs one more HTTP read on the next refresh. A 404
// is the exception: a serve without the endpoint gives no signal, and treating it as unsettled
// would stop caching for good.
func daemonSettled(addr string) bool {
	req, err := http.NewRequest("GET", addr+"/api/plugin", nil)
	if err != nil {
		return false
	}
	res, err := oauthClient.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return true
	}
	if res.StatusCode != http.StatusOK {
		return false
	}
	var env envelope[[]json.RawMessage]
	if json.NewDecoder(res.Body).Decode(&env) != nil {
		return false
	}
	return len(env.Data) > 0
}

// freeCost mirrors opencode's own rule: paid as soon as one input price is above zero.
func freeCost(tiers []struct {
	Input float64 `json:"input"`
}) bool {
	for _, t := range tiers {
		if t.Input > 0 {
			return false
		}
	}
	return true
}

// filterDaemonModels shapes the daemon's raw list into the same "provider/model" ids the
// CLI prints. Deprecated entries are dropped: the daemon's list includes them (measured, 31 of
// 110), and without matching the CLI's output (79) the launch list would carry retired models.
func filterDaemonModels(ms []daemonModel) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		if m.ID == "" || m.ProviderID == "" || m.Status == "deprecated" {
			continue
		}
		if m.Enabled != nil && !*m.Enabled {
			continue
		}
		out = append(out, m.ProviderID+"/"+m.ID)
	}
	return out
}

// InvalidateModels drops the cached catalog so the next read re-runs
// `opencode models`. The cache key is the injected provider env (auth.go), which a
// Console OAuth login does NOT change — the credential lands in opencode's own auth
// store — so an authentication change has to say so explicitly or the launch picker
// keeps the pre-login catalog for up to a minute (docs/log/54, when a change takes effect).
func InvalidateModels() {
	modelsMu.Lock()
	modelsAt = time.Time{}
	modelsMu.Unlock()
	// Status's launch_ready reads the same catalogue, which an account change reloads in place.
	invalidateListing()
	// The declared per-model windows come out of the config this same write just moved
	// (window.go), so one entry point drops both caches.
	invalidateWindows()
}

// awsChainEnv is every variable that lets the AWS SDK's credential chain resolve. Removing
// them is what keeps `amazon-bedrock` out of the catalog command; IMDS is not an environment
// variable, so it is closed separately with AWS_EC2_METADATA_DISABLED (on ecs-ec2 the slot's
// instance profile is reachable, so dropping the container variables alone is not enough).
var awsChainEnv = []string{
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
	"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_CREDENTIALS_FULL_URI",
	"AWS_CONTAINER_AUTHORIZATION_TOKEN", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE",
	"AWS_PROFILE", "AWS_ROLE_ARN", "AWS_WEB_IDENTITY_TOKEN_FILE",
	"AWS_SHARED_CREDENTIALS_FILE", "AWS_CONFIG_FILE",
}

// withoutAWSCredentialChain blinds `opencode models` to AWS, because opencode enables its
// built-in `amazon-bedrock` provider whenever the chain RESOLVES — and every ECS task carries
// AWS_CONTAINER_CREDENTIALS_RELATIVE_URI, so it always does.
//
// 🔴 This is a COST fix, not a cosmetic one, and it is a different bug from the one
// keepInMenu answers. keepInMenu drops `amazon-bedrock/…` from the list Catalog() shapes —
// i.e. AFTER this command has already run. Measured on the production deployment
// (docs/log/64 §64.43.8): with the chain resolving, `opencode models` took **45 seconds**
// (18.8s of it CPU) against a 10-second budget, so it was killed every single time and the
// picker fell back to "default only". The shaping never got a list to shape. Raising the
// timeout does not fix that — 18.8s of CPU is over any budget this path can justify, since
// the Console asks on every launch-modal open.
//
// Nothing is lost: these models cannot run here anyway. WsTaskRole carries no policies on
// purpose, so bedrock:InvokeModel is AccessDenied, and af never exports AWS_PROFILE into a
// session or the serve daemon. AF_OPENCODE_SHOW_BEDROCK=1 puts the chain back for a
// deployment that wired credentials up some other way — the same escape hatch keepInMenu has,
// and it has to be honoured HERE too, or the flag would show a menu this function emptied.
//
// Scope is this one subprocess. The Agent normally withholds the container variables from
// everything it starts (awsx.IsolateWorkloadChain); this still matters where a deployment
// opted back in with AF_WS_WORKLOAD_AWS=1, which is also what Bedrock through the task role
// needs on top of AF_OPENCODE_SHOW_BEDROCK.
func withoutAWSCredentialChain(env []string) []string {
	if envOr("AF_OPENCODE_SHOW_BEDROCK", "") == "1" {
		return env
	}
	drop := make(map[string]bool, len(awsChainEnv))
	for _, k := range awsChainEnv {
		drop[k] = true
	}
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		if ok && drop[name] {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "AWS_EC2_METADATA_DISABLED=true")
}

// firstLine trims a captured stderr down to something a log line can carry. Empty stays
// empty so the caller's message does not end in a dangling separator.
func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	const max = 200
	if len(s) > max {
		s = s[:max] + "…"
	}
	return ": " + s
}

// mergeCommandEnv applies stored connection values over the Agent's inherited
// environment without leaving duplicate names. The stored value must win if an
// image/operator environment happens to define the same provider variable.
func mergeCommandEnv(base, overrides []string) []string {
	out := append([]string(nil), base...)
	indexes := make(map[string]int, len(out))
	for i, entry := range out {
		if name, _, ok := strings.Cut(entry, "="); ok {
			indexes[name] = i
		}
	}
	for _, entry := range overrides {
		name, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if i, exists := indexes[name]; exists {
			out[i] = entry
			continue
		}
		indexes[name] = len(out)
		out = append(out, entry)
	}
	return out
}

// parseModels keeps provider/model lines and drops anything else (blank lines,
// warnings, future banners): a model id is a single token containing "/".
func parseModels(out string) []string {
	list := []string{}
	for _, ln := range strings.Split(out, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.ContainsAny(ln, " \t") || !strings.Contains(ln, "/") {
			continue
		}
		list = append(list, ln)
	}
	return list
}
