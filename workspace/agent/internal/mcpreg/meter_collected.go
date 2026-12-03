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
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
)

// MeterCollected is the body of PUT /workspace/mcp-calls/collected (the CP's mcpcalls.Collected).
type MeterCollected struct {
	// Run is the Agent run whose report the CP answers. The store is the same across runs, so
	// another run's answer is applied all the same, except for Owed.
	Run  string              `json:"run"`
	Days []MeterCollectedDay `json:"days"`
	// Owed are dates before the report's window that the report carried closed and the CP has
	// stored (meterOwed.confirmed). A CP that predates it sends none.
	Owed []string `json:"owed,omitempty"`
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

// MeterCollectedAnswer says how many dates the hand-back changed, and what this counter holds
// partial for each date it took: the CP stores the same, since a date this counter drops from its
// window before its next report would otherwise never reach it.
type MeterCollectedAnswer struct {
	Marked int                   `json:"marked"`
	Taken  []MeterCollectedTaken `json:"taken"`
}

// MeterCollectedTaken is one date the hand-back named that this counter keeps: the definitions it
// holds partial there, and All when the whole date is (its record was lost). A date outside the
// window or after the open date is not taken, and a retry answers the same as the first try.
type MeterCollectedTaken struct {
	Date string   `json:"date"`
	IDs  []string `json:"ids"`
	All  bool     `json:"all,omitempty"`
}

// meterCollectedMax bounds the body, and meterCollectedDays / meterCollectedDefs / meterCollectedID
// what it may name: the CP's largest report is 200 dates of 500 definitions.
const (
	meterCollectedMax  = 8 << 20
	meterCollectedDays = 200
	meterCollectedDefs = 500
	meterCollectedID   = 256
)

// errCollectedUnsaved is a hand-back whose marks could not all be written: they stay in memory,
// are written again with the dirty records, and the CP sends the hand-back again.
var errCollectedUnsaved = errors.New("the MCP call counter could not be written; try again")

// check refuses a hand-back this counter cannot take as a whole, before the meter's lock: one
// date named twice would make it write the same record again for each.
func (c MeterCollected) check() error {
	if len(c.Days) > meterCollectedDays || len(c.Owed) > meterCollectedDays {
		return errors.New("too many dates")
	}
	seen := make(map[string]bool, len(c.Days))
	for _, cd := range c.Days {
		if seen[cd.Date] {
			return fmt.Errorf("date %q is named twice", cd.Date)
		}
		seen[cd.Date] = true
		if len(cd.Defs) > meterCollectedDefs {
			return errors.New("too many definitions")
		}
		for _, def := range cd.Defs {
			if len(def.ID) > meterCollectedID {
				return errors.New("a definition id is too long")
			}
		}
	}
	return nil
}

// applyCollected marks every date x definition of c partial and answers how many dates changed and
// what it took. A
// date after the open date or before the window is ignored: the counter admits nothing under the
// first and keeps nothing of the second. A changed date is sent again (resend): the CP's cursor may
// already be past it. A mark that cannot be written is kept in memory as dirty and answered with
// errCollectedUnsaved; it never marks more than c names.
func (m *meterStore) applyCollected(c MeterCollected) (MeterCollectedAnswer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ans := MeterCollectedAnswer{Taken: []MeterCollectedTaken{}}
	if m.sealed {
		return ans, errMeterOff
	}
	m.flushDirtyLocked()
	if c.Run == m.run {
		m.confirmOwedLocked(c.Owed)
	}
	window := dateAdd(m.open, -meterRetention)
	marked := 0
	var unsaved bool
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
		lost := false
		if m.days[cd.Date] == nil {
			// The CP collected calls on a date this counter has no record of.
			_, err := m.readDay(cd.Date)
			lost = errors.Is(err, os.ErrNotExist)
		}
		d := m.dayLocked(cd.Date)
		changed := false
		if lost {
			d.markAll()
			changed = true
		}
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
		if changed || m.dirty[cd.Date] {
			if changed {
				m.unendLocked(d)
				m.resend[cd.Date] = true
				marked++
			}
			if !m.persistLocked(d) {
				unsaved = true
			}
		}
		ans.Taken = append(ans.Taken, MeterCollectedTaken{Date: cd.Date, IDs: ids, All: d.PartialAll && len(d.Exact) == 0})
		m.evictLocked(cd.Date)
	}
	ans.Marked = marked
	if unsaved {
		return ans, errCollectedUnsaved
	}
	return ans, nil
}

// confirmOwedLocked takes the CP's word that it stored the final state of the owed dates it names:
// each is then dropped meterOwedDays after it closed. Only a closed one is taken, since the CP
// names only dates a report carried closed, and only from an answer to this run's report: an owed
// date's final state does not change after it closes within a run, but a restart may change it
// and owe it again, unconfirmed, after the report the answer is about.
func (m *meterStore) confirmOwedLocked(dates []string) {
	for _, date := range dates {
		// A date whose original record is not read yet was reported from what this run holds
		// alone (it is not reported at all: owedReportLocked), so no answer is about its state.
		if o := m.owed[date]; o != nil && o.closed != "" && !o.confirmed && !m.unread[date] {
			o.confirmed = true
			m.syncOwedLocked(date)
		}
	}
}

// HandleMeterCollected (PUT /workspace/mcp-calls/collected) takes the CP's stored totals that a
// report came in below. CP-only, like GET /workspace/mcp-calls. A caller in the workspace that
// holds the Agent token can only make its own counts more conservative with it.
func HandleMeterCollected(w http.ResponseWriter, r *http.Request) {
	var c MeterCollected
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, meterCollectedMax))
	if err := dec.Decode(&c); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	if err := c.check(); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	m := meterCur.Load()
	if m == nil {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "meter_off", errMeterOff.Error())
		return
	}
	ans, err := m.applyCollected(c)
	if err != nil {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "meter_off", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ans)
}
