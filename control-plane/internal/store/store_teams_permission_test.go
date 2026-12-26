package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
)

const teamsTestSlot = "2026-12-22T09:00:00Z"

type teamsEnv struct {
	t        *testing.T
	st       *SQL
	ctx      context.Context
	tenant   string
	mid, sid string
	now      time.Time
}

// eachTeamsDialect runs f on both databases, on a member with a daily schedule and a Teams app that
// allows posts without a card.
func eachTeamsDialect(t *testing.T, f func(e *teamsEnv)) {
	t.Helper()
	run := func(t *testing.T, st *SQL) {
		e := &teamsEnv{t: t, st: st, ctx: context.Background(), sid: "sch_1", now: time.Date(2026, 12, 22, 9, 0, 5, 0, time.UTC)}
		e.must(st.Migrate(e.ctx))
		tn, err := st.CreateTenant(e.ctx, "acme", "Acme")
		e.must(err)
		id, err := st.UpsertIdentity(e.ctx, "a@example.com", "a", "")
		e.must(err)
		m, err := st.EnsureMembership(e.ctx, id.ID, tn.ID, "member")
		e.must(err)
		e.tenant, e.mid = tn.ID, m.ID
		e.app("app", "teams_post,teams_unattended")
		e.must(st.CreateSchedule(e.ctx, Schedule{ID: e.sid, MembershipID: e.mid, TenantID: tn.ID, SpecKind: "cron", Spec: "0 9 * * *",
			SpecLabel: "daily", SessionMode: "new", Prompt: "review", Enabled: true, NextRun: teamsTestSlot}))
		f(e)
	}
	t.Run("sqlite", func(t *testing.T) {
		st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		run(t, st)
	})
	t.Run("postgres", func(t *testing.T) {
		url, ok := pgtest.Schema(t)
		if !ok {
			t.Skip("set AF_TEST_DATABASE_URL to run against Postgres")
		}
		st, err := OpenPostgres(url)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		run(t, st)
	})
}

func (e *teamsEnv) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *teamsEnv) app(client, groups string) {
	e.t.Helper()
	e.must(e.st.PutTenantGitOAuth(e.ctx, TenantGitOAuth{ID: "app", TenantID: e.tenant, Provider: "teams", ClientID: client, DirectoryID: "dir", ScopeGroups: groups}))
}

func (e *teamsEnv) schedule() Schedule {
	e.t.Helper()
	sc, ok, err := e.st.GetSchedule(e.ctx, e.sid)
	if err != nil || !ok {
		e.t.Fatalf("schedule: %v %v", ok, err)
	}
	return sc
}

func (e *teamsEnv) wish(posts int) TeamsPermission {
	return TeamsPermission{ScheduleID: e.sid, MembershipID: e.mid, AccountID: "acct", AccountName: "A", ClientID: "app", DirectoryID: "dir",
		TeamID: "team", ChannelID: "chan", TeamName: "T", ChannelName: "C", PostsPerRun: posts, RunSeconds: 3600, EndsAt: e.now.Add(30 * 24 * time.Hour).Unix()}
}

func (e *teamsEnv) give(posts int) TeamsPermission {
	e.t.Helper()
	p, err := e.st.GiveTeamsPermission(e.ctx, e.wish(posts), e.schedule().Generation, e.now)
	e.must(err)
	return p
}

func (e *teamsEnv) permission() (TeamsPermission, bool) {
	e.t.Helper()
	p, ok, err := e.st.GetTeamsPermission(e.ctx, e.sid, e.mid)
	e.must(err)
	return p, ok
}

func (e *teamsEnv) open(slot string) bool {
	e.t.Helper()
	ok, err := e.st.OpenTeamsRun(e.ctx, e.schedule(), slot, e.now)
	e.must(err)
	e.must(e.st.BindTeamsRun(e.ctx, e.sid, slot, "s1"))
	return ok
}

// fired is what the scheduler does after the session started, so the next slot can open.
func (e *teamsEnv) fired(next string) {
	e.t.Helper()
	sc := e.schedule()
	_, err := e.st.RecordScheduleFire(e.ctx, e.sid, sc.Arm(), NowTS(), "fired", next, true, NowTS())
	e.must(err)
}

func (e *teamsEnv) claimOf(id, slot, root string) TeamsClaim {
	return TeamsClaim{ID: id, MembershipID: e.mid, ScheduleID: e.sid, Slot: slot, Session: "s1", AccountID: "acct", TeamID: "team", ChannelID: "chan", RootID: root}
}

func (e *teamsEnv) claim(c TeamsClaim) string {
	e.t.Helper()
	a, err := e.st.ClaimTeamsPost(e.ctx, c, e.now)
	e.must(err)
	if a.Reason != "" {
		return a.State + ":" + a.Reason
	}
	return a.State
}

func (e *teamsEnv) want(got, want string) {
	e.t.Helper()
	if got != want {
		e.t.Fatalf("got %q, want %q", got, want)
	}
}

func (e *teamsEnv) report(id string, o TeamsOutcome) string {
	e.t.Helper()
	a, ok, err := e.st.ReportTeamsPost(e.ctx, e.mid, id, o, e.now)
	e.must(err)
	if !ok {
		return "not found"
	}
	return a.State
}

// notes are the notifications filed, as kind/state/reason.
func (e *teamsEnv) notes() []string {
	e.t.Helper()
	ns, err := e.st.ListNotifications(e.ctx, e.mid, "", 50)
	e.must(err)
	var out []string
	for _, n := range ns {
		var p map[string]string
		e.must(json.Unmarshal([]byte(n.Payload), &p))
		out = append(out, strings.TrimPrefix(n.Kind, "teams-schedule-")+"/"+p["state"]+"/"+p["reason"])
	}
	return out
}

func (e *teamsEnv) result(slot string) string {
	e.t.Helper()
	m, err := e.st.ListTeamsRunResults(e.ctx, e.sid, e.mid)
	e.must(err)
	r := m[slot]
	return r.State + "/" + r.Reason + "/" + strconv.Itoa(r.Posted) + strconv.Itoa(r.Unknown) + strconv.Itoa(r.Failed)
}

