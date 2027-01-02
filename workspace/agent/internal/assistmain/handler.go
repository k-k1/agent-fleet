package assistmain

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistsrc"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memoryx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

const (
	maxHanded = 4 << 20 // the Control Plane's half of the facts
	maxPress  = 64      // the id of a press on "New summary"
)

func init() { sessionx.AssistantDraftStarting = agentKeeper.StartingDraft }

var agentKeeper = &Keeper{Path: recordPath, Seed: seedPath, Now: time.Now, Collect: assistfacts.Collect,
	Launch: sessionx.LaunchLikeOf, Create: sessionx.CreateLike, Sight: sessionx.ThreadOf, Over: assistfacts.NewLedger().Over,
	FromCP: fromCP, SwitchesFromCP: switchesFromCP, Zone: memberZone, OnScreen: screens.shows, Notify: notify, Notified: notified, wake: make(chan struct{}, 1),
	MCP: assistsrc.Default(), Reply: sessionx.AnswerAsk, Problem: memoryx.ReviewTextProblem,
	Lang: func() string { return cmp.Or(uiprefs.ChatOutputLanguage(), uiprefs.Locale()) },
	To: func() (chatx.Destination, bool) {
		to, ok := chatx.DenyAllDestinationCached(usagex.FeatureAssistantSummary, chatx.OneShotProse)
		if !ok {
			chatx.WarmDenyAllKind() // starts its own goroutine
		}
		return to, ok
	},
	Ask: func(ctx context.Context, to chatx.Destination, allowed func() error, trigger, persona, prompt string) (string, error) {
		ctx = usagex.WithTag(ctx, usagex.Tag{Feature: usagex.FeatureAssistantSummary, Trigger: trigger})
		return chatx.OneShotDenyAllTo(ctx, to, allowed, usagex.FeatureAssistantSummary, chatx.OneShotProse, persona, prompt)
	}}

// The reading plans of the sources are made by the Assistant's own no-tools call.
func init() { wirePlanner(assistsrc.Default(), agentKeeper) }

// wirePlanner gives s the vendor and the model call of k.
func wirePlanner(s *assistsrc.Service, k *Keeper) {
	s.Vendor = func() (assistsrc.Vendor, bool) {
		to, ok := k.To()
		return assistsrc.Vendor{Kind: to.Kind, Route: to.Route}, ok
	}
	s.Language = k.Lang
	s.Write = func(byMember bool) assistsrc.ModelCall {
		trigger := usagex.TriggerAuto
		if byMember {
			trigger = usagex.TriggerManual
		}
		return func(ctx context.Context, to assistsrc.Vendor, system, input string, allowed func() error) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, writeTimeout)
			defer cancel()
			// Sent to the vendor the member agreed to, or not at all.
			return k.Ask(ctx, chatx.Destination{Kind: to.Kind, Route: to.Route}, allowed, trigger, system, input)
		}
	}
}

// What this start of the workspace was for, which only its environment says.
func init() { agentKeeper.booked.Store(bookedFrom(os.Getenv(startEnv))) }

// HandleOpen is POST /assistant/main. Only the Control Plane calls it, with its own facts; a POST
// because the first call of a day writes that day's summary. Only one with the member's mark can have
// a model write it.
func HandleOpen(w http.ResponseWriter, r *http.Request) { handleOpen(w, r, agentKeeper) }

