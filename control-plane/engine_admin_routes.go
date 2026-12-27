package main

// engine_admin_routes.go — the super-admin engine routes and who may call each. The handler set
// (engineadmin.Panel) and what the mode toggle means are in internal/engineadmin/admin.go.

import (
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func registerEngineAdminRoutes(mux *http.ServeMux, cfg config, reg *engineRegistry) {
	var settings store.SettingsStore
	if cfg.mgr != nil && cfg.mgr.store != nil {
		settings = cfg.mgr.store
	}
	a := newEngineAdminAPI(cfg.mgr, reg, settings)
	auth := memberAuth{cfg.mgr}
	lend := engineLendingAPI{auth, reg}
	// The engine list. NOT super_admin-only: a tenant_admin of a tenant the operator granted
	// `allow_engine_ingest` gets a SUBSET of the same row, which is what the ingest form and the
	// catalogue list are drawn from (ADR 0072 open question 11). Same predicate as the ingest
	// routes below, so there is one answer to "may this person take a model in" and not two.
	mux.HandleFunc("GET /api/admin/engines", a.WithIngestAdmin(a.Get))
	mux.HandleFunc("PUT /api/admin/engines/{key}", auth.withSuperAdmin(a.Put))
	mux.HandleFunc("PUT /api/admin/engines/{key}/idle", auth.withSuperAdmin(a.PutIdle))
	mux.HandleFunc("GET /api/admin/engines/{key}/hourly", auth.withSuperAdmin(a.Uptime))
	// Whose work the engine was doing (ADR 0079 open question 7). A separate route from
	// /hourly next door because it answers a separate question: that one says the GPU was up,
	// this one says who for — and on a deployment that LENDS its engines it is the only place
	// that answer exists at all.
	mux.HandleFunc("GET /api/admin/engines/{key}/attribution", auth.withSuperAdmin(lend.attribution))
	// The GPU this role buys (ADR 0074). A separate route from the mode toggle above because
	// it is a separate act with a separate cost: the mode buys a box now, this says what the
	// NEXT box will be.
	mux.HandleFunc("PUT /api/admin/engines/{key}/class", auth.withSuperAdmin(a.PutClass))
	// Whether this role may buy an INTERRUPTIBLE box. Its own route beside the class for the
	// same reason the class is its own route beside the mode: it is a separate act, and the one
	// being consented to here is not "which card" but "this engine may be taken away mid-answer".
	mux.HandleFunc("PUT /api/admin/engines/{key}/spot", auth.withSuperAdmin(a.PutSpot))
	// What this deployment excludes from every image this engine makes (ADR 0072 follow-up,
	// negative prompts). Super-admin like the mode and the class: it is a statement about the
	// whole deployment, not about one model or one member.
	mux.HandleFunc("PUT /api/admin/engines/{key}/negative", auth.withSuperAdmin(a.PutNegative))
	// Stopping the BOX without changing the mode — the second half of a class change, since a
	// new rung reaches new instances only.
	mux.HandleFunc("POST /api/admin/engines/{key}/replace-box", auth.withSuperAdmin(a.ReplaceBox))
	// The model catalogue (ADR 0072 decision 7). A CP route, not an Agent one, so it needs no
	// entry in the agent-proxy allowlist in routes.go — that list exists for endpoints the
	// Workspace Agent implements and the CP forwards.
	mux.HandleFunc("PUT /api/admin/engines/{key}/models/{id}", auth.withSuperAdmin(a.PutModel))
	// Registering a file that is ALREADY in the bucket, and forgetting one. The ingest below
	// fetches; this only writes down what a staged file is, and it stays because it is the
	// route that needs no `ecs:RunTask` and works on a deployment whose egress is closed.
	mux.HandleFunc("POST /api/admin/engines/{key}/models", auth.withSuperAdmin(a.PostModel))
	mux.HandleFunc("DELETE /api/admin/engines/{key}/models/{id}", auth.withSuperAdmin(a.DeleteModel))
	// The discovery button (ADR 0082 decisions 6 and 7): what an external ComfyUI's own
	// checkpoint/LoRA/VAE folders currently hold, read off its /object_info and offered as
	// candidates. Under ingest authority, not super_admin only — the same predicate the ingest
	// form itself uses, since this is the other way a row's files get chosen rather than typed.
	mux.HandleFunc("POST /api/admin/engines/{key}/discover", a.WithIngestAdmin(a.DiscoverModelsGrant))
	// Taking a model IN from Hugging Face / Civitai / a URL (ADR 0072 decision 6, phase P4).
	//
	// These are the ONLY engine routes that are not super_admin: a tenant_admin of a tenant
	// the operator granted `allow_engine_ingest` may drive them too (ADR 0072 open question 11 —
	// internal/engineadmin/ingest_perm.go says why the axis stops here).
	mux.HandleFunc("POST /api/admin/engines/{key}/ingest", a.WithIngestAdmin(a.PostIngest))
	// And dismissing a job. The list itself is gone (ADR 0085 decision 6 — a job is its
	// destination object's progress in the ledger, not a second list), but a `failed` one is an
	// entry on that key with exactly one act, and this is it. Under the same authority as the
	// ledger rather than super_admin, because the rule is "your own jobs": a granted tenant_admin
	// may forget theirs, and DeleteIngest narrows by the same tenant the ledger does.
	mux.HandleFunc("DELETE /api/admin/engines/{key}/ingest/{id}", a.WithIngestAdmin(a.DeleteIngest))
	// Resolving a source WITHOUT starting anything: what the licence is, whether the repository
	// is gated, how big the file is. The panel calls it while somebody is typing, so that the
	// licence they are about to accept is on screen BEFORE the button that accepts it.
	mux.HandleFunc("POST /api/admin/engines/{key}/ingest/resolve", a.WithIngestAdmin(a.ResolveIngest))
	// And what the repository HAS, so the filename is picked rather than copied by hand across
	// two windows — the same read, filtered to the files this engine could actually load.
	mux.HandleFunc("POST /api/admin/engines/{key}/ingest/files", a.WithIngestAdmin(a.ListIngestFiles))
	// And WHICH repository, for somebody who does not already know the name (ADR 0072
	// decision 11). Reads only, filtered to what this engine could load.
	mux.HandleFunc("POST /api/admin/engines/{key}/ingest/search", a.WithIngestAdmin(a.SearchIngest))
	// A card identifies a repository/model; this read expands it into the versions that the
	// single-operation file picker can choose from.
	mux.HandleFunc("POST /api/admin/engines/{key}/ingest/versions", a.WithIngestAdmin(a.VersionsIngest))
	// The same read with no engine in the path: a deployment that has not adopted 60-engines
	// has an EMPTY panel, and "there is nothing here" is the worst answer to "what could I
	// run?". Browsing needs no engine because it needs no token, no bucket and no task.
	mux.HandleFunc("POST /api/admin/engines/search", a.WithIngestAdmin(a.BrowseSearch))
	// The operator's Hugging Face token (ADR 0072 decision 6 as revised, phase P5). Not under
	// {key}: one token serves every role, because one ingest task does. There is no GET that
	// returns it — only whether one is registered, by whom and when.
	mux.HandleFunc("GET /api/admin/engines/hf-token", auth.withSuperAdmin(a.GetHfToken))
	mux.HandleFunc("PUT /api/admin/engines/hf-token", auth.withSuperAdmin(a.PutHfToken))
	mux.HandleFunc("DELETE /api/admin/engines/hf-token", auth.withSuperAdmin(a.DeleteHfToken))
	// The operator's Civitai token (internal/enginetoken/civitai.go), the same shape and the same
	// reason: one account serves every role, because one ingest task does.
	mux.HandleFunc("GET /api/admin/engines/civitai-token", auth.withSuperAdmin(a.GetCivitaiToken))
	mux.HandleFunc("PUT /api/admin/engines/civitai-token", auth.withSuperAdmin(a.PutCivitaiToken))
	mux.HandleFunc("DELETE /api/admin/engines/civitai-token", auth.withSuperAdmin(a.DeleteCivitaiToken))
	// The LAN ComfyUI's URL and key (internal/engineadmin/comfy_panel.go, #957). Super_admin like the tokens:
	// it decides where every member's images are sent, and the key is a credential. Read through
	// GET /api/admin/engines' `comfy_lan`; there is no GET of its own.
	mux.HandleFunc("PUT /api/admin/engines/comfy-lan", auth.withSuperAdmin(a.PutComfyLan))
	mux.HandleFunc("DELETE /api/admin/engines/comfy-lan", auth.withSuperAdmin(a.DeleteComfyLan))
	// Whether the catalogue's search offers Civitai Red at all (internal/engineadmin/civitai_red.go). Under
	// engines rather than beside the egress mode because it is a property of this panel's own
	// search, and super_admin like every other deployment-wide write — a granted tenant_admin
	// reads the resulting list off GET /api/admin/engines below and moves nothing.
	mux.HandleFunc("GET /api/admin/engines/civitai-red", auth.withSuperAdmin(a.GetCivitaiRed))
	mux.HandleFunc("PUT /api/admin/engines/civitai-red", auth.withSuperAdmin(a.PutCivitaiRed))
	// The bucket read as the ledger, and the two acts that start from it (ADR 0085 decisions 2, 3
	// and 7). One line on purpose: the route table is what three lanes writing this ADR at once
	// would otherwise each append to.
	registerEngineObjectRoutes(mux, a)
	// Re-reading a model page for the name and the picture (ADR 0088), which is how a row taken
	// in before those columns existed gets them. One line for the same reason as the one above.
	registerEngineMetaRoutes(mux, a)
	// The credential another deployment borrows these engines with (ADR 0079 decision 3, P1).
	// Super_admin only and never GET — it opens every engine here, so a tenant-scoped role is
	// not in proportion, and a credential does not belong in a URL. engine_issue_token.go.
	mux.HandleFunc("POST /api/admin/engines/issue-token", auth.withSuperAdmin(lend.postIssueToken))
}

// registerEngineObjectRoutes is the ledger's four routes, together (ADR 0085 decisions 2, 3, 7).
//
// One function called from one line of registerEngineAdminRoutes on purpose: three lanes were
// writing this ADR's P1 at once, and a route table every one of them appends to is one merge
// conflict per lane.
func registerEngineObjectRoutes(mux *http.ServeMux, a engineadmin.Panel) {
	// The ledger itself. Under the ingest authority rather than super_admin: the scope is the
	// grant's, and a granted tenant that may take a model in has to be able to see what its own
	// downloads left in the bucket.
	mux.HandleFunc("GET /api/admin/engines/{key}/objects", a.WithIngestAdmin(a.GetObjects))
	// Registering a checkpoint that is already in the bucket — the road back for a deployment
	// that finds itself where af-sandbox was on 2026-09-15: bytes present, rows gone.
	mux.HandleFunc("POST /api/admin/engines/{key}/objects/register", a.WithIngestAdmin(a.PostObjectRegister))
	// And forgetting the bytes. The CP has no s3:DeleteObject (ADR 0072 decision 7), so this is
	// MODE=delete on the ingest task, refused while any row declares the key.
	mux.HandleFunc("DELETE /api/admin/engines/{key}/objects", a.WithIngestAdmin(a.DeleteObject))
	// The row as the subject: what the family reads, what the row has, what the bucket holds.
	mux.HandleFunc("POST /api/admin/engines/{key}/models/{id}/complete", a.WithIngestAdmin(a.CompleteModel))
}

// registerEngineMetaRoutes is called from one line of registerEngineAdminRoutes, for the reason
// registerEngineObjectRoutes is: a route table every lane appends to is one merge conflict per
// lane.
func registerEngineMetaRoutes(mux *http.ServeMux, a engineadmin.Panel) {
	// Under the ingest authority rather than super_admin, like 揃える next door: it reads the same
	// upstream the ingest reads and writes nothing a member can see.
	mux.HandleFunc("POST /api/admin/engines/{key}/models/{id}/meta", a.WithIngestAdmin(a.RefreshModelMeta))
}
