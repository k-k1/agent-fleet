package sessionx

import (
	"context"
	"encoding/json"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func beginScheduledRun(t *testing.T, name string) scheduledRun {
	t.Helper()
	status, out := post(HandleScheduledRun, name, "", "")
	var run scheduledRun
	if err := json.Unmarshal([]byte(out), &run); status != http.StatusOK || err != nil {
		t.Fatalf("%s: %d %s", name, status, out)
	}
	if at, err := time.Parse(time.RFC3339Nano, run.At); err != nil || time.Since(at) > time.Minute {
		t.Fatalf("%s: began at %q", name, run.At)
	}
	return run
}

func TestAScheduledRunLearnsOfThePause(t *testing.T) {
	p := newArrivalProbe(t)
	p.has(session.Meta{Name: "shelved", ProjectID: p.project.ID, Archived: true})
	p.has(session.Meta{Name: "child", UnderProjects: []string{p.project.ID}})
	p.has(session.Meta{Name: "gone", ProjectID: p.project.ID})
	for _, name := range []string{"gone", "other"} {
		m, _ := session.ReadMeta(name)
		if _, err := NoteDeletedOfProject(m); err != nil {
			t.Fatal(err)
		}
		session.RemoveMeta(name)
	}
	look := func(when string, paused bool) {
		for name, ofProject := range map[string]bool{"own": true, "shelved": true, "child": true, "gone": true, "other": false, "never": false} {
			if run := beginScheduledRun(t, name); run.OfProject != ofProject || run.Paused != (paused && ofProject) {
				t.Errorf("%s, %s: %+v", when, name, run)
			}
		}
	}
	look("paused", true)
	p.ask(HandleProjectLift)
	look("lifted", false)
	p.ask(HandleProjectPause)
	project, err := projectx.Get(p.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := projectx.Delete(context.Background(), project.ID, project.Revision); err != nil {
		t.Fatal(err)
	}
	look("the project deleted", false)
}

// Every request of a run is refused during a pause, and when the pause has come and gone since the
// run began. A later run goes on.
func TestAPauseEndsAScheduledRun(t *testing.T) {
	p := newArrivalProbe(t)
	p.ask(HandleProjectLift)
	before := beginScheduledRun(t, "own").At
	requests := []struct {
		name string
		h    http.HandlerFunc
		body string
	}{
		{"halt", HandleHaltSession, `{"disarm_report":true}`},
		{"start", HandleStartSession, ``},
		{"input", HandleSessionInput, `{"prompt":"x","source":"schedule","schedule_id":"s1"}`},
		{"stop after the run", HandleSessionStopAfterTurn, `{"on":true}`},
	}
	send := func(when, at string, refused bool) {
		t.Helper()
		for _, q := range requests {
			if !refused && q.name == "start" {
				continue // it would launch the real CLI
			}
			status, out := post(q.h, "own", "?origin=automatic&"+scheduledRunQuery+"="+url.QueryEscape(at), q.body)
			if got := status == http.StatusConflict && strings.Contains(out, `"project_paused"`); got != refused {
				t.Errorf("%s, %s: %d %s", when, q.name, status, out)
			}
		}
	}
	p.ask(HandleProjectPause)
	if _, err := noteResumed(context.Background(), p.own); err != nil {
		t.Fatal(err)
	}
	send("paused", before, true)
	send("paused, an instant nobody can read", "x", true)
	if status, out := post(HandleSessionStopAfterTurn, "own", "", `{"on":true}`); status != http.StatusOK {
		t.Errorf("the member's own: %d %s", status, out)
	}
	if status, out := post(HandleSessionStopAfterTurn, "own", "", `{"on":false}`); status != http.StatusOK {
		t.Errorf("the member's own: %d %s", status, out)
	}
	p.ask(HandleProjectLift)
	send("come and gone", before, true)
	if _, err := projectx.NoteTakenUp(context.Background(), p.project.ID, "own"); err != nil {
		t.Fatal(err)
	}
	send("come and gone, and what waited is taken up", before, true)
	if status, out := post(HandleScheduledRun, "own", "?"+scheduledRunQuery+"="+url.QueryEscape(before), ""); status != http.StatusOK || !strings.Contains(out, `"paused":true`) {
		t.Errorf("the run asks again: %d %s", status, out)
	}
	if m := readBack(t, "own"); m.StopAfterTurnAt != "" {
		t.Error("a later turn was given the run's stop")
	}
	later := beginScheduledRun(t, "own").At
	at, _ := time.Parse(time.RFC3339Nano, later)
	agents.NotePrompt("own", at)
	send("a later run", later, false)
}

// The stop after a run ends the turn of that run only.
func TestALaterTurnIsNotTheRunsToStop(t *testing.T) {
	newArrivalProbe(t)
	window := agents.PersonEnterWindow
	agents.PersonEnterWindow = 0 // the cases follow each other at once
	t.Cleanup(func() {
		agents.NotePrompt("other", time.Time{}) // drops the Enter's note, which would count for the next test
		agents.PersonEnterWindow = window
	})
	arm := func(run arrival) (status int, armed bool) {
		status, _ = post(HandleSessionStopAfterTurn, "other", "?"+scheduledRunQuery+"="+url.QueryEscape(run.Format(time.RFC3339Nano)), `{"on":true}`)
		return status, readBack(t, "other").StopAfterTurnAt != ""
	}
	run := arrival{Time: time.Now(), run: true}
	if status, armed := arm(run); status != http.StatusConflict || armed {
		t.Errorf("before its prompt: %d, armed %v", status, armed)
	}
	agents.NotePrompt("other", run.Time)
	if status, armed := arm(run); status != http.StatusOK || !armed {
		t.Errorf("after its prompt: %d, armed %v", status, armed)
	}
	NotePersonKeys("other", []byte("a draft"))
	if !agents.LastPromptOfRun("other", run.Time) {
		t.Error("superseded by keys that submit nothing")
	}
	if status, _ := arm(arrival{Time: run.Add(-time.Minute), run: true}); status != http.StatusConflict {
		t.Errorf("an earlier run: %d", status)
	}
	for what, ends := range map[string]func(){
		"the member's prompt": func() { agents.NotePrompt("other", time.Time{}); cancelStopArmOnNewPrompt("other") },
		"an Enter in the terminal": func() {
			NotePersonKeys("other", []byte("x\r"))
			setStopArm("other", false)
		},
		"an archive": func() {
			markArchived(&session.Meta{Name: "other"})
			setStopArm("other", false)
		},
		"a halt":        func() { stampHalted(readBack(t, "other"), false, false) },
		"a new process": func() { recordProcessStarted(readBack(t, "other")); setStopArm("other", false) },
	} {
		agents.NotePrompt("other", run.Time)
		ends()
		if status, armed := arm(run); status != http.StatusConflict || armed {
			t.Errorf("after %s: %d, armed %v", what, status, armed)
		}
	}
}

// pausingBody pauses and lifts while the request's body is read.
type pausingBody struct {
	*strings.Reader
	during func()
}

func (b *pausingBody) Read(p []byte) (int, error) {
	if b.during != nil {
		b.during()
		b.during = nil
	}
	return b.Reader.Read(p)
}

func TestARunsHaltIsAdmittedOnce(t *testing.T) {
	p := newArrivalProbe(t)
	p.ask(HandleProjectLift)
	halt := func(during func()) (int, string) {
		at := url.QueryEscape(beginScheduledRun(t, "own").At)
		r := httptest.NewRequest(http.MethodPost, "/sessions/own/halt?"+scheduledRunQuery+"="+at, &pausingBody{strings.NewReader("{}"), during})
		r.SetPathValue("name", "own")
		w := httptest.NewRecorder()
		HandleHaltSession(w, r)
		return w.Code, w.Body.String()
	}
	change := func(f func(context.Context, string) (projectx.Project, error)) {
		if _, err := changePause(context.Background(), p.project.ID, f); err != nil {
			t.Error(err)
		}
	}
	if status, out := halt(func() { change(projectx.SetPaused); change(projectx.LiftPause) }); status != http.StatusConflict || !strings.Contains(out, "project_paused") {
		t.Errorf("a pause while the request was read: %d %s", status, out)
	}
	// While it runs, the member's input does not go into what it ends.
	done, ref := admitRunHalt(readBack(t, "own"), arrival{Time: time.Now(), run: true})
	if ref != nil || !stopUnderWay("own") {
		t.Fatalf("refused %v, or not announced", ref)
	}
	done()
	release := noteLaunch(readBack(t, "own"), nil)
	if _, ref := admitRunHalt(readBack(t, "own"), arrival{Time: time.Now(), run: true}); ref == nil {
		t.Error("admitted beside a start")
	}
	release()
	if status, out := halt(nil); status != http.StatusOK || stopUnderWay("own") {
		t.Errorf("no pause: %d %s", status, out)
	}
}

// A start that waits for its launch is asked about the run again there.
func TestARunsStartIsAskedAtTheLaunch(t *testing.T) {
	p := newArrivalProbe(t)
	p.ask(HandleProjectLift)
	p.set("own", false)
	query := "?origin=automatic&" + scheduledRunQuery + "=" + url.QueryEscape(beginScheduledRun(t, "own").At)
	answer := make(chan string, 1)
	gitx.WithLaunchGate(func() {
		go func() {
			_, out := post(HandleStartSession, "own", query, "")
			answer <- out
		}()
		time.Sleep(300 * time.Millisecond) // past its first look
		for _, f := range []func(context.Context, string) (projectx.Project, error){projectx.SetPaused, projectx.LiftPause} {
			if _, err := changePause(context.Background(), p.project.ID, f); err != nil {
				t.Error(err)
			}
		}
	})
	if out := <-answer; !strings.Contains(out, "project_paused") {
		t.Errorf("started: %s", out)
	}
}

// A scheduled prompt that waits behind a turn goes with the pause, and its history hears of it.
func TestAPauseDropsQueuedRuns(t *testing.T) {
	p := newArrivalProbe(t)
	p.ask(HandleProjectLift)
	var dropped []agents.HeldDrop
	prev := agents.OnHeldDropped
	agents.OnHeldDropped = func(d agents.HeldDrop) { dropped = append(dropped, d) }
	t.Cleanup(func() { agents.OnHeldDropped = prev })
	for _, name := range []string{"own", "other"} {
		q := agents.NewTurnQueue(name, nil, agents.LedgerAtAccept)
		q.Accept(agents.TurnInput{Prompt: "a", Origin: agents.Origin{Kind: agents.OriginSchedule}, Schedule: agents.ScheduleRef{ID: "s1"}})
		q.Accept(agents.TurnInput{Prompt: "b", Origin: agents.Origin{Kind: agents.OriginPeer, From: "other"}})
	}
	p.ask(HandleProjectPause)
	if len(dropped) != 1 || dropped[0].Session != "own" || dropped[0].Schedule.ID != "s1" || dropped[0].Reason != agents.DropPaused {
		t.Errorf("dropped %+v", dropped)
	}
	if own, other := agents.HeldCount("own"), agents.HeldCount("other"); own != 1 || other != 2 {
		t.Errorf("%d and %d wait", own, other)
	}
}

// A pause that is lifted before its first pass has ended the runs that waited all the same.
func TestALiftedAtOncePauseDropsQueuedRuns(t *testing.T) {
	p := newArrivalProbe(t)
	p.ask(HandleProjectLift)
	q := agents.NewTurnQueue("own", nil, agents.LedgerAtAccept)
	q.Accept(agents.TurnInput{Prompt: "a", Origin: agents.Origin{Kind: agents.OriginSchedule}})
	for _, f := range []func(context.Context, string) (projectx.Project, error){projectx.SetPaused, projectx.LiftPause} {
		if _, err := changePause(context.Background(), p.project.ID, f); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(paths.AgentStateDir(), "held-peer", "own")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	SweepProjectPauses()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Tried again after a pass that could not read it, and for a project that is deleted by then.
	now, err := projectx.Get(p.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := projectx.Delete(context.Background(), now.ID, now.Revision); err != nil {
		t.Fatal(err)
	}
	SweepProjectPauses()
	if n := agents.HeldCount("own"); n != 0 {
		t.Errorf("%d wait", n)
	}
}

func TestATypedPromptIsKnownAsItsRuns(t *testing.T) {
	const name = "cxq_run"
	askingPane(t, name, false)
	run := arrival{Time: time.Now(), run: true}
	ours := func() bool {
		return agents.LastPromptOfRun(name, run.Time)
	}
	if status, out := post(HandleSessionInput, name, "?"+scheduledRunQuery+"="+url.QueryEscape(run.Format(time.RFC3339Nano)), scheduledInput); status != http.StatusOK || !ours() {
		t.Errorf("the run's: %d %s", status, out)
	}
	if status, out := post(HandleSessionInput, name, "", `{"prompt":"go on"}`); status != http.StatusOK || ours() {
		t.Errorf("the member's: %d %s", status, out)
	}
}

// The arm of a run that is superseded while it waits for the record leaves the newer arm as it is.
func TestALateStopOfARunKeepsANewerArm(t *testing.T) {
	newArrivalProbe(t)
	run := arrival{Time: time.Now(), run: true}
	agents.NotePrompt("other", run.Time)
	done := make(chan error, 1)
	UpdateSessionMeta("other", func(m *session.Meta) bool {
		go func() {
			_, _, err := setRunStopArm("other", run)
			done <- err
		}()
		time.Sleep(50 * time.Millisecond) // it waits for this record
		agents.NotePrompt("other", time.Time{})
		m.StopAfterTurnAt, m.SpendCapArmAt, m.SpendCapArmPrev = "a", "a", "b"
		return true
	})
	if err := <-done; err == nil {
		t.Error("armed")
	}
	if m := readBack(t, "other"); m.StopAfterTurnAt != "a" || m.SpendCapArmAt != "a" || m.SpendCapArmPrev != "b" {
		t.Errorf("the newer arm is %q %q %q", m.StopAfterTurnAt, m.SpendCapArmAt, m.SpendCapArmPrev)
	}
}

// An arm that is already written goes with the run's prompt, and with whatever comes after it.
func TestTheWrittenStopOfARunGoesWithIt(t *testing.T) {
	newArrivalProbe(t)
	run := arrival{Time: time.Now(), run: true}
	live := func() bool {
		_, live := session.StopArmedAt(readBack(t, "other"), time.Now())
		return live
	}
	for what, c := range map[string]struct {
		do   func()
		live bool
	}{
		"nothing":            {func() {}, true},
		"its prompt removed": {func() { agents.DropHeldOrigin("other", agents.OriginSchedule, agents.DropRemoved) }, false},
		"a newer prompt whose cancel read the record before the arm": {func() { agents.NotePrompt("other", time.Time{}) }, false},
		"the member's own arm": {func() { agents.NotePrompt("other", time.Time{}); setStopArm("other", true) }, true},
	} {
		q := agents.NewTurnQueue("other", nil, agents.LedgerAtAccept)
		q.Accept(agents.TurnInput{Prompt: "x", Origin: agents.Origin{Kind: agents.OriginSchedule}, RunAt: run.Time})
		if _, ok, err := setRunStopArm("other", run); !ok || err != nil {
			t.Fatalf("%s: not armed: %v", what, err)
		}
		c.do()
		if live() != c.live {
			t.Errorf("%s: live %v", what, !c.live)
		}
		agents.DropHeld("other", agents.DropTrashed)
		setStopArm("other", false)
	}
	agents.NotePrompt("other", run.Time)
	UpdateSessionMeta("other", func(m *session.Meta) bool { m.Archived = true; return true })
	if _, _, err := setRunStopArm("other", run); err == nil {
		t.Error("armed on the shelf")
	}
}

// The budget's arm can be of the same second as one that a run has left behind.
func TestTheBudgetsArmIsNotARuns(t *testing.T) {
	now := time.Now()
	at := now.Format(time.RFC3339)
	m := session.Meta{Name: "nobody", StopAfterTurnAt: at, StopRunArmAt: at, StopRunAt: now.Format(time.RFC3339Nano)}
	if _, live := session.StopArmedAt(m, now); live {
		t.Fatal("the run's arm is live without its prompt")
	}
	armForCrossing(&m, now, now)
	if _, live := session.StopArmedAt(m, now); !live || m.SpendCapArmAt != at {
		t.Errorf("the budget's arm: live %v, %+v", live, m)
	}
	// One that is displaced keeps its run.
	agents.NotePrompt("nobody", now)
	defer agents.NotePrompt("nobody", time.Time{})
	m = session.Meta{Name: "nobody", StopAfterTurnAt: at, StopRunArmAt: at, StopRunAt: now.Format(time.RFC3339Nano)}
	for _, bound := range []time.Duration{-time.Minute, time.Minute} { // also one that covers the crossing
		c := m
		armForCrossing(&c, now.Add(bound), now)
		if c.SpendCapArmPrev != at || c.StopRunArmAt != at || !session.SpendCapOwnsArm(c) {
			t.Errorf("displaced by %v: %+v", bound, c)
		}
	}
	armForCrossing(&m, now, now)
	if m.SpendCapArmPrev != "" || !session.SpendCapOwnsArm(m) {
		t.Errorf("of the same second: %+v", m)
	}
}

// A run's stop that comes after the budget's does not take its place.
func TestARunsStopKeepsTheBudgets(t *testing.T) {
	newArrivalProbe(t)
	run := arrival{Time: time.Now(), run: true}
	agents.NotePrompt("other", run.Time)
	budget := run.Add(-time.Minute).Format(time.RFC3339)
	UpdateSessionMeta("other", func(m *session.Meta) bool {
		m.SpendCapUSD, m.SpendCapHitAt = 1, budget
		m.StopAfterTurnAt, m.SpendCapArmAt = budget, budget
		return true
	})
	if _, ok, err := setRunStopArm("other", run); !ok || err != nil {
		t.Fatal(ok, err)
	}
	live := func() bool {
		_, live := session.StopArmedAt(readBack(t, "other"), time.Now())
		return live
	}
	agents.NotePrompt("other", time.Time{})
	if m := readBack(t, "other"); m.StopAfterTurnAt != budget || !live() {
		t.Errorf("the budget's stop is gone: %+v", m)
	}
	agents.NotePrompt("other", run.Time)
	if _, ok := setSpendCap("other", 9, session.Spend{USD: 2}); !ok || !live() {
		t.Error("the run's stop does not come back")
	}
	agents.NotePrompt("other", time.Time{})
	if live() {
		t.Error("what came back is not the run's")
	}
}

// Nor does it take the place of the member's, which is all the budget has when it covers the crossing.
func TestARunsStopKeepsTheMembers(t *testing.T) {
	newArrivalProbe(t)
	run := arrival{Time: time.Now(), run: true}
	agents.NotePrompt("other", run.Time)
	member := run.Add(-time.Minute)
	UpdateSessionMeta("other", func(m *session.Meta) bool {
		m.StopAfterTurnAt = member.Format(time.RFC3339)
		armForCrossing(m, run.Time, run.Time)
		return m.SpendCapArmAt == ""
	})
	if _, ok, err := setRunStopArm("other", run); !ok || err != nil {
		t.Fatal(ok, err)
	}
	agents.NotePrompt("other", time.Time{})
	m := readBack(t, "other")
	if _, live := session.StopArmedAt(m, time.Now()); !live || m.StopAfterTurnAt != member.Format(time.RFC3339) {
		t.Errorf("the member's stop is gone: %+v", m)
	}
}

// The Enter of a person that follows the Enter of a run is the later one, although the run's request
// still goes on. The notice of an agent belongs to the run's turn.
func TestAnEnterAfterTheRunsIsLater(t *testing.T) {
	const name = "cxq_later"
	askingPane(t, name, false)
	path, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	script, _ := os.ReadFile(path)
	dir := t.TempDir()
	hold := "case \"$*\" in send-keys*Enter) : > '" + dir + "/pressed'; while [ ! -e '" + dir + "/go' ]; do /bin/sleep 0.02; done ;; esac\n"
	if err := os.WriteFile(path, append(script, hold...), 0o755); err != nil {
		t.Fatal(err)
	}
	window := agents.PersonEnterWindow
	t.Cleanup(func() { agents.PersonEnterWindow = window })
	run := arrival{Time: time.Now(), run: true}
	query := "?" + scheduledRunQuery + "=" + url.QueryEscape(run.Format(time.RFC3339Nano))
	sent := make(chan int, 1)
	go func() {
		status, _ := post(HandleSessionInput, name, query, scheduledInput)
		sent <- status
	}()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(dir + "/pressed"); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no Enter")
		}
	}
	if !agents.LastPromptOfRun(name, run.Time) {
		t.Error("the run is not known at its Enter")
	}
	NotePersonKeys(name, []byte("\r"))
	writeFile(t, dir+"/go", "")
	if status := <-sent; status != http.StatusOK || agents.LastPromptOfRun(name, run.Time) {
		t.Errorf("%d: the run took the place of what came after it", status)
	}

	// The person's Enter may still be on its way when the next one of a run goes in.
	if status, out := post(HandleSessionInput, name, query, scheduledInput); status != http.StatusOK || agents.LastPromptOfRun(name, run.Time) {
		t.Errorf("%d %s: the run counts as later than an Enter that may still come", status, out)
	}
	agents.PersonEnterWindow = 0
	if status, out := post(HandleSessionInput, name, query, scheduledInput); status != http.StatusOK {
		t.Fatal(status, out)
	}
	if err := injectSessionPrompt(name, "a notice", agents.Origin{Kind: agents.OriginNotice}); err != nil {
		t.Fatal(err)
	}
	if !agents.LastPromptOfRun(name, run.Time) {
		t.Error("a notice counts as a newer prompt")
	}
}
