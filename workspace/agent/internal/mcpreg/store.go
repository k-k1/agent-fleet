package mcpreg

// User-scope CRUD and the effective-registry composition (docs/log/48 §3〜§4).
//
//	effective = builtin(connected) ∪ tenant(distributed, minus opt-out) ∪ user
//
// Name collisions resolve to TENANT: an admin-distributed definition must not be
// shadowable by a local one, or "everyone has X" stops being true. A user row that
// collides is kept on disk (nothing is silently deleted) but marked and skipped.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cpurl"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// ErrNotFound is returned for an unknown id.
var ErrNotFound = errors.New("MCP server not found")

// ErrReadOnly is returned when a tenant/builtin row is edited or deleted locally.
// It must not promise a disable: whether that works depends on the origin (ErrNotToggleable).
var ErrReadOnly = errors.New("this server is not editable")

// ErrNotToggleable is returned when a built-in row is switched on or off. A built-in's
// availability is its connection status, so it has no local opt-out.
var ErrNotToggleable = errors.New("this server cannot be disabled or enabled")

// ErrNameTaken is returned when a name already exists in the effective registry.
var ErrNameTaken = errors.New("a server with this name is already registered")

// tenantCachePath stays in AgentConfigDir, not the state dir the per-session stores moved
// to (ADR 0087 decision 4): a distributed definition that is not user_secret arrives with
// its header and env VALUES filled in, so this file can hold a credential.
func tenantCachePath() string {
	return filepath.Join(paths.AgentConfigDir(), "mcp-tenant.json")
}

// optOutPath holds ids only, but stays beside the cache above for a second reason that
// applies on its own: which servers a member switched off is their configuration, not state
// af can rebuild.
func optOutPath() string {
	return filepath.Join(paths.AgentConfigDir(), "mcp-optout.json")
}

// tenantCache is what the CP bridge writes (tenant.go, P4): the distributed set plus
// when it was last confirmed. A missing file means "no tenant servers", which is also
// what a deployment without the bridge looks like.
type tenantCache struct {
	FetchedAt int64       `json:"fetchedAt"`
	Servers   []ServerDef `json:"servers"`
	// WatchSources is the tenant switch for member-added watch sources (ADR 0133 §8). Absent
	// means off: a deployment whose CP predates the switch, or has no bridge, never enables it.
	WatchSources bool `json:"watchSources,omitempty"`
	// AssistantSources is the tenant switch for the MCP sources of the Assistant (ADR 0159
	// decision 7), separate from WatchSources. Absent means off.
	AssistantSources bool `json:"assistantSources,omitempty"`
	// Pins are the catalog references the tenant gave its definitions, by id, kept while a
	// definition is absent from the answer or refused: one that comes back at the same URL without
	// its reference is pinned as before (keepCatalogPins), across restarts too. Only a reference the
	// answer gives, or a definition at another URL, replaces one.
	Pins map[string]secrets.MCPCatalogRef `json:"pins,omitempty"`
	// Retired are the grants (grantKey) a catalog change this set applied has ended, written with
	// the set so ending them is part of applying it: they leave the store right after, and a poll
	// that finds any still there removes them before it applies anything (sweepRetired). Until
	// then the set that ended them is in force, so none of them serves.
	Retired []string `json:"retired,omitempty"`
}

func loadTenantCache() tenantCache {
	c, err := readTenantCache()
	if err != nil {
		return tenantCache{}
	}
	return c
}

func readTenantCache() (c tenantCache, err error) {
	if err := readStored(tenantCachePath(), &c); err != nil {
		return c, err
	}
	for i := range c.Servers {
		c.Servers[i].Origin = OriginTenant
	}
	return c, nil
}

