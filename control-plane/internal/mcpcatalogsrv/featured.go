package mcpcatalogsrv

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/envx"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The featured list (ADR 0150 decision 4). One deployment-wide copy of mcporigin's shortlist
// is fetched once a day (store.MCPFeaturedStore keeps it); each tenant holds the list an admin
// applied, and sees the change set from it to the copy. An admin applies the whole list in one
// step, or turns on the automatic apply, which never takes the first list. A failed or
// unavailable fetch keeps the copy and every tenant's list as they are and records a failure
// code: nothing is ever emptied by a fetch.
const (
	// featuredFetchEvery is how long a successful fetch stands; featuredRetryAfter, a failed one.
	featuredFetchEvery = 24 * time.Hour
	featuredRetryAfter = time.Hour
	// featuredTick is how often Run looks whether a fetch is due and applies the copy for the
	// tenants that apply automatically.
	featuredTick = 10 * time.Minute
	// featuredFetchGap bounds the upstream fetches deployment-wide: each takes the lease
	// featuredLease under a fresh holder for this long, so no other fetch starts until it
	// expires, on this Control Plane or another.
	featuredFetchGap = 10 * time.Minute
	featuredLease    = "mcp-catalog-shortlist"
	// featuredTakeInFresh: an admin's take-in fetches only when the copy was last fetched
	// successfully longer ago than this, and otherwise answers from the copy.
	featuredTakeInFresh = time.Hour
	// Each step of a fetch has its own deadline, detached from the request that started it, so
	// a slow step never leaves the next without time: taking the lease, the upstream read, and
	// recording its outcome.
	featuredLeaseBudget  = 10 * time.Second
	featuredFetchBudget  = 65 * time.Second
	featuredRecordBudget = 10 * time.Second
	// featuredAutoActor is the audit row's actor of an automatic apply.
	featuredAutoActor = "mcp-catalog-featured"
	// featuredApplyFailed is the failure code of an automatic apply that the store refused for
	// another reason than a race it lost.
	featuredApplyFailed = "apply-failed"
)

// featuredStore is what the featured list needs of the store.
type featuredStore interface {
	store.MCPFeaturedStore
	AcquireCPLeaseUntil(ctx context.Context, name, holder string, ttl time.Duration) (time.Time, error)
	CPLeaseWindow(ctx context.Context, name string) (expires, now time.Time, err error)
}

// shortlistSource reads mcporigin's shortlist (*mcpcatalog.OriginClient in production).
type shortlistSource interface {
	Shortlist(ctx context.Context) (mcpcatalog.Shortlist, error)
}

// Featured fetches the shortlist, applies it for the tenants that apply automatically, and
// reads the Registry versions a featured list names for the member's view. Safe for
// concurrent use. A nil *Featured is the catalog off.
type Featured struct {
	st       featuredStore
	src      shortlistSource
	now      func() time.Time
	versions *versionCache
	// fetchBudget is featuredFetchBudget; tests shorten it.
	fetchBudget     time.Duration
	requireVerified bool

	// life is the service's lifetime: every upstream read and the writes that record it derive
	// from it, never from a caller, so an admin or member who leaves cancels nothing, and
	// Shutdown cancels it all. work counts what runs on it: fetches and read-aheads.
	life context.Context
	stop context.CancelFunc
	work sync.WaitGroup

	mu sync.Mutex
	// flight is closed when the fetch running on this Control Plane ends; nil when none runs.
	// The background tick waits on it before applying the copy. Admins can watch the view.
	flight chan struct{}
}

// envFeatured is the featured list's own switch, read as envSwitch is; the catalog's switch off
// wins over it.
const envFeatured = "AF_MCP_CATALOG_FEATURED"

// FeaturedOn reads envFeatured: unset or empty, 1, true, on or yes is on; 0, false, off or no is
// off; any other value is off, with a warning. Off, NewFeatured is not called, so nothing of the
// featured list is fetched, read ahead or applied automatically, while the rest of the catalog
// keeps working.
func FeaturedOn() bool {
	switch v := strings.ToLower(strings.TrimSpace(envx.Or(envFeatured, ""))); v {
	case "", "1", "true", "on", "yes":
		return true
	case "0", "false", "off", "no":
		return false
	default:
		log.Printf("WARN: MCP catalog featured list off: %s=%q is neither on nor off", envFeatured, v)
		return false
	}
}

// NewFeaturedFromEnv is NewFeatured unless envFeatured turns the featured list off: then nil, so
// main's Run returns at once and the routes answer as for a list turned off.
func NewFeaturedFromEnv(st store.Store, cat Catalog) *Featured {
	if cat == nil || !FeaturedOn() {
		return nil
	}
	return NewFeatured(st, cat)
}

