package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The daily status check of definitions made from the catalog (ADR 0150 decision 1). A member's
// definitions live only in their Agent's store, so the Control Plane keeps a row per Registry
// version a definition was made from, and a claim per membership that holds one
// (store.MCPCatalogStatusStore). Claims come only from the member's own add, or from the
// member's own Agent listing its definitions: a member cannot make the Control Plane read, or
// keep, a version they hold no definition of. The checker reads each row's version, the
// Registry's latest version and mcporigin's verdicts once a day. The answer is what the
// Console shows beside a definition: the version's status (a deleted one is a Warning), its
// badge now, a newer version with how its remote differs, and whether the issuer mcporigin
// observes is on the host the definition signed in with. Nothing here changes a definition:
// the catalog adds, it never maintains.
const (
	// statusCheckEvery is how long a whole check stands before the version is read again.
	statusCheckEvery = 24 * time.Hour
	// statusStaleAfter: a status not checked whole for this long is shown as "not checked
	// since", not as current.
	statusStaleAfter = 48 * time.Hour
	// statusClaimWindow: a claim the member's Console has not renewed for this long is
	// deleted, and a row no claim names with it.
	statusClaimWindow = 30 * 24 * time.Hour
	// The claim budgets. The rows bound the daily reads; the membership's and the tenant's
	// shares keep one member, or one tenant, from taking the rows from everyone else.
	statusMaxRows       = 10000
	statusPerMembership = 100
	statusPerTenant     = 1000
	// statusTick is how often the checker looks for due rows. statusWakeGap is the least time
	// between two ticks a wake starts, so a burst of adds is one tick, not one per add.
	statusTick    = 10 * time.Minute
	statusWakeGap = time.Minute
	// statusPage is how many due rows one query returns; a tick goes on page by page until
	// nothing is due or its deadline. statusWorkers read rows side by side, so a slow upstream
	// does not hold the day's reads to one at a time: at 10 s a request, 8 workers make 69,120
	// requests a day.
	statusPage    = 100
	statusWorkers = 8
	// statusRate and statusBurst are the upstream request budget every tick shares, timed or
	// woken: one request a second is 86,400 a day, and a row takes at most 3 (the version,
	// versions/latest, mcporigin), so a full table is read in 30,000.
	statusRate  = rate.Limit(1)
	statusBurst = 3
	// statusReadDeadline bounds one row's reads, the budget's waits included.
	statusReadDeadline = 90 * time.Second
	statusLease        = "mcp-catalog-status"
)

// statusRetry is the wait after the n-th failed check in a row (n from 1); past the end, the
// version waits for the next day's read. A failed read is retried a bounded number of times.
var statusRetry = []time.Duration{15 * time.Minute, time.Hour}

// statusMissing is the status of a version the Registry answers 404 for.
const statusMissing = "missing"

// statusSnapshot is one whole check, stored as JSON in the row. Badges are computed at the
// check from the Registry's status and mcporigin's verdict, as the search computes them. The
// version's own status is not in it: the row keeps that apart (RecordMCPCatalogVersion).
type statusSnapshot struct {
	Remotes []checkedRemote `json:"remotes,omitempty"`
	// Latest is the Registry's latest version when it is another than this one.
	Latest *checkedVersion `json:"latest,omitempty"`
}

type checkedVersion struct {
	Version       string          `json:"version"`
	Status        string          `json:"status"`
	StatusMessage string          `json:"statusMessage,omitempty"`
	Remotes       []checkedRemote `json:"remotes,omitempty"`
}

// checkedRemote is a remote's badge as the search shows it, without what only an add needs.
type checkedRemote struct {
	Index      int        `json:"index"`
	URL        string     `json:"url"`
	Badge      badgeWire  `json:"badge"`
	VerdictAt  *time.Time `json:"verdictAt,omitempty"`
	ReadAt     *time.Time `json:"readAt,omitempty"`
	AuthKind   string     `json:"authKind,omitempty"`
	IssuerHost string     `json:"issuerHost,omitempty"`
	OriginURL  string     `json:"originUrl,omitempty"`
}

