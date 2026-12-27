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
)

// maxHanded bounds the Control Plane's half of the facts.
const maxHanded = 4 << 20

var agentKeeper = &Keeper{Path: recordPath, Now: time.Now, Collect: assistfacts.Collect}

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
