package main

// engines.go — the table of self-hosted inference engines, read once at boot and built into the
// registry the gateway and the controller share (ADR 0071 P0; internal/enginerun).
//
// The table is written by the 60-engines stack into ONE SSM parameter and read here once at
// startup. It is a parameter rather than a set of environment variables because 30-ingress
// has about 9 KB of CloudFormation template budget left and six knobs per engine would eat
// a third of it (ADR 0071 decision 8); the CP task role's SSM read is already scoped to
// /af-ws/*, so the name has to live under that prefix and nothing new is granted.
//
// Read ONCE, at startup, on purpose: an engine's service name and URL only change when the
// stack changes, and a stack change replaces the CP task anyway. Re-reading it per request
// would put an SSM call in front of every token, which is a rate limit waiting to happen.

import (
	"context"
	"log"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awscfg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginedial"
	"github.com/k-k1/agent-fleet/control-plane/internal/engineingest"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/envx"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// newEngineRegistry builds and starts the engines. A failure to read the table is logged
// and leaves the registry empty rather than stopping the CP: the deployment's Workspaces,
// sessions and everything else do not depend on an engine existing, and refusing to boot
// over an optional feature is the larger outage.
//
// ctx also ends the borrowed-catalogue poll; the controllers and the table reloader outlive it.
func newEngineRegistry(ctx context.Context, mgr *manager) *engineRegistry {
	name := strings.TrimSpace(envx.Or("AF_ENGINES_SSM_PARAM", ""))
	inline := strings.TrimSpace(envx.Or("AF_ENGINES_JSON", ""))
	envRow, envAPIKey, hasEnvRow := engineComfyEnvRow()
	llmEnvRow, hasLlmEnvRow := engineLlmEnvRow()
	// Borrowing is the fourth way a deployment can have engines (ADR 0079 decision 2), and it has
	// to be on this gate: a CP that declares nothing but AF_REMOTE_ENGINE_URL used to return here
	// with no registry at all — and registerEngineRoutes then skips the gateway routes entirely,
	// so `/engine/…` would not even be routed.
	rem := newEngineRemotes()
	// A CP with a store can be given a LAN ComfyUI from the admin panel at any time (#957), so it
	// always gets a registry — possibly an empty one — for the panel to put the row into. Without
	// it a first save on a deployment that booted with no engines would still need a restart.
	panel := engineComfyPanelOf(mgr)
	if name == "" && inline == "" && !hasEnvRow && !hasLlmEnvRow && rem == nil && panel == nil {
		return nil
	}
	// The inline table is parsed BEFORE any AWS client exists, because whether a single row
	// needs one is what decides whether a config is loaded at all (ADR 0076 decision 3).
	table := engineTable{}
	if inline != "" {
		t, err := parseEngineTable(inline)
		if err != nil {
			log.Printf("engines: disabled (%v)", err)
			return nil
		}
		table = t
	}
	var (
		ac      aws.Config
		ssmc    *ssm.Client
		ecsc    *ecs.Client
		ec2c    *ec2.Client
		haveAWS bool
	)
	if name != "" || engineTableNeedsAWS(table) {
		region := envx.First("AF_ECS_REGION", "AWS_REGION", "AWS_DEFAULT_REGION")
		cfg, err := awscfg.LoadDefaultConfig(ctx, awscfg.WithRegion(region))
		if err != nil {
			log.Printf("engines: disabled (aws config: %v)", err)
			return nil
		}
		ac, haveAWS = cfg, true
		ssmc, ecsc = ssm.NewFromConfig(ac), ecs.NewFromConfig(ac)
		// 🔴 On EVERY flavour, not only ecs-ec2 (ADR 0077 P1): until this ADR the only EC2
		// client in the Control Plane was the slot pool's, built by the ecs-ec2 runtime alone,
		// and an engine runs on a deployment that has no slot pool at all. Constructing a client
		// makes no call and costs nothing; what decides whether EC2 is ever ASKED anything is
		// the launch template in the table row.
		ec2c = ec2.NewFromConfig(ac)
		if inline == "" {
			t, err := loadEngineTable(ctx, ssmc)
			if err != nil {
				log.Printf("engines: disabled (%v)", err)
				return nil
			}
			table = t
		}
	}
	if hasEnvRow {
		table.Engines = engineTableWithEnvRow(table.Engines, envRow, "AF_COMFY_URL")
	}
	if hasLlmEnvRow {
		table.Engines = engineTableWithEnvRow(table.Engines, llmEnvRow, "AF_LLM_URL")
	}
	// The panel's URL goes on top of the environment's, after the row it would replace has been
	// kept as the fallback that clearing the panel returns to. The same merge as the environment's,
	// so a managed table row wins over the panel too (ADR 0076 decision 2, 2026-10-04 addendum).
	var comfyFallback *engineDef
	for _, d := range table.Engines {
		if d.Key == "image" && d.NotManagedHere() {
			d := d
			comfyFallback = &d
		}
	}
	panelURL, panelKey := panel.Boot(ctx)
	panelRow := engineComfyRow(panelURL, engineOriginPanel)
	if panelURL != "" {
		table.Engines = engineTableWithEnvRow(table.Engines, panelRow, "the admin panel")
	}
	// 🔴 NOT "return nil" any more (ADR 0077 P1 hardware run). A table with no rows is a real
	// state of a deployment that is mid-migration — the `<Role>Enabled` round trip drops the
	// conditional resources, the engine table among them — and a CP that started in that window
	// used to answer `{"engines":[]}` for the rest of its life, with no reloader to notice the
	// rows coming back. Measured: 86 seconds of force-new-deployment to recover. The registry is
	// now built empty and the poll below adopts what appears.
	//
	// A deployment that declares no table at all still gets nothing: `name` and `inline` are both
	// empty and this function returned nil long before here.
	//
	// 🔴 `rem != nil` belongs here for the same reason `haveAWS` does, and it is the gate ADR 0079's
	// review found: a borrowing native or docker CP has NO rows at boot — they arrive with the first
	// catalogue fetch (decision 2) — and no AWS either, so it used to fall out here and serve
	// nothing for the rest of its life.
	if len(table.Engines) == 0 && !haveAWS && rem == nil && panel == nil {
		return nil
	}

	var settings store.SettingsStore
	var auditor engineAuditor
	var models store.EngineModelStore
	if mgr != nil && mgr.store != nil {
		settings = mgr.store
		auditor = mgr.store
		models = mgr.store
	}
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{}, ComfyFallback: comfyFallback}
	if mgr != nil {
		reg.SignKey = engineSignKey(mgr.tokenSigningRoot())
	}
	cluster := envx.First("AF_ENGINE_ECS_CLUSTER", "AF_ECS_CLUSTER")
	// Taking models in (ADR 0072 decision 6). Only wired when the stack declared an ingest task
	// AND there is somewhere to keep the jobs: without either, the panel says so and the manual
	// route stays. The reconcile loop is started here rather than per engine — one task
	// definition serves both roles.
	if haveAWS && mgr != nil && mgr.store != nil {
		reg.StartIngest = func(def engineIngestDef) bool {
			if !def.OK() {
				return false
			}
			secrets := func(d engineIngestDef) (*engineHfTokens, *engineCivitaiTokens) {
				return newEngineHfTokens(d, mgr.store, mgr, secretsmanager.NewFromConfig(ac)),
					newEngineCivitaiTokens(d, mgr.store, mgr, secretsmanager.NewFromConfig(ac))
			}
			// 🔴 Already running: the RUNNER stays — its reconcile loop owns the jobs it started —
			// but everything the table decides is taken again. A CloudFormation update registers a
			// new ingest task definition revision and deregisters the previous one, so an ingester
			// that kept the block it booted with fails every ingest with `TaskDefinition is
			// inactive` until the Control Plane is replaced (af-sandbox, 2026-09-15).
			if ing := reg.Ingester(); ing != nil {
				moved := ing.Adopt(def, secrets)
				if ing.SetStorage(modelstore.New(def.Bucket,
					modelstore.NewS3Metadata(def.Bucket, s3.NewFromConfig(ac)))) {
					moved = true
				}
				return moved
			}
			ing := newEngineIngester(engineIngesterConfig{
				Def: def, Cluster: cluster, ECS: ecsc,
				Logs:   engineingest.NewLogs(ac),
				Store:  mgr.store,
				Models: mgr.store,
				Storage: modelstore.New(def.Bucket,
					modelstore.NewS3Metadata(def.Bucket, s3.NewFromConfig(ac))),
				HF:      newEngineHfTokens(def, mgr.store, mgr, secretsmanager.NewFromConfig(ac)),
				Civitai: newEngineCivitaiTokens(def, mgr.store, mgr, secretsmanager.NewFromConfig(ac)),
				OnDone: func(role string) {
					if e := reg.Get(role); e != nil {
						e.Catalog.Invalidate()
						if err := e.PublishActiveSet(context.Background()); err != nil {
							log.Printf("engines: %v", err)
						}
					}
					// …and the same push PutModel and DeleteModel make. An ingest that CREATES a
					// row changes nothing a workspace can see — the row arrives disabled — but one
					// that replaces a file under an enabled row changes what the box loads, and a
					// session holding a catalogue from before the swap would go on naming the file
					// that is gone until its own 10-minute TTL.
					go notifyEngineCatalogChanged(context.Background(), mgr, role)
				},
			})
			reg.Mu.Lock()
			reg.Ing = ing
			reg.Mu.Unlock()
			go ing.Run(context.Background())
			return true
		}
		reg.StartIngest(table.Ingest)
	}
	// One row's runtime, built the same way whether this process found it in the table at boot
	// or the reloader met it later (Adopt). Everything it needs is captured here rather than
	// passed: the clients, the stores, the cluster and the parameter name.
	build := func(d engineDef) *engineRuntimeState {
		// Detached from the caller's context on purpose. At boot this is the server's startup
		// context; an adopted row is built from a poll minutes later, and an engine that failed
		// to publish its active set because a startup context had ended would be a box that
		// loads nothing.
		ctx := context.WithoutCancel(ctx)
		// Said once per (re)build — at boot, and again if the table reloader or the remote
		// catalogue mirror adopts this row later — rather than gated into silence: this row still
		// gets a runtime state below, so it shows up in the admin panel with the mark row() adds,
		// instead of just not existing where an operator would look for it (ADR 0083 decision 5).
		if !imageProviderServable(d) {
			log.Printf("engines: %s declares images provider %q, which this build does not implement a client for (servable: comfy, openai-compat) - generate_image on this row will not work",
				d.Key, d.Provider)
		}
		// 🔴 A remote row with nothing to borrow FROM is refused rather than served. The shape that
		// reaches here is a hand-written `lifecycle:"remote"` table row on a deployment where
		// AF_REMOTE_ENGINE_URL / _TOKEN are unset: without the handle there is no catalogue source,
		// and a catalogue that cannot be read at all answers HasModels TRUE (internal/enginecatalog) — so
		// the row would pass serve's no-models gate and then 404 `model_unknown` on every request
		// that names a model. That is precisely the failure ADR 0079 decision 7 exists to prevent,
		// and it is quieter than the row simply not being there.
		if d.Remote() && rem == nil {
			log.Printf("engines: %s declares lifecycle %q but AF_REMOTE_ENGINE_URL / AF_REMOTE_ENGINE_TOKEN are unset, so there is nothing to borrow from - the role is not served",
				d.Key, engineLifecycleRemote)
			return nil
		}
		if d.NotManagedHere() {
			// Everything a row this deployment does not own does NOT get (ADR 0076 decision 1,
			// ADR 0079 decision 1): no ECS adapter, no controller, no demand counter, no active
			// set, no pending reader, no GPU ladder and no uptime sampler. The catalogue and the
			// settings store stay, because what may be generated and whether the route is open are
			// still this deployment's answers.
			st := &engineRuntimeState{
				Def:      d,
				Settings: settings,
				Catalog:  newEngineCatalog(models, d.Key),
				Inflight: enginerun.NewInFlight(),
			}
			// The bearer the reverse proxy in front of ComfyUI checks (ADR 0076 decision 7), and —
			// for every OTHER external row — the one AF_ENGINE_API_KEY_<KEY> declares (ADR 0079
			// decision 11). Same field a managed row fills from SSM, so dial and engineHealthy
			// already present it; SSM is never read for either of these lifecycles, which is the
			// point of the lane.
			//
			// AF_COMFY_API_KEY wins on the row AF_COMFY_URL synthesised: it is the more specific of
			// the two, and it is what every ADR 0076 deployment already sets. One line when both are
			// declared, because a bearer that is silently not the one the operator just edited is a
			// 401 with nothing to read.
			//
			// A row the admin panel synthesised gets neither: its key is the panel's own, set by the
			// caller (the boot loop below, ApplyComfyPanel), and engineEnvAPIKey refuses it.
			if hasEnvRow && d == envRow && envAPIKey != "" {
				st.APIKey = envAPIKey
				if other := engineEnvAPIKey(d); other != "" && other != envAPIKey {
					log.Printf("engines: %s has a bearer in both AF_COMFY_API_KEY and %s, and AF_COMFY_API_KEY wins",
						d.Key, engineAPIKeyEnvName(d.Key))
				}
			} else if k := engineEnvAPIKey(d); k != "" {
				st.APIKey = k
				log.Printf("engines: %s presents the bearer from %s upstream", d.Key, engineAPIKeyEnvName(d.Key))
			}
			// A remote row's catalogue is the FAR deployment's, mirrored read-only, and its
			// credential is minted per (key, session) rather than held in apiKey (ADR 0079
			// decisions 7 and 4). Both hang off this one handle so that nothing else in the
			// process has to know which flavour of "somebody else's" a row is.
			if d.Remote() {
				st.Remote = rem.ForKey(d.Key)
				st.Catalog.Source = st.Remote.CatalogSource()
			}
			// No `service=`: there is none, and printing an empty one reads as a truncated line.
			log.Printf("engines: %s (%s) -> %s (%s, health=%s models=%s)",
				d.Key, d.APIFamily(), d.URL, d.LifecycleKind(), enginedial.HealthPath(d), strings.Join(st.ModelIDs(ctx), ","))
			return st
		}
		st := &engineRuntimeState{
			Def: d,
			ECS: &engineECS{
				API: ecsc, Key: d.Key, Cluster: cluster,
				Service:  d.Service,
				RoleAttr: engineBoxRole(d),
			},
			APIKey:      readEngineAPIKey(ctx, ssmc, d),
			Settings:    settings,
			Catalog:     newEngineCatalog(models, d.Key),
			SSM:         ssmc,
			ActiveParam: engineActiveParamName(name, d.Key),
			Pending:     newEnginePending(ssmc, name, d.Key),
			Classes:     parseEngineClasses(d.OffersSpec()),
			Cluster:     cluster,
			Offers:      newEngineOfferRun(d.OfferBudget()),
			Audit:       auditor,
			Inflight:    enginerun.NewInFlight(),
		}
		// Published at start as well as on every change: the box reads it when it starts, and a
		// CP that came up after a catalogue edit it never saw (another replica's, or one made
		// while this process was down) would otherwise leave the parameter stale forever.
		if err := st.PublishActiveSet(ctx); err != nil {
			log.Printf("engines: %v", err)
		}
		cfg := engineControlCfgFor(d)
		st.Demand = enginectl.NewDemand(settings, engineSettingsFor(d.Key).DemandAt, cfg.Window)
		st.Ctrl = enginectl.NewController(st.ECS, engineSettingsFor(d.Key), st.WarmProbe, st.Demand, settings, auditor, cfg)
		// The controller must not buy a $1.26/hour box for an engine that has nothing to load.
		// Without this, `mode=on` with an empty catalogue starts the placeholder container
		// (`sleep infinity`) and the controller then watches it for ever at 5-second intervals,
		// because `running && !warmed` is not a failure state (ADR 0072 decision 1(c)).
		st.Ctrl.HasModels = st.Catalog.HasModels
		// The purchasing side (ADR 0077). newEngineFleet answers nil for a row that declares no
		// launch template, and WireOffers attaches nothing for a nil one — so a deployment that
		// does not buy boxes has no path to EC2 at all.
		st.WireOffers(newEngineFleet(ec2c, d.Key, cluster, d.LaunchTemplate, engineSubnets()))
		// The controller doubles as the uptime sampler (internal/enginectl/uptime.go). Attached here and
		// not inside enginectl.NewController because the VOICEVOX controller shares that
		// constructor and has no heatmap to feed: an INSERT every 30 seconds for a series
		// nothing reads is a cost with no reader.
		if mgr != nil && mgr.store != nil {
			st.Ctrl.Uptime = mgr.store
		}
		log.Printf("engines: %s (%s) -> %s (service=%s idle=%s deadline=%s models=%s)",
			d.Key, d.APIFamily(), d.URL, d.Service, cfg.Idle, cfg.Deadline,
			strings.Join(st.ModelIDs(ctx), ","))
		return st
	}
	// Whoever adopts a role later needs this, and there are two such pollers now: the table
	// reloader (ADR 0077 P1, AWS only) and the remote catalogue mirror (ADR 0079 decision 2). An
	// inline AF_ENGINES_JSON table with neither cannot change under a running process, so a
	// builder there would be a closure nobody calls.
	if haveAWS || rem != nil {
		reg.Build = build
	}
	// The panel rebuilds the image row whenever an administrator saves, on every deployment —
	// including one with no AWS and nothing to borrow, where build above stays unset.
	reg.BuildComfy = build
	for _, d := range table.Engines {
		st := build(d)
		if st == nil {
			continue
		}
		if d.Origin == engineOriginPanel {
			st.APIKey = panelKey
		}
		reg.ByKey[d.Key] = st
		if st.Ctrl != nil && st.Ctrl.Cfg.Interval > 0 {
			go st.Ctrl.Run(context.Background())
		}
	}
	// The table itself is re-read from here on (ADR 0074, the gap PR #520 measured): a rung
	// changed by a CloudFormation update used to reach a running CP only through a blue/green
	// of the CP. Seeded with an EMPTY value rather than the text this process started from —
	// the first tick then parses the table once and finds nothing to change, which costs one
	// parse and saves threading the raw parameter out of loadEngineTable.
	if haveAWS {
		go enginerun.NewTableReloader(ssmc, name, reg, "").Run(context.Background())
	}
	// The borrowed rows arrive the same way a rung does, on their own poll: the far catalogue is
	// what declares which engines exist, so there is nothing to read at boot (ADR 0079 decision 2).
	// It also refreshes the mirror every row already reads through.
	if rem != nil {
		reg.PollDone = make(chan struct{})
		go func() {
			defer close(reg.PollDone)
			rem.Run(ctx, newEngineRemoteHost(reg, mgr))
		}()
	}
	return reg
}

