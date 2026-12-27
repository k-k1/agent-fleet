package enginerun

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/engineingest"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetable"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
)

// Registry is every engine this deployment runs. Nil (or empty) is the normal case —
// self-hosted inference is opt-in and a GPU box is $1.26/hour — and every entry point
// checks for it rather than assuming.
type Registry struct {
	Mu      sync.RWMutex
	ByKey   map[string]*State
	SignKey []byte
	// PollDone closes when the borrowed-catalogue poll has returned; nil when nothing is borrowed.
	// A test waits on it so the poll does not log into the next test's captured output.
	PollDone chan struct{}
	// Build constructs one row's runtime with everything a boot-time engine gets: the clients,
	// the stores, the cluster, the controller and its goroutine. It is held here so that the
	// table reloader can adopt a role this process does not serve yet — see Adopt().
	//
	// nil on a CP with no AWS (an inline AF_ENGINES_JSON table, a dev process): such a table
	// changes only when the process is restarted, so there is nothing to adopt.
	Build func(engine.Def) *State
	// StartIngest attaches the deployment-wide ingest runner, for the same window: the table
	// that came back with no rows carried no `ingest` block either, and without this a CP that
	// booted inside the migration could serve every engine and still not be able to take a model
	// in until it was replaced. nil for the same deployments Build is nil for.
	StartIngest func(engine.IngestDef) bool
	// ingest is deployment-wide (one task definition serves both roles), so it hangs off the
	// registry rather than off an engine. Nil when the stack declares none — a deployment
	// running an ADR 0071 table, or one whose CP has no AWS at all.
	Ing *engineingest.Ingester
	// BuildComfy is Build, always set, for the image row the admin panel replaces at run time
	// (internal/engineadmin/comfy_panel.go). Separate from Build because Build's nil-ness is what tells Adopt
	// there is nothing to adopt with.
	BuildComfy func(engine.Def) *State
	// ComfyFallback is the external image row this process would serve without the panel —
	// AF_COMFY_URL's, or an external row of the table — which clearing the panel returns to. nil
	// when there is none, and then clearing the panel takes the role away.
	ComfyFallback *engine.Def
	// ComfyMu serialises a panel change from reading the current row to swapping it, and
	// ComfyWriteMu one save from the stored value to the swap (internal/engineadmin/comfy_panel.go).
	ComfyMu      sync.Mutex
	ComfyWriteMu sync.Mutex
}

// Ingester is the ingest runner, or nil when this deployment has none.
//
// Under the lock because it can now be attached AFTER boot, by the table reloader's goroutine
// (see StartIngest), while a request is reading it.
func (r *Registry) Ingester() *engineingest.Ingester {
	if r == nil {
		return nil
	}
	r.Mu.RLock()
	defer r.Mu.RUnlock()
	return r.Ing
}

// IngestDef is what the stack declared about taking models in. The zero value is a complete
// answer: `hasToken` false and `ok()` false mean "no gated repositories, no ingest".
func (r *Registry) IngestDef() engine.IngestDef {
	return r.Ingester().Def()
}

// Adopt registers a role the table now declares and this process does not serve.
//
// 🔴 It exists because of a window the ADR 0077 migration opens and hardware walked into: the
// `<Role>Enabled` round trip drops the whole 60-engines stack's conditional resources for a
// minute or two, the engine TABLE among them, and a Control Plane that starts inside that window
// reads a table with NO ROWS. Before this it answered `{"engines":[]}` for the rest of its life —
// no reloader was even created — and the only way back was a force-new-deployment of the CP
// (measured: 86 s, ADR 0077 P1 hardware run). A row appearing is now the ordinary case it always
// was for a rung or a launch template.
//
// It reports whether the role was taken on. The construction is the SAME function boot uses, so
// an adopted engine has the state the rest of this process assumes — which is what
// reload.go's header says the alternative could not have.
func (r *Registry) Adopt(d engine.Def) bool {
	if r == nil || r.Build == nil {
		return false
	}
	st := r.Build(d)
	if st == nil {
		return false
	}
	r.Mu.Lock()
	if r.ByKey[d.Key] != nil {
		// Somebody else got there first (two ticks, or a boot that raced the poll). Whatever was
		// built here has no controller running yet and is simply dropped.
		r.Mu.Unlock()
		return false
	}
	r.ByKey[d.Key] = st
	r.Mu.Unlock()
	// Registered FIRST, then driven: the controller reads the registry through the engine it was
	// given, and a loop that started before the role was visible would be a box nothing on the
	// admin side can see.
	if st.Ctrl != nil && st.Ctrl.Cfg.Interval > 0 {
		go st.Ctrl.Run(context.Background())
	}
	return true
}

func (r *Registry) Get(key string) *State {
	if r == nil {
		return nil
	}
	r.Mu.RLock()
	defer r.Mu.RUnlock()
	return r.ByKey[key]
}