func handleOpen(w http.ResponseWriter, r *http.Request, k *Keeper) {
	var in Handed
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHanded))
	if err != nil || json.Unmarshal(body, &in) != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	_, err = memberorigin.Verify(r, body)
	in.signed = err == nil
	if len(in.Refresh) > maxPress {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "refresh is too long")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), assistfacts.CollectTimeout)
	defer cancel()
	// Until the switches were heard, opening the view writes by a model for a press alone.
	if !k.mayStart(ctx) && in.Refresh == "" {
		in.signed = false
	}
	v, err := k.Open(ctx, in)
	if err != nil {
		log.Printf("assistant: open: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "assistant_main_failed", "the Assistant's conversation could not be opened")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

// HandleRead is POST /assistant/read {"id": …}.
func HandleRead(w http.ResponseWriter, r *http.Request) { handleRead(w, r, agentKeeper) }

func handleRead(w http.ResponseWriter, r *http.Request, k *Keeper) {
	var in struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in); err != nil || in.ID == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "id is required")
		return
	}
	switch err := k.Read(in.ID); {
	case errors.Is(err, ErrUnknownMessage):
		httpx.WriteErr(w, http.StatusNotFound, "assistant_message_not_found", "no such message")
	case err != nil:
		log.Printf("assistant: read: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "assistant_main_failed", "the Assistant's conversation could not be saved")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// HandleMessage is GET /assistant/messages/{id}: one message, for a view that waits for a summary to
// be written. It collects nothing.
func HandleMessage(w http.ResponseWriter, r *http.Request) { handleMessage(w, r, agentKeeper) }

func handleMessage(w http.ResponseWriter, r *http.Request, k *Keeper) {
	switch m, err := k.Message(r.PathValue("id")); {
	case errors.Is(err, ErrUnknownMessage):
		httpx.WriteErr(w, http.StatusNotFound, "assistant_message_not_found", "no such message")
	case err != nil:
		log.Printf("assistant: message: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "assistant_main_failed", "the Assistant's conversation could not be read")
	default:
		httpx.WriteJSON(w, http.StatusOK, m)
	}
}

// HandleVoiceNow is GET /assistant/voice.
func HandleVoiceNow(w http.ResponseWriter, r *http.Request) { handleVoiceNow(w, r, agentKeeper) }

func handleVoiceNow(w http.ResponseWriter, r *http.Request, k *Keeper) {
	k.mayStart(r.Context())
	_, v := k.voiceNow()
	if v == nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "assistant_main_failed", "the Assistant's settings could not be read")
		return
	}
	if rec, err := k.load(); err == nil && len(rec.Messages) > 0 {
		v.Latest = rec.Messages[len(rec.Messages)-1].ID
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

// VoiceMaxRequest bounds a change of the Assistant's voice.
const VoiceMaxRequest = 4 << 10

// HandleVoice is POST /assistant/voice: the Console showed the first message, or the member changed
// when the Assistant writes or what it may read. Signed by the Control Plane.
func HandleVoice(w http.ResponseWriter, r *http.Request) { handleVoice(w, r, agentKeeper) }

func handleVoice(w http.ResponseWriter, r *http.Request, k *Keeper) {
	if !memberorigin.RefuseUnverified(w, r) {
		return
	}
	var in VoiceChange
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, VoiceMaxRequest)).Decode(&in); err != nil || !in.whole() {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	k.mayStart(r.Context()) // a switch held for the stopped workspace comes before this change
	v, err := k.SetVoice(in)
	if err != nil {
		log.Printf("assistant: voice: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "assistant_main_failed", "the Assistant's settings could not be saved")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

// HideMaxRequest bounds "Later" or "Not needed" on a fact.
const HideMaxRequest = 8 << 10

const maxHideKey, maxHideVersion = 4096, 512

// HandleHide is POST /assistant/hide {"key", "version", "until"}: the member's "Later" ("day"), "Not
// needed" ("change") or "Show again" ("") on one occurrence of a fact. Signed by the Control Plane, so that
// no session can hide from the member what waits.
func HandleHide(w http.ResponseWriter, r *http.Request) { handleHide(w, r, agentKeeper) }

type hideChange struct {
	Key, Version string
	Until        *string // "" shows it again, so a missing one is not taken for that
}

func (c hideChange) whole() bool {
	return c.Key != "" && c.Version != "" && len(c.Key) <= maxHideKey && len(c.Version) <= maxHideVersion &&
		c.Until != nil && slices.Contains([]string{HideDay, HideChange, HideNot}, *c.Until)
}

func handleHide(w http.ResponseWriter, r *http.Request, k *Keeper) {
	if !memberorigin.RefuseUnverified(w, r) {
		return
	}
	var in hideChange
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, HideMaxRequest)).Decode(&in); err != nil || !in.whole() {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "key, version and until (day, change or empty) are required")
		return
	}
	hidden, err := k.Hide(in.Key, in.Version, *in.Until)
	if err != nil {
		log.Printf("assistant: hide: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "assistant_main_failed", "this could not be saved")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, struct {
		Hidden []Hidden `json:"hidden"`
	}{hidden})
}

// StartMaxRequest bounds a press.
const StartMaxRequest = 64 << 10

// HandleStart is POST /assistant/start: the member's press on "Start", signed by the Control Plane.
func HandleStart(w http.ResponseWriter, r *http.Request) { handleStart(w, r, agentKeeper) }

func handleStart(w http.ResponseWriter, r *http.Request, k *Keeper) {
	if !memberorigin.RefuseUnverified(w, r) {
		return
	}
	var in Press
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, StartMaxRequest)).Decode(&in); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), assistfacts.CollectTimeout)
	defer cancel()
	out, err := k.Start(ctx, in)
	var refused *Refused
	switch {
	case err == nil:
		httpx.WriteJSON(w, http.StatusOK, out)
	case errors.Is(err, ErrBadPress):
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", err.Error())
	case errors.Is(err, ErrStale):
		httpx.WriteErr(w, http.StatusConflict, "assistant_start_stale", err.Error())
	case errors.Is(err, ErrStarting):
		httpx.WriteErr(w, http.StatusConflict, "assistant_start_in_progress", err.Error())
	case errors.Is(err, ErrUnknown):
		httpx.WriteErr(w, http.StatusConflict, "assistant_start_unknown", err.Error())
	case errors.As(err, &refused):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(refused.Status)
		_, _ = w.Write(refused.Body)
	default:
		log.Printf("assistant: start: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "assistant_main_failed", "the work could not be started")
	}
}

