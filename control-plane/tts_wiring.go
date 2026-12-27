package main

// tts_wiring.go — the seam onto read-aloud (internal/ttssrv): its routes, and the generic engine
// controller and ECS adapter wired for VOICEVOX.

import (
	"context"
	"log"
	"net/http"
	"time"

	awscfg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ecs"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/envx"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/ttssrv"
)

// ttsEngineSettings is the VOICEVOX engine's row names.
func ttsEngineSettings() engineSettings {
	return engineSettings{Mode: ttssrv.EngineSetting, ModeAt: ttssrv.ModeAtSetting, DemandAt: "tts_demand_at"}
}

// registerTTSRoutes registers the CP-native TTS routes (called from buildMux). They sit
// under the default authGate — never exempt, so login is required — and are not
// workspace-scoped, hence no withResolved. Synthesis still works when cfg.mgr is nil (tests).
func registerTTSRoutes(mux *http.ServeMux, cfg config) {
	var st store.Store
	if cfg.mgr != nil {
		st = cfg.mgr.store
	}
	eng := newTTSEngine()
	tts := newTTSServer(cfg.voicevoxURL, eng, st)

	// The on-demand controller and the demand counter exist only where there is a service
	// to start: elsewhere the engine's lifecycle is somebody else's (a standing dev
	// docker), and counting demand for it would be bookkeeping nobody reads. This is also
	// what keeps every test that registers these routes free of a background goroutine.
	if eng != nil {
		ccfg := ttsControlCfgFromEnv()
		var settings store.SettingsStore
		var auditor engineAuditor
		if st != nil {
			settings, auditor = st, st
		}
		demand := enginectl.NewDemand(settings, ttsEngineSettings().DemandAt, ccfg.Window)
		ctrl := newTTSController(eng, tts, demand, settings, auditor, ccfg)
		if ccfg.Interval > 0 {
			log.Printf("tts: on-demand controller every %s (start %d chars / %s, idle %s, off grace %s)",
				ccfg.Interval, ccfg.StartUnits, ccfg.Window, ccfg.Idle, ccfg.OffGrace)
			go ctrl.Run(context.Background())
		}
	}

	auth := memberAuth{cfg.mgr}
	mux.HandleFunc("POST /api/tts/synthesize", tts.Synthesize)
	mux.HandleFunc("GET /api/tts/status", tts.Status)
	// The explicit start trigger of ADR 0070 decision 4, for any logged in member.
	mux.HandleFunc("POST /api/tts/wake", auth.withIdentity(tts.Wake))
	mux.HandleFunc("GET /api/tts/speakers", tts.Speakers)
	mux.HandleFunc("GET /api/tts/dict", tts.Dict)
	// super_admin toggle for the VOICEVOX engine. Under ECS it flips the desired count
	// between 0 and 1 (on-demand start, zero cost while stopped); the intent is always
	// recorded in the setting as well, the same way egress does with SettingsStore.
	mux.HandleFunc("GET /api/admin/tts", auth.withSuperAdmin(tts.AdminGet))
	mux.HandleFunc("PUT /api/admin/tts", auth.withSuperAdmin(tts.AdminPut))
	mux.HandleFunc("PUT /api/admin/tts/dict", auth.withSuperAdmin(tts.AdminPutDict))
}

// newTTSServer hands over only what is there: a nil pointer inside an interface would read as an
// engine or a store.
func newTTSServer(voicevoxURL string, eng *engineECS, st store.Store) *ttssrv.Server {
	o := ttssrv.Options{VoicevoxURL: voicevoxURL}
	if st != nil {
		o.Settings, o.Audit = st, st
	}
	if eng != nil {
		o.Engine = ttsEngine{eng}
	}
	return ttssrv.New(o)
}

type ttsEngine struct{ eng *engineECS }

func (e ttsEngine) View(ctx context.Context) (string, int32, error) {
	v, err := e.eng.View(ctx)
	return v.State, v.Desired, err
}

