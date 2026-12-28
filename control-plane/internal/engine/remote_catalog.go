package engine

// remote_catalog.go — the far deployment's catalogue, read and mirrored (ADR 0079
// decision 7).
//
// The far side publishes /internal/engine/catalog for the AGENT to read, so the shape here is the
// Agent's shape and not this deployment's own store rows. Two consequences, and both are traps the
// ADR's review wrote down:
//
//   - ⚠️ `kind` IS NOT ON THE WIRE. LoRAs ride a separate `loras` array beside `model_rows`, so
//     which array a row arrived in is the only thing that says it is one. Get it wrong and every
//     borrowed LoRA becomes a model: it enters the launch menu, and a LoRA-only catalogue makes
//     HasModels answer true, which is a GPU started to run nothing.
//   - ⚠️ `enabled` is not on the wire either, because only enabled rows are published. Every
//     mirrored row is enabled by construction.
//
// 🔴 And the file key is `s3_key` here while store.EngineModelFile tags it `s3Key`. The two are
// different spellings of the same fact and the struct tag cannot be relied on, which is why the
// wire has its own type below. Only the BASENAME of that key is ever used — the Agent takes the
// last path segment as the file name to put in a loader node, because the box mirrors bucket keys
// onto disk verbatim — so mirroring the far key is correct rather than a leak of somebody else's
// bucket layout.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// remoteHTTPTimeout bounds one catalogue or token call. Both are ordinary JSON round trips to
// another deployment's Control Plane — never to an engine — so there is no cold start to wait out
// here and a slow answer is a failure rather than something to hold a request for.
const remoteHTTPTimeout = 20 * time.Second

// remoteMaxBody bounds what is read from the far side. A catalogue is a list of model rows;
// anything of this size is a wrong URL answering, not a catalogue.
const remoteMaxBody = 4 << 20

// remoteCatalog is the far side's /internal/engine/catalog answer.
type remoteCatalog struct {
	Engines []remoteCatalogRow `json:"engines"`
}

// remoteCatalogRow is one borrowed engine as the far deployment declares it. `api` and
// `provider` are the fields that must never be guessed (decision 2): the Workspace composes a
// completely different request for a comfy role than for an sdcpp one.
type remoteCatalogRow struct {
	Key      string               `json:"key"`
	API      string               `json:"api"`
	Provider string               `json:"provider"`
	BaseURL  string               `json:"base_url"`
	Models   []remoteCatalogModel `json:"model_rows"`
	Loras    []remoteCatalogModel `json:"loras"`
	// NegativeAlways is what the far ADMINISTRATOR excludes from every image on that engine. It is
	// a deployment-wide setting there, so it is not a model row and does not go in the mirror; it
	// travels to the Workspace through this deployment's own catalogue answer instead.
	NegativeAlways string `json:"negative_always"`
}

// remoteCatalogModel is one model row on the wire. Deliberately not store.EngineModel: see
// the file header for the three fields where the two shapes disagree.
type remoteCatalogModel struct {
	ID              string              `json:"id"`
	ContextTokens   int                 `json:"context_tokens"`
	MaxOutputTokens int                 `json:"max_output_tokens"`
	Description     string              `json:"description"`
	Sizes           []string            `json:"sizes"`
	BaseModel       string              `json:"base_model"`
	Negative        string              `json:"negative"`
	Params          *store.EngineParams `json:"params"`
	Selected        bool                `json:"selected"`
	Default         bool                `json:"default"`
	Warm            bool                `json:"warm"`
	Files           []remoteCatalogFile `json:"files"`
	// What ADR 0081 decision 5 added to enginecatalog.AgentRow. Read here as well because this
	// wire is the SAME answer one deployment further out: a borrowed adapter whose trigger words
	// stop at this struct loads and changes nothing visible, and the licence of a borrowed model
	// is the one thing a member has no other way to look up.
	TrainedWords []string `json:"trained_words"`
	LicenseName  string   `json:"license_name"`
	LicenseURL   string   `json:"license_url"`
}

// remoteCatalogFile is one file of a model row, in the wire's own spelling.
type remoteCatalogFile struct {
	Flag  string `json:"flag"`
	S3Key string `json:"s3_key"`
}

// fetchCatalog asks the far deployment which engines it offers. The issuing token is the only
// credential it needs, and this call reaches no engine at all — the whole point of the far side's
// catalogue route is that the launch menu can be drawn while every engine is asleep.
//
// What comes back is the far side's answer plus one empty row per role that has GONE from it —
// see withVanishedRoles, without which a role the far administrator switches off keeps serving
// its last mirror here for as long as this process runs.
func (r *Remotes) fetchCatalog(ctx context.Context) ([]remoteCatalogRow, error) {
	var out remoteCatalog
	if err := r.call(ctx, http.MethodGet, "/internal/engine/catalog", nil, &out); err != nil {
		return nil, err
	}
	return r.withVanishedRoles(out.Engines), nil
}