// statusStore is what the checker needs of the store.
type statusStore interface {
	store.MCPCatalogStatusStore
	AcquireCPLease(ctx context.Context, name, holder string, ttl time.Duration) (bool, error)
}

// Checker runs the daily status check. One Control Plane runs it at a time (statusLease).
type Checker struct {
	st      statusStore
	cat     Catalog
	holder  string
	now     func() time.Time
	wake    chan struct{}
	limit   *rate.Limiter
	workers int
	wakeGap time.Duration
}

// NewChecker returns the checker of cat's definitions, nil when the catalog is off.
func NewChecker(st store.Store, cat Catalog) *Checker {
	if cat == nil {
		return nil
	}
	return newChecker(st, cat, time.Now)
}

func newChecker(st statusStore, cat Catalog, now func() time.Time) *Checker {
	return &Checker{st: st, cat: cat, holder: store.NewID(), now: now, wake: make(chan struct{}, 1),
		limit: rate.NewLimiter(statusRate, statusBurst), workers: statusWorkers, wakeGap: statusWakeGap}
}

// Wake asks for a tick soon, after a claim was made: its first check should not wait for the
// next tick. A nil checker does nothing.
func (c *Checker) Wake() {
	if c == nil {
		return
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Run ticks until ctx ends. A nil checker returns at once.
func (c *Checker) Run(ctx context.Context) {
	if c == nil {
		return
	}
	t := time.NewTicker(statusTick)
	defer t.Stop()
	for {
		last := time.Now()
		c.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-c.wake:
			if wait := c.wakeGap - time.Since(last); wait > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
			}
		}
	}
}

// tick checks the due rows if this Control Plane holds the lease, and gives up well before the
// lease can expire, counted from when the request that took it was sent.
func (c *Checker) tick(ctx context.Context) {
	ttl := 3 * statusTick
	sent := time.Now()
	ok, err := c.st.AcquireCPLease(ctx, statusLease, c.holder, ttl)
	if err != nil {
		log.Printf("mcp catalog status: lease: %v", err)
		return
	}
	if !ok {
		return
	}
	tctx, cancel := context.WithDeadline(ctx, sent.Add(ttl*2/3))
	defer cancel()
	c.checkDue(tctx)
}

// checkDue prunes the claims nobody renewed and the rows they leave, then reads the rows due at
// its start, page by page, statusWorkers at a time, the longest overdue first.
func (c *Checker) checkDue(ctx context.Context) {
	now := c.now()
	if _, err := c.st.PruneMCPCatalogStatus(ctx, now.Add(-statusClaimWindow).UnixMilli()); err != nil {
		log.Printf("mcp catalog status: prune: %v", err)
	}
	done := map[store.MCPCatalogStatusKey]bool{}
	sem := make(chan struct{}, c.workers)
	var wg sync.WaitGroup
	defer wg.Wait()
	for ctx.Err() == nil {
		rows, err := c.st.DueMCPCatalogStatus(ctx, now.UnixMilli(), statusPage)
		if err != nil {
			log.Printf("mcp catalog status: due rows: %v", err)
			return
		}
		fresh := 0
		for _, row := range rows {
			// A row whose outcome could not be recorded stays due; it waits for the next tick.
			if done[row.MCPCatalogStatusKey] {
				continue
			}
			done[row.MCPCatalogStatusKey] = true
			fresh++
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			wg.Add(1)
			go func(row store.MCPCatalogStatus) {
				defer wg.Done()
				defer func() { <-sem }()
				c.checkRow(ctx, row)
			}(row)
		}
		if fresh == 0 {
			return
		}
		// The next page is read once this one's checks are recorded, or it would list them again.
		wg.Wait()
	}
}