func TestTeamsClaimOnceAndCount(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "denied:no_permission")
		e.give(2)
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "denied:no_permission") // no run is open
		if !e.open(teamsTestSlot) {
			t.Fatal("the timed run did not open")
		}
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "go")
		// The answer was lost: the same id allows no second send and counts nothing.
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "open")
		e.want(e.claim(e.claimOf("post-2", teamsTestSlot, "")), "denied:busy")
		other := e.claimOf("post-3", teamsTestSlot, "")
		other.Session = "s2"
		e.want(e.claim(other), "denied:no_permission")
		e.want(e.report("post-1", TeamsOutcome{State: TeamsClaimPosted, MessageID: "m1"}), "posted")
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "posted")
		// Only a root posted under this permission, in this channel.
		e.want(e.claim(e.claimOf("post-4", teamsTestSlot, "m9")), "denied:destination")
		away := e.claimOf("post-4", teamsTestSlot, "")
		away.ChannelID = "elsewhere"
		e.want(e.claim(away), "denied:destination")
		e.want(e.claim(e.claimOf("post-4", teamsTestSlot, "m1")), "go")
		e.want(e.report("post-4", TeamsOutcome{State: TeamsClaimPosted, MessageID: "m2"}), "posted")
		// A reply is no root.
		e.want(e.claim(e.claimOf("post-5", teamsTestSlot, "m2")), "denied:destination")
		e.want(e.claim(e.claimOf("post-5", teamsTestSlot, "")), "denied:count")
		e.must(e.st.EndTeamsRun(e.ctx, e.mid, e.sid, teamsTestSlot, "", TeamsRunEnded, e.now))
		e.want(e.claim(e.claimOf("post-6", teamsTestSlot, "")), "denied:run_closed")
		e.want(e.result(teamsTestSlot), "posted/run_closed/201")
		if got := e.notes(); !reflect.DeepEqual(got, []string{"posted/posted/", "posted/posted/"}) {
			t.Fatalf("notifications = %v", got)
		}
	})
}

// Two calls at once: one may send.
func TestTeamsClaimConcurrent(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.give(5)
		e.open(teamsTestSlot)
		var wg sync.WaitGroup
		states := make([]string, 6)
		for i := range states {
			wg.Add(1)
			go func() {
				defer wg.Done()
				id := "same-post"
				if i%2 == 0 {
					id = "post-" + strconv.Itoa(i)
				}
				a, err := e.st.ClaimTeamsPost(e.ctx, e.claimOf(id, teamsTestSlot, ""), e.now)
				if err != nil {
					t.Error(err)
				}
				states[i] = a.State
			}()
		}
		wg.Wait()
		n := 0
		for _, s := range states {
			if s == TeamsClaimGo {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("%d of %v may send", n, states)
		}
	})
}

// A repeated fire of one due time gets no new posts and no more time; a run-now opens nothing.
func TestTeamsRunOpensOnce(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		if e.open(teamsTestSlot) {
			t.Fatal("opened without a permission")
		}
		e.give(1)
		stale := e.schedule()
		if !e.open(teamsTestSlot) || !e.open(teamsTestSlot) {
			t.Fatal("the run is not open")
		}
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "go")
		e.report("post-1", TeamsOutcome{State: TeamsClaimPosted, MessageID: "m1"})
		e.open(teamsTestSlot)
		e.want(e.claim(e.claimOf("post-2", teamsTestSlot, "")), "denied:count")
		e.now = e.now.Add(time.Hour)
		if e.open(teamsTestSlot) {
			t.Fatal("a repeated fire got more time")
		}
		// Another Control Plane still holds the booking this one has spent.
		next := "2026-12-23T09:00:00Z"
		e.fired(next)
		if ok, err := e.st.OpenTeamsRun(e.ctx, stale, "2026-12-22T09:30:00Z", e.now); err != nil || ok {
			t.Fatalf("a spent booking opened: %v %v", ok, err)
		}
		e.must(e.st.MarkManualFirePending(e.ctx, e.sid, e.mid, ScheduleOriginConsole, next, NowTS()))
		if sc := e.schedule(); sc.FireOrigin() != ScheduleOriginConsole || e.open(next) {
			t.Fatalf("a run-now (%s) opened the permission", sc.FireOrigin())
		}
		e.fired(next)
		if e.schedule().FireOrigin() != ScheduleOriginTimer || !e.open(next) {
			t.Fatal("the next timed run did not open")
		}
	})
}

func TestTeamsPauseClosesTheRun(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.give(1)
		e.open(teamsTestSlot)
		e.must(e.st.SetScheduleEnabled(e.ctx, e.sid, e.mid, false, "", NowTS()))
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "denied:run_closed")
		next := "2026-12-23T09:00:00Z"
		e.must(e.st.SetScheduleEnabled(e.ctx, e.sid, e.mid, true, next, NowTS()))
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "denied:run_closed")
		if p, ok := e.permission(); !ok || p.Suspended != "" || !e.open(next) {
			t.Fatalf("a pause and a resume touched the permission: %+v %v", p, ok)
		}
	})
}

func TestTeamsEditSuspends(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		first := e.give(1)
		e.open(teamsTestSlot)
		sc := e.schedule()
		sc.ShowInSessions = true
		e.must(e.st.UpdateSchedule(e.ctx, sc, sc.Arm()))
		if p, _ := e.permission(); p.Suspended != "" {
			t.Fatal("showing the schedule elsewhere suspended the permission")
		}
		sc = e.schedule()
		sc.Prompt = "something else"
		e.must(e.st.UpdateSchedule(e.ctx, sc, sc.Arm()))
		if p, _ := e.permission(); p.Suspended != TeamsSuspendedEdited {
			t.Fatalf("suspended = %q", p.Suspended)
		}
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "denied:suspended")
		// Undoing the edit does not bring it back.
		sc = e.schedule()
		sc.Prompt = "review"
		e.must(e.st.UpdateSchedule(e.ctx, sc, sc.Arm()))
		if p, _ := e.permission(); p.Suspended == "" {
			t.Fatal("undoing the edit revived the permission")
		}
		if _, err := e.st.GiveTeamsPermission(e.ctx, e.wish(1), sc.Generation, e.now); !errors.Is(err, ErrScheduleChanged) {
			t.Fatalf("given for a version the member did not see: %v", err)
		}
		if again := e.give(1); again.ID != first.ID || again.Generation != first.Generation+1 {
			t.Fatalf("given again = %+v, first %+v", again, first)
		}
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "denied:run_closed") // the old run stays closed
	})
}

// An older Control Plane edits the row and knows nothing of the permission.
func TestTeamsEditByAnOlderControlPlane(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.give(1)
		e.open(teamsTestSlot)
		_, err := e.st.db.ExecContext(e.ctx, `UPDATE schedule SET prompt='x', generation=generation+1 WHERE id=?`, e.sid)
		e.must(err)
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "denied:suspended")
		if p, _ := e.permission(); p.Suspended != TeamsSuspendedEdited {
			t.Fatalf("suspended = %q", p.Suspended)
		}
	})
}

