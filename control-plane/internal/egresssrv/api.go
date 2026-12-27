package egresssrv

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/egressallow"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Egress observation ingestion + read (docs/log/20 M2, log-only forward proxy).
//
// The proxy (proxy.go) batches destination observations and POSTs them to
// /internal/egress; the CP aggregates them into egress_daily and mirrors the FIRST
// would-block sighting of each host per day into the audit ledger (action=
// egress.observe) so operators see exfil-shaped attempts without the log flooding.
// Nothing is ENFORCED in M1/M2 — this is log-only (docs/log/20 §B.6).

// egressIngest is the wire body the proxy POSTs.
type egressIngest struct {
	Events []egressEvent `json:"events"`
	// Dropped is how many observations the proxy discarded while the CP was unreachable
	// (its pending-bucket cap was full), so the loss shows up in the audit ledger.
	Dropped int `json:"dropped,omitempty"`
}

type egressEvent struct {
	Host    string `json:"host"`
	Allowed bool   `json:"allowed"`
	Count   int    `json:"count"`
	// The fields below come from the egress gateway (ADR 0122, addendum 2026-10-24); the
	// own proxy sends none of them. ID is the sender's key for this observation (the
	// gateway uses its log position), so a resent batch is stored and counted once. At is
	// unix milliseconds, Source the address the connection came from, Dest the address it
	// went to. An event with an ID is kept raw and attributed later; without one it only
	// feeds the daily aggregate.
	ID     string `json:"id,omitempty"`
	At     int64  `json:"at,omitempty"`
	Source string `json:"source,omitempty"`
	Dest   string `json:"dest,omitempty"`
	// Port is the destination port of a TCP passthrough connection (ADR 0122, addendum
	// 2026-11-05); 0 for the HTTP path. It is stored inside Dest as "address:port", so the
	// event table and the archive keep their shape.
	Port int `json:"port,omitempty"`
}

// AuditDedup collapses would-block audit rows to one per (day, host) so a
// chatty blocked host doesn't flood the ledger. Reset when the day rolls over.
type AuditDedup struct {
	mu   sync.Mutex
	day  string
	seen map[string]bool
}

func (d *AuditDedup) firstToday(day, host string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.day != day {
		d.day, d.seen = day, map[string]bool{}
	}
	if d.seen[host] {
		return false
	}
	d.seen[host] = true
	return true
}

// bearerToken extracts a "Bearer <tok>" Authorization value.
func bearerToken(r *http.Request) string {
	return strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
}

// tokenOK checks the shared AF_EGRESS_TOKEN bearer in constant time, so the token cannot
// be guessed by timing.
func (a API) tokenOK(r *http.Request) bool {
	return a.token != "" &&
		subtle.ConstantTimeCompare([]byte(bearerToken(r)), []byte(a.token)) == 1
}

// egressStore is the narrow store view the egress feature needs: observation
// aggregation + allowlist (EgressStore), raw events and their attribution
// (EgressAttributionStore), the admin-action / observe audit rows (AuditStore) and the
// egress_mode setting (SettingsStore).
type egressStore interface {
	store.EgressStore
	store.EgressAttributionStore
	store.AuditStore
	store.SettingsStore
}

// API is the egress observation/allowlist handler set.
// The /internal/* routes (ingest, policy) are authenticated by the shared
// AF_EGRESS_TOKEN bearer — NOT a user session — so they register directly;
// main registers the /api/admin/egress* routes through withSuperAdmin and the member ones through
// withMembership.
type API struct {
	token string // AF_EGRESS_TOKEN ("" = ingestion/policy disabled)
	// proxy is AF_EGRESS_PROXY_ADDR — the ONLY thing that actually constrains a
	// workspace (main.go injects http(s)_proxy into every container when it is set).
	// Empty means this deployment has no egress control at all, which the member-facing
	// check reports as configured=false so the Console does not warn about a restriction
	// that is not there (member.go).
	proxy string
	dedup *AuditDedup
	store egressStore
	// infra is AF_EGRESS_INFRA_CIDRS: source ranges attributed to the stack itself rather
	// than reported as unattributed (attribution.go).
	infra []netip.Prefix
	// retention is AF_EGRESS_EVENT_RETENTION_DAYS as a duration: an id-carrying event older
	// than this is refused (purge.go). Zero keeps every event and refuses none.
	retention time.Duration
	// now is the clock the retention bound is read against; nil is time.Now.
	now func() time.Time
	// cpURLs are the URLs workspaces reach this Control Plane by.
	cpURLs []string
}