// NewFeatured returns the featured list of cat, nil when the catalog is off or cat cannot read
// the shortlist.
func NewFeatured(st store.Store, cat Catalog) *Featured {
	src, ok := cat.(shortlistSource)
	if cat == nil || !ok {
		return nil
	}
	f := newFeatured(st, src, cat.Version, time.Now)
	f.requireVerified = mcpcatalog.ShortlistVerificationRequired()
	return f
}

func newFeatured(st featuredStore, src shortlistSource,
	version func(ctx context.Context, name, version string) (mcpcatalog.RegistryServer, error), now func() time.Time) *Featured {
	life, stop := context.WithCancel(context.Background())
	vc := newVersionCache(version, now)
	vc.life = life
	return &Featured{st: st, src: src, now: now, versions: vc, fetchBudget: featuredFetchBudget, life: life, stop: stop}
}

// Shutdown cancels everything the service runs (the Run loop and the tick in progress, its
// store reads and auto-apply writes included, a fetch, the read-ahead and the Registry reads
// members' views started) and waits up to wait for it to end. A nil *Featured returns at once. After it, Run returns and nothing new starts upstream.
func (f *Featured) Shutdown(wait time.Duration) {
	if f == nil {
		return
	}
	// Cancelled under both locks that admit new work (a fetch under f.mu, a read under the
	// cache's mu), so nothing is added to a wait group after the wait below has begun.
	f.mu.Lock()
	f.versions.mu.Lock()
	f.stop()
	f.versions.mu.Unlock()
	f.mu.Unlock()
	done := make(chan struct{})
	go func() {
		f.work.Wait()
		f.versions.flying.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(wait):
		log.Printf("mcp catalog featured: shutdown: work still running after %s", wait)
	}
}