// The Agent stopped after the send: the post counts as unknown, and the second in a row suspends.
func TestTeamsUnknownTwiceSuspends(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.give(5)
		e.open(teamsTestSlot)
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "go")
		e.must(e.st.SettleTeamsPosts(e.ctx, e.now))
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "open")
		e.now = e.now.Add(TeamsSettleAfter)
		e.must(e.st.SettleTeamsPosts(e.ctx, e.now))
		e.must(e.st.SettleTeamsPosts(e.ctx, e.now))
		if p, _ := e.permission(); p.UnknownStreak != 1 || p.Suspended != "" {
			t.Fatalf("after one unknown: %+v", p)
		}
		// Late: the history learns of it, the permission does not change.
		e.want(e.report("post-1", TeamsOutcome{State: TeamsClaimPosted, MessageID: "m1"}), "posted")
		if p, _ := e.permission(); p.UnknownStreak != 1 {
			t.Fatalf("a late report changed the permission: %+v", p)
		}
		e.want(e.claim(e.claimOf("post-2", teamsTestSlot, "")), "go")
		e.report("post-2", TeamsOutcome{State: TeamsClaimRefused, Reason: "http_400"})
		if p, _ := e.permission(); p.UnknownStreak != 0 {
			t.Fatal("a refusal did not start the count again")
		}
		for _, id := range []string{"post-3", "post-4"} {
			e.want(e.claim(e.claimOf(id, teamsTestSlot, "")), "go")
			e.want(e.report(id, TeamsOutcome{State: TeamsClaimUnknown}), "unknown")
		}
		if p, _ := e.permission(); p.Suspended != TeamsSuspendedUnknown {
			t.Fatalf("suspended = %q", p.Suspended)
		}
		e.want(e.claim(e.claimOf("post-5", teamsTestSlot, "")), "denied:suspended")
		e.want(e.result(teamsTestSlot), "unknown/http_400/122")
	})
}

func TestTeamsRefusalSuspends(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.give(3)
		e.open(teamsTestSlot)
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "go")
		old := e.now
		// Given again while the send is under way: its report is about the earlier permission.
		e.give(3)
		e.report("post-1", TeamsOutcome{State: TeamsClaimRefused, Reason: "http_403", Suspend: TeamsSuspendedNoAccess})
		if p, _ := e.permission(); p.Suspended != "" {
			t.Fatal("a report suspended a permission given since")
		}
		e.fired("2026-12-23T09:00:00Z")
		e.now = old
		e.open("2026-12-23T09:00:00Z")
		e.want(e.claim(e.claimOf("post-2", "2026-12-23T09:00:00Z", "")), "go")
		e.report("post-2", TeamsOutcome{State: TeamsClaimRefused, Reason: "http_403", Suspend: TeamsSuspendedNoAccess})
		if p, _ := e.permission(); p.Suspended != TeamsSuspendedNoAccess {
			t.Fatalf("suspended = %q", p.Suspended)
		}
	})
}

func TestTeamsRunWithoutAPost(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.give(1)
		e.open(teamsTestSlot)
		if ok, err := e.st.StateTeamsNothing(e.ctx, e.mid, e.sid, teamsTestSlot, "s1", e.now); err != nil || !ok {
			t.Fatalf("nothing to post: %v %v", ok, err)
		}
		if ok, _ := e.st.StateTeamsNothing(e.ctx, e.mid, e.sid, teamsTestSlot, "s2", e.now); ok {
			t.Fatal("another session spoke for the run")
		}
		e.want(e.result(teamsTestSlot), "running//000")
		e.must(e.st.EndTeamsRun(e.ctx, e.mid, e.sid, teamsTestSlot, "", TeamsRunEnded, e.now))
		e.want(e.result(teamsTestSlot), "nothing//000")
		if n := e.notes(); len(n) != 0 {
			t.Fatalf("notifications = %v", n)
		}
		// Silence is a failure, told once, also when nobody reports the end of the turn.
		silent := "2026-12-23T09:00:00Z"
		e.fired(silent)
		e.open(silent)
		e.now = e.now.Add(2 * time.Hour)
		e.must(e.st.SettleTeamsPosts(e.ctx, e.now))
		e.must(e.st.EndTeamsRun(e.ctx, e.mid, e.sid, silent, "", TeamsRunEnded, e.now))
		e.want(e.result(silent), "failed/time_up/000")
		if n := e.notes(); !reflect.DeepEqual(n, []string{"problem/failed/no_post"}) {
			t.Fatalf("notifications = %v", n)
		}
	})
}

// ends is the audit rows that say p ended, each as "<actor kind>[/<actor id>] <reason>".
func (e *teamsEnv) ends(p TeamsPermission) []string {
	e.t.Helper()
	rows, err := e.st.SearchAuditByTenant(e.ctx, e.tenant, "teams.permission_end", 1000)
	e.must(err)
	prefix := fmt.Sprintf("permission=%s/%d reason=", p.ID, p.Generation)
	var out []string
	for _, r := range rows {
		reason, ok := strings.CutPrefix(r.Detail, prefix)
		if !ok || r.Target != p.ScheduleID {
			continue
		}
		actor := r.ActorKind
		if r.ActorID != "" {
			actor += "/" + r.ActorID
		}
		out = append(out, actor+" "+reason)
	}
	return out
}

// A held schedule can still carry the permission it had before the edit that held it.
func TestTeamsPermissionEndsWithAHeldSchedule(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		p := e.give(1)
		_, err := e.st.DB().ExecContext(e.ctx, `UPDATE schedule SET approval_pending=1 WHERE id='sch_1'`)
		e.must(err)
		gen := e.schedule().Generation
		ok, err := e.st.DeleteHeldSchedule(e.ctx, e.sid, e.mid, gen+1)
		e.must(err)
		if _, kept := e.permission(); ok || !kept || len(e.ends(p)) != 0 {
			t.Fatalf("a stale delete: deleted=%v kept=%v ends=%q", ok, kept, e.ends(p))
		}
		ok, err = e.st.DeleteHeldSchedule(e.ctx, e.sid, e.mid, gen)
		e.must(err)
		want := []string{"membership/" + e.mid + " schedule_deleted"}
		if got := e.ends(p); !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("deleted=%v ends=%q", ok, got)
		}
	})
}