// versionRead is a successful read of the exact version.
type versionRead struct{ status, message string }

// checkRow reads one row's version and records the outcome. The exact version's read is
// recorded on its own as soon as it succeeds, so a deletion shows even when the other reads
// fail. A failed check keeps the last whole one and is retried after statusRetry; a row of
// another registry than the catalog's (the deployment replaced it since) cannot be read and
// waits like a failure.
func (c *Checker) checkRow(ctx context.Context, row store.MCPCatalogStatus) {
	rctx, cancel := context.WithTimeout(ctx, statusReadDeadline)
	defer cancel()
	var snap []byte
	var ver *versionRead
	var err error
	if row.Registry != c.cat.Registry() {
		err = fmt.Errorf("the catalog reads %s now", c.cat.Registry())
	} else {
		snap, ver, err = c.read(rctx, row.Name, row.Version)
	}
	at := c.now()
	next := at.Add(statusCheckEvery)
	if err != nil {
		log.Printf("mcp catalog status: %s@%s: %v", row.Name, row.Version, err)
		if n := row.Failures; n < len(statusRetry) {
			next = at.Add(statusRetry[n])
		}
		snap = nil
	}
	// The outcome is recorded even when ctx ended meanwhile, or the row would be read again at
	// once on the next tick.
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), auditBudget)
	defer wcancel()
	if ver != nil {
		if err := c.st.RecordMCPCatalogVersion(wctx, row.MCPCatalogStatusKey, ver.status, ver.message, at.UnixMilli()); err != nil {
			log.Printf("mcp catalog status: record %s@%s: %v", row.Name, row.Version, err)
		}
	}
	if err := c.st.RecordMCPCatalogCheck(wctx, row.MCPCatalogStatusKey, string(snap), at.UnixMilli(), next.UnixMilli()); err != nil {
		log.Printf("mcp catalog status: record %s@%s: %v", row.Name, row.Version, err)
	}
}

// upstream waits for the shared request budget.
func (c *Checker) upstream(ctx context.Context) error {
	return c.limit.Wait(ctx)
}

// read makes one check: the exact version, the latest version unless this one is it (a missing
// version included, whose name may have others), and mcporigin's entry. ver is the exact
// version's read once it succeeded, whatever happens after. Any later read that fails,
// mcporigin included, fails the check: a verdict missing for a day would show every definition
// of the name as Not judged, and the last whole check stands until the Console calls it stale.
func (c *Checker) read(ctx context.Context, name, version string) (snap []byte, ver *versionRead, err error) {
	if err := c.upstream(ctx); err != nil {
		return nil, nil, err
	}
	var found *mcpcatalog.RegistryServer
	s, err := c.cat.Version(ctx, name, version)
	switch {
	case err == nil:
		found, ver = &s, &versionRead{status: string(s.Status), message: s.StatusMessage}
	case errors.Is(err, mcpcatalog.ErrNotFound):
		ver = &versionRead{status: statusMissing}
	default:
		return nil, nil, fmt.Errorf("registry: %w", err)
	}
	var latest *mcpcatalog.RegistryServer
	if found == nil || !found.IsLatest {
		if err := c.upstream(ctx); err != nil {
			return nil, ver, err
		}
		l, err := c.cat.Latest(ctx, name)
		switch {
		case err == nil && l.Version != version:
			latest = &l
		case err != nil && !errors.Is(err, mcpcatalog.ErrNotFound):
			return nil, ver, fmt.Errorf("registry latest: %w", err)
		}
	}
	var origin *mcpcatalog.OriginLookup
	if (found != nil && found.Official) || (latest != nil && latest.Official) {
		if err := c.upstream(ctx); err != nil {
			return nil, ver, err
		}
		info, e, err := c.cat.Lookup(ctx, name)
		switch {
		case err == nil:
			origin = &mcpcatalog.OriginLookup{Info: info, Entry: e}
		case !errors.Is(err, mcpcatalog.ErrNotFound):
			return nil, ver, fmt.Errorf("mcporigin: %w", err)
		}
	}
	var out statusSnapshot
	if found != nil {
		out.Remotes = checkedRemotes(*found, origin)
	}
	if latest != nil {
		out.Latest = &checkedVersion{Version: latest.Version, Status: string(latest.Status),
			StatusMessage: latest.StatusMessage, Remotes: checkedRemotes(*latest, origin)}
	}
	b, err := json.Marshal(out)
	return b, ver, err
}

