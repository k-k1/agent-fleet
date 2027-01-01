package mcpreg

// Tenant distribution — the Workspace half of docs/log/48 §6 / P4.
//
//	tenant_admin ──▶ CP /api/admin/mcp-servers        (control-plane/mcp_server.go)
//	                     │
//	agent ──(AF_MCP_TOKEN)──▶ CP GET /internal/mcp-servers
//	                     │
//	                 ~/.config/agent-fleet/mcp-tenant.json (0600 cache)
//
// Three properties this file exists to guarantee:
//
//   - **fail-open.** An unreachable CP keeps the previous cache. Fail-closed would mean
//     a CP blip silently strips MCP servers out of every member's next session, which is
//     worse than serving a slightly stale set. FetchedAt is surfaced so the Console can
//     show HOW stale (docs/log/48 §6).
//   - **the tenant cannot ship a command.** Every incoming definition is re-validated
//     locally and anything that is not a well-formed remote server is dropped. ADR0031
//     decision 2 is enforced three times over — the CP table has no command columns, the CP
//     API refuses stdio, and this drops it if it ever arrives anyway. The last one is the
//     only check that runs on the machine that would execute the command.
//   - **the member's own values survive.** For a user_secret definition the CP sends
//     header NAMES only; the values come from the local encrypted store (see compose).
//
// The cache is written only when the set actually changed, so a poll that finds nothing
// new does not churn the file (and does not trigger a materialize).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cpurl"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// TenantPollInterval is how often the agent re-pulls the distributed set. Five minutes
// is the same order as the other CP-backed caches: long enough to be invisible in CP
// load, short enough that an admin's edit lands without anyone asking for a refresh.
const TenantPollInterval = 5 * time.Minute

// ErrTenantBridgeOff reports that this deployment has no distribution bridge — the CP
// injects AF_CP_BASE_URL / AF_MCP_TOKEN only when it has a public base URL. It is a
// normal state (single-node dev), not a failure, so callers stay quiet about it.
var ErrTenantBridgeOff = fmt.Errorf("tenant MCP distribution is not configured in this deployment")

// TenantFetchResult describes one poll for the log and for the Console's refresh button.
type TenantFetchResult struct {
	Servers int `json:"servers"`
	// Dropped counts definitions refused by local validation. Non-zero means the CP and
	// this agent disagree about what a legal definition is — worth surfacing, since the
	// affected servers simply will not appear for the member.
	Dropped int `json:"dropped"`
	// Unreadable is the CP's count of rows whose headers would not decrypt, so the
	// Console can say the set is incomplete for a reason that is not the member's fault.
	Unreadable int   `json:"unreadable,omitempty"`
	Changed    bool  `json:"changed"`
	FetchedAt  int64 `json:"fetchedAt"`
	// EndedOAuth names the OAuth servers whose sign-in this fetch ended: the tenant stopped
	// distributing them, moved them to another URL, took OAuth off them or changed their client.
	// A grant belongs to the URL it was made for, so the caller ends these (EndTenantSignIn).
	EndedOAuth []EndedOAuth `json:"-"`
}

// The poll and the Console's refresh fetch concurrently, so their answers can arrive in either
// order. Each fetch is numbered when it starts, and the cache is written one answer at a time, never
// by one older than an answer already written: the older would replace the newer set, and with it
// a daily limit the meter reads from the cache.
var (
	tenantFetchSeq atomic.Uint64
	tenantApplyMu  sync.Mutex
	// tenantApplied is the number of the newest fetch whose answer was written, and
	// tenantAppliedRes what that fetch reported: an older answer reports it in its place.
	tenantApplied    uint64
	tenantAppliedRes TenantFetchResult
)

