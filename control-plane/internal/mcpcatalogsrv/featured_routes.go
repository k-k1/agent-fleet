package mcpcatalogsrv

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Wire codes of the featured list; declared in control-plane/errcodes.go and the Console's
// catalogue like the others.
const (
	// codeFeaturedMoved: the publication or the tenant's list is not the one the admin reviewed
	// (or no newer than the list held). Nothing changed; the admin reads the change set again.
	codeFeaturedMoved = "mcp_catalog_featured_moved"
	// codeFeaturedNone: there is no publication to apply, or no list held to apply
	// automatically over (the first list is always applied by an admin).
	codeFeaturedNone = "mcp_catalog_featured_none"
	// codeFeaturedOff: the catalog is on but the featured list is turned off on this deployment
	// (AF_MCP_CATALOG_FEATURED).
	codeFeaturedOff = "mcp_catalog_featured_off"
)

// featuredViewDeadline bounds the member's view, the Registry reads included.
const featuredViewDeadline = 30 * time.Second

// RegisterFeatured adds the featured list's routes. f nil is the catalog off, or with catalogOn
// the featured list alone off: the member's route and a take-in answer mcp_catalog_off or
// mcp_catalog_featured_off, and an admin still reads and applies what is held.
func RegisterFeatured(mux *http.ServeMux, cp CP, f *Featured, catalogOn bool) {
	registerFeatured(mux, cp, f, catalogOn, mcpcatalog.ShortlistVerificationRequired())
}

func registerFeatured(mux *http.ServeMux, cp CP, f *Featured, catalogOn, requireVerified bool) {
	a := featuredAPI{cp: cp, f: f, catalogOn: catalogOn, requireVerified: requireVerified}
	mux.HandleFunc("GET /api/mcp-catalog/featured", a.member)
	mux.HandleFunc("GET /api/admin/tenants/{slug}/mcp-catalog-featured", a.get)
	mux.HandleFunc("POST /api/admin/tenants/{slug}/mcp-catalog-featured/fetch", a.takeIn)
	mux.HandleFunc("POST /api/admin/tenants/{slug}/mcp-catalog-featured/apply", a.apply)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/mcp-catalog-featured/auto", a.auto)
}

type featuredAPI struct {
	cp CP
	f  *Featured
	// catalogOn tells which switch made f nil: false is the catalog off (AF_MCP_CATALOG), true
	// the featured list alone (AF_MCP_CATALOG_FEATURED).
	catalogOn       bool
	requireVerified bool
}

// off answers a route that needs the featured service while it is nil, naming the switch that
// is off.
func (a featuredAPI) off(w http.ResponseWriter) {
	if a.catalogOn {
		writeAPIErr(w, &APIError{http.StatusNotFound, codeFeaturedOff, "the featured list is not enabled on this deployment"})
		return
	}
	writeOff(w)
}

func (a featuredAPI) clock() time.Time {
	if a.f != nil {
		return a.f.now()
	}
	return time.Now()
}

// featuredAdminWire is the admin's view of the tenant's featured list.
type featuredAdminWire struct {
	Tenant string `json:"tenant"`
	// Served is whether this deployment fetches and serves the featured list: off, nothing is
	// fetched or applied automatically, and members see none.
	Served bool `json:"served"`
	// FeaturedOff is set when the catalog is on but the featured list alone is turned off
	// (AF_MCP_CATALOG_FEATURED); Served is then false too.
	FeaturedOff bool `json:"featuredOff,omitempty"`
	// Held is the list the tenant holds, nil while none was applied.
	Held *featuredHeldWire `json:"held"`
	// AutoApply, and the last automatic apply's failure code with its time.
	AutoApply   bool       `json:"autoApply"`
	AutoError   string     `json:"autoError,omitempty"`
	AutoErrorAt *time.Time `json:"autoErrorAt,omitempty"`
	// Publication is the deployment's copy of mcporigin's shortlist, nil before the first one.
	Publication *featuredPublicationWire `json:"publication"`
	// Fetch is the latest attempt: when it started and its failure code ("" for a success).
	Fetch *featuredFetchWire `json:"fetch"`
	// Fetching includes a fetch started by another Control Plane.
	Fetching bool `json:"fetching,omitempty"`
	// NextTakeInAt is set while the lease or a freshly confirmed copy prevents another take-in.
	NextTakeInAt *time.Time `json:"nextTakeInAt,omitempty"`
	// Pending is set when the publication is newer than the list held (or nothing is held):
	// Changes is then the change set an apply makes, computed now.
	Pending bool                        `json:"pending"`
	Changes *mcpcatalog.FeaturedChanges `json:"changes,omitempty"`
	// TakeIn is set on the take-in's answer only: what the call did (takeIn* below).
	TakeIn        string `json:"takeIn,omitempty"`
	takeInBlocked string
}