// checkedRemotes badges each remote of s as the search and the verdict re-read do: a deleted
// version is a Warning, whatever the verdict.
func checkedRemotes(s mcpcatalog.RegistryServer, origin *mcpcatalog.OriginLookup) []checkedRemote {
	sv := mcpcatalog.ServerView{Server: s, Origin: origin}
	out := make([]checkedRemote, 0, len(s.Remotes))
	for _, rem := range s.Remotes {
		rw := remoteAnswer(mcpcatalog.PolicyNotWarning, sv, rem)
		if s.Status == mcpcatalog.StatusDeleted {
			rw.Badge = warningBadge()
		}
		out = append(out, checkedRemote{Index: rw.Index, URL: rw.URL, Badge: rw.Badge, VerdictAt: rw.VerdictAt,
			ReadAt: rw.ReadAt, AuthKind: rw.AuthKind, IssuerHost: rw.IssuerHost, OriginURL: rw.OriginURL})
	}
	return out
}

func warningBadge() badgeWire { return badgeWire{Kind: string(mcpcatalog.BadgeWarning)} }

type statusWire struct {
	Refs []refStatusWire `json:"refs"`
}

// The states of one definition's answer.
const (
	refChecked       = "checked"        // a whole check made since the member's claim
	refPending       = "pending"        // none yet; the first is on its way
	refOtherRegistry = "other-registry" // made from another registry than the catalog reads
	refUntracked     = "untracked"      // not claimed: a budget is used up
)

// The ways a newer version's remote differs from the definition's URL.
const (
	changeNone = "none" // the same URL
	changeURL  = "url"  // another URL on the same origin
	changeHost = "host" // another scheme, host or port
	changeGone = "gone" // no streamable-http remote at the definition's index
)

// refStatusWire is one definition's status, in the order its Agent lists them. Nothing read
// before the member's claim is shown: a version other members hold answers its first time as
// one nobody held.
type refStatusWire struct {
	// ID is the definition's id in the member's own registry.
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	RemoteIndex int    `json:"remoteIndex"`
	State       string `json:"state"`
	// Status and StatusMessage are the version's Registry status ("missing" for a version the
	// Registry no longer has) from the last read of it, at StatusAt; present as soon as one
	// succeeded, even while the rest of the check is pending.
	StatusAt      *time.Time `json:"statusAt,omitempty"`
	Status        string     `json:"status,omitempty"`
	StatusMessage string     `json:"statusMessage,omitempty"`
	// CheckedAt is the last whole check. Stale is set when the last whole check, or the claim
	// while none came, is older than 48 hours: the Console then shows "not checked since"
	// rather than the status as current.
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
	Stale     bool       `json:"stale,omitempty"`
	// Badge is the definition's badge now: a Warning for a deleted or missing version, or an
	// issuer on another host than the definition signed in with; otherwise its remote's
	// badge, or Not judged when the version has no remote at its index. nil while nothing
	// is known.
	Badge *badgeWire `json:"badge,omitempty"`
	// Remote is the definition's remote in its version, nil when the version or the index is
	// gone.
	Remote *checkedRemote `json:"remote,omitempty"`
	// Issuer compares the issuer the definition recorded with the one mcporigin observes now
	// (mcpcatalog.IssuerComparison; a definition that recorded no OAuth differs from any
	// observed issuer).
	Issuer string     `json:"issuer,omitempty"`
	Newer  *newerWire `json:"newer,omitempty"`
}