// FetchTenant pulls the tenant set from the CP and updates the cache. It returns an
// error only for a real failure to talk to the CP; a successful fetch of zero servers is
// a legitimate result (the tenant distributes nothing) and clears the cache.
func FetchTenant() (TenantFetchResult, error) {
	res, err := fetchTenant()
	if err == nil {
		// A new limit or revision alone is no change to the set (runtimeDefs), but the meter
		// should adopt it now; an unchanged cache file makes this a stat.
		AdoptTenantLimits()
	}
	return res, err
}

func fetchTenant() (TenantFetchResult, error) {
	seq := tenantFetchSeq.Add(1)
	base := cpurl.Request()
	token := os.Getenv("AF_MCP_TOKEN")
	if base == "" || token == "" {
		return TenantFetchResult{}, ErrTenantBridgeOff
	}
	req, err := http.NewRequest(http.MethodGet, base+"/internal/mcp-servers", nil)
	if err != nil {
		return TenantFetchResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (redirectpolicy.Client(20 * time.Second)).Do(req)
	if err != nil {
		return TenantFetchResult{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return TenantFetchResult{}, fmt.Errorf("CP MCP registry API error (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var wire struct {
		Servers    []ServerDef `json:"servers"`
		Unreadable int         `json:"unreadable"`
		// WatchSources: the tenant switch, off unless the CP says true.
		WatchSources bool `json:"watchSources"`
		// AssistantSources: the tenant switch of the Assistant's MCP sources, same rule.
		AssistantSources bool `json:"assistantSources"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return TenantFetchResult{}, fmt.Errorf("CP MCP registry response is not JSON: %w", err)
	}
	kept, dropped := acceptTenant(wire.Servers)
	res := TenantFetchResult{Servers: len(kept), Dropped: dropped, Unreadable: wire.Unreadable, FetchedAt: time.Now().Unix()}
	tenantApplyMu.Lock()
	defer tenantApplyMu.Unlock()
	if seq < tenantApplied {
		// A fetch that started later has already written its answer: this one is older, and
		// reports what is in force, with nothing for the caller to do again.
		return tenantAppliedRes, nil
	}
	cache := loadTenantCache()
	// Grants an earlier set ended and could not take out of the store go first: applying another
	// set could make one of them serve again.
	if err := sweepRetired(cache.Retired); err != nil {
		return res, err
	}
	prev := cache.Servers
	kept, lostPins := keepCatalogPins(cachedPins(cache), kept)
	res.Servers, res.Dropped = len(kept), res.Dropped+lostPins
	res.EndedOAuth = endedOAuth(prev, kept)
	// A catalog definition the answer changes or removes is written under its gate, as a member's
	// edit is (Update): no sign-in or renewal is between its check of the definition and the
	// request it allowed, and the generation bump ends the sign-ins prepared before.
	var gates []*gateWrite
	for _, id := range defsChanged(prev, kept) {
		gw := catalogGate(id).write()
		gates = append(gates, gw)
		defer gw.done()
	}
	// The grants a catalog change ends are chosen now, under the gates (no grant of these
	// definitions is stored or renewed meanwhile), and written as retired with the set: a grant
	// made after this poll is never taken for one, and ending them cannot be lost between two
	// writes.
	ending, err := endingGrants(res.EndedOAuth, kept)
	if err != nil {
		// Without the store the grants to end are not known: applying the set without them would
		// let a later read bring them back.
		return res, err
	}
	var retired []string
	for _, gs := range ending {
		for i := range gs {
			retired = append(retired, grantKey(&gs[i]))
		}
	}
	sort.Strings(retired)
	// The set and the switch go out in one write: a write that fails leaves the whole previous
	// cache in place, so this answer is either in force or not at all.
	changed, err := saveTenantCacheRetiring(kept, res.FetchedAt, tenantSwitches{Watch: wire.WatchSources, Assistant: wire.AssistantSources}, retired)
	if err != nil {
		return res, err
	}
	for _, gw := range gates {
		gw.changed = true
	}
	if err := sweepRetired(retired); err != nil {
		// The set that ended them is in force, so they serve nothing; the next poll removes them.
		log.Printf("mcp tenant: %d ended grant(s) stay in the store until the next poll: %v", len(retired), err)
	}
	for i := range res.EndedOAuth {
		e := &res.EndedOAuth[i]
		e.Removed = ending[e.ID]
		endEditedGrants(e.ID, e.Removed)
	}
	res.Changed = changed
	tenantApplied = seq
	tenantAppliedRes = TenantFetchResult{Servers: res.Servers, Dropped: res.Dropped, Unreadable: res.Unreadable, FetchedAt: res.FetchedAt}
	return res, nil
}

// acceptTenant filters a distributed set down to what is safe to use here. A definition
// is dropped when it is not a valid remote server — most importantly a stdio one, which
// would be an admin executing a command inside this container (ADR0031 decision 2).
//
// A user_secret definition arrives with empty header values, which Validate allows (it
// checks shape, not completeness) and Ready() later refuses until the member fills them
// in — so it is kept here and simply stays inert until it is usable.
func acceptTenant(in []ServerDef) (kept []ServerDef, dropped int) {
	for _, d := range in {
		d.Origin = OriginTenant
		d.Targets.Watch = false // a watch source is a member's own server, never a distributed one
		d.Enabled = true        // the CP only distributes enabled rows; local opt-out is applied in compose
		if d.Transport != TransportHTTP {
			dropped++
			continue
		}
		if err := Validate(d); err != nil {
			dropped++
			continue
		}
		if d.CatalogRef != nil {
			// A reference that does not describe the definition is dropped with it, not
			// ignored: without it the server would be signed in to unchecked.
			if !tenantCatalogRefValid(d) {
				dropped++
				continue
			}
			ref := *d.CatalogRef
			d.CatalogRef = &ref
		}
		kept = append(kept, d)
	}
	return kept, dropped
}

// EndedOAuth is one definition whose sign-in a tenant fetch ended.
type EndedOAuth struct {
	ID string
	// Group is the shared grant's group the definition was in (grantGroup), "" when its grant was
	// its own.
	Group string
	// GroupGone: no definition of the new set is in Group. Its grant then ends with it; while one
	// is, the grant follows the change (the definition reads as needing more permission).
	GroupGone bool
	// Catalog: the definition had a catalog reference, so a revocation goes out under the
	// catalog's network rules.
	Catalog bool
	// IssuerMoved: the definition stays, and its catalog reference now names another issuer.
	// The grants that end are Obsolete, chosen when the poll applied the move: its own grants the
	// new reference does not allow. Exactly those go, so a later poll that pins the old issuer
	// again does not bring them back, and a grant stored after the poll is not taken for one. A
	// group's grant is not used for it any more (grantApplies) and keeps serving the group. No
	// sign-in ends: those prepared before the poll ended with its generation (fetchTenant).
	IssuerMoved bool
	// Pinned: the definition was catalog-pinned (tenantPinned). Its Removed grants are retired
	// without a revocation: an unsigned poll is no confirmation of the pin (keepCatalogPins can
	// put the cached one back into it), and the revocation would send the refresh token and the
	// client's credentials to an authorization server the pin may have left (catalog_pin.go).
	Pinned bool
	// Removed are, for a definition with a catalog reference before or after the change, the own
	// grants the poll ended, chosen when it applied the change and retired with the set it wrote
	// (tenantCache.Retired): they serve nothing from then on, across a later poll and a restart
	// alike. What is left is revoking them, which is best effort.
	Removed []secrets.MCPOAuthGrant
}

// endedOAuth lists the OAuth definitions of prev whose sign-in next no longer covers: gone,
// another URL, no longer OAuth, or another tenant client (a grant made with a confidential
// client is renewed through the CP with that client, which may be gone). Only what the tenant changed counts here; a member's own
// opt-out keeps the grant, so switching the server back on needs no new sign-in.
func endedOAuth(prev, next []ServerDef) []EndedOAuth {
	now := make(map[string]ServerDef, len(next))
	groups := map[string]bool{}
	for _, d := range next {
		now[d.ID] = d
		if g := grantGroup(d); g != "" {
			groups[g] = true
		}
	}
	var out []EndedOAuth
	for _, p := range prev {
		if p.Auth != AuthOAuth {
			continue
		}
		n, ok := now[p.ID]
		pinned := tenantPinned(p)
		if !ok || n.Auth != AuthOAuth || !sameURL(n.URL, p.URL) || !reflect.DeepEqual(n.OAuthClient, p.OAuthClient) {
			g := grantGroup(p)
			out = append(out, EndedOAuth{ID: p.ID, Group: g, GroupGone: g != "" && !groups[g],
				Catalog: p.CatalogRef != nil || (ok && n.CatalogRef != nil), Pinned: pinned})
			continue
		}
		if r := n.CatalogRef; r != nil && catalogIssuerMoved(p.CatalogRef, r) {
			out = append(out, EndedOAuth{ID: p.ID, Catalog: true, IssuerMoved: true, Pinned: pinned})
		}
	}
	return out
}

// EndTenantSignIn ends what a tenant fetch ended for e (revoked at the authorization server when
// it offers that, deleted locally either way). The definition's own grants go, as before, a tenant
// client's grant made before groups existed included. A shared grant goes only with its group:
// until then it keeps serving the group's other servers, and this one, no longer what the grant
// was made for, reads as needing more permission.
func EndTenantSignIn(ctx context.Context, e EndedOAuth) error {
	if e.Catalog {
		ctx = withCatalogNet(ctx) // the revocation goes to an endpoint a catalog entry led to
	}
	own := func(g *secrets.MCPOAuthGrant) bool {
		_, member := grantMember(g, e.ID)
		return member && g.Group == ""
	}
	if e.Catalog {
		// The grants were chosen and taken out when the poll applied the change: a sign-in made
		// since is the definition's new one and stays, and so does one open now.
		for _, g := range e.Removed {
			if !e.Pinned {
				revokeUnstored(ctx, g)
			}
		}
	} else if _, err := disconnectWhere(ctx, e.ID, "", own); err != nil {
		return err
	}
	if e.Group == "" || !e.GroupGone {
		return nil
	}
	// For a catalog change only the group's own sign-ins end with its grant: one this server
	// opened alone since the poll is its new sign-in.
	_, err := disconnectWhere(ctx, e.ID, e.Group, func(g *secrets.MCPOAuthGrant) bool { return g.Group == e.Group },
		disconnectOpt{groupOnly: e.Catalog})
	return err
}

// sameURL compares two server URLs the way a grant's resource is compared, so an edit that only
// changes the spelling (host case, a default port) ends no sign-in.
func sameURL(a, b string) bool {
	x, ok1 := canonicalResource(a)
	y, ok2 := canonicalResource(b)
	if !ok1 || !ok2 {
		return a == b
	}
	return x == y
}

// tenantSwitches are the tenant-wide switches that ride on the server-set poll.
type tenantSwitches struct{ Watch, Assistant bool }

func switchesOf(c tenantCache) tenantSwitches {
	return tenantSwitches{Watch: c.WatchSources, Assistant: c.AssistantSources}
}

// saveTenantCache writes the server set and the tenant's switches, and reports whether
// the set changed. The comparison ignores FetchedAt on purpose: stamping a new time on an
// unchanged set would make every poll look like a change and re-materialize every CLI config for
// nothing.
func saveTenantCache(servers []ServerDef, fetchedAt int64, sw tenantSwitches) (bool, error) {
	return saveTenantCacheRetiring(servers, fetchedAt, sw, nil)
}

// saveTenantCacheRetiring is saveTenantCache that records retired with the set (tenantCache.Retired).
func saveTenantCacheRetiring(servers []ServerDef, fetchedAt int64, sw tenantSwitches, retired []string) (bool, error) {
	prev := loadTenantCache()
	same := reflect.DeepEqual(runtimeDefs(prev.Servers), runtimeDefs(servers))
	if same && prev.FetchedAt != 0 {
		// Still refresh the stamp so the Console does not show a set as stale when it was
		// just confirmed — but say "unchanged" so no materialize is triggered.
		// A change no CLI configuration reads (the group label, the daily limit, the revision, the switch) is
		// stored but is not a change.
		if switchesOf(prev) != sw || !reflect.DeepEqual(normalizeDefs(prev.Servers), normalizeDefs(servers)) {
			// The label, the limit and the switch are read by the Console, the meter and the
			// watch engine: a write that fails is reported, unlike the stamp below, which only
			// keeps the set from looking stale.
			return false, writeTenantCacheWith(servers, fetchedAt, sw, retired)
		}
		_ = writeTenantCacheWith(prev.Servers, fetchedAt, sw, retired)
		return false, nil
	}
	if err := writeTenantCacheWith(servers, fetchedAt, sw, retired); err != nil {
		return false, err
	}
	return !same, nil
}

// writeTenantCache writes servers and keeps the tenant switches the cache holds.
func writeTenantCache(servers []ServerDef, fetchedAt int64) error {
	c := loadTenantCache()
	return writeTenantCacheWith(servers, fetchedAt, switchesOf(c), c.Retired)
}

func writeTenantCacheWith(servers []ServerDef, fetchedAt int64, sw tenantSwitches, retired []string) error {
	b, err := json.Marshal(tenantCache{FetchedAt: fetchedAt, Servers: servers, WatchSources: sw.Watch, AssistantSources: sw.Assistant,
		Pins: nextPins(cachedPins(loadTenantCache()), servers), Retired: retired})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(tenantCachePath()), 0o700); err != nil {
		return err
	}
	// 0600: the cache holds the tenant's header values in plaintext (docs/log/48 §5.1 —
	// unavoidable, since the CLIs have to be able to read them; the mitigation is the
	// mode and staying inside home).
	defer sendgen.Decide()() // the tenant switches are in it
	return tenantCacheWrite(tenantCachePath(), b, 0o600)
}

// tenantCacheWrite writes the tenant cache file; a var so a test can see each write and fail one.
var tenantCacheWrite = writeFileAtomic

// runtimeDefs is normalizeDefs without the fields no CLI configuration reads (the Console's label,
// the relay's daily limit, the CP's revision), so a change to them alone does not count as a change of the set (it
// would re-materialize every CLI configuration).
func runtimeDefs(in []ServerDef) []ServerDef {
	out := normalizeDefs(in)
	for i := range out {
		out[i].GroupLabel = ""
		out[i].DailyCallLimit = 0
		out[i].Revision = 0
	}
	return out
}

// normalizeDefs makes two sets comparable regardless of nil-vs-empty map/slice
// differences that a JSON round-trip introduces.
func normalizeDefs(in []ServerDef) []ServerDef {
	out := make([]ServerDef, 0, len(in))
	for _, d := range in {
		if len(d.Args) == 0 {
			d.Args = nil
		}
		if len(d.Env) == 0 {
			d.Env = nil
		}
		if len(d.Headers) == 0 {
			d.Headers = nil
		}
		if len(d.Kinds) == 0 {
			d.Kinds = nil
		}
		out = append(out, d)
	}
	return out
}

// WatchSourcesAllowed is the tenant switch for member-added watch sources (ADR 0133 §8). It
// answers false until the CP has said true: no bridge, a CP that predates the switch and a
// cache that cannot be read are all "off". An unreachable CP keeps the last answer, as the
// server set does; the switch going off reaches the engine with the next poll (TenantPollInterval).
func WatchSourcesAllowed() bool { return loadTenantCache().WatchSources }

// AssistantSourcesAllowed is the tenant switch for the Assistant's MCP sources (ADR 0159 decision
// 7), off until the CP has said true, as WatchSourcesAllowed is.
func AssistantSourcesAllowed() bool { return loadTenantCache().AssistantSources }

// endingGrants are, by definition, the own grants (not a group's) the catalog changes of ended
// end: for an issuer move those the new reference does not allow, for any other change of a
// definition with a catalog reference before or after it, every one. Read from the store as it is
// now; a store that cannot be read is an error when there is anything to choose.
func endingGrants(ended []EndedOAuth, next []ServerDef) (map[string][]secrets.MCPOAuthGrant, error) {
	any := false
	for _, e := range ended {
		any = any || e.Catalog
	}
	if !any {
		return nil, nil
	}
	data, err := secrets.Load()
	if err != nil {
		return nil, fmt.Errorf("mcp tenant: the grants a change ends could not be read: %w", err)
	}
	out := map[string][]secrets.MCPOAuthGrant{}
	for _, e := range ended {
		if !e.Catalog {
			continue
		}
		var d ServerDef
		for _, n := range next {
			if n.ID == e.ID {
				d = n
			}
		}
		for _, g := range data.MCPOAuth {
			if _, member := grantMember(&g, e.ID); !member || g.Group != "" {
				continue
			}
			// A grant of another pin generation goes even at an issuer the new pin allows: the
			// pin moved away and back, and the grant is of the first visit (catalog_pin.go).
			if !e.IssuerMoved || !pinAllows(d, g.Issuer) || (tenantPinned(d) && g.CatalogPinGen != d.CatalogRef.PinGen) {
				out[e.ID] = append(out[e.ID], g)
			}
		}
	}
	return out, nil
}

// sweepRetired takes the grants keys names out of the store.
func sweepRetired(keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	var removed []string
	err := updateGrantSecrets(func(s *secrets.Data) error {
		kept := s.MCPOAuth[:0]
		removed = removed[:0]
		for _, g := range s.MCPOAuth {
			if containsString(keys, grantKey(&g)) {
				removed = append(removed, g.SignInID)
			} else {
				kept = append(kept, g)
			}
		}
		s.MCPOAuth = kept
		return nil
	})
	if err == nil {
		forgetPinStores(removed)
	}
	return err
}

// retiredSnap is the tenant cache's Retired, read again whenever the file changes: every write
// renames a new file into place (writeFileAtomic), so a write is another file even within one
// mtime tick. The cache is the one place a retirement is recorded, so a restart reads it too.
var retiredSnap struct {
	sync.Mutex
	path string
	file os.FileInfo
	keys map[string]bool
}

// grantRetired reports whether the tenant cache in force lists g as retired. A cache that is there
// and cannot be read answers true and is not remembered: an empty set kept for a failed read would
// let a retired grant serve until the next write.
func grantRetired(g *secrets.MCPOAuthGrant) bool {
	path := tenantCachePath()
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false // no cache: no tenant definition either
	}
	if err != nil {
		return true
	}
	retiredSnap.Lock()
	defer retiredSnap.Unlock()
	if f := retiredSnap.file; retiredSnap.path != path || f == nil || !os.SameFile(f, st) || !f.ModTime().Equal(st.ModTime()) || f.Size() != st.Size() {
		b, err := os.ReadFile(path)
		var c tenantCache
		if err == nil {
			err = json.Unmarshal(b, &c)
		}
		if err != nil {
			retiredSnap.path, retiredSnap.file, retiredSnap.keys = "", nil, nil
			return true
		}
		keys := map[string]bool{}
		for _, k := range c.Retired {
			keys[k] = true
		}
		retiredSnap.path, retiredSnap.file, retiredSnap.keys = path, st, keys
	}
	return retiredSnap.keys[grantKey(g)]
}

// forgetRetiredSnap drops the remembered set; the next check reads the file.
func forgetRetiredSnap() {
	retiredSnap.Lock()
	retiredSnap.path, retiredSnap.file, retiredSnap.keys = "", nil, nil
	retiredSnap.Unlock()
}