// An Agent from before #7030 deletes by id alone, so its delete can take a schedule a person has since
// given a permission. A delete that spares the row, paused or another member's, spares the permission.
func TestTeamsPermissionEndsWithAnUnlessPausedDelete(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		t := e.t // a failure belongs to its dialect, and the other one still runs
		p := e.give(1)
		if !e.open(teamsTestSlot) {
			t.Fatal("the run did not open")
		}
		openRuns := func() (n int) {
			e.must(e.st.DB().QueryRowContext(e.ctx, `SELECT COUNT(*) FROM teams_permission_run WHERE closed_at=0`).Scan(&n))
			return n
		}
		spared := func(when, membershipID string) {
			t.Helper()
			ok, err := e.st.DeleteScheduleUnlessPaused(e.ctx, e.sid, membershipID)
			e.must(err)
			if _, kept := e.permission(); ok || !kept || openRuns() != 1 || len(e.ends(p)) != 0 {
				t.Fatalf("%s: deleted=%v kept=%v open runs=%d ends=%q", when, ok, kept, openRuns(), e.ends(p))
			}
		}
		spared("another member's", "someone-else")
		_, err := e.st.DB().ExecContext(e.ctx, `UPDATE schedule SET enabled=0 WHERE id=?`, e.sid)
		e.must(err)
		spared("paused", e.mid)
		_, err = e.st.DB().ExecContext(e.ctx, `UPDATE schedule SET enabled=1 WHERE id=?`, e.sid)
		e.must(err)

		repair := e.breakAudit("teams.permission_end")
		if ok, err := e.st.DeleteScheduleUnlessPaused(e.ctx, e.sid, e.mid); ok || err == nil {
			t.Fatalf("the end row could not be written: deleted=%v err=%v", ok, err)
		}
		if _, kept := e.permission(); !kept || openRuns() != 1 || countRows(t, e.st, "schedule") != 1 || len(e.ends(p)) != 0 {
			t.Fatalf("half a delete: kept=%v open runs=%d ends=%q", kept, openRuns(), e.ends(p))
		}
		repair()

		ok, err := e.st.DeleteScheduleUnlessPaused(e.ctx, e.sid, e.mid)
		e.must(err)
		want := []string{"membership/" + e.mid + " schedule_deleted"}
		if got := e.ends(p); !ok || !reflect.DeepEqual(got, want) || countRows(t, e.st, "schedule") != 0 {
			t.Fatalf("deleted=%v ends=%q", ok, got)
		}
	})
}

// Another writer can end a permission while the delete of its schedule waits for that row: the
// permission ends once, so it gets one row. SQLite has one writer, so only Postgres can get there.
func TestTeamsPermissionEndedDuringAScheduleDelete(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		if e.st.dialect != "postgres" {
			return
		}
		p := e.give(1)
		tx, err := e.st.db.BeginTx(e.ctx, nil)
		e.must(err)
		defer tx.Rollback()
		e.must(deleteTeamsPermissions(e.ctx, tx, "schedule_id=?", e.sid, TeamsRunSwitchedOff, "user", "admin"))
		ctx, cancel := context.WithTimeout(e.ctx, 30*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- e.st.DeleteSchedule(ctx, e.sid, e.mid) }()
		waitBlockedBy(e.t, e.st, backendPID(e.t, tx))
		e.must(tx.Commit())
		e.must(<-done)
		if got := e.ends(p); !reflect.DeepEqual(got, []string{"user/admin switched_off"}) {
			t.Fatalf("ends = %q", got)
		}
		if n := countRows(t, e.st, "schedule"); n != 0 {
			t.Fatalf("%d schedules left", n)
		}
	})
}

var teamsMembershipDeletes = map[string]func(e *teamsEnv) error{
	"membership": func(e *teamsEnv) error { return e.st.DeleteMembership(e.ctx, e.mid) },
	"tenant":     func(e *teamsEnv) error { return e.st.DeleteTenant(e.ctx, e.tenant) },
}

// A member re-activated between the handler's status check and the delete can have given permissions
// again: deleting the membership, or its tenant, ends each with one audit row.
func TestTeamsPermissionsEndWithTheMembership(t *testing.T) {
	for name, del := range teamsMembershipDeletes {
		t.Run(name, func(t *testing.T) {
			eachTeamsDialect(t, func(e *teamsEnv) {
				before := e.give(1)
				e.must(e.st.SetMembershipStatus(e.ctx, e.mid, "inactive"))
				e.must(e.st.SetMembershipStatus(e.ctx, e.mid, "active"))
				p := e.give(1)
				e.must(e.st.AllowTeamsReplies(e.ctx, e.replies("w1"), e.now))
				if !e.open(teamsTestSlot) {
					e.t.Fatal("the run did not open")
				}
				e.must(del(e))
				want := []string{"system member_removed"}
				for _, perm := range []TeamsPermission{before, p} {
					if got := e.ends(perm); !reflect.DeepEqual(got, want) {
						e.t.Fatalf("ends of %s = %q, want %q", perm.ID, got, want)
					}
				}
				replies, err := e.st.SearchAuditByTenant(e.ctx, e.tenant, "teams.replies_end", 1000)
				e.must(err)
				if len(replies) != 1 || replies[0].ActorKind != "system" || !strings.Contains(replies[0].Detail, "reason=member_removed") {
					e.t.Fatalf("ends of the replies = %+v", replies)
				}
				for _, table := range []string{"membership", "schedule", "teams_permission", "teams_permission_run", "teams_reply_permission"} {
					if n := countRows(e.t, e.st, table); n != 0 {
						e.t.Fatalf("%d rows left in %s", n, table)
					}
				}
			})
		})
	}
}

// The end of a permission to reply is written last, so its failure has the most to undo.
func TestTeamsMembershipDeleteWithoutItsAuditRow(t *testing.T) {
	for name, del := range teamsMembershipDeletes {
		t.Run(name, func(t *testing.T) {
			eachTeamsDialect(t, func(e *teamsEnv) {
				p := e.give(1)
				e.must(e.st.AllowTeamsReplies(e.ctx, e.replies("w1"), e.now))
				if !e.open(teamsTestSlot) {
					e.t.Fatal("the run did not open")
				}
				e.breakAudit("teams.replies_end")
				if del(e) == nil {
					e.t.Fatal("deleted although the end row could not be written")
				}
				for _, table := range []string{"tenant", "membership", "schedule", "teams_permission", "teams_permission_run WHERE closed_at=0", "teams_reply_permission"} {
					if n := countRows(e.t, e.st, table); n != 1 {
						e.t.Fatalf("%d rows in %s after a failed delete, want 1", n, table)
					}
				}
				if got := e.ends(p); len(got) != 0 {
					e.t.Fatalf("ends = %q after a failed delete", got)
				}
			})
		})
	}
}