const (
	takeInFetched  = "fetched"
	takeInFailed   = "failed"
	takeInFetching = "fetching"
	takeInWait     = "wait"
	takeInFresh    = "fresh"
)

// featuredHeldWire is the list held. GeneratedAt is when mcporigin made the publication,
// AppliedAt when it was applied here, and each remote's readAt when mcporigin read it: three
// times shown apart, never one for another.
type featuredHeldWire struct {
	Digest         string                      `json:"digest"`
	GeneratedAt    time.Time                   `json:"generatedAt"`
	SpecVersion    string                      `json:"specVersion"`
	ProminenceList string                      `json:"prominenceList"`
	AppliedAt      time.Time                   `json:"appliedAt"`
	AppliedBy      string                      `json:"appliedBy"`
	Remotes        []mcpcatalog.FeaturedRemote `json:"remotes"`
}

type featuredPublicationWire struct {
	Digest      string    `json:"digest"`
	GeneratedAt time.Time `json:"generatedAt"`
	// FetchedAt is when this publication became the copy.
	FetchedAt time.Time `json:"fetchedAt"`
}

type featuredFetchWire struct {
	AttemptAt time.Time `json:"attemptAt"`
	Error     string    `json:"error,omitempty"`
}

func ms(v int64) time.Time { return time.UnixMilli(v).UTC() }

// adminView builds the admin's view of tenant t.
func (a featuredAPI) adminView(ctx context.Context, t store.Tenant) (featuredAdminWire, error) {
	st := a.cp.Store()
	out := featuredAdminWire{Tenant: t.Slug, Served: a.f != nil, FeaturedOff: a.f == nil && a.catalogOn}
	h, rows, err := st.GetTenantMCPFeatured(ctx, t.ID)
	if err != nil {
		return out, err
	}
	held, err := featuredFromStore(h, rows)
	if err != nil {
		return out, err
	}
	out.AutoApply, out.AutoError = h.AutoApply, h.AutoError
	if h.AutoErrorAt > 0 && h.AutoError != "" {
		at := ms(h.AutoErrorAt)
		out.AutoErrorAt = &at
	}
	if h.Held() {
		out.Held = &featuredHeldWire{Digest: h.Digest, GeneratedAt: held.GeneratedAt, SpecVersion: h.SpecVersion,
			ProminenceList: h.ProminenceList, AppliedAt: ms(h.AppliedAt), AppliedBy: h.AppliedBy, Remotes: held.Remotes}
	}
	var lease, dbNow time.Time
	if a.f != nil {
		out.Fetching = a.f.localFetch()
		// Read the lease before the attempt so a completed fetch cannot look pending just
		// because its outcome was written between the two reads.
		lease, dbNow, err = a.f.st.CPLeaseWindow(ctx, featuredLease)
		if err != nil {
			return out, err
		}
	}
	c, found, err := st.GetMCPShortlistFetch(ctx)
	if err != nil {
		return out, err
	}
	if found && c.AttemptAt > 0 {
		out.Fetch = &featuredFetchWire{AttemptAt: ms(c.AttemptAt), Error: c.LastError}
	}
	if a.f != nil {
		out.Fetching = out.Fetching || leaseFetchInProgress(lease, dbNow, c.AttemptAt)
		if !lease.IsZero() {
			out.NextTakeInAt, out.takeInBlocked = &lease, takeInWait
		}
		if fresh := freshUntil(c, a.requireVerified); a.f.now().Before(fresh) {
			if fresh.After(lease) {
				out.NextTakeInAt = &fresh
			}
			out.takeInBlocked = takeInFresh
		}
		if out.Fetching {
			out.takeInBlocked = takeInFetching
		}
	}
	if !found || !c.CanApply(a.requireVerified) {
		return out, nil
	}
	pub, err := featuredFromBody(c.Body, c.Digest)
	if err != nil {
		return out, err
	}
	out.Publication = &featuredPublicationWire{Digest: c.Digest, GeneratedAt: pub.GeneratedAt, FetchedAt: ms(c.FetchedAt)}
	if !h.Held() || c.GeneratedAt > h.GeneratedAt {
		changes := mcpcatalog.FeaturedChangeSet(held, pub)
		out.Pending, out.Changes = true, &changes
	}
	return out, nil
}

