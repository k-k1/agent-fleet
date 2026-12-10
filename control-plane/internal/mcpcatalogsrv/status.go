package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The daily status check of definitions made from the catalog (ADR 0150 decision 1). A member's
// definitions live only in their Agent's store, so the Control Plane cannot list them: it keeps
// a row per Registry version a definition was made from (store.MCPCatalogStatusStore), made by
// the add and by a member's Console asking for its definitions' status, and reads each row's
// version, the Registry's latest version and mcporigin's verdicts once a day. The answer is
// what the Console shows beside a definition: the version's status (a deleted one is a
// Warning), its badge now, a newer version with how its remote differs, and whether the issuer
// mcporigin observes is on the host the definition signed in with. Nothing here changes a
// definition: the catalog adds, it never maintains.
const (
	// statusCheckEvery is how long a successful check stands before the version is read again.
	statusCheckEvery = 24 * time.Hour
	// statusStaleAfter: a status not checked successfully for this long is shown as "not
	// checked since", not as current.
	statusStaleAfter = 48 * time.Hour
	// statusSeenWindow: a row no add and no Console has named for this long is deleted before
	// the due rows are read.
	statusSeenWindow = 30 * 24 * time.Hour
	// statusMaxRows bounds the table. A member's Console may name any version, so without a
	// bound one member could grow it, and the daily reads with it, without limit.
	statusMaxRows = 10000
	// statusMaxRefs bounds one status request.
	statusMaxRefs = 100
	// statusTick is how often the checker looks for due rows; statusBatch bounds one tick, and
	// at 144 ticks a day reads more rows than statusMaxRows, so a full table is still read
	// daily. statusReadDeadline bounds one row's reads.
	statusTick         = 10 * time.Minute
	statusBatch        = 100
	statusReadDeadline = 30 * time.Second
	statusLease        = "mcp-catalog-status"
	// statusMaxFieldBytes bounds a URL, an issuer or a registry in a status request.
	statusMaxFieldBytes = 2048
	// statusMaxIDBytes bounds a name and a version, as the Registry client does.
	statusMaxIDBytes = 255
	// statusMaxIndex bounds a remote index.
	statusMaxIndex = 1023
)

// statusRetry is the wait after the n-th failed read in a row (n from 1); past the end, the
// version waits for the next day's read. A failed read is retried a bounded number of times.
var statusRetry = []time.Duration{15 * time.Minute, time.Hour}

// codeStatusInvalid: a status request that is not a list of up to statusMaxRefs well-formed
// definition references.
const codeStatusInvalid = "mcp_catalog_status_invalid"

// Status values of a version beside the Registry's own (active, deprecated, deleted, unknown).
const statusMissing = "missing" // the Registry answered 404 for the version

// statusSnapshot is one successful check, stored as JSON in the row. Badges are computed at the
// check from the Registry's status and mcporigin's verdict, as the search computes them.
type statusSnapshot struct {
	Status        string          `json:"status"`
	StatusMessage string          `json:"statusMessage,omitempty"`
	Remotes       []checkedRemote `json:"remotes,omitempty"`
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
	st     statusStore
	cat    Catalog
	holder string
	now    func() time.Time
	wake   chan struct{}
}

// NewChecker returns the checker of cat's definitions, nil when the catalog is off.
func NewChecker(st store.Store, cat Catalog) *Checker {
	if cat == nil {
		return nil
	}
	return newChecker(st, cat, time.Now)
}

func newChecker(st statusStore, cat Catalog, now func() time.Time) *Checker {
	return &Checker{st: st, cat: cat, holder: store.NewID(), now: now, wake: make(chan struct{}, 1)}
}

// Wake asks for a tick soon, after a row was made: its first check should not wait for the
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
		c.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-c.wake:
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

// checkDue prunes the rows nobody named for statusSeenWindow, then reads up to statusBatch due
// rows, one after another.
func (c *Checker) checkDue(ctx context.Context) {
	now := c.now()
	seenSince := now.Add(-statusSeenWindow).UnixMilli()
	if _, err := c.st.PruneMCPCatalogStatus(ctx, seenSince); err != nil {
		log.Printf("mcp catalog status: prune: %v", err)
	}
	rows, err := c.st.DueMCPCatalogStatus(ctx, now.UnixMilli(), statusBatch)
	if err != nil {
		log.Printf("mcp catalog status: due rows: %v", err)
		return
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		c.checkRow(ctx, row)
	}
}

