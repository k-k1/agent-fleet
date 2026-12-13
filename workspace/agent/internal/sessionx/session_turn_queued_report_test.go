package sessionx

import (
	"net/http"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

type queuedReportTestHandle struct {
	agents.ThreadHandle
	calls    int
	requeues int
	accepted bool
	err      error
}

func (h *queuedReportTestHandle) RequeueDeclinedReport(id string) error {
	if id != "report" {
		return agents.ErrNotQueued
	}
	h.requeues++
	return h.err
}

func (h *queuedReportTestHandle) SteerQueuedReport(id, turnID string) (bool, error) {
	if id != "report" || turnID != "turn_1" {
		return false, agents.ErrQueuedSteerUnavailable
	}
	h.calls++
	return h.accepted, h.err
}

type queuedReportTestDriver struct {
	agents.Driver
	h agents.ThreadHandle
}

func (d *queuedReportTestDriver) LiveHandle(session.Meta) (agents.ThreadHandle, bool) {
	return d.h, d.h != nil
}

func TestQueuedReportTurnOperation(t *testing.T) {
	useStopWire(t)
	d := &queuedReportTestDriver{}
	prev := managedDrivers[session.KindCodex]
	managedDrivers[session.KindCodex] = d
	t.Cleanup(func() { managedDrivers[session.KindCodex] = prev })
	meta := session.Meta{Name: "report-parent", Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged}
	session.WriteMeta(meta)

	const body = `{"op":"steer_queued_report","id":"report","turn_id":"turn_1","prompt":"ignored"}`
	check := func(body string, code int, text string) {
		t.Helper()
		rec := postTurn(t, meta.Name, body)
		if rec.Code != code || !strings.Contains(rec.Body.String(), text) {
			t.Fatalf("status = %d, body = %s, want %d with %q", rec.Code, rec.Body.String(), code, text)
		}
	}
	check(body, http.StatusConflict, "queued_steer_unavailable")
	check(`{"op":"steer_queued_report","id":"report"}`, http.StatusBadRequest, "missing_id")
	h := &queuedReportTestHandle{accepted: true}
	d.h = h
	sid := session.UUID(meta.Dir, meta.Name)
	for _, state := range []string{"question", "plan", "permission"} {
		status.Persist(sid, state)
		check(body, http.StatusConflict, state+"_pending")
	}
	if h.calls != 0 {
		t.Fatal("a queued report reached the driver during a pending interaction")
	}
	status.Persist(sid, "working")
	check(body, http.StatusOK, `"accepted":true`)
	h.accepted = false
	check(body, http.StatusOK, `"accepted":false`)
	h.err = agents.ErrDeliveryUnconfirmed
	check(body, http.StatusBadGateway, "delivery_unconfirmed")
	h.err = agents.ErrQueuedReportDeclined
	check(body, http.StatusConflict, "queued_report_declined")

	const recover = `{"op":"requeue_declined_report","id":"report"}`
	check(`{"op":"requeue_declined_report"}`, http.StatusBadRequest, "missing_id")
	check(`{"op":"requeue_declined_report","id":"stale"}`, http.StatusNotFound, "not_queued")
	check(recover, http.StatusConflict, "queued_report_requeue_failed")
	h.err = nil
	check(recover, http.StatusOK, "requeue_declined_report")
	if h.requeues != 2 {
		t.Fatalf("manual recovery calls = %d, want 2", h.requeues)
	}
}