// get (GET /api/admin/tenants/{slug}/mcp-catalog-featured) is the admin's view.
func (a featuredAPI) get(w http.ResponseWriter, r *http.Request) {
	_, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	out, err := a.adminView(r.Context(), t)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// takeIn (POST …/mcp-catalog-featured/fetch) is the admin's take-in: it fetches only when the
// copy is over an hour old and no fetch started deployment-wide in the last ten minutes
// (Featured.TakeIn), then answers the view. It applies nothing.
func (a featuredAPI) takeIn(w http.ResponseWriter, r *http.Request) {
	_, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	if a.f == nil {
		a.off(w)
		return
	}
	fetched, err := a.f.TakeIn(r.Context())
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out, err := a.adminView(r.Context(), t)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	switch {
	case !fetched:
		out.TakeIn = out.takeInBlocked
	case out.Fetch != nil && out.Fetch.Error != "":
		out.TakeIn = takeInFailed
	default:
		out.TakeIn = takeInFetched
	}
	writeJSON(w, http.StatusOK, out)
}

// apply (POST …/mcp-catalog-featured/apply, body {"publication": digest, "base": digest}) replaces
// the tenant's list with the publication in one step, bound to what the admin reviewed: the
// publication's digest, and the digest of the list the change set was computed against ("" for
// none). Both are checked again in the apply's transaction, with the copy's row locked until
// the commit, so a fetch storing a newer publication meanwhile is not overrun. Either moved, or a
// publication no newer than the list held, is 409 mcp_catalog_featured_moved and nothing changes. It works with the catalog off: it applies
// what was fetched before.
func (a featuredAPI) apply(w http.ResponseWriter, r *http.Request) {
	ident, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	var body struct {
		Publication string `json:"publication"`
		Base        string `json:"base"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Publication == "" {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "publication is required"})
		return
	}
	st := a.cp.Store()
	c, found, err := st.GetMCPShortlistFetch(r.Context())
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !found || !c.CanApply(a.requireVerified) {
		writeAPIErr(w, &APIError{http.StatusConflict, codeFeaturedNone, "no featured list is available to apply"})
		return
	}
	if c.Digest != body.Publication {
		writeMoved(w)
		return
	}
	pub, err := featuredFromBody(c.Body, c.Digest)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	head, rows, err := featuredForStore(pub, ident.ID, a.clock())
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	// The store applies only over body.Base, so the audit row's "from" is that list.
	err = st.ApplyTenantMCPFeatured(r.Context(), t.ID, body.Base, false, a.requireVerified, head, rows,
		featuredApplyAudit(t.ID, t.Slug, "user", ident.ID, store.MCPFeaturedHead{Digest: body.Base}, head, len(rows)))
	switch {
	case err == nil:
	case errors.Is(err, store.ErrMCPFeaturedPublicationMoved), errors.Is(err, store.ErrMCPFeaturedBaseChanged),
		errors.Is(err, store.ErrMCPFeaturedNotNewer):
		writeMoved(w)
		return
	default:
		writeAPIErr(w, internalErr(err))
		return
	}
	out, err := a.adminView(r.Context(), t)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func writeMoved(w http.ResponseWriter) {
	writeAPIErr(w, &APIError{http.StatusConflict, codeFeaturedMoved,
		"the featured list or the publication changed since it was reviewed; review the changes again"})
}

// auto (PUT …/mcp-catalog-featured/auto, body {"auto": bool}) turns the automatic apply on or
// off, audited from the value it replaced. On needs a list held: the first list is always an
// admin's apply.
func (a featuredAPI) auto(w http.ResponseWriter, r *http.Request) {
	ident, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	var body struct {
		Auto *bool `json:"auto"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Auto == nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "auto is required"})
		return
	}
	st := a.cp.Store()
	if *body.Auto {
		h, _, err := st.GetTenantMCPFeatured(r.Context(), t.ID)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		// A list removed after this read is not possible: nothing removes a held list.
		if !h.Held() {
			writeAPIErr(w, &APIError{http.StatusConflict, codeFeaturedNone, "apply a featured list before turning on the automatic apply"})
			return
		}
	}
	if _, err := st.SetTenantMCPFeaturedAuto(r.Context(), t.ID, *body.Auto, func(before bool) store.AuditLog {
		return store.AuditLog{ID: store.NewID(), TenantID: t.ID, ActorKind: "user", ActorID: ident.ID,
			Action: "tenant.mcp_catalog_featured.auto", Target: t.Slug,
			Detail: fmt.Sprintf("from=%t to=%t", before, *body.Auto), At: store.NowTS()}
	}); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out, err := a.adminView(r.Context(), t)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// featuredMemberWire is GET /api/mcp-catalog/featured: the tenant's held list as a member sees