func (e ttsEngine) SetEnabled(ctx context.Context, on bool) error { return e.eng.SetEnabled(ctx, on) }

type ttsController struct{ c *engineController }

func (t ttsController) NoteAdminAction() { t.c.NoteAdminAction() }

type ttsDemand struct{ d *engineDemand }

func (t ttsDemand) Record(ctx context.Context, units int) { t.d.Record(ctx, units) }
func (t ttsDemand) Stamp(ctx context.Context)             { t.d.Stamp(ctx) }

// newTTSController is enginectl.NewController for the VOICEVOX engine, attached to the read-aloud
// server whose readiness and catalogue follow the engine it starts and stops.
func newTTSController(eng *engineECS, tts *ttssrv.Server, demand *engineDemand, settings store.SettingsStore, audit engineAuditor, cfg engineControlCfg) *engineController {
	c := enginectl.NewController(eng, ttsEngineSettings(), tts.WarmUp, demand, settings, audit, cfg)
	tts.Control(ttsController{c}, ttsDemand{demand}, c.Warmed)
	return c
}

// newTTSEngine is how the TTS routes obtain their engine adapter. It is a variable so a test
// can install one backed by a fake ECS API: everything on-demand hangs off "is there a
// service to start", and that question is unanswerable in a test otherwise. Production never
// assigns it.
var newTTSEngine = newTTSEngineFromEnv

// newTTSEngineFromEnv returns a controller only when AF_TTS_ECS_SERVICE is set. Unset
// means the engine is not managed here (a long-running dev docker, say) and its lifecycle
// belongs to someone else. Cluster and region fall back to the workspace's AF_ECS_* when
// the dedicated AF_TTS_ECS_* are absent.
func newTTSEngineFromEnv() *engineECS {
	service := envx.First("AF_TTS_ECS_SERVICE")
	if service == "" {
		return nil
	}
	region := envx.First("AF_TTS_ECS_REGION", "AF_ECS_REGION", "AWS_REGION", "AWS_DEFAULT_REGION")
	ac, err := awscfg.LoadDefaultConfig(context.Background(), awscfg.WithRegion(region))
	if err != nil {
		log.Printf("tts: ecs engine control disabled (aws config: %v)", err)
		return nil
	}
	cluster := envx.First("AF_TTS_ECS_CLUSTER", "AF_ECS_CLUSTER")
	log.Printf("tts: voicevox engine managed via ecs (cluster=%s service=%s)", cluster, service)
	return &engineECS{API: ecs.NewFromConfig(ac), Key: "tts", Cluster: cluster, Service: service}
}

// ttsControlCfgFromEnv reads the tuning. The defaults are ADR 0070's: a 5-minute window,
// 2,000 characters (one answer read aloud, about three times the measured break-even
// against Polly neural), a 30-minute idle window, and a start deadline set from the
// measured cold start of 70-77 seconds with room for a slow pull.
func ttsControlCfgFromEnv() engineControlCfg {
	return engineControlCfg{
		Interval:   time.Duration(runtime.EnvInt("AF_TTS_ECS_CONTROL_INTERVAL_SEC", 30)) * time.Second,
		Window:     time.Duration(runtime.EnvInt("AF_TTS_ECS_WINDOW_SEC", 300)) * time.Second,
		StartUnits: runtime.EnvInt("AF_TTS_ECS_START_CHARS", 2000),
		Idle:       time.Duration(runtime.EnvInt("AF_TTS_ECS_IDLE_SEC", 1800)) * time.Second,
		Deadline:   time.Duration(runtime.EnvInt("AF_TTS_ECS_START_DEADLINE_SEC", 300)) * time.Second,
		Cooldown:   time.Duration(runtime.EnvInt("AF_TTS_ECS_FAIL_COOLDOWN_SEC", 900)) * time.Second,
		OffGrace:   time.Duration(runtime.EnvInt("AF_TTS_ECS_OFF_GRACE_SEC", 60)) * time.Second,
	}
}
