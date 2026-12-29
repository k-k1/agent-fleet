package assistmain

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

// maxHanded bounds the Control Plane's half of the facts.
const maxHanded = 4 << 20

var agentKeeper = &Keeper{Path: recordPath, Seed: seedPath, Now: time.Now, Collect: assistfacts.Collect,
	Launch: sessionx.LaunchLikeOf, Create: sessionx.CreateLike, Sight: sessionx.ThreadOf, Over: assistfacts.NewLedger().Over,
	Reply: sessionx.AnswerAsk}

// HandleOpen is POST /assistant/main. Only the Control Plane calls it, with its own facts; a POST
// because the first call of a day writes that day's summary.
func HandleOpen(w http.ResponseWriter, r *http.Request) { handleOpen(w, r, agentKeeper) }

func handleOpen(w http.ResponseWriter, r *http.Request, k *Keeper) {
	var in Handed
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxHanded)).Decode(&in); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), assistfacts.CollectTimeout)
	defer cancel()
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