// it. Everything in it is for display: the add reads the Registry and mcporigin again.
type featuredMemberWire struct {
	Policy          string `json:"policy"`
	PolicyIsDefault bool   `json:"policyIsDefault"`
	// Held is false while the tenant's admins have applied no list; Items is then empty.
	Held        bool               `json:"held"`
	GeneratedAt *time.Time         `json:"generatedAt,omitempty"`
	Items       []featuredItemWire `json:"items"`
	// LeftOut counts the listed remotes not shown: the version is deleted or gone, or has no
	// streamable-http remote at the listed index any more.
	LeftOut int `json:"leftOut"`
	// Unmatched counts the listed remotes not shown because the held verdict no longer
	// describes what the Registry answers: this deployment reads another registry, or the
	// remote at that index has another URL now. A recommendation is never shown for a remote
	// it was not made for.
	Unmatched int `json:"unmatched"`
}

// featuredListedWire is how mcporigin's shortlist listed the remote: the held verdict, shown
// dated by its publication and apart from the badge, which is the current one. It is given only
// while it describes the remote the Registry answers now (the same registry and URL).
type featuredListedWire struct {
	Tier          string                 `json:"tier"`
	RelativeTo    *mcpcatalog.RelativeTo `json:"relativeTo,omitempty"`
	UnconfirmedBy string                 `json:"unconfirmedBy,omitempty"`
	WarningBy     string                 `json:"warningBy,omitempty"`
	PublishedAt   time.Time              `json:"publishedAt"`
	ReadAt        *time.Time             `json:"readAt,omitempty"`
}

// featuredItemWire is one listed remote. Unavailable: its version could not be read now; Remote
// is then nil and the entry shows the listed name and title only.
type featuredItemWire struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// RemoteIndex is the listed remote's index: with name and version, the item's identity, as a
	// list can name several remotes of one version.
	RemoteIndex int `json:"remoteIndex"`
	// Official is false when the deployment reads another registry than the official one.
	Official      bool   `json:"official"`
	Title         string `json:"title,omitempty"`
	Description   string `json:"description,omitempty"`
	WebsiteURL    string `json:"websiteUrl,omitempty"`
	Status        string `json:"status,omitempty"`
	StatusMessage string `json:"statusMessage,omitempty"`
	Unavailable   bool   `json:"unavailable,omitempty"`
	// OverBound: the remote exists in its version but is over the display bounds (a URL
	// longer than the search shows); Remote is nil. Not counted in LeftOut, which is for
	// remotes that are gone.
	OverBound bool                `json:"overBound,omitempty"`
	Remote    *remoteWire         `json:"remote,omitempty"`
	Listed    *featuredListedWire `json:"listed,omitempty"`
}

// featuredOutcome is what the member's view does with a listed remote.
type featuredOutcome int

const (
	featuredShown featuredOutcome = iota
	featuredLeftOut
	featuredUnmatched
)