// newerWire is the Registry's latest version when the definition's is not, with its own badge.
// Adopting it is an edit by a person; the catalog never follows it.
type newerWire struct {
	Version       string         `json:"version"`
	Status        string         `json:"status"`
	StatusMessage string         `json:"statusMessage,omitempty"`
	Change        string         `json:"change"`
	Remote        *checkedRemote `json:"remote,omitempty"`
	Issuer        string         `json:"issuer,omitempty"`
}

// status is POST /api/mcp-catalog/status: the status of the member's definitions made from the
// catalog, as their own Agent lists them (CP.CatalogRefs). It releases the claims of definitions
// the Agent no longer holds, claims each listed one, and answers from the last checks; it never
// reads the Registry or mcporigin itself. A new claim wakes the checker.
func (a api) status(w http.ResponseWriter, r *http.Request) {
	ident, mv, ok := a.cp.MemberFor(w, r)
	if !ok {
		return
	}
	if a.cat == nil {
		writeOff(w)
		return
	}
	refs, ok := a.cp.CatalogRefs(w, r, ident, mv)
	if !ok {
		return
	}
	reg := a.cat.Registry()
	var keys []store.MCPCatalogStatusKey
	for _, ref := range refs {
		if ref.Registry == reg {
			keys = append(keys, store.MCPCatalogStatusKey{Registry: reg, Name: ref.Name, Version: ref.Version})
		}
	}
	now := a.clock()
	st := a.cp.Store()
	// Released first, so a definition the member removed frees its place for one they added.
	if err := st.ReleaseMCPCatalogClaims(r.Context(), mv.MembershipID, keys); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	claimed, made, err := st.ClaimMCPCatalogStatus(r.Context(), mv.MembershipID, mv.TenantID, keys, now.UnixMilli(), statusBudget)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if made > 0 {
		a.chk.Wake()
	}
	rows, err := st.ReadMCPCatalogStatus(r.Context(), keys)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := statusWire{Refs: make([]refStatusWire, 0, len(refs))}
	for _, ref := range refs {
		rs := refStatusWire{ID: ref.ID, Name: ref.Name, Version: ref.Version, RemoteIndex: ref.RemoteIndex}
		key := store.MCPCatalogStatusKey{Registry: reg, Name: ref.Name, Version: ref.Version}
		at, isClaimed := claimed[key]
		switch {
		case ref.Registry != reg:
			rs.State = refOtherRegistry
		case !isClaimed:
			rs.State = refUntracked
		default:
			row := rows[key]
			refAnswer(&rs, ref, row, at, now)
		}
		out.Refs = append(out.Refs, rs)
	}
	writeJSON(w, http.StatusOK, out)
}

// statusBudget is what claims may make the Control Plane read.
var statusBudget = store.MCPCatalogClaimBudget{PerMembership: statusPerMembership, PerTenant: statusPerTenant, Rows: statusMaxRows}