// checkRow reads one row's version and records the outcome. A failed read keeps the last
// success and is retried after statusRetry; a row for another registry than the catalog's (the
// deployment replaced it since) cannot be read and waits a day like a failure.
func (c *Checker) checkRow(ctx context.Context, row store.MCPCatalogStatus) {
	rctx, cancel := context.WithTimeout(ctx, statusReadDeadline)
	defer cancel()
	var snap []byte
	var err error
	if row.Registry != c.cat.Registry() {
		err = fmt.Errorf("the catalog reads %s now", c.cat.Registry())
	} else {
		snap, err = c.read(rctx, row.Name, row.Version)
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
	if err := c.st.RecordMCPCatalogCheck(wctx, row.MCPCatalogStatusKey, string(snap), at.UnixMilli(), next.UnixMilli()); err != nil {
		log.Printf("mcp catalog status: record %s@%s: %v", row.Name, row.Version, err)
	}
}

// read makes one check: the version, the latest version when this one is not, and mcporigin's
// entry. Any read that fails, mcporigin included, fails the check: a verdict missing for a
// day would show every definition of the name as Not judged, and the last success stands
// until the Console calls it stale.
func (c *Checker) read(ctx context.Context, name, version string) ([]byte, error) {
	s, err := c.cat.Version(ctx, name, version)
	if errors.Is(err, mcpcatalog.ErrNotFound) {
		return json.Marshal(statusSnapshot{Status: statusMissing})
	}
	if err != nil {
		return nil, fmt.Errorf("registry: %w", err)
	}
	var latest *mcpcatalog.RegistryServer
	if !s.IsLatest {
		l, err := c.cat.Latest(ctx, name)
		switch {
		case err == nil && l.Version != s.Version:
			latest = &l
		case err != nil && !errors.Is(err, mcpcatalog.ErrNotFound):
			return nil, fmt.Errorf("registry latest: %w", err)
		}
	}
	var origin *mcpcatalog.OriginLookup
	if s.Official {
		info, e, err := c.cat.Lookup(ctx, name)
		switch {
		case err == nil:
			origin = &mcpcatalog.OriginLookup{Info: info, Entry: e}
		case !errors.Is(err, mcpcatalog.ErrNotFound):
			return nil, fmt.Errorf("mcporigin: %w", err)
		}
	}
	snap := statusSnapshot{Status: string(s.Status), StatusMessage: s.StatusMessage, Remotes: checkedRemotes(s, origin)}
	if latest != nil {
		snap.Latest = &checkedVersion{Version: latest.Version, Status: string(latest.Status),
			StatusMessage: latest.StatusMessage, Remotes: checkedRemotes(*latest, origin)}
	}
	return json.Marshal(snap)
}

// checkedRemotes badges each remote of s as the search and the verdict re-read do: a deleted
// version is a Warning, whatever the verdict.
func checkedRemotes(s mcpcatalog.RegistryServer, origin *mcpcatalog.OriginLookup) []checkedRemote {
	sv := mcpcatalog.ServerView{Server: s, Origin: origin}
	out := make([]checkedRemote, 0, len(s.Remotes))
	for _, rem := range s.Remotes {
		rw := remoteAnswer(mcpcatalog.PolicyNotWarning, sv, rem)
		if s.Status == mcpcatalog.StatusDeleted {
			rw.Badge = badgeWire{Kind: string(mcpcatalog.BadgeWarning)}
		}
		out = append(out, checkedRemote{Index: rw.Index, URL: rw.URL, Badge: rw.Badge, VerdictAt: rw.VerdictAt,
			ReadAt: rw.ReadAt, AuthKind: rw.AuthKind, IssuerHost: rw.IssuerHost, OriginURL: rw.OriginURL})
	}
	return out
}

// statusRequest is POST /api/mcp-catalog/status: the references of the member's definitions
// made from the catalog, as their Agent stored them (catalogRef).
type statusRequest struct {
	Refs []statusRef `json:"refs"`
}

type statusRef struct {
	Registry    string `json:"registry"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	RemoteIndex int    `json:"remoteIndex"`
	URL         string `json:"url"`
	Issuer      string `json:"issuer,omitempty"`
	NoOAuth     bool   `json:"noOAuth,omitempty"`
}

type statusWire struct {
	Refs []refStatusWire `json:"refs"`
}

// The states of one reference's answer.
const (
	refChecked       = "checked"        // a successful check is there
	refPending       = "pending"        // none yet; the first is on its way
	refOtherRegistry = "other-registry" // the reference names another registry than the catalog's
	refUntracked     = "untracked"      // no row, and the table is full
)

// The ways a newer version's remote differs from the definition's URL.
const (
	changeNone = "none" // the same URL
	changeURL  = "url"  // another URL on the same origin
	changeHost = "host" // another scheme, host or port
	changeGone = "gone" // no streamable-http remote at the definition's index
)

// refStatusWire is one reference's status, in the order asked.
type refStatusWire struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	RemoteIndex int    `json:"remoteIndex"`
	State       string `json:"state"`
	// CheckedAt is the last successful check; Stale is set when it is older than 48 hours,
	// so the Console shows "not checked since" rather than the status as current.
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
	Stale     bool       `json:"stale,omitempty"`
	// Status is the version's Registry status, or "missing"; StatusMessage is the Registry's.
	Status        string `json:"status,omitempty"`
	StatusMessage string `json:"statusMessage,omitempty"`
	// Remote is the definition's remote in its version, nil when the version or the index is
	// gone. Its badge is a Warning for a deleted version, and when Issuer is different-host.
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

// status is POST /api/mcp-catalog/status. It answers from the last checks and never reads the
// Registry or mcporigin itself: the reads are the daily checker's. A reference without a row
// gets one, and the checker is woken for it.
func (a api) status(w http.ResponseWriter, r *http.Request) {
	_, _, ok := a.cp.MemberFor(w, r)
	if !ok {
		return
	}
	if a.cat == nil {
		writeOff(w)
		return
	}
	var req statusRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if err := validRefs(req.Refs); err != nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, codeStatusInvalid, err.Error()})
		return
	}
	reg := a.cat.Registry()
	var keys []store.MCPCatalogStatusKey
	for _, ref := range req.Refs {
		if ref.Registry == reg {
			keys = append(keys, store.MCPCatalogStatusKey{Registry: reg, Name: ref.Name, Version: ref.Version})
		}
	}
	now := a.clock()
	st := a.cp.Store()
	created, err := st.SeeMCPCatalogStatus(r.Context(), keys, now.UnixMilli(), statusMaxRows)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if created > 0 {
		a.chk.Wake()
	}
	rows, err := st.ReadMCPCatalogStatus(r.Context(), keys)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := statusWire{Refs: make([]refStatusWire, 0, len(req.Refs))}
	for _, ref := range req.Refs {
		rs := refStatusWire{Name: ref.Name, Version: ref.Version, RemoteIndex: ref.RemoteIndex}
		row, found := rows[store.MCPCatalogStatusKey{Registry: reg, Name: ref.Name, Version: ref.Version}]
		switch {
		case ref.Registry != reg:
			rs.State = refOtherRegistry
		case !found:
			rs.State = refUntracked
		case row.CheckedAt == 0:
			rs.State = refPending
		default:
			refAnswer(&rs, ref, row, now)
		}
		out.Refs = append(out.Refs, rs)
	}
	writeJSON(w, http.StatusOK, out)
}

// refAnswer fills rs from row's last successful check. A snapshot that cannot be read is
// answered as pending: the next check replaces it.
func refAnswer(rs *refStatusWire, ref statusRef, row store.MCPCatalogStatus, now time.Time) {
	var snap statusSnapshot
	if err := json.Unmarshal([]byte(row.Snapshot), &snap); err != nil {
		log.Printf("mcp catalog status: snapshot of %s@%s: %v", row.Name, row.Version, err)
		rs.State = refPending
		return
	}
	at := time.UnixMilli(row.CheckedAt).UTC()
	rs.State, rs.CheckedAt, rs.Stale = refChecked, &at, now.Sub(at) > statusStaleAfter
	rs.Status, rs.StatusMessage = snap.Status, snap.StatusMessage
	if rem := remoteAtIndex(snap.Remotes, ref.RemoteIndex); rem != nil {
		rs.Issuer = issuerAgainst(ref, rem)
		if rs.Issuer == string(mcpcatalog.IssuerDifferentHost) {
			rem.Badge = badgeWire{Kind: string(mcpcatalog.BadgeWarning)}
		}
		rs.Remote = rem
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
func issuerAgainst(ref statusRef, rem *checkedRemote) string {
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

// validRefs checks a status request's shape and bounds.
func validRefs(refs []statusRef) error {
	if len(refs) == 0 || len(refs) > statusMaxRefs {
		return fmt.Errorf("refs must hold 1 to %d references", statusMaxRefs)
	}
	for i, ref := range refs {
		switch {
		case ref.Registry == "" || len(ref.Registry) > statusMaxFieldBytes:
			return fmt.Errorf("refs[%d]: a registry is required", i)
		case ref.Name == "" || len(ref.Name) > statusMaxIDBytes, ref.Version == "" || len(ref.Version) > statusMaxIDBytes:
			return fmt.Errorf("refs[%d]: a name and a version are required", i)
		case ref.RemoteIndex < 0 || ref.RemoteIndex > statusMaxIndex:
			return fmt.Errorf("refs[%d]: remoteIndex is out of range", i)
		case len(ref.URL) > statusMaxFieldBytes || len(ref.Issuer) > statusMaxFieldBytes:
			return fmt.Errorf("refs[%d]: url or issuer is too long", i)
		}
	}
	return nil
}

// seen records that an add made a definition of s, so its version is checked from now on. It
// runs whether or not the client or the membership is still there, as the add's audit does. A
// failure is logged: the member's Console names the version again when it asks.
func (a api) seen(ctx context.Context, s mcpcatalog.RegistryServer) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditBudget)
	defer cancel()
	key := store.MCPCatalogStatusKey{Registry: a.cat.Registry(), Name: s.Name, Version: s.Version}
	created, err := a.cp.Store().SeeMCPCatalogStatus(ctx, []store.MCPCatalogStatusKey{key}, a.clock().UnixMilli(), statusMaxRows)
	if err != nil {
		log.Printf("mcp catalog status: record the add of %s@%s: %v", s.Name, s.Version, err)
		return
	}
	if created > 0 {
		a.chk.Wake()
	}
}