// readStored decodes the file into v and leaves v alone when there is none.
func readStored(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

type optOut struct {
	IDs []string `json:"ids"`
}

func loadOptOut() map[string]bool {
	out, err := readOptOut()
	if err != nil {
		return map[string]bool{}
	}
	return out
}

func readOptOut() (map[string]bool, error) {
	var o optOut
	err := readStored(optOutPath(), &o)
	out := map[string]bool{}
	for _, id := range o.IDs {
		out[id] = true
	}
	return out, err
}

func saveOptOut(ids map[string]bool) error {
	defer sendgen.Basis()() // a draft is judged from which servers are on
	list := make([]string, 0, len(ids))
	for id, on := range ids {
		if on {
			list = append(list, id)
		}
	}
	sort.Strings(list)
	b, err := json.Marshal(optOut{IDs: list})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(optOutPath()), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(optOutPath(), b, 0o600)
}

// writeFileAtomic writes through a fresh temp file created with exactly mode. A stale temp left
// at a wider mode would otherwise keep it (os.WriteFile applies mode only to a file it creates),
// and the result is renamed over the target.
func writeFileAtomic(path string, b []byte, mode os.FileMode) error {
	tmp := path + ".af-tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	if werr == nil {
		werr = f.Chmod(mode) // the umask only ever narrows, but say it
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return werr
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// holdsRelayKey reports whether a config written from defs carries the relay key.
func holdsRelayKey(defs []ServerDef) bool {
	for _, d := range defs {
		if d.Headers[RelayKeyHeader] != "" {
			return true
		}
	}
	return false
}

// keepPrivate narrows a config that carries the relay key to 0600 even when its content is
// unchanged: a CLI or the member may have rewritten the file wider since af last wrote it.
func keepPrivate(path string, defs []ServerDef) error {
	if !holdsRelayKey(defs) {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() == 0o600 {
		return nil
	}
	return os.Chmod(path, 0o600)
}

// Registry is one composed snapshot. TenantFetchedAt is surfaced so the Console can
// show how stale the distributed set is (the bridge is fail-open: an unreachable CP
// keeps the last cache rather than dropping everyone's servers).
type Registry struct {
	Servers         []ServerDef `json:"servers"`
	TenantFetchedAt int64       `json:"tenantFetchedAt,omitempty"`
	// Shadowed lists user-scope names that lost a collision against a tenant row.
	Shadowed []string `json:"shadowed,omitempty"`
	// WatchSources is the tenant switch for member-added watch sources. Nil until a tenant
	// snapshot has been fetched (TenantFetchedAt == 0): the Console disables the Watch source
	// checkbox only on a definite false, and "not known yet" must not read as "off".
	WatchSources *bool `json:"watchSources,omitempty"`
}

// Load composes the effective registry. Secrets are NOT masked — callers that hand
// the result to the Console must map through Masked first (Handlers do).
func Load() (Registry, error) {
	s, err := secrets.Load()
	if err != nil {
		return Registry{}, err
	}
	return compose(s, loadTenantCache(), loadOptOut()), nil
}

// LoadChecked is Load that answers an error when the tenant's servers or the member's opt-outs are
// stored and cannot be read. Load takes both for empty, which keeps the Console's list usable.
func LoadChecked() (Registry, error) {
	s, err := secrets.Load()
	if err != nil {
		return Registry{}, err
	}
	tc, err := readTenantCache()
	if err != nil {
		return Registry{}, err
	}
	opted, err := readOptOut()
	if err != nil {
		return Registry{}, err
	}
	return compose(s, tc, opted), nil
}

func compose(s *secrets.Data, tc tenantCache, opted map[string]bool) Registry {
	reg := Registry{TenantFetchedAt: tc.FetchedAt}
	if tc.FetchedAt != 0 {
		on := tc.WatchSources
		reg.WatchSources = &on
	}
	taken := map[string]bool{}

	others := map[string]bool{}
	for _, d := range tc.Servers {
		others[strings.ToLower(d.Name)] = true
	}
	for _, d := range s.MCP {
		others[strings.ToLower(d.Name)] = true
	}
	for _, d := range builtinDefs(s, others) {
		taken[strings.ToLower(d.Name)] = true
		reg.Servers = append(reg.Servers, d)
	}
	for _, d := range tc.Servers {
		d.Origin = OriginTenant
		if d.UserSecret {
			d.Headers = withMemberSecrets(d.Headers, s.MCPSecrets[d.ID])
		}
		if opted[d.ID] {
			d.Enabled = false
		}
		taken[strings.ToLower(d.Name)] = true
		reg.Servers = append(reg.Servers, d)
	}
	catalog, known := loadCatalogIDs()
	for _, d := range s.MCP {
		d.Origin = OriginUser
		if d.CatalogRef == nil && (catalog[d.ID] || (!known && d.Transport == TransportHTTP)) {
			d.CatalogRef = &secrets.MCPCatalogRef{Lost: true}
		}
		if taken[strings.ToLower(d.Name)] {
			reg.Shadowed = append(reg.Shadowed, d.Name)
			continue
		}
		taken[strings.ToLower(d.Name)] = true
		reg.Servers = append(reg.Servers, d)
	}
	sort.SliceStable(reg.Servers, func(i, j int) bool {
		return strings.ToLower(reg.Servers[i].Name) < strings.ToLower(reg.Servers[j].Name)
	})
	return reg
}

// Get resolves one definition from the effective registry, secrets intact.
func Get(id string) (ServerDef, error) {
	reg, err := Load()
	if err != nil {
		return ServerDef{}, err
	}
	for _, d := range reg.Servers {
		if d.ID == id {
			return d, nil
		}
	}
	return ServerDef{}, ErrNotFound
}

// ForAssistant returns the enabled, ready definitions an assistant running on the
// given backend kind may attach, keyed by id for the chat's integration lookup.
// A kind of "" skips the scope filter (used for listing, not for attaching).
func ForAssistant(kind string) (map[string]ServerDef, error) {
	reg, err := Load()
	if err != nil {
		return nil, err
	}
	return forAssistant(reg, kind), nil
}

// AssistantServers resolves an assistant's integration ids (SelectIntegrations) to the
// definitions it attaches on the given backend kind, from one read of the store.
func AssistantServers(kind string, ids []string) ([]ServerDef, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	s, err := secrets.Load()
	if err != nil {
		return nil, err
	}
	reg := compose(s, loadTenantCache(), loadOptOut())
	return SelectIntegrations(forAssistant(reg, kind), ids, s), nil
}

func forAssistant(reg Registry, kind string) map[string]ServerDef {
	out := map[string]ServerDef{}
	for _, d := range reg.Servers {
		if !d.Targets.Assistant || !Ready(d) {
			continue
		}
		if viaRelay(d) {
			// Through the relay, and only while a grant is live (see ForSession).
			var ok bool
			if d, ok = relayDefFor(d, callerAssistant); !ok {
				continue
			}
		}
		if kind != "" && !KindAllowed(d, kind) {
			continue
		}
		out[d.ID] = d
	}
	return out
}

// Known reports whether id names something an assistant may hold. It deliberately
// looks past enabled/ready: an assistant keeps its selection while the underlying
// connection is missing or the server is switched off (the pre-registry behavior for
// the builtins — a disconnected PagerDuty left the SRE assistant's id in place), so
// re-connecting restores the tools instead of silently having dropped them on save.
func Known(id string) bool {
	if IsBuiltin(id) {
		return true
	}
	s, err := secrets.Load()
	if err != nil {
		return false
	}
	for _, d := range s.MCP {
		if d.ID == id {
			return true
		}
	}
	for _, d := range loadTenantCache().Servers {
		if d.ID == id {
			return true
		}
	}
	return false
}

// ForSession returns the definitions to materialize into the given agent kind's
// native config, in stable name order.
func ForSession(kind string) ([]ServerDef, error) {
	reg, err := Load()
	if err != nil {
		return nil, err
	}
	var out []ServerDef
	for _, d := range reg.Servers {
		if !AppliesTo(d, kind) || !Ready(d) {
			continue
		}
		// An OAuth definition is written only while a session can actually use it (ADR 0119
		// decision 7): as the relay URL plus the relay key, and only while the member holds a
		// live grant. A plain URL with no credential would make the CLI meet the 401 and start
		// its own OAuth flow, whose loopback callback the member's browser cannot reach. Every
		// kind's config, and muse's wire list, come through here.
		if viaRelay(d) {
			var ok bool
			if d, ok = relayDef(d); !ok {
				continue
			}
		}
		out = append(out, d)
	}
	return out, nil
}

// --- user-scope CRUD -------------------------------------------------------

// Create stores a new user-scope definition and returns it (secrets intact). A catalogRef in
// the request is dropped: only the catalog add records one (createFromCatalog).
func Create(in ServerDef) (ServerDef, error) {
	in.CatalogRef = nil
	return create(in)
}

func create(in ServerDef) (ServerDef, error) {
	in.Origin = OriginUser
	in.ID = newID()
	in.CreatedAt = time.Now().Unix()
	in.UpdatedAt = in.CreatedAt
	if err := Validate(in); err != nil {
		return ServerDef{}, err
	}
	if err := refuseOwnCP(in); err != nil {
		return ServerDef{}, err
	}
	// A brand-new definition has no stored counterpart, so a masked value here is a
	// client bug rather than "keep the old one" — drop it the same way.
	in = MergeSecrets(in, ServerDef{})
	if err := editDefs("", func(s *secrets.Data) error {
		reg := compose(s, loadTenantCache(), loadOptOut())
		for _, d := range reg.Servers {
			if strings.EqualFold(d.Name, in.Name) {
				return fmt.Errorf("%w: %s", ErrNameTaken, in.Name)
			}
		}
		if in.CatalogRef != nil {
			if err := markCatalogID(in.ID); err != nil {
				return err
			}
		}
		s.MCP = append(s.MCP, in)
		return nil
	}); err != nil {
		return ServerDef{}, err
	}
	return in, nil
}

// nextUpdatedAt is the new UpdatedAt of an edited definition. It always moves past the old one:
// the clock has one-second resolution, and the watch engine lifts a paused source when UpdatedAt
// changes, which an edit or a toggle made within the same second must still do.
func nextUpdatedAt(old int64) int64 {
	return max(time.Now().Unix(), old+1)
}

// Update replaces a user-scope definition. Masked secret values keep their stored
// counterparts. Tenant rows are read-only locally (use SetEnabled); builtin rows are read-only, period.
func Update(id string, in ServerDef) (ServerDef, error) {
	out, ended, err := update(id, in)
	if len(ended) > 0 {
		// Revoked after the gate is released, under the catalog's network rules the grants were
		// made under; they are already out of the store whatever the answer.
		ctx, cancel := context.WithTimeout(withCatalogNet(context.Background()), 2*oauthHTTPTimeout)
		defer cancel()
		for _, g := range ended {
			revokeUnstored(ctx, g)
		}
	}
	return out, err
}

// update is Update's store transaction. ended are the grants it took out of the store: those of a
// catalog definition whose URL changed or that left OAuth.
func update(id string, in ServerDef) (ServerDef, []secrets.MCPOAuthGrant, error) {
	// A row this member cannot write is refused before the write side is taken: taking it cuts
	// the calls waiting for their answer, which a refused edit has no reason to.
	if !storedUserRow(id) {
		if _, gerr := Get(id); gerr == nil {
			return ServerDef{}, nil, ErrReadOnly
		}
		return ServerDef{}, nil, ErrNotFound
	}
	gw := catalogGate(id).write()
	defer gw.done()
	var before ServerDef
	var out ServerDef
	var ended []secrets.MCPOAuthGrant
	unmark := false
	err := editDefs("", func(s *secrets.Data) error {
		unmark, ended = false, nil
		idx := -1
		for i := range s.MCP {
			if s.MCP[i].ID == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			return errNotStored
		}
		stored := s.MCP[idx]
		before = stored
		in.ID = stored.ID
		in.Origin = OriginUser
		in.CreatedAt = stored.CreatedAt
		in.UpdatedAt = nextUpdatedAt(stored.UpdatedAt)
		// The catalog reference is the stored one, never the request's: it cannot be forged through
		// the URL form. A changed URL is another server, so the reference goes and the row becomes a
		// plain definition.
		in.CatalogRef = nil
		if stored.CatalogRef != nil && in.URL == stored.URL {
			ref := *stored.CatalogRef
			in.CatalogRef = &ref
		}
		if err := Validate(in); err != nil {
			return err
		}
		// A stored row that already holds the URL stays editable (disable, rename); only a
		// changed URL is checked.
		if in.URL != stored.URL {
			if err := refuseOwnCP(in); err != nil {
				return err
			}
		}
		reg := compose(s, loadTenantCache(), loadOptOut())
		for _, d := range reg.Servers {
			if d.ID != id && strings.EqualFold(d.Name, in.Name) {
				return fmt.Errorf("%w: %s", ErrNameTaken, in.Name)
			}
		}
		// While the tenant blocks watch sources the Console cannot send targets.watch (the CP would
		// refuse it), so an edit of another field must not drop the mark: the definition stays
		// paused and comes back when the administrator turns the switch on (ADR 0133 §8).
		if stored.Targets.Watch && !WatchSourcesAllowed() {
			in.Targets.Watch = true
		}
		// Re-pointed through the URL form: a plain definition from now on, whether it still had its
		// reference or had lost it. The record goes once the store is written (unmarkCatalogID).
		listed, known := loadCatalogIDs()
		wasCatalog := stored.CatalogRef != nil || listed[id] || (!known && stored.Transport == TransportHTTP)
		unmark = in.URL != stored.URL && (stored.CatalogRef != nil || listed[id])
		// A catalog definition's sign-in ends in this very write when it is re-pointed or leaves
		// OAuth: no later disconnect or renewal can find its grant under the plain definition it
		// becomes and send its tokens out without the catalog's network rules.
		if wasCatalog && (in.URL != stored.URL || (stored.Auth == AuthOAuth && in.Auth != AuthOAuth)) {
			kept := s.MCPOAuth[:0]
			for _, g := range s.MCPOAuth {
				if g.ServerID == id {
					ended = append(ended, g)
					continue
				}
				kept = append(kept, g)
			}
			s.MCPOAuth = kept
		}
		out = MergeSecrets(in, stored)
		s.MCP[idx] = out
		return nil
	})
	if errors.Is(err, errNotStored) {
		if _, gerr := Get(id); gerr == nil {
			return ServerDef{}, nil, ErrReadOnly
		}
		return ServerDef{}, nil, ErrNotFound
	}
	if err != nil {
		return ServerDef{}, nil, err
	}
	// Any edit of a catalog definition ends its open sign-ins; for another, a new URL or sign-in.
	gw.changed = before.CatalogRef != nil || before.URL != out.URL || before.Auth != out.Auth
	if unmark {
		unmarkCatalogID(id)
	}
	endEditedGrants(id, ended)
	return out, ended, nil
}

// endEditedGrants finishes, for the grants an edit took out of the store, what a disconnect does
// besides the write: a renewal whose own write failed left the live tokens in memory, so those
// replace the stored ones in ended (they are what must be revoked) and the entry goes; the
// refusals made with exactly these sign-ins are forgotten. Nothing else is touched: a sign-in
// completed after the edit is the definition's new one. Called under the definition's gate, so no
// renewal of these grants is in flight.
func endEditedGrants(id string, ended []secrets.MCPOAuthGrant) {
	if len(ended) == 0 {
		return
	}
	gens := map[string]bool{}
	for i := range ended {
		g := &ended[i]
		gens[grantGeneration(g)] = true
		rk := rotationKey(g)
		rotatedMu.Lock()
		if r, ok := rotated[rk]; ok && r.oldRefresh == g.RefreshToken {
			applyRotation(g, r)
			delete(rotated, rk)
		}
		rotatedMu.Unlock()
	}
	clearRefusalsOf(map[string]bool{id: true}, gens)
}

// Delete removes a user-scope definition. Tenant rows can only be opted out of.
func Delete(id string) error {
	if !storedUserRow(id) {
		if _, gerr := Get(id); gerr == nil {
			return ErrReadOnly
		}
		return ErrNotFound
	}
	gw := catalogGate(id).write()
	defer gw.done()
	err := editDefs(id, func(s *secrets.Data) error {
		for i := range s.MCP {
			if s.MCP[i].ID == id {
				s.MCP = append(s.MCP[:i], s.MCP[i+1:]...)
				return nil
			}
		}
		return errNotStored
	})
	if err == nil {
		gw.changed = true
		unmarkCatalogID(id)
		return nil
	}
	if !errors.Is(err, errNotStored) {
		return err
	}
	if _, gerr := Get(id); gerr == nil {
		return ErrReadOnly
	}
	return ErrNotFound
}

// withMemberSecrets fills a user_secret definition's header values from the member's
// own store (docs/log/48 §5.2). Only the NAMES the tenant distributed are filled: a stale
// local value for a header the tenant has since removed is ignored rather than sent, so
// the tenant stays in control of WHICH headers the server sees.
func withMemberSecrets(names map[string]string, mine map[string]string) map[string]string {
	if len(names) == 0 {
		return nil
	}
	out := make(map[string]string, len(names))
	for k, v := range names {
		if own, ok := mine[k]; ok && own != "" {
			out[k] = own
			continue
		}
		out[k] = v // still empty — Ready() holds the server back until it is filled
	}
	return out
}

// SetTenantSecrets stores the member's own header values for a tenant-distributed
// user_secret definition. Masked values keep what is already stored (the same round-trip
// contract as MergeSecrets), and a name the tenant did not distribute is refused —
// otherwise the local store would accumulate values that nothing can ever use.
//
// It is the ONE write a member has into a tenant row's content, and it stays in the
// member's own encrypted store: the tenant definition itself is never modified.
func SetTenantSecrets(id string, incoming map[string]string) error {
	var def ServerDef
	found := false
	for _, d := range loadTenantCache().Servers {
		if d.ID == id {
			def, found = d, true
			break
		}
	}
	if !found {
		return ErrNotFound
	}
	if !def.UserSecret {
		return ErrReadOnly
	}
	return editDefs("", func(s *secrets.Data) error {
		return setTenantSecretsLocked(s, id, def, incoming)
	})
}

func setTenantSecretsLocked(s *secrets.Data, id string, def ServerDef, incoming map[string]string) error {
	stored := s.MCPSecrets[id]
	next := map[string]string{}
	for k, v := range incoming {
		if _, ok := def.Headers[k]; !ok {
			continue // not a header this tenant server asks for
		}
		if isMaskedHeader(v) {
			if old, ok := stored[k]; ok {
				next[k] = old
			}
			continue
		}
		if strings.TrimSpace(v) == "" {
			continue // blank clears the value
		}
		if strings.ContainsAny(v, "\r\n") {
			return invalid(CodeHeaderValue, "a header value cannot contain a newline")
		}
		next[k] = v
	}
	if s.MCPSecrets == nil {
		s.MCPSecrets = map[string]map[string]string{}
	}
	if len(next) == 0 {
		delete(s.MCPSecrets, id)
	} else {
		s.MCPSecrets[id] = next
	}
	return nil
}

// SetEnabled toggles a definition. For a user row it flips the stored flag; for a
// tenant row it records a local opt-out, which is the ONLY local edit a member has
// over distributed servers — the escape hatch for a broken one (docs/log/48 §4).
// A builtin's availability is its connection status, so it has no toggle.
func SetEnabled(id string, on bool) error {
	err := editDefs("", func(s *secrets.Data) error {
		for i := range s.MCP {
			if s.MCP[i].ID == id {
				s.MCP[i].Enabled = on
				s.MCP[i].UpdatedAt = nextUpdatedAt(s.MCP[i].UpdatedAt)
				return nil
			}
		}
		return errNotStored
	})
	if !errors.Is(err, errNotStored) {
		return err
	}
	for _, d := range loadTenantCache().Servers {
		if d.ID == id {
			opted := loadOptOut()
			opted[id] = !on
			return saveOptOut(opted)
		}
	}
	if IsBuiltin(id) {
		return ErrNotToggleable
	}
	return ErrNotFound
}

func newID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("mcp-%d", time.Now().UnixNano())
	}
	return "mcp-" + hex.EncodeToString(b)
}

// refuseOwnCP applies RefuseOwnMCP against the Control Plane bases this Workspace knows.
func refuseOwnCP(d ServerDef) error {
	if d.Transport != TransportHTTP {
		return nil
	}
	return RefuseOwnMCP(d.URL, cpurl.All()...)
}

// storedUserRow reports whether the member's own store holds a definition with that id. A store
// that cannot be read answers true: the edit then finds out itself, as before.
func storedUserRow(id string) bool {
	s, err := secrets.Load()
	if err != nil {
		return true
	}
	for _, d := range s.MCP {
		if d.ID == id {
			return true
		}
	}
	return false
}
