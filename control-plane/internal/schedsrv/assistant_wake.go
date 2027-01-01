package schedsrv

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The Assistant's daily summary in a stopped workspace (ADR 0159 decisions 5 and 12). The Agent writes
// the summary by its own clock, so all the Control Plane does is start the workspace for it, and only
// for a member who allowed that. The tick's reading of the bookings is a hint that takes nothing: one
// commit, on the row and the clock as they are at that moment, takes the date, immediately before the
// runtime starts. So two replicas, or a restart in between, start at most once for a date, and a date
// that was missed is not made up.

// assistantWakeFor is how long after the booked instant a start still serves: the Agent writes within
// it (morningFor in workspace/agent/internal/assistmain).
const assistantWakeFor = time.Hour

// StartEnv tells the Agent of a workspace that this start of it is for the summary of a date, under a
// version: "2027-01-02/3". It lives as long as the start does, so a start by the member carries none.
const StartEnv = "AF_ASSISTANT_START"

func (f *WakeFirer) clock() time.Time {
	if f.Clock != nil {
		return f.Clock()
	}
	return time.Now()
}

// summaryStart is the first instant at which the clock of at's zone has reached hour on at's date, as
// summaryStart in workspace/agent/internal/assistmain: the two must agree, or a workspace is started
// at an hour when its Agent writes nothing.
func summaryStart(at time.Time, hour int) time.Time {
	wall := time.Date(at.Year(), at.Month(), at.Day(), hour, 0, 0, 0, time.UTC)
	for t := wall.Add(-48 * time.Hour).In(at.Location()); ; {
		_, end := t.ZoneBounds()
		_, offset := t.Zone()
		start := wall.Add(-time.Duration(offset) * time.Second).In(at.Location())
		if start.Before(t) {
			start = t
		}
		if end.IsZero() || start.Before(end) {
			return start
		}
		if !end.After(t) {
			end = t.Add(time.Hour)
		}
		t = end
	}
}

// bookAssistantWake is the next start after lastDay whose time has not passed at now: the instant and
// the local date, both "" when the zone or the hour is not usable. A date on which the clock jumps from
// before the hour into the next date has none.
func bookAssistantWake(now time.Time, hour int, zone, lastDay string) (nextRun, day string) {
	loc, err := time.LoadLocation(zone)
	if err != nil || zone == "" || hour < 0 || hour > 23 {
		return "", ""
	}
	local := now.In(loc)
	for i := range 5 {
		// Noon, which every date has.
		d := time.Date(local.Year(), local.Month(), local.Day()+i, 12, 0, 0, 0, loc)
		date := d.Format(time.DateOnly)
		start := summaryStart(d, hour)
		if date <= lastDay || start.Format(time.DateOnly) != date || !now.Before(start.Add(assistantWakeFor)) {
			continue
		}
		return start.UTC().Format(time.RFC3339), date
	}
	return "", ""
}

// changeAssistantWake applies change to the member's row and books anew, with a version of its own.
// create: a member without a row gets one, else nothing is written for them. found reports a row.
func changeAssistantWake(ctx context.Context, st store.AssistantWakeStore, membershipID string, now time.Time, create bool, change func(*store.AssistantWake)) (store.AssistantWake, bool, error) {
	var w store.AssistantWake
	for range 5 {
		old, found, err := st.AssistantWakeOf(ctx, membershipID)
		if err != nil || !found && !create {
			return store.AssistantWake{}, false, err
		}
		w = old
		w.MembershipID = membershipID
		change(&w)
		if found && w == old {
			return w, true, nil
		}
		w.Version = old.Version + 1
		w.NextRun, w.NextDay = bookAssistantWake(now, w.Hour, w.Zone, old.LastDay)
		ok, err := st.SaveAssistantWake(ctx, w, old.Version)
		if err != nil {
			return store.AssistantWake{}, false, err
		}
		if ok {
			return w, true, nil
		}
	}
	return store.AssistantWake{}, false, errAssistantWakeBusy
}

