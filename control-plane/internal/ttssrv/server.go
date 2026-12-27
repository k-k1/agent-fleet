// Package ttssrv reads text aloud for the Console (docs/log/24, ADR 0070): VOICEVOX and Polly
// behind one synthesis route, the character catalogue, the reading dictionary, and the button and
// the admin toggle that start and stop the engine.
//
// The engine itself — the ECS service, the controller that starts and stops it, the demand it
// counts — stays with the other engines in package main, which hands it over as Engine, Controller
// and Demand and mounts the routes behind its own checks of who is asking (tts_wiring.go).
package ttssrv

import (
	"context"
	"encoding/json"
	"log"
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginemode"
	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Engine is the service VOICEVOX runs in, where this deployment manages one.
type Engine interface {
	View(ctx context.Context) (state string, desired int32, err error)
	SetEnabled(ctx context.Context, on bool) error
}

// Controller starts and stops the engine on its own.
type Controller interface {
	NoteAdminAction()
}

// Demand counts what wanted the engine.
type Demand interface {
	Record(ctx context.Context, units int)
	Stamp(ctx context.Context)
}

// Auditor is the ledger.
type Auditor interface {
	InsertAudit(context.Context, store.AuditLog) error
}

// Options is what New needs of the deployment. A nil interface is "there is none": never put a
// nil pointer in one.
type Options struct {
	VoicevoxURL string
	Settings    store.SettingsStore // may be nil (tests)
	Audit       Auditor             // may be nil (tests)
	Engine      Engine              // nil = not managed here
}

// Server is the read-aloud handler set.
type Server struct {
	vv        *voicevoxProvider
	pl        *pollyProvider
	providers map[string]ttsProvider
	settings  store.SettingsStore
	status    statusView
	// The character catalogue outlives the engine (ADR 0070 decision 12): under on-demand
	// the engine is stopped most of the time, and a picker that can only be filled by a
	// running engine is a picker nobody can use.
	speakers *ttsSpeakerCache
	demand   Demand
	wake     *wakeAPI
	admin    adminAPI
}

func New(o Options) *Server {
	vv := &voicevoxProvider{base: o.VoicevoxURL}
	pl := newPollyProvider()
	status := statusView{vv: vv, pl: pl, eng: o.Engine, settings: o.Settings}
	return &Server{
		vv: vv, pl: pl, providers: map[string]ttsProvider{"voicevox": vv, "polly": pl},
		settings: o.Settings, status: status, speakers: &ttsSpeakerCache{settings: o.Settings},
		wake:  &wakeAPI{ledger: o.Audit, status: status, eng: o.Engine},
		admin: adminAPI{audit: o.Audit, settings: o.Settings, eng: o.Engine, vv: vv, pl: pl},
	}
}

// Control attaches what runs the engine, before the first request. warmed also becomes the
// warm-up gate in front of readiness: /version answers 200 before a voice model is loaded
// (ADR 0070 decision 16), and a gate somebody forgot to attach fails silently — it just reads
// ready too early, once, per start.
func (s *Server) Control(c Controller, d Demand, warmed func() bool) {
	s.demand, s.wake.demand = d, d
	s.wake.ctrl, s.admin.ctrl = c, c
	s.vv.warmGate = warmed
}

// VoicevoxReady reports whether a listener can be routed to the engine.
func (s *Server) VoicevoxReady(ctx context.Context) bool { return s.vv.Ready(ctx) }

// Wake (POST /api/tts/wake) is "call Zundamon" (wake.go), for any logged-in member.
func (s *Server) Wake(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	s.wake.post(w, r, ident)
}

// AdminGet, AdminPut and AdminPutDict are the super_admin panel (/api/admin/tts).
func (s *Server) AdminGet(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	s.admin.get(w, r, ident)
}

func (s *Server) AdminPut(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	s.admin.put(w, r, ident)
}

func (s *Server) AdminPutDict(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	s.admin.putDict(w, r, ident)
}

func noteAdminAction(c Controller) {
	if c != nil {
		c.NoteAdminAction()
	}
}

// ttsDemandIntent reports whether one synthesis request wanted the engine, judged from the
// member's configured preference rather than from what answered it (decision 3). An
// explicit "voicevox" counts whatever the language, because that request does reach the
// engine; "polly" never counts; everything else counts unless the text is English, which
// is what routing would have sent to Polly anyway.
func ttsDemandIntent(pref, lang, mode string) bool {
	if mode == enginemode.Off {
		return false // routing is off: nothing would have reached the engine
	}
	switch pref {
	case "polly":
		return false
	case "voicevox":
		return true
	}
	return lang != "en"
}

// ttsWarmupText is the warm-up utterance (decision 16). /version answers 200 before any
// voice model is loaded — measured: the engine boots in under a second without
// --load_all_models and then pays 650 ms on the first audio_query — so the engine is not
// called ready until one synthesis has actually come back. Short, and never heard by
// anyone: the audio is discarded.
const ttsWarmupText = "こんにちは。"

// WarmUp is the controller's warm-up of the engine: whether it has served something since it came
// up. The transition to warm is also where the character catalogue is captured (ADR 0070 decision
// 12): doing it only from the /speakers handler would mean a deployment where nobody opens the
// settings screen during the engine's half hour of life never stores one at all, and then the
// picker is empty for the rest of that deployment's life.
func (s *Server) WarmUp(ctx context.Context, alreadyWarm bool) bool {
	if !voicevoxReady(ctx, s.vv.base) {
		return false
	}
	if alreadyWarm {
		return true
	}
	if _, aerr := voicevoxSynthesize(ctx, s.vv.base, ttsWarmupText, "", 0, false); aerr != nil {
		log.Printf("tts: warm-up synthesis failed: %s", aerr.Message)
		return false
	}
	if _, aerr := s.speakers.refresh(ctx, s.vv.base); aerr != nil {
		log.Printf("tts: refreshing the character catalogue failed: %s", aerr.Message)
	}
	return true
}

// APIError is the CP's API error shape (package main's apiError). Declared here, not aliased:
// package main's fields are unexported.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func internalErr(err error) *APIError {
	return &APIError{Status: http.StatusInternalServerError, Code: "internal", Message: errref.Message(errref.Log(err))}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIErr(w http.ResponseWriter, e *APIError) {
	// A 5xx body may carry only a fixed message; the log keeps the status and code so the
	// operator sees what was answered (internalErr logs the cause under the same ref).
	if e.Status >= 500 {
		log.Printf("api error %d %s: %q", e.Status, e.Code, e.Message)
	}
	writeJSON(w, e.Status, map[string]any{
		"error": map[string]string{"code": e.Code, "message": e.Message},
	})
}