// List returns the engines in a stable order, for the launch-menu answer.
func (r *Registry) List() []*State {
	if r == nil {
		return nil
	}
	r.Mu.RLock()
	defer r.Mu.RUnlock()
	out := make([]*State, 0, len(r.ByKey))
	for _, key := range []string{"llm", "image", "comfy"} {
		if e := r.ByKey[key]; e != nil {
			out = append(out, e)
		}
	}
	for k, e := range r.ByKey {
		if k != "llm" && k != "image" && k != "comfy" {
			out = append(out, e)
		}
	}
	return out
}

// SettingsFor names an engine's settings rows. VOICEVOX keeps the names ADR
// 0070 shipped (ttsEngineSettings); everything since is prefixed by its key.
func SettingsFor(key string) enginectl.Settings {
	return enginectl.Settings{
		Mode:     "engine_" + key + "_mode",
		ModeAt:   "engine_" + key + "_mode_at",
		DemandAt: "engine_" + key + "_demand_at",
		Negative: "engine_" + key + "_negative",
		Idle:     "engine_" + key + "_idle_sec",
	}
}

// ControlCfgFor is the controller tuning for one engine. Two of the values come from
// the stack rather than the environment, because they are properties of the hardware that
// stack bought: a start deadline shorter than the real cold start records every start as a
// failure and doubles the cooldown away (measured cold start from S3: 527 s, against ADR
// 0070's 300 s default), and the idle window is what a $1.26/hour box is worth.
//
// startUnits is 1: for an inference engine the request IS the demand (ADR 0071 decision 5).
// There is no Polly standing in while it starts, so there is no reason to wait for a second
// request before believing the first one.
func ControlCfgFor(d engine.Def) enginectl.Config {
	deadline := time.Duration(d.StartDeadlineSec) * time.Second
	if deadline <= 0 {
		deadline = 900 * time.Second
	}
	idle := time.Duration(d.IdleSec) * time.Second
	if d.IdleSec == 0 {
		idle = 1800 * time.Second
	}
	up := strings.ToUpper(d.Key)
	return enginectl.Config{
		Interval:   time.Duration(runtime.EnvInt("AF_ENGINE_"+up+"_CONTROL_INTERVAL_SEC", 30)) * time.Second,
		Window:     time.Duration(runtime.EnvInt("AF_ENGINE_"+up+"_WINDOW_SEC", 300)) * time.Second,
		StartUnits: 1,
		Idle:       time.Duration(runtime.EnvInt("AF_ENGINE_"+up+"_IDLE_SEC", int(idle.Seconds()))) * time.Second,
		Deadline:   time.Duration(runtime.EnvInt("AF_ENGINE_"+up+"_START_DEADLINE_SEC", int(deadline.Seconds()))) * time.Second,
		Cooldown:   time.Duration(runtime.EnvInt("AF_ENGINE_"+up+"_FAIL_COOLDOWN_SEC", 900)) * time.Second,
		// No undo window, even though there IS a toggle now (the admin panel of ADR 0071
		// P1.5). The grace exists to make an accidental OFF→ON cheap, and for VOICEVOX it is:
		// a 2 GB pull and 80 seconds. Here it would mean paying $1.26/hour for a box nobody
		// may ask for again, so the engine's own cold start is the price of changing your
		// mind (ADR 0070 decision 5, and why this one departs from it).
		OffGrace: 0,
	}
}

// ApplyComfyPanel makes the registry's image row what the panel now says: the panel's URL with
// its key, else the fallback this process booted with, else no image row at all. The row is
// REBUILT rather than edited, so the cached health answers (extWarm, ExtDown) that belonged to
// the previous URL go with it — a panel that just named a new host must not be told the old
// host's answer for ten more seconds.
//
// It reports false, and changes nothing, when a managed row holds the role.
func (r *Registry) ApplyComfyPanel(u, key string) bool {
	if r == nil || r.BuildComfy == nil {
		return false
	}
	r.ComfyMu.Lock()
	defer r.ComfyMu.Unlock()
	cur := r.Get("image")
	if cur != nil && !cur.Def.NotManagedHere() {
		return false
	}
	var next *State
	switch {
	case u != "":
		next = r.BuildComfy(enginetable.ComfyRow(u, engine.OriginPanel))
		if next != nil {
			next.APIKey = key
		}
	case r.ComfyFallback != nil:
		next = r.BuildComfy(*r.ComfyFallback)
	}
	r.Mu.Lock()
	defer r.Mu.Unlock()
	// Read again under the lock that guards the swap: the table reloader can adopt a managed image
	// row (and start its controller) while BuildComfy ran, and overwriting it would leave that
	// controller driving a GPU nothing in the registry can reach.
	if now := r.ByKey["image"]; now != nil && !now.Def.NotManagedHere() {
		return false
	}
	if next != nil {
		r.ByKey["image"] = next
		return true
	}
	// Cleared with nothing to fall back to. A borrowed row is left alone — the panel never put it
	// there — and anything else the panel or the environment synthesised goes.
	if now := r.ByKey["image"]; now != nil && !now.Def.Remote() {
		delete(r.ByKey, "image")
	}
	return true
}

// ComfyManaged reports whether a managed table row holds the image role.
func (r *Registry) ComfyManaged() bool {
	e := r.Get("image")
	return e != nil && !e.Def.NotManagedHere()
}