// Run fetches when a fetch is due and applies the copy for the tenants that apply
// automatically, every featuredTick until ctx ends or Shutdown. A nil *Featured returns at once.
// Each tick runs on ctx cancelled by either, so Shutdown also stops a store read or a tenant
// write in progress, and waits for Run to return.
func (f *Featured) Run(ctx context.Context) {
	if f == nil {
		return
	}
	f.mu.Lock()
	if f.life.Err() != nil {
		f.mu.Unlock()
		return
	}
	f.work.Add(1)
	f.mu.Unlock()
	defer f.work.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	unhook := context.AfterFunc(f.life, cancel)
	defer unhook()
	t := time.NewTicker(featuredTick)
	defer t.Stop()
	for {
		f.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (f *Featured) tick(ctx context.Context) {
	c, found, err := f.st.GetMCPShortlistFetch(ctx)
	if err != nil {
		log.Printf("mcp catalog featured: %v", err)
		return
	}
	if fetchDue(c, found, f.now(), f.requireVerified) {
		if _, err := f.fetch(ctx, true); err != nil {
			log.Printf("mcp catalog featured: fetch: %v", err)
		}
	}
	if ctx.Err() != nil {
		return
	}
	f.autoApply(ctx)
}

// fetchDue: no attempt yet, a success older than featuredFetchEvery, or a failure older than
// featuredRetryAfter.
func fetchDue(c store.MCPShortlistFetch, found bool, now time.Time, requireVerified bool) bool {
	if !found || c.AttemptAt == 0 {
		return true
	}
	wait := featuredFetchEvery
	if c.LastError != "" {
		wait = featuredRetryAfter
	} else if requireVerified && c.Digest != "" && !c.CanApply(true) {
		// A copy from before verification was enabled cannot satisfy a scheduled read.
		return true
	}
	return now.Sub(time.UnixMilli(c.AttemptAt)) >= wait
}

// lastGood is when the copy was last confirmed by a successful fetch: the latest attempt when
// it succeeded (the copy stored, or read again unchanged), otherwise when the copy was stored.
// An older publication is recorded as a failure (store.MCPShortlistNotNewerCode), so it never
// counts as confirming the copy.
func lastGood(c store.MCPShortlistFetch) int64 {
	if c.LastError == "" {
		return c.AttemptAt
	}
	return c.FetchedAt
}

// freshUntil is when a take-in may check a confirmed copy again.
func freshUntil(c store.MCPShortlistFetch, requireVerified bool) time.Time {
	if !c.CanApply(requireVerified) {
		return time.Time{}
	}
	return time.UnixMilli(lastGood(c)).UTC().Add(featuredTakeInFresh)
}

// localFetch reports whether this Control Plane is trying to fetch, including while it takes the lease.
func (f *Featured) localFetch() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.flight != nil
}

// leaseFetchInProgress infers progress until the attempt is recorded or its budgets have elapsed.
// The lease remains held for longer to enforce the fetch gap, even if its holder stopped.
func leaseFetchInProgress(expires, now time.Time, attemptAt int64) bool {
	if expires.IsZero() {
		return false
	}
	start := expires.Add(-featuredFetchGap)
	return attemptAt < start.UnixMilli() && now.Before(start.Add(featuredLeaseBudget+featuredFetchBudget+featuredRecordBudget))
}

// TakeIn is an admin's take-in: it fetches only when the copy was last confirmed longer ago
// than featuredTakeInFresh, and then only within the deployment-wide gap (fetch). It never
// applies anything. fetched says whether an upstream fetch ran.
func (f *Featured) TakeIn(ctx context.Context) (fetched bool, err error) {
	c, _, err := f.st.GetMCPShortlistFetch(ctx)
	if err != nil {
		return false, err
	}
	if f.now().Before(freshUntil(c, f.requireVerified)) {
		return false, nil
	}
	return f.fetch(ctx, false)
}

// fetch makes one upstream attempt unless another runs on this Control Plane or one started
// deployment-wide within featuredFetchGap. The attempt validates the
// publication, refuses one dated ahead of the clock, and refuses a list storage could not keep
// before anything is stored; any failure is recorded as a code (mcpcatalog.FailureKind), never
// as the error's text, and keeps the copy. A newer copy is read ahead into the version cache.
// fetched says whether this call ran an upstream attempt; err is about recording it, not about
// the publication.
func (f *Featured) fetch(ctx context.Context, waitForFlight bool) (fetched bool, err error) {
	f.mu.Lock()
	if ch := f.flight; ch != nil {
		f.mu.Unlock()
		if waitForFlight {
			select {
			case <-ch:
			case <-ctx.Done():
			}
		}
		return false, nil
	}
	if f.life.Err() != nil {
		f.mu.Unlock()
		return false, nil
	}
	ch := make(chan struct{})
	f.flight = ch
	f.work.Add(1)
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.flight = nil
		f.mu.Unlock()
		close(ch)
		f.work.Done()
	}()

	// The service's lifetime, not the caller's: an admin who leaves does not cancel the fetch
	// that the others wait on, nor leave its outcome unrecorded; a shutdown cancels it.
	base := f.life
	lctx, lcancel := context.WithTimeout(base, featuredLeaseBudget)
	expires, err := f.st.AcquireCPLeaseUntil(lctx, featuredLease, store.NewID(), featuredFetchGap)
	lcancel()
	if err != nil || expires.IsZero() {
		return false, err
	}
	// Record the lease's start so another Control Plane can match the attempt using the same clock.
	attemptAt := expires.Add(-featuredFetchGap).UnixMilli()
	rctx, rcancel := context.WithTimeout(base, f.fetchBudget)
	l, body, digest, verified, ferr := f.read(rctx, f.now())
	rcancel()
	wctx, wcancel := context.WithTimeout(base, featuredRecordBudget)
	defer wcancel()
	if ferr != nil {
		code := mcpcatalog.FailureKind(ferr)
		log.Printf("mcp catalog featured: shortlist: %s", code)
		return true, f.st.RecordMCPShortlistFetchFailure(wctx, attemptAt, code)
	}
	out, err := f.st.RecordMCPShortlistFetch(wctx, body, digest, l.GeneratedAt.UnixMilli(), attemptAt, verified)
	if err != nil {
		return true, err
	}
	if out == store.MCPShortlistStored {
		f.work.Add(1)
		go func() {
			defer f.work.Done()
			f.versions.warm(l)
		}()
	}
	return true, nil
}

// read fetches and checks one publication, returning it as the copy keeps it.
func (f *Featured) read(ctx context.Context, attempt time.Time) (mcpcatalog.FeaturedList, string, string, bool, error) {
	s, err := f.src.Shortlist(ctx)
	if err != nil {
		return mcpcatalog.FeaturedList{}, "", "", false, err
	}
	if f.requireVerified && !s.Verified {
		return mcpcatalog.FeaturedList{}, "", "", false, mcpcatalog.ErrShortlistUnverified
	}
	// Only the clock is checked here: the copy orders publications itself (RecordMCPShortlistFetch).
	if err := s.CheckNewer(time.Time{}, attempt); err != nil {
		return mcpcatalog.FeaturedList{}, "", "", false, err
	}
	l, err := mcpcatalog.FeaturedFrom(s)
	if err != nil {
		return mcpcatalog.FeaturedList{}, "", "", false, err
	}
	body, err := featuredBody(l)
	if err != nil {
		return mcpcatalog.FeaturedList{}, "", "", false, fmt.Errorf("%w: %v", mcpcatalog.ErrMalformed, err)
	}
	digest, err := l.Digest()
	if err != nil {
		return mcpcatalog.FeaturedList{}, "", "", false, fmt.Errorf("%w: %v", mcpcatalog.ErrMalformed, err)
	}
	return l, body, digest, s.Verified, nil
}