// withVanishedRoles appends an empty row for every role already borrowed that this answer does
// not mention.
//
// 🔴 Absence is the far side's way of saying "off". A role its administrator switches off, or
// whose last enabled model it removes, is skipped by the far catalogue handler rather than
// reported empty (internal/enginegw/gateway.go, and enginegw.CatalogRowFor answers nil for a role with no
// models). A mirror refreshed only from the rows that ARE present would therefore keep offering
// the models of a role that stopped being offered — and every request to them would be relayed
// to a far gateway that now refuses.
//
// The row itself stays in the registry. ADR 0079 decision 7: rows are added but never removed
// while the process runs, so what an absent role collapses to is an EMPTY catalogue, which
// serve already refuses with `engine_unavailable` and a sentence saying the engine has no
// enabled model. The empty row carries no `api`, which is what applyCatalogRow refuses to adopt
// a row on: an absent role is never evidence that a role exists.
func (r *Remotes) withVanishedRoles(rows []remoteCatalogRow) []remoteCatalogRow {
	if r == nil {
		return rows
	}
	offered := make(map[string]bool, len(rows))
	for _, row := range rows {
		offered[row.Key] = true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.byKey {
		if !offered[key] {
			rows = append(rows, remoteCatalogRow{Key: key})
		}
	}
	return rows
}

// call is the one HTTP shape both far-side calls share: the issuing token in, JSON out.
func (r *Remotes) call(ctx context.Context, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, remoteHTTPTimeout)
	defer cancel()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, r.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, remoteMaxBody))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		// The status, not the body: a 401 here means the borrowing membership is gone or the token
		// is wrong, and that is the sentence an operator needs. A far deployment's error body may
		// carry its own detail, so the first line of it rides along.
		return fmt.Errorf("%s %s answered %s: %s", method, path, resp.Status,
			strings.TrimSpace(tailLine(string(raw))))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// tailLine is the first line of a far error body, bounded. An error message is for a log line, and
// a whole HTML page in one is what makes logs unreadable.
func tailLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// applyCatalogRow brings one borrowed role up to date: the mirror is replaced, and the row is
// adopted if this process does not serve it yet.
//
// The row it adopts is built from the far declaration and nothing else — `api` and `provider` are
// the far administrator's to state, `url` is the far fleet's base, and `lifecycle` is what makes
// every other branch in the process treat it as somebody else's (decision 1).
func (r *Remotes) applyCatalogRow(ctx context.Context, host RemoteHost, row remoteCatalogRow) {
	if r == nil || host == nil || row.Key == "" {
		return
	}
	def, invalidate, served := host.Served(row.Key)
	if served && !def.Remote() {
		// 🔴 A key a LOCAL row already holds is not borrowed, and the far declaration is not even
		// mirrored: the registry is one map keyed by role, and quietly replacing a managed row
		// would leave its ECS service with nobody to stop it at $1.26/hour — the same reasoning
		// engineTableWithEnvRow already applies to AF_COMFY_URL. The line repeats once per poll on
		// purpose: the local table and the far catalogue go on disagreeing until an operator
		// changes one of them.
		log.Printf("engines: %s is already served by a %s row, so it is not borrowed from %s",
			row.Key, lifecycleLabel(def), r.base)
		return
	}
	// The mirror is replaced before the row is adopted, so that the row build's own log line —
	// and the first request to reach it — see the models rather than an empty catalogue.
	changed := r.ForKey(row.Key).setMirror(row)
	if served {
		// Already borrowed. The mirror above is the whole update — engineCatalog reads through
		// it — and dropping the row's ten-second cache is what stops a role the far side has just
		// switched off from being offered for ten seconds more. The re-read costs a mutex and a
		// slice, not a database round trip, because the source is the mirror in memory.
		if invalidate != nil {
			invalidate()
		}
		if changed {
			// 🔥 A borrowed catalogue used to move in silence. Decision 7's push is wired to this
			// deployment's own admin routes, so every workspace learned about a far checkpoint on
			// its own ten-minute TTL and not before — which is the difference between "a model
			// somebody enabled" and "a model nobody can find". Telling them here costs one POST
			// per running workspace, and only when the mirror really moved.
			host.NotifyCatalogChanged(context.WithoutCancel(ctx), row.Key)
		}
		return
	}
	if row.API == "" {
		// Decision 2: `api` and `provider` are the far administrator's to state and must never be
		// guessed here, because the Workspace composes a completely different request for an
		// images role than for a chat one. A row without one is a vanished role (withVanishedRoles)
		// or a wrong URL answering — neither is an engine to take on.
		return
	}
	adopted := Def{
		Key:       row.Key,
		API:       row.API,
		Provider:  row.Provider,
		URL:       r.base,
		Lifecycle: LifecycleRemote,
	}
	if host.Adopt(adopted) {
		log.Printf("engines: %s (%s/%s) is borrowed from %s (%d model(s))",
			row.Key, adopted.APIFamily(), adopted.Provider, r.base, len(row.Models))
		// A role that did not exist a moment ago is the largest change a workspace can be told
		// about: with no row, generate_image was not advertised at all.
		host.NotifyCatalogChanged(context.WithoutCancel(ctx), row.Key)
		return
	}
	log.Printf("engines: %s is offered by %s but this process cannot take it on", row.Key, r.base)
}