// Options is what New needs of the deployment; the fields of API say what each is for.
type Options struct {
	Store     store.Store
	Token     string
	Proxy     string
	Dedup     *AuditDedup
	Infra     []netip.Prefix
	Retention time.Duration
	// CPURLs are the URLs workspaces reach this Control Plane by (CPHosts).
	CPURLs []string
}

func New(o Options) API {
	return API{token: o.Token, proxy: o.Proxy, dedup: o.Dedup, store: o.Store, infra: o.Infra, retention: o.Retention, cpURLs: o.CPURLs}
}

// auditAdmin records a deployment-wide admin action (docs/log/20 M3: allowlist/mode edits
// are themselves audited). Best-effort.
func (a API) auditAdmin(ctx context.Context, ident store.Identity, action, target, detail string) {
	_ = a.store.InsertAudit(ctx, store.AuditLog{
		ID: store.NewID(), TenantID: "", ActorKind: "admin", ActorID: ident.ID,
		Action: action, Target: target, Detail: detail, At: store.NowTS(),
	})
}

// effectivePolicy is what the proxy enforces: the built-in product-critical defaults
// (docs/log/20 §B.5), the CP's own hosts, every ACTIVE allowlist entry, and the deployment
// egress mode (log-only unless set to enforce).
//
// When the active entries cannot be read it still answers, with the defaults alone, so the
// proxy keeps a working policy; a caller that reports a verdict to a person must use
// readEffectivePolicy instead, because a verdict built on that fallback is a guess.
func (a API) effectivePolicy(ctx context.Context) (entries []string, enforce bool) {
	entries, enforce, _ = a.readEffectivePolicy(ctx)
	return entries, enforce
}

// readEffectivePolicy is effectivePolicy plus the read errors, joined. With err non-nil the
// result is the fallback for whatever could not be read (no active entries, log-only), not
// the deployment's policy.
func (a API) readEffectivePolicy(ctx context.Context) (entries []string, enforce bool, err error) {
	entries = Builtin(a.cpURLs...)
	extra, listErr := a.store.EffectiveAllowlist(ctx)
	// The store can return the rows read so far together with the error; a partial list is
	// no policy, so it is dropped.
	if listErr == nil {
		entries = append(entries, extra...)
	}
	mode, modeErr := a.store.GetSetting(ctx, "egress_mode")
	return entries, mode == "enforce", errors.Join(listErr, modeErr)
}