// refAnswer fills rs from row, showing only what was read at or after claimedAt. A snapshot that
// cannot be read is answered as pending: the next check replaces it.
func refAnswer(rs *refStatusWire, ref CatalogRef, row store.MCPCatalogStatus, claimedAt int64, now time.Time) {
	rs.State = refPending
	since := time.UnixMilli(claimedAt)
	if row.StatusAt >= claimedAt && row.StatusAt > 0 {
		at := time.UnixMilli(row.StatusAt).UTC()
		rs.StatusAt, rs.Status, rs.StatusMessage = &at, row.Status, row.StatusMessage
	}
	gone := rs.Status == string(mcpcatalog.StatusDeleted) || rs.Status == statusMissing
	if gone {
		b := warningBadge()
		rs.Badge = &b
	}
	var snap statusSnapshot
	if row.CheckedAt < claimedAt || row.CheckedAt == 0 {
		rs.Stale = now.Sub(since) > statusStaleAfter
		return
	}
	if err := json.Unmarshal([]byte(row.Snapshot), &snap); err != nil {
		log.Printf("mcp catalog status: snapshot of %s@%s: %v", row.Name, row.Version, err)
		rs.Stale = now.Sub(since) > statusStaleAfter
		return
	}
	at := time.UnixMilli(row.CheckedAt).UTC()
	rs.State, rs.CheckedAt, rs.Stale = refChecked, &at, now.Sub(at) > statusStaleAfter
	if rem := remoteAtIndex(snap.Remotes, ref.RemoteIndex); rem != nil {
		rs.Issuer = issuerAgainst(ref, rem)
		if gone || rs.Issuer == string(mcpcatalog.IssuerDifferentHost) {
			rem.Badge = warningBadge()
		}
		rs.Remote = rem
	}
	if rs.Badge == nil {
		b := badgeWire{Kind: string(mcpcatalog.BadgeNotJudged)}
		if rs.Remote != nil {
			b = rs.Remote.Badge
		}
		rs.Badge = &b
	}
	if l := snap.Latest; l != nil {
		nw := &newerWire{Version: l.Version, Status: l.Status, StatusMessage: l.StatusMessage, Change: changeGone}
		if rem := remoteAtIndex(l.Remotes, ref.RemoteIndex); rem != nil {
			nw.Remote, nw.Issuer = rem, issuerAgainst(ref, rem)
			switch {
			case rem.URL == ref.URL:
				nw.Change = changeNone
			case mcpcatalog.SameOrigin(rem.URL, ref.URL):
				nw.Change = changeURL
			default:
				nw.Change = changeHost
			}
		}
		rs.Newer = nw
	}
}

// remoteAtIndex returns a copy of the remote at index, nil when there is none.
func remoteAtIndex(rems []checkedRemote, index int) *checkedRemote {
	for _, rem := range rems {
		if rem.Index == index {
			return &rem
		}
	}
	return nil
}

// issuerAgainst compares the issuer ref recorded with the host mcporigin observed for rem, as
// the add compared them (ADR 0150 decision 5): hosts only, as the published issuer is redacted.
// A reference that recorded no OAuth differs from any observed issuer.
func issuerAgainst(ref CatalogRef, rem *checkedRemote) string {
	if rem.IssuerHost == "" {
		return string(mcpcatalog.IssuerNotCompared)
	}
	if ref.NoOAuth {
		return string(mcpcatalog.IssuerDifferentHost)
	}
	h, ok := mcpcatalog.IssuerHost(ref.Issuer)
	switch {
	case !ok:
		return string(mcpcatalog.IssuerNotCompared)
	case h == rem.IssuerHost:
		return string(mcpcatalog.IssuerSameHost)
	}
	return string(mcpcatalog.IssuerDifferentHost)
}

// seen claims s's version for the membership whose add made a definition of it, so it is
// checked from now on, within the same budgets as the status's claims. It runs whether or not
// the client or the membership is still there, as the add's audit does. A failure is logged:
// the member's Console claims the version when it next asks.
func (a api) seen(ctx context.Context, mv store.MembershipView, s mcpcatalog.RegistryServer) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditBudget)
	defer cancel()
	key := store.MCPCatalogStatusKey{Registry: a.cat.Registry(), Name: s.Name, Version: s.Version}
	_, made, err := a.cp.Store().ClaimMCPCatalogStatus(ctx, mv.MembershipID, mv.TenantID, []store.MCPCatalogStatusKey{key},
		a.clock().UnixMilli(), statusBudget)
	if err != nil {
		log.Printf("mcp catalog status: claim the add of %s@%s: %v", s.Name, s.Version, err)
		return
	}
	if made > 0 {
		a.chk.Wake()
	}
}