// lifecycleLabel names a row's lifecycle for a log line, including the unnamed one.
func lifecycleLabel(d Def) string {
	if l := d.LifecycleKind(); l != "" {
		return l
	}
	return "managed"
}

// setMirror replaces this role's mirrored catalogue with what the far side just declared.
//
// 🔴 Always a list, never nil: enginecatalog.Catalog.HasModels answers TRUE for a catalogue it cannot read
// at all, so an absent mirror would pass serve's no-models gate and then 404 every named model.
// An empty list is the honest "this role has nothing enabled", which serve already refuses with
// `engine_unavailable` and a sentence saying so.
// It reports whether the mirror it just wrote differs from the one it replaced, which is what
// decides whether every running workspace is told (applyCatalogRow). false on the FIRST mirror:
// there is nothing to have changed from, and the adoption that follows it does the telling.
func (e *Remote) setMirror(row remoteCatalogRow) (changed bool) {
	if e == nil {
		return false
	}
	rows := make([]store.EngineModel, 0, len(row.Models)+len(row.Loras))
	// Warmth is read off the model the far side says its engine last answered with, and only off
	// a MODEL: the far catalogue stamps `warm` on whichever row carries that id, and a LoRA that
	// happened to share it would make this deployment call a sleeping engine warm.
	warm := ""
	for _, m := range row.Models {
		rows = append(rows, e.mirrorRow(m, ""))
		if m.Warm {
			warm = m.ID
		}
	}
	// The kind comes from WHICH ARRAY this arrived in and nowhere else — see the file header.
	for _, m := range row.Loras {
		rows = append(rows, e.mirrorRow(m, ModelKindLora))
	}
	sig := mirrorSignature(rows)
	e.mu.Lock()
	changed = e.loaded && sig != e.sig
	e.rows, e.warmModel, e.loaded, e.sig = rows, warm, true, sig
	e.mu.Unlock()
	return changed
}

// mirrorSignature is what "the far catalogue moved" means, and it deliberately does not
// mean "the answer differed".
//
// 🔴 Sorted, because a far side that listed the same rows in another order would otherwise be a
// change on every tick — and a change on every tick is a fan-out to every running workspace every
// two minutes, forever. Order carries nothing here that the rows do not: which checkpoint is the
// default is the `Selected`/`Default` flag, and that IS part of the signature.
//
// 🔴 The warm model is deliberately absent. It moves whenever anyone over there generates with a
// different checkpoint — several times an hour on a busy engine — and all it changes on this side
// is a hint in a tool description. Waking every workspace for it would spend the push on the one
// fact that does not need it.
func mirrorSignature(rows []store.EngineModel) string {
	parts := make([]string, 0, len(rows))
	for _, r := range rows {
		// 🔴 Params is a pointer, and %+v prints a pointer as an address: every fetch allocates a
		// new one, so a row with a recipe would fingerprint differently on every tick. The
		// pointee is printed by value instead.
		var params string
		if r.Params != nil {
			params = fmt.Sprintf("%+v", *r.Params)
			r.Params = nil
		}
		parts = append(parts, fmt.Sprintf("%+v params=%s", r, params))
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

// mirrorRow turns one wire row into a catalogue row of this deployment's own shape.
//
// Enabled is true by construction: the far side publishes only what its administrator switched on,
// so a row being here IS the enablement. `bytes` is absent on the wire, which leaves the panel's
// "+N s on the next cold start" at zero for a borrowed row — harmless, since that estimate is
// about a box this deployment does not pay for.
func (e *Remote) mirrorRow(m remoteCatalogModel, kind string) store.EngineModel {
	files := make([]store.EngineModelFile, 0, len(m.Files))
	for _, f := range m.Files {
		files = append(files, store.EngineModelFile{Flag: f.Flag, S3Key: f.S3Key})
	}
	return store.EngineModel{
		Role:            e.key,
		ID:              m.ID,
		Kind:            kind,
		Files:           files,
		Enabled:         true,
		Selected:        m.Selected,
		Default:         m.Default,
		ContextTokens:   m.ContextTokens,
		MaxOutputTokens: m.MaxOutputTokens,
		Sizes:           m.Sizes,
		Params:          m.Params,
		Description:     m.Description,
		BaseModel:       m.BaseModel,
		NegativePrompt:  m.Negative,
		TrainedWords:    m.TrainedWords,
		LicenseName:     m.LicenseName,
		LicenseURL:      m.LicenseURL,
		// 🔴 `source_url` is the one of ADR 0081's four fields that stops here. Source holds the
		// token the URL is composed FROM (`civitai:<version>`), a borrowed row has none, and a
		// composed URL put in Source would be re-composed to nothing on the way out —
		// modelsource.SourceURL refuses to link a bare URL on purpose. A borrowed model therefore
		// names its licence but not the page it came from, which is the honest state: the far
		// deployment holds that row, not this one.
	}
}

// ModelKindLora is the one catalogue kind that is an accessory rather than a model.
const ModelKindLora = "lora"