// Policy (GET /internal/egress/policy) serves the effective allowlist +
// mode to the forward proxy, which polls it so admin edits take effect without a proxy
// restart. AF_EGRESS_TOKEN bearer (authGate-exempt), same as ingestion.
func (a API) Policy(w http.ResponseWriter, r *http.Request) {
	if !a.tokenOK(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	entries, enforce := a.effectivePolicy(r.Context())
	// TCP passthrough entries ride in their own field, so an agent that predates them
	// ignores them instead of reading them as dstdomain entries.
	httpEntries, tcp := egressallow.SplitTCP(entries)
	body := map[string]any{"allowlist": httpEntries, "enforce": enforce}
	if len(tcp) > 0 {
		body["tcp"] = tcp
	}
	writeJSON(w, http.StatusOK, body)
}

// Ingest (POST /internal/egress) receives a batch of observations from the
// egress proxy. Deployment-internal: authenticated by the shared AF_EGRESS_TOKEN bearer
// (not a user session — it is authGate-exempt). A malformed row is skipped and the audit
// insert is best-effort, but a store failure answers 500 so the proxy keeps the batch and
// retries. A row with an ID is stored once however often it is resent; a row without one,
// recorded before the failure, is counted again on that retry (at-least-once).
func (a API) Ingest(w http.ResponseWriter, r *http.Request) {
	if !a.tokenOK(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var body egressIngest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	ctx := context.Background()
	clock := time.Now
	if a.now != nil {
		clock = a.now
	}
	now := clock().UTC()
	day := now.Format("2006-01-02")
	// Dedup on id only holds while the row exists, and the purge deletes rows past the
	// retention window. An event older than the window, or than the floor a purge has
	// persisted (RecordEgressEvent checks that one, for every CP and every retention setting),
	// is therefore refused, not stored and not counted: it could be the resend of one already
	// purged and counted. It is still answered with a 2xx, or the gateway would resend it for
	// ever.
	var oldest int64
	expired := 0
	var notBefore int64
	if a.retention > 0 {
		notBefore = now.Add(-a.retention).UnixMilli()
	}
	defer func() {
		if expired > 0 {
			log.Printf("egress ingest: refused %d events older than the %s retention window (oldest at %s)",
				expired, a.retention, time.UnixMilli(oldest).UTC().Format(time.RFC3339))
		}
	}()
	for _, e := range body.Events {
		host := strings.ToLower(strings.TrimSpace(e.Host))
		if e.ID != "" {
			ev, ok := rawEgressEvent(e, host)
			if !ok {
				log.Printf("egress ingest: skipping event %q without a source address or time", e.ID)
				continue
			}
			if ev.At < notBefore {
				if expired == 0 || ev.At < oldest {
					oldest = ev.At
				}
				expired++
				continue
			}
			// Counted under the day it happened, not the day it arrived: a batch the gateway
			// resends after an outage belongs to the day of the connections.
			evDay := time.UnixMilli(ev.At).UTC().Format("2006-01-02")
			inserted, err := a.store.RecordEgressEvent(ctx, evDay, ev, now.UnixMilli())
			if err != nil {
				if errors.Is(err, store.ErrEgressEventExpired) {
					if expired == 0 || ev.At < oldest {
						oldest = ev.At
					}
					expired++
					continue
				}
				log.Printf("egress ingest: record event %s: %v", e.ID, err)
				http.Error(w, "record failed", http.StatusInternalServerError)
				return
			}
			if inserted && host != "" {
				a.auditWouldBlock(ctx, evDay, host, e.Allowed)
			}
			continue
		}
		if host == "" || e.Count <= 0 {
			continue
		}
		if err := a.store.RecordEgress(ctx, day, host, e.Allowed, e.Count); err != nil {
			log.Printf("egress ingest: record %s: %v", host, err)
			http.Error(w, "record failed", http.StatusInternalServerError)
			return
		}
		a.auditWouldBlock(ctx, day, host, e.Allowed)
	}
	if body.Dropped > 0 {
		_ = a.store.InsertAudit(ctx, store.AuditLog{
			ID: store.NewID(), TenantID: "", ActorKind: "system", ActorID: "egress-proxy",
			Action: "egress.dropped", Target: "egress-proxy",
			Detail: strconv.Itoa(body.Dropped) + " observations dropped while the CP was unreachable", At: store.NowTS(),
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

// auditWouldBlock records the first would-block observation of a host per day.
func (a API) auditWouldBlock(ctx context.Context, day, host string, allowed bool) {
	if allowed || a.dedup == nil || !a.dedup.firstToday(day, host) {
		return
	}
	_ = a.store.InsertAudit(ctx, store.AuditLog{
		ID: store.NewID(), TenantID: "", ActorKind: "system", ActorID: "egress-proxy",
		Action: "egress.observe", Target: host, Detail: "would-block (log-only)", At: store.NowTS(),
	})
}

// rawEgressEvent validates a gateway event. The source address and the time are what
// attribution joins on, so an event missing either cannot be attributed and is refused
// rather than stored under a guess. A connection with no name (a bare address, no SNI)
// is still an event: host may be empty.
func rawEgressEvent(e egressEvent, host string) (store.EgressEvent, bool) {
	src, err := netip.ParseAddr(strings.TrimSpace(e.Source))
	if err != nil || e.At <= 0 {
		return store.EgressEvent{}, false
	}
	count := e.Count
	if count <= 0 {
		count = 1
	}
	dest := strings.TrimSpace(e.Dest)
	if a, err := netip.ParseAddr(dest); err == nil && e.Port > 0 && e.Port <= 65535 {
		dest = netip.AddrPortFrom(a.Unmap(), uint16(e.Port)).String()
	}
	return store.EgressEvent{
		ID: e.ID, At: e.At, Source: src.Unmap().String(), Dest: dest,
		Host: host, Allowed: e.Allowed, Count: count,
	}, true
}

// Stats (GET /api/admin/egress?days=N) serves aggregated egress stats
// (busiest destination hosts with would-allow / would-block split). Attribution is
// deployment-wide in M2, so this is super_admin only.
func (a API) Stats(w http.ResponseWriter, r *http.Request, _ store.Identity) {
	days := 7
	if v := r.URL.Query().Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 90 {
			days = n
		}
	}
	since := time.Now().UTC().AddDate(0, 0, -(days - 1)).Format("2006-01-02")
	rows, err := a.store.ListEgress(r.Context(), since, 500)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, e := range rows {
		out = append(out, map[string]any{"host": e.Host, "allowed": e.Allowed, "blocked": e.Blocked})
	}
	mode, _ := a.store.GetSetting(r.Context(), "egress_mode")
	if mode == "" {
		mode = "log-only"
	}
	writeJSON(w, http.StatusOK, map[string]any{"egress": out, "days": days, "mode": mode, "enforce": mode == "enforce"})
}

// invalidTCPReason is why a stored tcp: entry fails today's grammar, or "" for anything else.
func invalidTCPReason(entry string) string {
	if !egressallow.IsTCPEntry(entry) {
		return ""
	}
	if _, err := egressallow.ParseTCPEntry(entry); err != nil {
		return err.Error()
	}
	return ""
}

// AllowlistList (GET /api/admin/egress/allowlist?state=) lists allowlist
// entries, optionally filtered by state (active | proposed | retired). super_admin only.
func (a API) AllowlistList(w http.ResponseWriter, r *http.Request, _ store.Identity) {
	rows, err := a.store.ListAllowlist(r.Context(), r.URL.Query().Get("state"), 500)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, e := range rows {
		row := map[string]any{
			"id": e.ID, "tenant_id": e.TenantID, "entry": e.Entry, "state": e.State,
			"reason": e.Reason, "added_by": e.AddedBy, "added_at": e.AddedAt,
		}
		// A tcp: entry stored before its grammar tightened is never shipped to the gateway
		// (SplitTCP drops it); say so instead of letting an active row look live.
		if reason := invalidTCPReason(e.Entry); reason != "" {
			row["invalid_reason"] = reason
		}
		out = append(out, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"allowlist": out, "defaults": defaultEgressAllowlist, "builtin": a.cpHosts()})
}

// AllowlistAdd (POST /api/admin/egress/allowlist) adds an ACTIVE entry.
// Body: {entry, reason?, tenant?}. super_admin only; the change is audited.
func (a API) AllowlistAdd(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	var b struct{ Entry, Reason, Tenant string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&b); err != nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_body", "invalid JSON"})
		return
	}
	// Same normalisation and validation as the member request path, so dead entries and
	// whole-TLD openings like ".com" cannot get in through the admin route either.
	entry, aerr := NormalizeEntry(b.Entry)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	e := store.AllowlistEntry{
		ID: store.NewID(), TenantID: b.Tenant, Entry: entry, State: "active",
		Reason: b.Reason, AddedBy: ident.Email, AddedAt: store.NowTS(),
	}
	if err := a.store.AddAllowlist(r.Context(), e); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	a.auditAdmin(r.Context(), ident, "egress.allow.add", entry, "reason="+b.Reason)
	writeJSON(w, http.StatusOK, map[string]any{"id": e.ID, "entry": e.Entry, "state": e.State})
}

// AllowlistState (POST /api/admin/egress/allowlist/{id}/state) transitions
// an entry: approve a proposed one (active), or retire one. Body: {state}. super_admin.
func (a API) AllowlistState(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	var b struct{ State string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&b); err != nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_body", "invalid JSON"})
		return
	}
	if b.State != "active" && b.State != "retired" && b.State != "proposed" {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_state", "state must be active|retired|proposed"})
		return
	}
	id := r.PathValue("id")
	if b.State == "active" {
		// Activating re-checks the entry: a row stored under an older, looser grammar must not
		// become active only to be dropped from the shipped policy.
		e, ok, err := a.store.GetAllowlist(r.Context(), id)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		if ok {
			if reason := invalidTCPReason(e.Entry); reason != "" {
				writeAPIErr(w, &APIError{http.StatusBadRequest, codeEgressEntryInvalid, reason + ": " + e.Entry})
				return
			}
		}
	}
	if err := a.store.SetAllowlistState(r.Context(), id, b.State); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	a.auditAdmin(r.Context(), ident, "egress.allow."+b.State, id, "")
	w.WriteHeader(http.StatusNoContent)
}

// Mode (GET|PUT /api/admin/egress/mode) reads or sets the deployment
// egress mode. PUT body: {enforce:bool}. super_admin only; a change is audited.
func (a API) Mode(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	if r.Method == http.MethodGet {
		mode, _ := a.store.GetSetting(r.Context(), "egress_mode")
		if mode == "" {
			mode = "log-only"
		}
		writeJSON(w, http.StatusOK, map[string]any{"mode": mode, "enforce": mode == "enforce"})
		return
	}
	var b struct{ Enforce bool }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&b); err != nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_body", "invalid JSON"})
		return
	}
	mode := "log-only"
	if b.Enforce {
		mode = "enforce"
	}
	if err := a.store.SetSetting(r.Context(), "egress_mode", mode); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	a.auditAdmin(r.Context(), ident, "egress.mode", mode, "")
	writeJSON(w, http.StatusOK, map[string]any{"mode": mode, "enforce": mode == "enforce"})
}