// behind runs f, which has to wait for a lock tx holds. wait returns its error; stop, to be deferred,
// ends both transactions before the database closes, also when the test failed in between.
func (e *teamsEnv) behind(tx *sqlTx, f func(ctx context.Context) error) (wait func() error, stop func()) {
	ctx, cancel := context.WithTimeout(e.ctx, 30*time.Second)
	done := make(chan struct{})
	var err error
	go func() { defer close(done); err = f(ctx) }()
	return func() error { <-done; return err }, func() { cancel(); _ = tx.Rollback(); <-done }
}

// An edit holds the schedule and then takes its permission. The delete of the membership takes them
// in the same order, so the two cannot deadlock.
func TestTeamsMembershipDeleteWaitsForAScheduleEdit(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		if e.st.dialect != "postgres" {
			return // one writer at a time
		}
		p := e.give(1)
		tx, err := e.st.db.BeginTx(e.ctx, nil)
		e.must(err)
		defer tx.Rollback()
		_, err = tx.ExecContext(e.ctx, `UPDATE schedule SET id=id WHERE id=?`, e.sid)
		e.must(err)
		wait, stop := e.behind(tx, func(ctx context.Context) error { return e.st.DeleteMembership(ctx, e.mid) })
		defer stop()
		waitBlockedBy(e.t, e.st, backendPID(e.t, tx))
		e.must(suspendTeamsPermission(e.ctx, tx, p, TeamsSuspendedEdited))
		e.must(tx.Commit())
		e.must(wait())
		if got := e.ends(p); !reflect.DeepEqual(got, []string{"system member_removed"}) {
			e.t.Fatalf("ends = %q", got)
		}
	})
}

// Switching posting off ends the permissions for channels and for the own chat in the order a
// membership delete takes them, by schedule, so the two cannot deadlock.
func TestTeamsSwitchOffTakesPermissionsInScheduleOrder(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		if e.st.dialect != "postgres" {
			return // one writer at a time
		}
		e.app("app", "teams_post,teams_unattended,teams_chats")
		channel := e.give(1)
		sc := e.schedule()
		sc.ID = "sch_0"
		e.must(e.st.CreateSchedule(e.ctx, sc))
		e.sid = sc.ID
		self := e.wish(1)
		self.TeamID, self.ChannelID, self.TeamName, self.ChannelName = TeamsSelfTeam, TeamsSelfChannel, "", ""
		self, err := e.st.GiveTeamsPermission(e.ctx, self, e.schedule().Generation, e.now)
		e.must(err)

		tx, err := e.st.db.BeginTx(e.ctx, nil)
		e.must(err)
		defer tx.Rollback()
		end := func(id string) {
			e.t.Helper()
			e.must(deleteTeamsPermissions(e.ctx, tx, "schedule_id=?", id, TeamsRunMemberRemoved, "system", ""))
		}
		end(self.ScheduleID)
		wait, stop := e.behind(tx, func(ctx context.Context) error {
			return e.st.PutTenantGitOAuth(ctx, TenantGitOAuth{ID: "app", TenantID: e.tenant, Provider: "teams", ClientID: "app", DirectoryID: "dir"})
		})
		defer stop()
		waitBlockedBy(e.t, e.st, backendPID(e.t, tx))
		end(channel.ScheduleID)
		e.must(tx.Commit())
		e.must(wait())
		for _, p := range []TeamsPermission{self, channel} {
			if got := e.ends(p); !reflect.DeepEqual(got, []string{"system member_removed"}) {
				e.t.Fatalf("ends of %s = %q", p.ScheduleID, got)
			}
		}
	})
}

// A tenant delete ends permissions member by member, not in the order of the schedules. A change of
// the app waits for it from the start instead of holding a permission the delete needs next.
func TestTeamsAppChangeWaitsForATenantDelete(t *testing.T) {
	for name, c := range map[string]struct {
		change func(e *teamsEnv, ctx context.Context) error
		want   error
	}{
		"switched off": {func(e *teamsEnv, ctx context.Context) error {
			return e.st.PutTenantGitOAuth(ctx, TenantGitOAuth{ID: "app", TenantID: e.tenant, Provider: "teams", ClientID: "app", DirectoryID: "dir"})
		}, ErrTenantGone},
		"removed": {func(e *teamsEnv, ctx context.Context) error {
			return e.st.DeleteTenantGitOAuth(ctx, e.tenant, "teams")
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			eachTeamsDialect(t, func(e *teamsEnv) {
				if e.st.dialect != "postgres" {
					return // one writer at a time
				}
				first, firstPerm := e.mid, e.give(1)
				id, err := e.st.UpsertIdentity(e.ctx, "b@example.com", "b", "")
				e.must(err)
				second, err := e.st.EnsureMembership(e.ctx, id.ID, e.tenant, "member")
				e.must(err)
				sc := e.schedule()
				sc.ID, sc.MembershipID = "sch_0", second.ID
				e.must(e.st.CreateSchedule(e.ctx, sc))
				e.sid, e.mid = sc.ID, second.ID
				secondPerm := e.give(1)

				tx, err := e.st.db.BeginTx(e.ctx, nil)
				e.must(err)
				defer tx.Rollback()
				_, err = e.st.lockTenantTx(e.ctx, tx, e.tenant)
				e.must(err)
				e.must(e.st.deleteMembershipTx(e.ctx, tx, first))
				wait, stop := e.behind(tx, func(ctx context.Context) error { return c.change(e, ctx) })
				defer stop()
				waitBlockedBy(e.t, e.st, backendPID(e.t, tx))
				e.must(e.st.deleteMembershipTx(e.ctx, tx, second.ID))
				for _, q := range []string{`DELETE FROM tenant_git_oauth WHERE tenant_id=?`, `DELETE FROM tenant WHERE id=?`} {
					_, err := tx.ExecContext(e.ctx, q, e.tenant)
					e.must(err)
				}
				e.must(tx.Commit())
				if err := wait(); err != c.want {
					e.t.Fatalf("after the tenant delete: %v, want %v", err, c.want)
				}
				if n := countRows(e.t, e.st, "tenant_git_oauth"); n != 0 {
					e.t.Fatal("the app of the deleted tenant came back")
				}
				for _, p := range []TeamsPermission{firstPerm, secondPerm} {
					if got := e.ends(p); !reflect.DeepEqual(got, []string{"system member_removed"}) {
						e.t.Fatalf("ends of %s = %q", p.ScheduleID, got)
					}
				}
			})
		})
	}
}

