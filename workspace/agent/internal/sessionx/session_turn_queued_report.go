package sessionx

import (
	"errors"
	"log"
	"net/http"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

type queuedReportSteerResponse struct {
	Accepted bool `json:"accepted"`
}

func handleQueuedReportSteer(w http.ResponseWriter, d agents.Driver, meta session.Meta, req turnReq) {
	if req.ID == "" || req.TurnID == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "missing_id", "id and turn_id are required to deliver a queued report")
		return
	}
	var steerer agents.QueuedReportSteerer
	if live, ok := d.(agents.LiveHandles); ok {
		h, _ := live.LiveHandle(meta)
		steerer, _ = h.(agents.QueuedReportSteerer)
	}
	if steerer == nil {
		httpx.WriteErr(w, http.StatusConflict, "queued_steer_unavailable", agents.ErrQueuedSteerUnavailable.Error())
		return
	}
	// Codex's ModalProbe looks for Terminal UI. Also check the persisted pending
	// cards, even on Managed sessions, before delivering any queued input.
	sid := session.UUID(meta.Dir, meta.Name)
	st, _ := status.Read(sid)
	if blocked := blockingState(effectiveModal(sid, st.State)); blocked != "" {
		writeBlockedErr(w, blocked, meta.Kind)
		return
	}
	if authBlockedFor(meta) {
		writeBlockedErr(w, agents.StateAuth, meta.Kind)
		return
	}
	accepted, err := steerer.SteerQueuedReport(req.ID, req.TurnID)
	switch {
	case err == nil:
		notePersonAct(meta.Name)
		httpx.WriteJSON(w, http.StatusOK, queuedReportSteerResponse{Accepted: accepted})
	case errors.Is(err, agents.ErrQueuedReportDeclined):
		notePersonAct(meta.Name)
		httpx.WriteErr(w, http.StatusConflict, "queued_report_declined", err.Error())
	case errors.Is(err, agents.ErrQuestionPending):
		writeBlockedErr(w, "question", meta.Kind)
	case errors.Is(err, agents.ErrNotQueued):
		httpx.WriteErr(w, http.StatusNotFound, "not_queued", "no such queued input")
	case errors.Is(err, agents.ErrAlreadyStarted):
		httpx.WriteErr(w, http.StatusConflict, "already_started", err.Error())
	case errors.Is(err, agents.ErrNotChildReport), errors.Is(err, agents.ErrQueuedSteerUnavailable):
		httpx.WriteErr(w, http.StatusConflict, "queued_steer_unavailable", err.Error())
	default:
		writeRuntimeErr(w, err)
	}
}

func handleDeclinedReportRequeue(w http.ResponseWriter, d agents.Driver, meta session.Meta, req turnReq) {
	if req.ID == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "missing_id", "id is required to requeue a declined report")
		return
	}
	var requeuer agents.DeclinedReportRequeuer
	if live, ok := d.(agents.LiveHandles); ok {
		h, _ := live.LiveHandle(meta)
		requeuer, _ = h.(agents.DeclinedReportRequeuer)
	}
	if requeuer == nil {
		httpx.WriteErr(w, http.StatusNotFound, "not_queued", "no such parked report")
		return
	}
	err := requeuer.RequeueDeclinedReport(req.ID)
	switch {
	case errors.Is(err, agents.ErrNotQueued):
		httpx.WriteErr(w, http.StatusNotFound, "not_queued", "no such parked report")
	case errors.Is(err, agents.ErrAlreadyStarted):
		httpx.WriteErr(w, http.StatusConflict, "already_started", err.Error())
	case err != nil:
		log.Printf("codex managed: requeue declined report %q in %s: %v", req.ID, meta.Name, err)
		httpx.WriteErr(w, http.StatusConflict, "queued_report_requeue_failed", "the declined report could not return to the queue")
	default:
		notePersonAct(meta.Name)
		writeTurnSent(w, meta.Name, req, true)
	}
}