// member (GET /api/mcp-catalog/featured) is the tenant's held list, each remote read from its
// exact Registry version and index: never a later version. A deleted or missing version, or an
// index with no streamable-http remote, is left out. The badge is the held verdict's, with the
// publication's time, and whether the remote is addable is decided as the search decides it
// under the tenant's policy.
func (a featuredAPI) member(w http.ResponseWriter, r *http.Request) {
	_, mv, ok := a.cp.MemberFor(w, r)
	if !ok {
		return
	}
	if a.f == nil {
		a.off(w)
		return
	}
	st := a.cp.Store()
	stored, err := st.GetTenantMCPCatalogPolicy(r.Context(), mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	p, isDefault := mcpcatalog.PolicyOf(stored)
	h, rows, err := st.GetTenantMCPFeatured(r.Context(), mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	l, err := featuredFromStore(h, rows)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := featuredMemberWire{Policy: string(p), PolicyIsDefault: isDefault, Held: h.Held(), Items: []featuredItemWire{}}
	if !h.Held() {
		writeJSON(w, http.StatusOK, out)
		return
	}
	out.GeneratedAt = &l.GeneratedAt
	ctx, cancel := context.WithTimeout(r.Context(), featuredViewDeadline)
	defer cancel()
	reads := a.f.versions.getAll(ctx, l)
	for _, fr := range l.Remotes {
		item, outcome := featuredItem(p, l, fr, reads[versionKey(fr.Name, fr.Version)])
		switch outcome {
		case featuredLeftOut:
			out.LeftOut++
		case featuredUnmatched:
			out.Unmatched++
		default:
			out.Items = append(out.Items, item)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// featuredItem is fr as the member sees it, from rd, the read of its exact version, and whether
// it is shown, left out (gone) or unmatched (the held verdict is not about this remote).
func featuredItem(p mcpcatalog.Policy, l mcpcatalog.FeaturedList, fr mcpcatalog.FeaturedRemote, rd versionRead) (featuredItemWire, featuredOutcome) {
	item := featuredItemWire{Name: fr.Name, Version: fr.Version, RemoteIndex: fr.RemoteIndex, Title: fr.Title}
	if rd.failed {
		item.Unavailable = true
		return item, featuredShown
	}
	s := rd.server
	item.Official = s.Official
	if !rd.found || s.Status == mcpcatalog.StatusDeleted {
		return item, featuredLeftOut
	}
	var rem *mcpcatalog.RegistryRemote
	if i, ok := rd.remoteAt[fr.RemoteIndex]; ok {
		rem = &s.Remotes[i]
	}
	// The source first: mcporigin's verdicts are about the official Registry's entries, so a
	// replacement registry's entry of the same name and version is never shown as listed, whatever
	// its remotes are.
	if !s.Official {
		if rem == nil && !rd.overBound[fr.RemoteIndex] {
			return item, featuredLeftOut
		}
		return item, featuredUnmatched
	}
	if rem == nil {
		if rd.overBound[fr.RemoteIndex] {
			// The remote's URL is over the display bounds, so it cannot be compared with the one the
			// verdict names: shown with the listed title only, as one that cannot be checked here.
			item.Status = string(s.Status)
			item.OverBound = true
			return item, featuredShown
		}
		return item, featuredLeftOut
	}
	item.Title, item.Description, item.WebsiteURL = s.Title, s.Description, s.WebsiteURL
	item.Status, item.StatusMessage = string(s.Status), s.StatusMessage
	// The held verdict stands in for mcporigin's entry, dated by the publication it came from;
	// it is joined to the Registry's remote as a fresh one is (mcpcatalog.Join), so a URL the
	// verdict does not name gets no badge and is not addable.
	sv := mcpcatalog.ServerView{
		Server: s,
		Origin: &mcpcatalog.OriginLookup{
			Info:  mcpcatalog.OriginInfo{GeneratedAt: l.GeneratedAt},
			Entry: mcpcatalog.OriginEntry{Name: fr.Name, Version: fr.Version, Verdicts: []mcpcatalog.Verdict{heldVerdict(fr)}},
		},
		HeadersOmitted: rd.headersOmitted,
	}
	// A held verdict that Join does not attach (another registry, or another URL at that index
	// now) recommends a remote it was not made for: such an item is not shown.
	if sv.Verdict(*rem) == nil {
		return item, featuredUnmatched
	}
	// The listing is shown apart from the badge: the badge is decided by the version's current
	// status (a deprecated version is never Official), and so is whether it can be added, while
	// the listing says, dated, what mcporigin published about this same remote.
	item.Listed = &featuredListedWire{Tier: string(fr.Tier), RelativeTo: fr.RelativeTo, UnconfirmedBy: fr.UnconfirmedBy,
		WarningBy: fr.WarningBy, PublishedAt: l.GeneratedAt, ReadAt: fr.ReadAt}
	rw := remoteAnswer(p, sv, *rem)
	item.Remote = &rw
	return item, featuredShown
}

// heldVerdict is the verdict a held remote keeps. The list keeps the issuer's host only (the
// published issuer is redacted), which is all the answer shows of it, and not the auth kind.
func heldVerdict(fr mcpcatalog.FeaturedRemote) mcpcatalog.Verdict {
	v := mcpcatalog.Verdict{Index: fr.RemoteIndex, URL: fr.URL, URLUnchanged: fr.URLUnchanged, Tier: fr.Tier,
		RelativeTo: fr.RelativeTo, UnconfirmedBy: fr.UnconfirmedBy, WarningBy: fr.WarningBy, ReadAt: fr.ReadAt}
	if fr.IssuerHost != "" {
		v.Auth.Issuer = "https://" + fr.IssuerHost + "/"
	}
	return v
}