// A save that comes after the tenant is deleted leaves no app, and no secret, behind.
func TestTeamsAppSavedAfterTheTenantIsDeleted(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.must(e.st.DeleteTenant(e.ctx, e.tenant))
		err := e.st.PutTenantGitOAuth(e.ctx, TenantGitOAuth{ID: "app", TenantID: e.tenant, Provider: "teams", ClientID: "app", SecretEnc: "sealed", DirectoryID: "dir"})
		if n := countRows(e.t, e.st, "tenant_git_oauth"); err != ErrTenantGone || n != 0 {
			e.t.Fatalf("saved: %v, %d rows", err, n)
		}
	})
}

// breakAudit makes the audit log refuse rows of action until the returned function is called.
func (e *teamsEnv) breakAudit(action string) (repair func()) {
	e.t.Helper()
	ddl := []string{`CREATE TRIGGER audit_fail BEFORE INSERT ON audit_log WHEN NEW.action='` + action + `'
		BEGIN SELECT RAISE(ABORT,'audit down'); END`}
	drop := `DROP TRIGGER audit_fail`
	if e.st.dialect == "postgres" {
		ddl = []string{
			`CREATE FUNCTION audit_fail() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'audit down'; END $$ LANGUAGE plpgsql`,
			`CREATE TRIGGER audit_fail BEFORE INSERT ON audit_log FOR EACH ROW WHEN (NEW.action='` + action + `') EXECUTE FUNCTION audit_fail()`,
		}
		drop = `DROP TRIGGER audit_fail ON audit_log`
	}
	for _, q := range ddl {
		_, err := e.st.DB().ExecContext(e.ctx, q)
		e.must(err)
	}
	return func() {
		e.t.Helper()
		_, err := e.st.DB().ExecContext(e.ctx, drop)
		e.must(err)
	}
}

// A delete whose end row cannot be written deletes nothing.
func TestTeamsScheduleDeleteWithoutItsAuditRow(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		p := e.give(1)
		if !e.open(teamsTestSlot) {
			t.Fatal("the run did not open")
		}
		repair := e.breakAudit("teams.permission_end")
		if err := e.st.DeleteSchedule(e.ctx, e.sid, e.mid); err == nil {
			t.Fatal("the schedule was deleted although the end row could not be written")
		}
		var open int
		e.must(e.st.DB().QueryRowContext(e.ctx, `SELECT COUNT(*) FROM teams_permission_run WHERE closed_at=0`).Scan(&open))
		if _, kept := e.permission(); !kept || open != 1 || countRows(t, e.st, "schedule") != 1 || len(e.ends(p)) != 0 {
			t.Fatalf("half a delete: kept=%v open runs=%d ends=%q", kept, open, e.ends(p))
		}
		repair()
		e.must(e.st.DeleteSchedule(e.ctx, e.sid, e.mid))
		want := []string{"membership/" + e.mid + " schedule_deleted"}
		if got := e.ends(p); !reflect.DeepEqual(got, want) || countRows(t, e.st, "schedule") != 0 {
			t.Fatalf("after the retry: ends = %q", got)
		}
	})
}

func TestTeamsPermissionEnds(t *testing.T) {
	stops := []struct {
		name string
		stop func(e *teamsEnv)
		end  string // the audit row's actor and reason
	}{
		{"member stops", func(e *teamsEnv) { _, err := e.st.StopTeamsPermission(e.ctx, e.sid, e.mid, "x"); e.must(err) }, "user/x stopped"},
		{"disconnect", func(e *teamsEnv) { e.must(e.st.DropTeamsPermissions(e.ctx, e.mid, "", TeamsRunDisconnected)) }, "membership disconnected"},
		{"another account", func(e *teamsEnv) { e.must(e.st.DropTeamsPermissions(e.ctx, e.mid, "acct2", TeamsRunDisconnected)) }, "membership disconnected"},
		{"unattended off", func(e *teamsEnv) { e.app("app", "teams_post") }, "user switched_off"},
		{"posting off", func(e *teamsEnv) { e.app("app", "teams_unattended") }, "user switched_off"},
		{"app replaced", func(e *teamsEnv) { e.app("app2", "teams_post,teams_unattended") }, "user switched_off"},
		{"app removed", func(e *teamsEnv) { e.must(e.st.DeleteTenantGitOAuth(e.ctx, e.tenant, "teams")) }, "system switched_off"},
		{"member removed", func(e *teamsEnv) { e.must(e.st.SetMembershipStatus(e.ctx, e.mid, "inactive")) }, "system member_removed"},
		{"claim as another", func(e *teamsEnv) {
			c := e.claimOf("post-9", e.schedule().NextRun, "")
			c.AccountID = "acct2"
			e.want(e.claim(c), "denied:account")
		}, "system disconnected"},
	}
	eachTeamsDialect(t, func(e *teamsEnv) {
		day := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
		for i, c := range stops {
			slot := TeamsSlot(day.AddDate(0, 0, i))
			p := e.give(1)
			if !e.open(slot) {
				t.Fatalf("%s: the run did not open", c.name)
			}
			c.stop(e)
			if _, ok := e.permission(); ok {
				t.Fatalf("%s: the permission is still there", c.name)
			}
			want := []string{strings.Replace(c.end, "membership ", "membership/"+e.mid+" ", 1)}
			if got := e.ends(p); !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: ends = %q, want %q", c.name, got, want)
			}
			// Putting the setting or the member back revives nothing.
			e.app("app", "teams_post,teams_unattended")
			e.must(e.st.SetMembershipStatus(e.ctx, e.mid, "active"))
			if _, ok := e.permission(); ok {
				t.Fatalf("%s: the permission came back", c.name)
			}
			if got := e.claim(e.claimOf("post-"+strconv.Itoa(i), slot, "")); !strings.HasPrefix(got, "denied:") {
				t.Fatalf("%s: claim = %s", c.name, got)
			}
			e.fired(TeamsSlot(day.AddDate(0, 0, i+1)))
		}
		// The rows go with the schedule, and the log says the permission ended.
		p := e.give(1)
		e.open(e.schedule().NextRun)
		e.want(e.claim(e.claimOf("post-last", e.schedule().NextRun, "")), "go")
		e.must(e.st.DeleteSchedule(e.ctx, e.sid, "another-member"))
		if _, ok := e.permission(); !ok || len(e.ends(p)) != 0 {
			t.Fatal("somebody else's delete ended the permission")
		}
		e.must(e.st.DeleteSchedule(e.ctx, e.sid, e.mid))
		want := []string{"membership/" + e.mid + " schedule_deleted"}
		if got := e.ends(p); !reflect.DeepEqual(got, want) {
			t.Fatalf("ends = %q, want %q", got, want)
		}
		e.must(e.st.DeleteSchedule(e.ctx, e.sid, e.mid)) // a repeat writes nothing
		if got := e.ends(p); !reflect.DeepEqual(got, want) {
			t.Fatalf("ends after a repeat = %q", got)
		}
		for _, table := range []string{"teams_permission", "teams_permission_run", "teams_permission_claim"} {
			if n := countRows(t, e.st, table); n != 0 {
				t.Fatalf("%d rows left in %s", n, table)
			}
		}
		e.want(e.report("post-last", TeamsOutcome{State: TeamsClaimPosted}), "not found")
	})
	t.Run("same account keeps it", func(t *testing.T) {
		eachTeamsDialect(t, func(e *teamsEnv) {
			e.give(1)
			e.must(e.st.DropTeamsPermissions(e.ctx, e.mid, "acct", TeamsRunDisconnected))
			e.app("app", "teams_post,teams_unattended") // a new secret, say
			if _, ok := e.permission(); !ok {
				t.Fatal("the permission is gone")
			}
		})
	})
}

