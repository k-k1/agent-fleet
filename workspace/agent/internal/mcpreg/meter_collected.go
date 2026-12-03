package mcpreg

// The CP's stored totals handed back after a pull (ADR 0149 decision 5, restored-store
// detection). Sent counts only grow, so a stored total above what this Agent reported means its
// store went back: an older copy was restored, or a record was lost. The CP sends only the date x
// definition pairs the report came in below, and each makes that definition partial on that date
// here; on the open date a limited definition then refuses calls until the next one.
//
// The pair is marked whatever the counter holds now: calls made after the report may have
// brought it back above the CP's total without the missing calls being counted. A date this
// counter holds no record for, within its window, is lost and partial for every definition.

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
)

// MeterCollected is the body of PUT /workspace/mcp-calls/collected (the CP's mcpcalls.Collected).
type MeterCollected struct {
	// Run is the Agent run whose report the CP answers. The store is the same across runs, so
	// another run's answer is applied all the same.
	Run  string              `json:"run"`
	Days []MeterCollectedDay `json:"days"`
}

// MeterCollectedDay is one date's stored totals above the report.
type MeterCollectedDay struct {
	Date string              `json:"date"`
	Defs []MeterCollectedDef `json:"defs"`
}

// MeterCollectedDef is one tenant definition's stored sent count on one date.
type MeterCollectedDef struct {
	ID   string `json:"id"`
	Sent int64  `json:"sent"`
}

// MeterCollectedAnswer says how many dates the hand-back changed.
type MeterCollectedAnswer struct {
	Marked int `json:"marked"`
}

// meterCollectedMax bounds the body: the CP's largest report is 200 dates of 500 definitions.
const meterCollectedMax = 8 << 20

// applyCollected marks every date x definition of c partial and reports how many dates changed. A
// date after the open date or before the window is ignored: the counter admits nothing under the
// first and keeps nothing of the second.
func (m *meterStore) applyCollected(c MeterCollected) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sealed {
		return 0, errMeterOff
	}
	m.flushDirtyLocked()
	window := dateAdd(m.open, -meterRetention)
	marked := 0
	for _, cd := range c.Days {
		if !validDate(cd.Date) || cd.Date > m.open || cd.Date < window {
			continue
		}
		var ids []string
		for _, def := range cd.Defs {
			if def.ID != "" && def.Sent > 0 {
				ids = append(ids, def.ID)
			}
		}
		if len(ids) == 0 {
			continue
		}
		if m.days[cd.Date] == nil {
			if _, err := m.readDay(cd.Date); errors.Is(err, os.ErrNotExist) {
				// The CP collected calls on a date this counter has no record of.
				m.markLostLocked(cd.Date)
				marked++
				continue
			}
		}
		d := m.dayLocked(cd.Date)
		changed := false
		for _, id := range ids {
			if !d.partialFor(id) {
				dd := d.def(id, "")
				if dd.Origin == "" {
					dd.Origin = OriginTenant
				}
				dd.Partial = true
				changed = true
			}
		}
		if changed {
			m.unendLocked(d)
			m.writeLocked(d, "")
			marked++
		}
		m.evictLocked(cd.Date)
	}
	return marked, nil
}

// HandleMeterCollected (PUT /workspace/mcp-calls/collected) takes the CP's stored totals that a
// report came in below. CP-only, like GET /workspace/mcp-calls. A caller in the workspace that
// holds the Agent token can only make its own counts more conservative with it.
func HandleMeterCollected(w http.ResponseWriter, r *http.Request) {
	var c MeterCollected
	if err := json.NewDecoder(io.LimitReader(r.Body, meterCollectedMax)).Decode(&c); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	m := meterCur.Load()
	if m == nil {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "meter_off", errMeterOff.Error())
		return
	}
	n, err := m.applyCollected(c)
	if err != nil {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "meter_off", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, MeterCollectedAnswer{Marked: n})
}
