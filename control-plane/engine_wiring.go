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
	engineBox         = enginectl.Box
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

var (
	errEngineBoxRegistering = engine.ErrBoxRegistering
)

func newEngineOfferRun(budget time.Duration) *engineOfferRun { return engine.NewOfferRun(budget) }

func imageProviderServable(d engineDef) bool { return engine.ImageProviderServable(d) }

func parseEngineClasses(spec string) []engineClass { return engine.ParseClasses(spec) }

func engineClassByID(list []engineClass, id string) (engineClass, bool) {
	return engine.ClassByID(list, id)
}

func engineClassFits(c engineClass, needMiB int) bool { return engine.ClassFits(c, needMiB) }

func engineClassSettingKey(key string) string { return engine.ClassSettingKey(key) }

func engineSpotSettingKey(key string) string { return engine.SpotSettingKey(key) }

func engineClassesHaveSpot(list []engineClass) bool { return engine.ClassesHaveSpot(list) }

func engineClassHasType(c engineClass, instanceType string) bool {
	return engine.ClassHasType(c, instanceType)
}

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

func engineBaseModelsFor(provider string) []string { return engine.BaseModelsFor(provider) }

// The two places a model is taken in from (internal/modelsource).
type (
	engineIngestSource  = modelsource.Source
	engineIngestHF      = modelsource.HF
	engineIngestCivitai = modelsource.Civitai
	engineResolved      = modelsource.Resolved
)

// engineSourceErr turns a refusal of internal/modelsource into main's. Nil stays nil: every
// caller asks `aerr != nil` first.
func engineSourceErr(e *modelsource.APIError) *apiError {
	if e == nil {
		return nil
	}
	return &apiError{status: e.Status, code: e.Code, message: e.Message}
}

func engineIngestResolve(ctx context.Context, src engineIngestSource) (engineResolved, *apiError) {
	res, err := modelsource.Resolve(ctx, src)
	return res, engineSourceErr(err)
}

func engineIngestList(ctx context.Context, src engineIngestSource, kind string) ([]modelsource.Candidate, *apiError) {
	files, err := modelsource.List(ctx, src, kind)
	return files, engineSourceErr(err)
}

func engineSearchHFPage(ctx context.Context, req modelsource.SearchReq) ([]modelsource.SearchHit, string, *apiError) {
	hits, next, err := modelsource.SearchHFPage(ctx, req)
	return hits, next, engineSourceErr(err)
}

func engineSearchCivitaiPage(ctx context.Context, req modelsource.SearchReq, nsfw bool) ([]modelsource.SearchHit, string, *apiError) {
	hits, next, err := modelsource.SearchCivitaiPage(ctx, req, nsfw)
	return hits, next, engineSourceErr(err)
}

func engineIngestVersions(ctx context.Context, req modelsource.VersionsReq, kind string) (modelsource.VersionsAnswer, *apiError) {
	answer, err := modelsource.Versions(ctx, req, kind)
	return answer, engineSourceErr(err)
}

func engineSourceAllowedForKind(kind string, src engineIngestSource) *apiError {
	return engineSourceErr(modelsource.SourceAllowedForKind(kind, src))
}

func engineFamilyGuess(provider, upstream string) string {
	return modelsource.FamilyGuess(provider, upstream)
}

func engineCommercialUse(r engineResolved) string { return modelsource.CommercialUse(r) }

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

// engineTokenErr turns a refusal of internal/enginetoken into main's. Nil stays nil: every
// caller asks `aerr != nil` first.
func engineTokenErr(e *enginetoken.APIError) *apiError {
	if e == nil {
		return nil
	}
	return &apiError{status: e.Status, code: e.Code, message: e.Message}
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
		aerr := engineIngestDestinationUnused(ctx, c.Models, c.Store, storage, role, s3key).Plain()
		if aerr == nil {
			return nil
		}
		return &engineingest.APIError{Status: aerr.status, Code: aerr.code, Message: aerr.message}
	}
	return engineingest.New(c)
}

// engineIngestErr turns a refusal of internal/engineingest into main's. Nil stays nil: every
// caller asks `aerr != nil` first.
func engineIngestErr(e *engineingest.APIError) *apiError {
	if e == nil {
		return nil
	}
	return &apiError{status: e.Status, code: e.Code, message: e.Message}
}

// engineIngestStarted is engineIngestErr for the calls that answer a job beside the refusal.
func engineIngestStarted(j store.EngineIngestJob, e *engineingest.APIError) (store.EngineIngestJob, *apiError) {
	return j, engineIngestErr(e)
}

func engineIngestFailureCode(source, msg string) string { return engineingest.FailureCode(source, msg) }

func engineFlagLabel(flag string) string { return engineingest.FlagLabel(flag) }

func engineLicenceLabel(res engineResolved) string { return modelsource.LicenceLabel(res) }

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

func engineFamilyMainFlag(family string) string { return enginecatalog.FamilyMainFlag(family) }

func engineComfyRoleDir(flag string, lora bool) string { return enginecatalog.ComfyRoleDir(flag, lora) }

func engineComfyKeyFor(role, flag, file string, lora bool) string {
	return enginecatalog.ComfyKeyFor(role, flag, file, lora)
}

func engineFileFlagsFor(provider string) []string { return enginecatalog.FileFlagsFor(provider) }

func engineBaseModelValid(provider, baseModel string) bool {
	return enginecatalog.BaseModelValid(provider, baseModel)
}

func engineLoraBasePresent(lora store.EngineModel, rows []store.EngineModel) bool {
	return enginecatalog.LoraBasePresent(lora, rows)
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

func (c engineAdminCP) IdentityFor(ctx context.Context, r *http.Request) (store.Identity, *apiError) {
	return c.m.identityFor(ctx, r)
}

func (c engineAdminCP) SelectMembership(ms []store.MembershipView, tenantSel string) (store.MembershipView, *apiError) {
	return selectMembership(ms, tenantSel)
}

func (c engineAdminCP) CheckTenantAdminAccess(ctx context.Context, ident store.Identity, tenantID, slug string) *apiError {
	return c.m.checkTenantAdminAccess(ctx, ident, tenantID, slug)
}

func (c engineAdminCP) AllowsEngineIngest(limits string) bool {
	return parseLimits(limits).AllowEngineIngest
}

func (c engineAdminCP) CatalogChanged(ctx context.Context, role string) {
	notifyEngineCatalogChanged(ctx, c.m, role)
}

// engineComfyPanelOf is nil on a CP with no store.
func engineComfyPanelOf(mgr *manager) *engineComfyPanel {
	if mgr == nil || mgr.store == nil {
		return nil
	}
	return newEngineComfyPanel(mgr.store, engineTokenSealOf(mgr))
}

func newEngineAdminAPI(mgr *manager, reg *engineRegistry, settings store.SettingsStore) engineAdminAPI {
	a := engineAdminAPI{Host: engineAdminCPOf(mgr), Reg: reg, Settings: settings}
	if mgr != nil {
		a.Store = mgr.store
	}
	return a
}