func TestTeamsRestoreSuspendsAll(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.give(5)
		e.open(teamsTestSlot)
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "go")
		if n, err := e.st.SuspendAllTeamsPermissions(e.ctx, TeamsSuspendedRestored, e.now); err != nil || n != 1 {
			t.Fatalf("suspended %d, %v", n, err)
		}
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "unknown:restored")
		e.want(e.claim(e.claimOf("post-2", teamsTestSlot, "")), "denied:suspended")
		if e.open(teamsTestSlot) {
			t.Fatal("the run is still open")
		}
		if p, _ := e.permission(); p.Suspended != TeamsSuspendedRestored {
			t.Fatalf("suspended = %q", p.Suspended)
		}
	})
}

func TestTeamsPermissionLimits(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		gen := e.schedule().Generation
		for name, change := range map[string]func(*TeamsPermission){
			"posts": func(p *TeamsPermission) { p.PostsPerRun = TeamsMaxPostsPerRun + 1 },
			"time":  func(p *TeamsPermission) { p.RunSeconds = TeamsMaxRunSeconds + 1 },
			"end":   func(p *TeamsPermission) { p.EndsAt = e.now.Add(91 * 24 * time.Hour).Unix() },
			"past":  func(p *TeamsPermission) { p.EndsAt = e.now.Unix() },
			"app":   func(p *TeamsPermission) { p.ClientID = "other" },
		} {
			p := e.wish(1)
			change(&p)
			if _, err := e.st.GiveTeamsPermission(e.ctx, p, gen, e.now); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
		_, err := e.st.db.ExecContext(e.ctx, `UPDATE schedule SET session_mode='reuse' WHERE id=?`, e.sid)
		e.must(err)
		if _, err := e.st.GiveTeamsPermission(e.ctx, e.wish(1), gen, e.now); !errors.Is(err, ErrTeamsScheduleUnfit) {
			t.Fatalf("a reused session: %v", err)
		}
		_, err = e.st.db.ExecContext(e.ctx, `UPDATE schedule SET session_mode='new' WHERE id=?`, e.sid)
		e.must(err)
		e.give(1)
		e.now = e.now.Add(31 * 24 * time.Hour)
		if e.open(teamsTestSlot) {
			t.Fatal("opened after its end date")
		}
	})
}

// ScheduleShape covers every field of a schedule but those named here, so a field added later has to
// be judged: does it change what the member permitted?
func TestScheduleShapeCoversTheSchedule(t *testing.T) {
	free := map[string]bool{
		"ID": true, "MembershipID": true, "TenantID": true, "OwnerConv": true, "ShowInSessions": true, "Enabled": true,
		"NextRun": true, "LastRun": true, "LastStatus": true, "CreatedAt": true, "UpdatedAt": true,
		"ReuseSession": true, "ReuseStartedAt": true, "ReuseRunCount": true, "ManualFirePending": true, "ManualFireOrigin": true,
		"HeldByRemoval": true, "RearmedAfterRun": true, "ApprovalPending": true, "ManagedKind": true, "Generation": true, "BookingOp": true,
		"GateFiredFingerprint": true, "GateFiredAt": true, "GateWindowStart": true, "GateWindowCount": true,
		"GateLastEvalAt": true, "GateLastVerdict": true, "GateRefs": true,
	}
	base := ScheduleShape(Schedule{})
	typ := reflect.TypeOf(Schedule{})
	for i := range typ.NumField() {
		var sc Schedule
		f := reflect.ValueOf(&sc).Elem().Field(i)
		switch f.Kind() {
		case reflect.String:
			f.SetString("x")
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Int:
			f.SetInt(7)
		case reflect.Slice:
			f.Set(reflect.ValueOf([]string{"x"}))
		default:
			t.Fatalf("%s: unexpected kind %s", typ.Field(i).Name, f.Kind())
		}
		if name := typ.Field(i).Name; (ScheduleShape(sc) == base) != free[name] {
			t.Errorf("%s: in the digest = %v, want %v", name, ScheduleShape(sc) != base, !free[name])
		}
	}
}

// Writes of a Control Plane that knows nothing of permissions and runs.
func TestTeamsWritesOfAnOlderControlPlane(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		old := func(q string, args ...any) {
			t.Helper()
			_, err := e.st.db.ExecContext(e.ctx, q, args...)
			e.must(err)
		}
		e.give(1)
		e.open(teamsTestSlot)
		const enable = `UPDATE schedule SET enabled=?, next_run=?, generation=generation+1, manual_fire_pending=0 WHERE id=?`
		old(enable, 0, "", e.sid)
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "denied:run_closed")
		next := "2026-12-23T09:00:00Z"
		old(enable, 1, next, e.sid)
		if e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "denied:run_closed"); !e.open(next) {
			t.Fatal("the next timed run did not open")
		}
		// Paused and resumed between two claims: the run is not opened again either.
		old(enable, 0, "", e.sid)
		old(enable, 1, next, e.sid)
		if e.open(next) {
			t.Fatal("a pause left the run open")
		}
		e.want(e.claim(e.claimOf("post-2", next, "")), "denied:run_closed")

		// Switched off there, on again here.
		old(`UPDATE tenant_git_oauth SET scope_groups='teams_post' WHERE provider='teams'`)
		e.app("app", "teams_post,teams_unattended")
		if _, ok := e.permission(); ok {
			t.Fatal("switching posting on again brought the permission back")
		}
		e.give(1)
		old(`DELETE FROM tenant_git_oauth WHERE provider='teams'`)
		e.app("app", "teams_post,teams_unattended")
		if _, ok := e.permission(); ok {
			t.Fatal("adding the app again brought the permission back")
		}
	})
}

