package main

// engine_wiring.go — aliases and forwarders for the engine packages: internal/engine (#3810),
// internal/enginecatalog,
// internal/enginectl, internal/enginefleet, internal/engineingest, internal/enginetable,
// internal/enginetoken and internal/modelsource. They carry exported names; main keeps its
// historical unexported ones so the engine call sites and tests do not change.

import (
	"context"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginedial"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginefleet"
	"github.com/k-k1/agent-fleet/control-plane/internal/engineingest"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginemode"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetable"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

type (
	engineDef           = engine.Def
	engineTable         = engine.Table
	engineIngestDef     = engine.IngestDef
	engineClass         = engine.Class
	engineOfferRun      = engine.OfferRun
	engineSessionClaims = engine.SessionClaims
	engineRemotes       = engine.Remotes
	engineRemote        = engine.Remote
)

// The on-demand controller (internal/enginectl), under the names main has for it.
type (
	engineAuditor     = enginectl.Auditor
	engineControlCfg  = enginectl.Config
	engineController  = enginectl.Controller
	engineDemand      = enginectl.Demand
	engineECS         = enginectl.ECS
	engineECSAPI      = enginectl.ECSAPI
	engineServiceView = enginectl.ServiceView
	engineSettings    = enginectl.Settings
)

// The box purchase (internal/enginefleet) and the engine table (internal/enginetable).
type (
	engineFleet    = enginefleet.Fleet
	engineFleetAPI = enginefleet.API
	engineSSMAPI   = enginetable.SSMAPI
)

func newEngineFleet(api engineFleetAPI, key, pool, template string, subnets []string) *engineFleet {
	return enginefleet.New(api, key, pool, template, subnets)
}

func engineBoxRole(d engineDef) string { return enginefleet.BoxRole(d) }

func loadEngineTable(ctx context.Context, api engineSSMAPI) (engineTable, error) {
	return enginetable.Load(ctx, api)
}

func parseEngineTable(raw string) (engineTable, error) { return enginetable.Parse(raw) }

func engineSubnets() []string { return enginetable.Subnets() }

func engineComfyEnvRow() (engineDef, string, bool) { return enginetable.ComfyEnvRow() }

func engineComfyRow(url, origin string) engineDef { return enginetable.ComfyRow(url, origin) }

func engineLlmEnvRow() (engineDef, bool) { return enginetable.LlmEnvRow() }

func engineTableWithEnvRow(rows []engineDef, env engineDef, envVar string) []engineDef {
	return enginetable.WithEnvRow(rows, env, envVar)
}

func engineTableNeedsAWS(t engineTable) bool { return enginetable.NeedsAWS(t) }

func engineEnvAPIKey(d engineDef) string { return enginetable.EnvAPIKey(d) }

func engineAPIKeyEnvName(key string) string { return enginetable.APIKeyEnvName(key) }

func readEngineAPIKey(ctx context.Context, api engineSSMAPI, d engineDef) string {
	return enginetable.ReadAPIKey(ctx, api, d)
}

// The three values an engine's mode setting takes (ADR 0070 decision 7). The desired count
// is no longer the admin's intent — under on-demand it moves by itself — so the intent
// lives here and only here.
const (
	engineModeOff      = enginemode.Off      // routing stops; the engine is stopped and stays stopped
	engineModeOn       = enginemode.On       // keep the engine running whatever the demand
	engineModeOnDemand = enginemode.OnDemand // start on demand, stop after the idle window
)

const (
	engineSessionTokenTTL = engine.SessionTokenTTL

	engineOriginEnv   = engine.OriginEnv
	engineOriginPanel = engine.OriginPanel

	engineLifecycleExternal = engine.LifecycleExternal
	engineLifecycleRemote   = engine.LifecycleRemote

	engineAPIChat   = engine.APIChat
	engineAPIImages = engine.APIImages

	engineOfferBudgetDefault = engine.OfferBudgetDefault

	engineOfferActive = engine.OfferActive

	engineModelKindLora = engine.ModelKindLora

	engineBuyOnDemand = engine.BuyOnDemand
	engineBuySpot     = engine.BuySpot

	engineVramDeclared  = engine.VramDeclared
	engineVramFloor     = engine.VramFloor
	engineVramWeightsKV = engine.VramWeightsKV
	engineVramUnknown   = engine.VramUnknown
)

func newEngineOfferRun(budget time.Duration) *engineOfferRun { return engine.NewOfferRun(budget) }

func imageProviderServable(d engineDef) bool { return engine.ImageProviderServable(d) }

func parseEngineClasses(spec string) []engineClass { return engine.ParseClasses(spec) }

func engineClassSettingKey(key string) string { return engine.ClassSettingKey(key) }

func engineSpotSettingKey(key string) string { return engine.SpotSettingKey(key) }

func engineSignKey(master32 []byte) []byte { return engine.SignKey(master32) }

func mintEngineIssueToken(signKey []byte, membershipID string) string {
	return engine.MintIssueToken(signKey, membershipID)
}

func verifyEngineIssueToken(signKey []byte, token string) (string, bool) {
	return engine.VerifyIssueToken(signKey, token)
}

func mintEngineSessionToken(signKey []byte, membershipID, session, key string, exp time.Time) string {
	return engine.MintSessionToken(signKey, membershipID, session, key, exp)
}

func verifyEngineSessionToken(signKey []byte, token string, now time.Time) (engineSessionClaims, bool) {
	return engine.VerifySessionToken(signKey, token, now)
}

func engineSessionMembership(token string) (string, bool) { return engine.SessionMembership(token) }

// newEngineRemotes reads the operator's borrowing declaration; nil when nothing is borrowed.
func newEngineRemotes() *engineRemotes { return engine.NewRemotes(enginedial.Client) }

// engineRemoteHost is the registry side of borrowing (engine.RemoteHost): the four things the
// remote cluster does to main's engineRegistry and to the workspaces.
type engineRemoteHost struct {
	reg *engineRegistry
	mgr *manager
}

// newEngineRemoteHost is nil for a nil registry, as an interface: the cluster treats "no
// registry" as a no-op, and a typed nil inside a non-nil interface would defeat that check.
func newEngineRemoteHost(reg *engineRegistry, mgr *manager) engine.RemoteHost {
	if reg == nil {
		return nil
	}
	return engineRemoteHost{reg: reg, mgr: mgr}
}

func (h engineRemoteHost) Served(key string) (engine.Def, func(), bool) {
	e := h.reg.Get(key)
	if e == nil {
		return engine.Def{}, nil, false
	}
	return e.Def, e.Catalog.Invalidate, true
}

func (h engineRemoteHost) Adopt(d engine.Def) bool { return h.reg.Adopt(d) }

func (h engineRemoteHost) NotifyCatalogChanged(ctx context.Context, key string) {
	// The function variable is read here, before the goroutine starts, as `go notify(...)` did at
	// the old call site: a test that swaps the stub afterwards must not race a late read.
	go notifyEngineCatalogChanged(ctx, h.mgr, key)
}

// The engines as this process runs them (internal/enginerun).
type (
	engineRuntimeState = enginerun.State
	engineRegistry     = enginerun.Registry
)

func engineSettingsFor(key string) engineSettings { return enginerun.SettingsFor(key) }

func engineControlCfgFor(d engineDef) engineControlCfg { return enginerun.ControlCfgFor(d) }

// Which checkpoint families a provider dispatches on.
var engineComfyFamilies = engine.ComfyFamilies

// The two places a model is taken in from (internal/modelsource).
type (
	engineIngestSource  = modelsource.Source
	engineIngestHF      = modelsource.HF
	engineIngestCivitai = modelsource.Civitai
	engineResolved      = modelsource.Resolved
)

func engineSourceURL(source string) string { return modelsource.SourceURL(source) }

func engineBaseName(file string) string { return modelsource.BaseName(file) }

// The accounts models are fetched with (internal/enginetoken).
type (
	engineHfTokens      = enginetoken.HF
	engineCivitaiTokens = enginetoken.Civitai
)

const (
	engineHfTokenSetting         = enginetoken.HFSetting
	engineHfTokenRefSetting      = enginetoken.HFRefSetting
	engineHfTokenKeyRef          = enginetoken.HFKeyRef
	engineCivitaiTokenSetting    = enginetoken.CivitaiSetting
	engineCivitaiTokenRefSetting = enginetoken.CivitaiRefSetting
	engineCivitaiTokenKeyRef     = enginetoken.CivitaiKeyRef
)

// engineTokenSealer is the manager's envelope, as the engine settings use it.
type engineTokenSealer interface {
	sealTenantSecret(ctx context.Context, keyRef, secret string) (enc, ref string, err error)
	openTenantSecret(ctx context.Context, enc, keyRef string) (string, error)
}

// engineTokenSeal gives internal/enginetoken the manager's envelope, whose methods are private
// to package main.
type engineTokenSeal struct{ s engineTokenSealer }

func (e engineTokenSeal) SealTenantSecret(ctx context.Context, keyRef, secret string) (enc, ref string, err error) {
	return e.s.sealTenantSecret(ctx, keyRef, secret)
}

func (e engineTokenSeal) OpenTenantSecret(ctx context.Context, enc, keyRef string) (string, error) {
	return e.s.openTenantSecret(ctx, enc, keyRef)
}

// engineTokenSealOf keeps an absent sealer absent: internal/enginetoken asks for nil, and a
// wrapped nil would pass that check and panic at the first registration.
func engineTokenSealOf(s engineTokenSealer) enginetoken.Sealer {
	if s == nil {
		return nil
	}
	return engineTokenSeal{s}
}

func newEngineHfTokens(def engineIngestDef, settings store.SettingsStore,
	sealer engineTokenSealer, sm enginetoken.SecretWriter) *engineHfTokens {
	return enginetoken.NewHF(def, settings, engineTokenSealOf(sealer), sm)
}

func newEngineCivitaiTokens(def engineIngestDef, settings store.SettingsStore,
	sealer engineTokenSealer, sm enginetoken.SecretWriter) *engineCivitaiTokens {
	return enginetoken.NewCivitai(def, settings, engineTokenSealOf(sealer), sm)
}

// The job that takes a model in (internal/engineingest).
type (
	engineIngester       = engineingest.Ingester
	engineIngesterConfig = engineingest.Config
	engineIngestRequest  = engineingest.Request
	engineVaeFollowUp    = engineingest.FollowUp
)

// newEngineIngester makes an ingester that asks package main whether a destination key is free.
// It replaces any check in c: a test that needs its own calls engineingest.New.
func newEngineIngester(c engineIngesterConfig) *engineIngester {
	c.DestinationUnused = func(ctx context.Context, storage *modelstore.Bucket, role, s3key string) *engineingest.APIError {
		// The holder and the next act are dropped here and only here: the ingester answers a bare
		// refusal, and the routes that can draw a button (PostIngest) ask the same question
		// themselves before calling it.
		aerr := engineadmin.IngestDestinationUnused(ctx, c.Models, c.Store, storage, role, s3key).Plain()
		if aerr == nil {
			return nil
		}
		return &engineingest.APIError{Status: aerr.Status, Code: aerr.Code, Message: aerr.Message}
	}
	return engineingest.New(c)
}

func engineIngestFailureCode(source, msg string) string { return engineingest.FailureCode(source, msg) }

func engineIngestGeometry(ctx context.Context, kind string, res engineResolved, tokens *engineHfTokens) modelfile.Geometry {
	return engineingest.Geometry(ctx, kind, res, tokens)
}

// The model catalogue (internal/enginecatalog).
type (
	engineCatalog = enginecatalog.Catalog
	enginePending = enginecatalog.Pending
)

const (
	engineNegativeMaxRunes = enginecatalog.NegativeMaxRunes
)

var engineComfyRequiredFlags = enginecatalog.ComfyRequiredFlags

func newEngineCatalog(st store.EngineModelStore, role string) *engineCatalog {
	return enginecatalog.New(st, role)
}

func engineModelIsLora(m store.EngineModel) bool { return enginecatalog.IsLora(m) }

func engineMissingFileFlags(provider string, m store.EngineModel) []string {
	return enginecatalog.MissingFileFlags(provider, m)
}

func engineComfyRoleDir(flag string, lora bool) string { return enginecatalog.ComfyRoleDir(flag, lora) }

func engineComfyKeyFor(role, flag, file string, lora bool) string {
	return enginecatalog.ComfyKeyFor(role, flag, file, lora)
}

func engineActiveParamName(base, key string) string { return enginecatalog.ActiveParamName(base, key) }

func engineCatalogModelRow(m store.EngineModel, warm string) map[string]any {
	return enginecatalog.AgentRow(m, warm)
}

func engineAdminModelRow(m store.EngineModel) map[string]any { return enginecatalog.AdminRow(m) }

func engineModelFileRows(m store.EngineModel) []map[string]any { return enginecatalog.FileRows(m) }

func engineModelVramNeed(m store.EngineModel) (int, string) { return enginecatalog.VramNeed(m) }

func newEnginePending(api engineSSMAPI, base, key string) *enginePending {
	return enginecatalog.NewPending(api, base, key)
}

func engineHealthy(ctx context.Context, eng *engineRuntimeState) bool {
	return enginedial.Healthy(ctx, eng.Dial())
}

func engineLoadedModels(ctx context.Context, eng *engineRuntimeState) []string {
	return enginedial.LoadedModels(ctx, eng.Dial())
}

// engineAdminCP is the Control Plane as the admin panel sees it.
type engineAdminCP struct {
	enginetoken.Sealer
	m *manager
}

func engineAdminCPOf(mgr *manager) engineAdminCP {
	return engineAdminCP{engineTokenSealOf(mgr), mgr}
}

// engineAdminErr turns main's refusal into the panel's. Nil stays nil: every caller asks
// `aerr != nil` first.
func engineAdminErr(e *apiError) *engineadmin.APIError {
	if e == nil {
		return nil
	}
	return &engineadmin.APIError{Status: e.status, Code: e.code, Message: e.message}
}

func (c engineAdminCP) IdentityFor(ctx context.Context, r *http.Request) (store.Identity, *engineadmin.APIError) {
	ident, aerr := c.m.identityFor(ctx, r)
	return ident, engineAdminErr(aerr)
}

func (c engineAdminCP) SelectMembership(ms []store.MembershipView, tenantSel string) (store.MembershipView, *engineadmin.APIError) {
	mv, aerr := selectMembership(ms, tenantSel)
	return mv, engineAdminErr(aerr)
}

func (c engineAdminCP) CheckTenantAdminAccess(ctx context.Context, ident store.Identity, tenantID, slug string) *engineadmin.APIError {
	return engineAdminErr(c.m.checkTenantAdminAccess(ctx, ident, tenantID, slug))
}

func (c engineAdminCP) AllowsEngineIngest(limits string) bool {
	return parseLimits(limits).AllowEngineIngest
}

func (c engineAdminCP) CatalogChanged(ctx context.Context, role string) {
	notifyEngineCatalogChanged(ctx, c.m, role)
}

func (c engineAdminCP) UsageHourWindow(r *http.Request, now time.Time) (string, string, string, string, *engineadmin.APIError) {
	fromDay, toDay, fromHour, toHour, aerr := usageHourWindow(r, now)
	return fromDay, toDay, fromHour, toHour, engineAdminErr(aerr)
}

// engineComfyPanelOf is nil on a CP with no store.
func engineComfyPanelOf(mgr *manager) *engineadmin.ComfyPanel {
	if mgr == nil || mgr.store == nil {
		return nil
	}
	return engineadmin.NewComfyPanel(mgr.store, engineTokenSealOf(mgr))
}

func newEngineAdminAPI(mgr *manager, reg *engineRegistry, settings store.SettingsStore) engineadmin.Panel {
	a := engineadmin.Panel{Host: engineAdminCPOf(mgr), Reg: reg, Settings: settings}
	if mgr != nil {
		a.Store = mgr.store
	}
	return a
}

// engineGatewayCP is the Control Plane as the gateway sees it. GateFor is in engine_access.go.
type engineGatewayCP struct{ m *manager }

func newEngineGateway(mgr *manager, reg *engineRegistry) engineGateway {
	g := engineGateway{Host: engineGatewayCP{mgr}, Reg: reg}
	if mgr != nil {
		g.Store = mgr.store
	}
	return g
}

func (c engineGatewayCP) IssuerOf(ctx context.Context, signKey []byte, tok string) (string, []byte, bool) {
	mid, epoch, ok := c.m.verifyBridgeAt(ctx, signKey, tok, verifyEngineIssueToken)
	if !ok {
		return "", nil, false
	}
	return mid, bridgeKeyAt(signKey, epoch), true
}

func (c engineGatewayCP) SessionKey(ctx context.Context, signKey []byte, membershipID string) ([]byte, bool) {
	epoch, ok := c.m.bridgeEpoch(ctx, membershipID)
	if !ok {
		return nil, false
	}
	return bridgeKeyAt(signKey, epoch), true
}

func (c engineGatewayCP) TrackMember(ctx context.Context, membershipID string) (context.Context, func()) {
	return c.m.memberConns.track(ctx, membershipID)
}

func (c engineGatewayCP) AgentOf(ctx context.Context, identityID, membershipID string) (string, string, bool) {
	res, aerr := c.m.resolveByMembership(ctx, identityID, membershipID)
	if aerr != nil || res == nil || res.rt == nil || res.rt.Endpoint() == "" {
		return "", "", false
	}
	return res.rt.Endpoint(), res.rt.Token(), true
}