// AnswerMaxRequest bounds a press on an option, which carries the whole question.
const AnswerMaxRequest = 64 << 10

// HandleAnswer is POST /assistant/answer: the member's press on an option of a question, signed by the
// Control Plane.
func HandleAnswer(w http.ResponseWriter, r *http.Request) { handleAnswer(w, r, agentKeeper) }

func handleAnswer(w http.ResponseWriter, r *http.Request, k *Keeper) {
	if !memberorigin.RefuseUnverified(w, r) {
		return
	}
	var in AnswerPress
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, AnswerMaxRequest)).Decode(&in); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	out, err := k.Answer(r.Context(), in)
	switch {
	case err == nil:
		httpx.WriteJSON(w, http.StatusOK, out)
	case errors.Is(err, ErrBadAnswer):
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", err.Error())
	case errors.Is(err, ErrGiven):
		httpx.WriteErr(w, http.StatusConflict, "assistant_answer_given", err.Error())
	case errors.Is(err, sessionx.ErrAskStale):
		httpx.WriteErr(w, http.StatusConflict, "assistant_answer_stale", err.Error())
	case errors.Is(err, sessionx.ErrAskRefused):
		httpx.WriteErr(w, http.StatusConflict, "assistant_answer_refused", err.Error())
	default:
		log.Printf("assistant: answer: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "assistant_main_failed", "the answer could not be sent")
	}
}

// HandleDraft is GET /assistant/drafts/{message}/{key}: what the launch dialog opens with, refused
// once what it was made from has changed.
func HandleDraft(w http.ResponseWriter, r *http.Request) { handleDraft(w, r, agentKeeper) }

func handleDraft(w http.ResponseWriter, r *http.Request, k *Keeper) {
	switch d, err := k.Draft(r.PathValue("message"), r.PathValue("key")); {
	case errors.Is(err, ErrUnknownMessage):
		httpx.WriteErr(w, http.StatusNotFound, "assistant_message_not_found", "no such proposal")
	case errors.Is(err, ErrLapsed):
		httpx.WriteErr(w, http.StatusConflict, "assistant_draft_lapsed", "what this draft was made from has changed")
	case err != nil:
		log.Printf("assistant: draft: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "assistant_main_failed", "the draft could not be read")
	default:
		httpx.WriteJSON(w, http.StatusOK, d)
	}
}