// An edit that suspends nothing leaves the run under way usable.
func TestTeamsHarmlessEditKeepsTheRun(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.give(1)
		e.open(teamsTestSlot)
		sc := e.schedule()
		sc.ShowInSessions = !sc.ShowInSessions
		e.must(e.st.UpdateSchedule(e.ctx, sc, sc.Arm()))
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "go")
	})
}

// A session cannot move the time of a schedule while the member gives the permission.
func TestTeamsResumeAgainstGive(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		const moved = "2026-12-22T10:00:00Z"
		for range 5 {
			if _, err := e.st.StopTeamsPermission(e.ctx, e.sid, e.mid, "u"); err != nil {
				t.Fatal(err)
			}
			e.must(e.st.SetScheduleEnabled(e.ctx, e.sid, e.mid, true, teamsTestSlot, NowTS()))
			seen, gave := e.schedule().Generation, make(chan error, 1)
			go func() {
				_, err := e.st.GiveTeamsPermission(e.ctx, e.wish(1), seen, e.now)
				gave <- err
			}()
			resumed := e.st.ResumeScheduleUnpermitted(e.ctx, e.sid, e.mid, moved, NowTS())
			err := <-gave
			switch {
			case err == nil && errors.Is(resumed, ErrTeamsPermitted) && e.schedule().NextRun == teamsTestSlot:
			case resumed == nil && errors.Is(err, ErrScheduleChanged) && e.schedule().NextRun == moved:
			default:
				t.Fatalf("give: %v, resume: %v", err, resumed)
			}
		}
		if _, ok := e.permission(); !ok {
			e.give(1)
		}
		if err := e.st.MarkManualFirePending(e.ctx, e.sid, e.mid, ScheduleOriginSession, moved, NowTS()); !errors.Is(err, ErrTeamsPermitted) {
			t.Fatalf("run-now from a session: %v", err)
		}
		e.must(e.st.MarkManualFirePending(e.ctx, e.sid, e.mid, ScheduleOriginConsole, moved, NowTS()))
	})
}

func TestTeamsRunIsEndedByItsOwnSession(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.give(2)
		if ok, err := e.st.OpenTeamsRun(e.ctx, e.schedule(), teamsTestSlot, e.now); err != nil || !ok {
			t.Fatalf("open: %v %v", ok, err)
		}
		// Before the scheduler recorded the session, no name is believed.
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "denied:busy")
		if ok, err := e.st.StateTeamsNothing(e.ctx, e.mid, e.sid, teamsTestSlot, "another", e.now); err != nil || ok {
			t.Fatalf("nothing: %v %v", ok, err)
		}
		if err := e.st.EndTeamsRun(e.ctx, e.mid, e.sid, teamsTestSlot, "another", TeamsRunEnded, e.now); !errors.Is(err, ErrTeamsRunUnbound) {
			t.Fatalf("end: %v", err)
		}
		e.must(e.st.BindTeamsRun(e.ctx, e.sid, teamsTestSlot, "s1"))
		e.must(e.st.BindTeamsRun(e.ctx, e.sid, teamsTestSlot, "another"))
		e.want(e.claim(e.claimOf("post-1", teamsTestSlot, "")), "go")
		e.want(e.report("post-1", TeamsOutcome{State: TeamsClaimPosted, MessageID: "m1"}), "posted")
		e.must(e.st.EndTeamsRun(e.ctx, e.mid, e.sid, teamsTestSlot, "another", TeamsRunEnded, e.now))
		e.want(e.claim(e.claimOf("post-2", teamsTestSlot, "")), "go")
		e.must(e.st.EndTeamsRun(e.ctx, e.mid, e.sid, teamsTestSlot, "s1", TeamsRunEnded, e.now))
		e.want(e.claim(e.claimOf("post-3", teamsTestSlot, "")), "denied:run_closed")
	})
}

func TestTeamsPermissionForTheOwnChat(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		self := e.wish(1)
		self.TeamID, self.ChannelID, self.TeamName, self.ChannelName = TeamsSelfTeam, TeamsSelfChannel, "", ""
		give := func(p TeamsPermission) error {
			_, err := e.st.GiveTeamsPermission(e.ctx, p, e.schedule().Generation, e.now)
			return err
		}
		if err := give(self); !errors.Is(err, ErrTeamsNotAllowed) {
			t.Fatalf("without the setting for chats: %v", err)
		}
		e.app("app", "teams_chats")
		if err := give(e.wish(1)); !errors.Is(err, ErrTeamsNotAllowed) {
			t.Fatalf("a channel with the setting for chats alone: %v", err)
		}
		for name, change := range map[string]func(*TeamsPermission){
			"a thread":     func(p *TeamsPermission) { p.RootID = "1" },
			"a team":       func(p *TeamsPermission) { p.TeamID = "team" },
			"another chat": func(p *TeamsPermission) { p.ChannelID = "19:x@thread.v2" },
		} {
			p := self
			if change(&p); give(p) == nil {
				t.Fatalf("%s was taken", name)
			}
		}
		e.must(give(self))
		if !e.open(teamsTestSlot) {
			t.Fatal("the run did not open")
		}
		c := e.claimOf("post-1", teamsTestSlot, "")
		e.want(e.claim(c), "denied:destination")
		c.TeamID, c.ChannelID = TeamsSelfTeam, TeamsSelfChannel
		e.want(e.claim(c), "go")
		// Each destination follows its own setting.
		e.app("app", "teams_chats,teams_post,teams_unattended")
		e.app("app", "teams_chats")
		if _, ok := e.permission(); !ok {
			t.Fatal("the settings for channels ended it")
		}
		e.app("app", "teams_post,teams_unattended")
		if _, ok := e.permission(); ok {
			t.Fatal("it outlived the setting for chats")
		}
		e.app("app", "teams_chats,teams_post,teams_unattended")
		e.give(1)
		e.app("app", "teams_post,teams_unattended")
		if _, ok := e.permission(); !ok {
			t.Fatal("the setting for chats ended a permission for a channel")
		}
	})
}