// registerEngineRoutes wires the gateway (called from buildMux).
//
// The GATEWAY is registered only when the deployment has engines: a 404 from an unregistered
// path and a 404 from a handler that found no engine read the same to a client, and not
// registering keeps the surface off a deployment that never asked for it.
//
// 🔴 The ADMIN routes are registered either way, and that is a deliberate exception. They used
// to sit behind the same return, so a deployment without 60-engines answered 404 to
// `GET /api/admin/engines` — the panel could not even say "no engines here", and ADR 0072
// decision 11's browse (which needs no engine, no token and no bucket) was unreachable exactly
// where it is most useful: deciding whether to stand the stack up at all. Every one of those
// handlers is nil-safe on the registry and answers "there is no such engine" by itself. The
// member fallback (engine_member.go) is registered the same unconditional way, for the same
// reason (ADR 0084 decision 1).
//
// It answers the registry it built, so registerEventsRoutes — called earlier in buildMux — can
// wire the SAME registry into the `engines` SSE stream rather than building a second one. Two
// registries would mean two controller goroutines per engine, each buying its own box.
func registerEngineRoutes(mux *http.ServeMux, cfg config) *engineRegistry {
	reg := newEngineRegistry(context.Background(), cfg.mgr)
	// The super-admin panel. Registered before the gateway's own guard because it is the one
	// part that has something to say when there is no engine at all.
	registerEngineAdminRoutes(mux, cfg, reg)
	registerEngineMemberRoutes(mux, cfg, reg)
	if reg == nil {
		return nil
	}
	g := newEngineGateway(cfg.mgr, reg)
	// Session-exempt, like /mcp and /git/*: the caller is a Workspace with a token, not a
	// browser with a login cookie, and the ingress passes both through untouched.
	exemptPrefix("/engine/", "/internal/engine/")
	mux.HandleFunc("POST /internal/engine/token", g.IssueSessionToken)
	mux.HandleFunc("GET /internal/engine/catalog", g.Catalog)
	// Registered as its own literal route, not folded into the /v1/{path...} wildcard above:
	// llama-server's /props lives at the engine's ROOT, and engineUpstreamPrefix always prepends
	// /v1/ for that wildcard's target (ADR 0093 decision 7, docs/log/99 §4.11). There is no path
	// through Serve()'s prefix that reaches it.
	mux.HandleFunc("GET /engine/{key}/props", g.Props)
	mux.HandleFunc("/engine/{key}/v1/{path...}", g.Serve)
	return reg
}
