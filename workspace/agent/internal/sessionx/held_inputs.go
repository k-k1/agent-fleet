package sessionx

// Operator and scheduled prompts held in a Managed session's queue (#1257). The queue keeps
// them across a stop (agents/heldpeers.go); this is where one that goes without running is
// accounted for: its instruction row is reported as not run (chatx), and its scheduled run is
// recorded as not executed on the Control Plane, which had recorded it as fired when the queue
// accepted it.

import (
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// scheduleRefOf is the scheduled run a send belongs to: only a schedule source names one.
func scheduleRefOf(source, id, slot string) agents.ScheduleRef {
	if scheduleInjectionSource(source) == "" || id == "" {
		return agents.ScheduleRef{}
	}
	if _, err := time.Parse(time.RFC3339, slot); err != nil {
		slot = ""
	}
	return agents.ScheduleRef{ID: id, Slot: slot}
}

// scheduleDeliveryOf is the delivery a scheduled send asked for (#1560), completed with the
// run's identity, or nil: only a schedule source names one, and without it the run is handled
// exactly as before delivery targets existed.
func scheduleDeliveryOf(source, id, slot string, d *chatx.ScheduleDelivery) *chatx.ScheduleDelivery {
	ref := scheduleRefOf(source, id, slot)
	if d == nil || ref.ID == "" {
		return nil
	}
	c := *d
	c.ScheduleID, c.Slot = ref.ID, ref.Slot
	return &c
}

// InstallHeldDropHook routes held operator and scheduled prompts that are dropped before they
// ran to their reports. Called once at boot, before anything is queued and before SweepHeld,
// whose drops it must see.
func InstallHeldDropHook() {
	agents.OnHeldDropped = noteHeldDropped
	agents.QueuedTurnGate = queuedTurnAllowed
}

// queuedTurnAllowed is agents.QueuedTurnGate: a queued input becomes a turn only while the
// credential policy would leave the session running (runningPolicyRefusal, the sweep's own
// judgement, read from the stored meta without resolving any credential: it runs under a
// driver's handle lock).
func queuedTurnAllowed(name string) bool {
	m, ok := session.ReadMeta(name)
	return !ok || runningPolicyRefusal(m) == nil
}

// noteHeldDropped runs under a driver's handle lock: the ledger write is local, and the
// Control Plane call goes on its own goroutine.
func noteHeldDropped(d agents.HeldDrop) {
	chatx.MarkInstrNotRun(d.Session, d.Instr, d.Reason)
	// A retry can be abandoned after the original started. The schedule's fired
	// record stays until there is evidence the run did not execute.
	if d.Schedule.ID == "" || d.Reason == agents.DropDeliveryUnconfirmed {
		return
	}
	scheduleNotRuns.Add(1)
	go func() {
		defer scheduleNotRuns.Done()
		recordScheduleNotRunFn(d)
	}()
}

// scheduleNotRuns counts the in-flight Control Plane calls, so a test can wait for them.
var scheduleNotRuns sync.WaitGroup

// recordScheduleNotRunFn is recordScheduleNotRun behind a seam: tests must not reach a CP.
var recordScheduleNotRunFn = recordScheduleNotRun

// scheduleNotRunWaits are the pauses between the tries. The scheduler writes the history of a run only
// once all of its requests are through, and a prompt can be dropped before that.
var scheduleNotRunWaits = []time.Duration{time.Second, 4 * time.Second, 15 * time.Second, 40 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute}

// recordScheduleNotRun asks the Control Plane to mark the run as not executed. What fails to the end
// is logged only: the run history then keeps "fired".
func recordScheduleNotRun(d agents.HeldDrop) {
	body, _ := json.Marshal(map[string]string{
		"session": d.Session, "slot": d.Schedule.Slot, "reason": d.Reason,
	})
	for try := 0; ; try++ {
		_, err := mcpx.CPScheduleDo("POST", "/internal/schedules/"+url.PathEscape(d.Schedule.ID)+"/runs/not-executed", body)
		if err == nil {
			return
		}
		var refused *mcpx.CPScheduleError
		again := !errors.As(err, &refused) || refused.Status >= 500 || strings.Contains(refused.Body, `"run_not_found"`)
		if !again || try == len(scheduleNotRunWaits) || !mcpx.CPSchedulesConfigured() {
			log.Printf("held input: %s: record schedule %s run %s as not executed: %v",
				d.Session, d.Schedule.ID, d.Schedule.Slot, err)
			return
		}
		time.Sleep(scheduleNotRunWaits[try])
	}
}