// AssistantWakes are the starts that are due at now, for the tick to run beside its fires.
func (f *WakeFirer) AssistantWakes(ctx context.Context, now time.Time) (out []func(context.Context)) {
	due, err := f.cp.Store().DueAssistantWakes(ctx, now.UTC().Format(time.RFC3339))
	if err != nil {
		log.Printf("scheduler: list the Assistant's starts: %v", err)
		return nil
	}
	for _, w := range due {
		out = append(out, func(ctx context.Context) { f.assistantWake(ctx, w, now) })
	}
	unread, err := f.cp.Store().UnreadAssistantZones(ctx, now.UTC().Format(time.RFC3339))
	if err != nil {
		log.Printf("scheduler: list the Assistant's unread time zones: %v", err)
		return out
	}
	for _, w := range unread {
		out = append(out, func(ctx context.Context) { f.readAssistantZone(ctx, w) })
	}
	return out
}

// readAssistantZone books anew for a time zone that could not be read when it changed, once the
// workspace runs again.
func (f *WakeFirer) readAssistantZone(ctx context.Context, w store.AssistantWake) {
	membershipID := w.MembershipID
	identityID, ok, err := f.cp.Store().IdentityIDForMembership(ctx, membershipID)
	if err != nil || !ok {
		return
	}
	res, aerr := f.cp.Resolve(ctx, identityID, membershipID)
	if aerr != nil || res.RT.State(ctx) != "running" {
		return
	}
	s := AssistantSwitches{Store: f.cp.Store(), Client: f.cp.AgentClient(), Now: time.Now}
	if s.FollowZone(ctx, membershipID, AssistantAgent{RT: res.RT}) && w.ZoneHold != "" {
		if err := f.cp.Store().ReleaseAssistantZone(ctx, membershipID, w.ZoneHold); err != nil {
			log.Printf("scheduler: the time zone of %s: %v", membershipID, err)
		}
	}
}

func (f *WakeFirer) assistantWake(ctx context.Context, w store.AssistantWake, now time.Time) {
	slot, err := time.Parse(time.RFC3339, w.NextRun)
	if err != nil || w.NextDay <= w.LastDay || !now.Before(slot.Add(assistantWakeFor)) {
		nextRun, nextDay := bookAssistantWake(now, w.Hour, w.Zone, w.LastDay)
		if err := f.cp.Store().RebookAssistantWake(ctx, w, nextRun, nextDay); err != nil {
			log.Printf("scheduler: book the Assistant's start of %s anew: %v", w.MembershipID, err)
		}
		return
	}
	if err := f.startForSummary(ctx, w); err != nil {
		log.Printf("scheduler: the Assistant's summary of %s for %s: %s", w.NextDay, w.MembershipID, err.Message)
	}
}

// commitAssistantStart takes the date of the booking w if, now, everything it was made under still
// stands: the permission, no pause, the version, a time zone that was read, and the date's hour.
func (f *WakeFirer) commitAssistantStart(ctx context.Context, w store.AssistantWake) (bool, error) {
	return f.cp.Store().CommitAssistantStart(ctx, w.MembershipID, func(row store.AssistantWake) (string, string, bool) {
		now := f.clock()
		run, day := bookAssistantWake(now, row.Hour, row.Zone, row.LastDay)
		due, err := time.Parse(time.RFC3339, run)
		if !row.Wake || row.Paused || row.Version != w.Version || row.ZoneSeq != row.ZoneRead ||
			err != nil || day != w.NextDay || run != row.NextRun || now.Before(due) {
			return "", "", false
		}
		nextRun, nextDay := bookAssistantWake(now, row.Hour, row.Zone, day)
		return nextRun, nextDay, true
	})
}