// copyList is the deployment's copy as a list, found false before the first stored fetch.
func (f *Featured) copyList(ctx context.Context) (store.MCPShortlistFetch, mcpcatalog.FeaturedList, bool, error) {
	c, found, err := f.st.GetMCPShortlistFetch(ctx)
	if err != nil || !found || !c.CanApply(f.requireVerified) {
		return c, mcpcatalog.FeaturedList{}, false, err
	}
	l, err := featuredFromBody(c.Body, c.Digest)
	if err != nil {
		return c, mcpcatalog.FeaturedList{}, false, err
	}
	return c, l, true, nil
}

// autoApply applies the copy for every tenant that holds an older list and applies
// automatically. The store re-checks both under the tenant's lock, so an admin who turned it off
// or applied meanwhile wins.
func (f *Featured) autoApply(ctx context.Context) {
	_, l, found, err := f.copyList(ctx)
	if err != nil {
		log.Printf("mcp catalog featured: copy: %v", err)
		return
	}
	if !found {
		return
	}
	tenants, err := f.st.ListTenantsMCPFeaturedAuto(ctx)
	if err != nil {
		log.Printf("mcp catalog featured: tenants: %v", err)
		return
	}
	for _, tid := range tenants {
		if ctx.Err() != nil {
			return
		}
		f.autoApplyTenant(ctx, tid, l)
	}
}

func (f *Featured) autoApplyTenant(ctx context.Context, tenantID string, l mcpcatalog.FeaturedList) {
	h, _, err := f.st.GetTenantMCPFeatured(ctx, tenantID)
	if err != nil {
		log.Printf("mcp catalog featured: tenant %s: %v", tenantID, err)
		return
	}
	// The store checks all three again under the tenant's lock; this only skips the work for
	// the common case of nothing to apply.
	if !h.Held() || !h.AutoApply || l.GeneratedAt.UnixMilli() <= h.GeneratedAt {
		return
	}
	at := f.now()
	head, rows, err := featuredForStore(l, store.MCPFeaturedAuto, at)
	if err == nil {
		err = f.st.ApplyTenantMCPFeatured(ctx, tenantID, h.Digest, true, f.requireVerified, head, rows,
			featuredApplyAudit(tenantID, tenantID, "system", featuredAutoActor, h, head, len(rows)))
	}
	switch {
	case err == nil:
	case errors.Is(err, store.ErrMCPFeaturedBaseChanged), errors.Is(err, store.ErrMCPFeaturedNotNewer),
		errors.Is(err, store.ErrMCPFeaturedAutoOff), errors.Is(err, store.ErrMCPFeaturedPublicationMoved):
		// An admin applied or turned the switch off meanwhile, or a newer copy arrived, which
		// the next tick applies: nothing failed.
	default:
		log.Printf("mcp catalog featured: auto apply for tenant %s: %v", tenantID, err)
		if _, rerr := f.st.RecordTenantMCPFeaturedAutoError(ctx, tenantID, h.Digest, at.UnixMilli(), featuredApplyFailed); rerr != nil {
			log.Printf("mcp catalog featured: record auto error for tenant %s: %v", tenantID, rerr)
		}
	}
}

// featuredApplyAudit is the audit row of an apply: digests, publication times and the count,
// never a URL (store.MCPFeaturedStore).
func featuredApplyAudit(tenantID, target, actorKind, actorID string, from, to store.MCPFeaturedHead, remotes int) store.AuditLog {
	return store.AuditLog{
		ID: store.NewID(), TenantID: tenantID, ActorKind: actorKind, ActorID: actorID,
		Action: "tenant.mcp_catalog_featured.apply", Target: target,
		Detail: fmt.Sprintf("auto=%t from=%s to=%s generatedAt=%s remotes=%d", actorID == featuredAutoActor,
			digestOrNone(from.Digest), to.Digest, time.UnixMilli(to.GeneratedAt).UTC().Format(time.RFC3339), remotes),
		At: store.NowTS(),
	}
}

func digestOrNone(d string) string {
	if d == "" {
		return "none"
	}
	return d
}