// startForSummary starts the workspace of w if it is stopped, and tells its Agent the date and the
// version. A running one is told as well: one that an earlier summary started writes only what it is told.
func (f *WakeFirer) startForSummary(ctx context.Context, w store.AssistantWake) *APIError {
	identityID, ok, err := f.cp.Store().IdentityIDForMembership(ctx, w.MembershipID)
	if err != nil {
		return internalErr(err)
	}
	if !ok {
		return nil // the membership is gone
	}
	res, aerr := f.cp.Resolve(ctx, identityID, w.MembershipID)
	if aerr != nil {
		return aerr
	}
	release, err := f.cp.TrackConnection(ctx, res.WS.ID)
	if err != nil {
		return internalErr(err)
	}
	f.ScheduleRelease(release)
	committed := false
	if res.RT.State(ctx) != "running" {
		// Read by the Agent of this start, and of no other.
		env := []string{fmt.Sprintf("%s=%s/%d", StartEnv, w.NextDay, w.Version)}
		aerr = f.cp.StartUnattendedDecided(ctx, res, env, func(ctx context.Context) *APIError {
			ok, err := f.commitAssistantStart(ctx, w)
			if err != nil {
				return internalErr(err)
			}
			if !ok {
				return &APIError{Status: http.StatusConflict, Code: codeWakeBookingInactive, Message: "what it was booked under no longer stands"}
			}
			committed = true
			return nil
		})
		// A start that failed before the commit took nothing: a later tick of the hour tries again.
		if aerr != nil && !committed {
			return aerr
		}
	}
	// As a schedule's fire: a start can report a failure and come up.
	if err := f.AwaitAgentReady(ctx, res.RT); err != nil {
		if aerr != nil {
			return aerr
		}
		return internalErr(err)
	}
	if !committed {
		// Running already, or started by another meanwhile.
		ok, err := f.commitAssistantStart(ctx, w)
		if err != nil {
			return internalErr(err)
		}
		if !ok {
			return nil
		}
	}
	return f.tellSummaryRun(ctx, res, w)
}

// summaryRun is the body of the Agent's POST /assistant/summary-run: the date and the version, and
// nothing else.
type summaryRun struct {
	Date    string `json:"date"`
	Version int64  `json:"version"`
}

// summaryRunReply is what the Agent answers to POST /assistant/summary-run.
type summaryRunReply struct {
	Accepted bool   `json:"accepted"`
	Zone     string `json:"zone"`
}

func (f *WakeFirer) tellSummaryRun(ctx context.Context, res *Workspace, w store.AssistantWake) *APIError {
	body, _ := json.Marshal(summaryRun{w.NextDay, w.Version})
	raw, status, err := f.agentReq(ctx, res.RT, http.MethodPost, "/assistant/summary-run", body)
	if err != nil {
		return internalErr(err)
	}
	var reply summaryRunReply
	switch {
	case status == http.StatusNotFound:
		// An Agent from before this would be started day after day for nothing.
		// Only the permission this start was made under: a newer one is another matter.
		_, _, err := changeAssistantWake(ctx, f.cp.Store(), w.MembershipID, time.Now(), false, func(x *store.AssistantWake) {
			if x.Version == w.Version {
				x.Wake = false
			}
		})
		if err != nil {
			return internalErr(err)
		}
		return &APIError{Status: status, Code: "assistant_wake_unsupported", Message: "the workspace's Agent cannot be started for this: the permission is withdrawn"}
	case status != http.StatusOK || json.Unmarshal(raw, &reply) != nil:
		return &APIError{Status: http.StatusBadGateway, Code: "agent_unavailable", Message: "the Agent did not take the run"}
	}
	// The zone the Agent goes by, which the next booking follows. A reply that arrives after a change says
	// nothing about what stands now.
	if reply.Zone != "" {
		_, _, err := changeAssistantWake(ctx, f.cp.Store(), w.MembershipID, time.Now(), false, func(x *store.AssistantWake) {
			if x.Version == w.Version {
				x.Zone = reply.Zone
			}
		})
		if err != nil {
			return internalErr(err)
		}
	}
	return nil
}
