package sessionx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

const childStopped = "2027-01-01T10:00:00Z"

// childEnv is a parent and one stopped child of it that finished its turn.
func childEnv(t *testing.T) (running map[string]bool) {
	t.Helper()
	_, running = archiveStoppedEnv(t)
	saveMeta(t, session.Meta{Name: "boss", Kind: session.KindClaude, Dir: t.TempDir()})
	return running
}

func saveMeta(t *testing.T, m session.Meta) session.Meta {
	t.Helper()
	if err := session.WriteMetaChecked(m); err != nil {
		t.Fatal(err)
	}
	return m
}

func childMeta(t *testing.T, name string, edit func(*session.Meta)) session.Meta {
	t.Helper()
	m := session.Meta{Name: name, Kind: session.KindClaude, Dir: t.TempDir(), Origin: session.OriginSession,
		OriginSession: "boss", StoppedAt: childStopped, FinishedStopAt: childStopped}
	if edit != nil {
		edit(&m)
	}
	return saveMeta(t, m)
}

func askArchive(t *testing.T, parent, name string) (int, string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/sessions/"+name+"/archive-child", strings.NewReader(`{"parent":"`+parent+`"}`))
	r.SetPathValue("name", name)
	w := httptest.NewRecorder()
	HandleArchiveChild(w, r)
	return w.Code, w.Body.String()
}

func TestAParentArchivesItsFinishedChild(t *testing.T) {
	childEnv(t)
	fakeCodex(t)
	childMeta(t, "halted", nil)
	ended := childMeta(t, "ended", func(m *session.Meta) { m.FinishedStopAt = "" })
	status.PersistTurnEnd(session.UUID(ended.Dir, ended.Name), "idle")
	childMeta(t, "codex1", func(m *session.Meta) { m.Kind, m.Driver = "codex", session.DriverManaged })
	for _, name := range []string{"halted", "ended", "codex1"} {
		if code, body := askArchive(t, "boss", name); code != http.StatusOK {
			t.Errorf("%s: %d %s", name, code, body)
		}
		if m, _ := session.ReadMeta(name); !m.Archived || m.ArchivedBy != "boss" {
			t.Errorf("%s: %+v", name, m)
		}
	}
	if n := countChildren("boss"); n != 0 {
		t.Errorf("%d slots still taken", n)
	}
}

func TestAParentIsRefused(t *testing.T) {
	running := childEnv(t)
	fakeCodex(t)
	childMeta(t, "running", nil)
	running["running"] = true
	childMeta(t, "cut", func(m *session.Meta) { m.FinishedStopAt = "" })
	working := childMeta(t, "working", nil)
	status.Persist(session.UUID(working.Dir, working.Name), "working")
	childMeta(t, "again", func(m *session.Meta) { m.StoppedAt = "2027-01-01T11:00:00Z" }) // ran after the stop that saw it finished
	childMeta(t, "codexcut", func(m *session.Meta) {
		m.Kind, m.Driver, m.FinishedStopAt = "codex", session.DriverManaged, ""
	})
	asking := childMeta(t, "asking", nil)
	status.WritePendingQuestion(session.UUID(asking.Dir, asking.Name), []byte(`{}`))
	childMeta(t, "locked", func(m *session.Meta) { m.Locked = true })
	childMeta(t, "parented", nil)
	childMeta(t, "grandchild", func(m *session.Meta) { m.OriginSession = "parented" })
	childMeta(t, "kept", func(m *session.Meta) { m.ArchiveKept = true })
	childMeta(t, "stranger", func(m *session.Meta) { m.OriginSession = "other" })
	childMeta(t, "forked", func(m *session.Meta) { m.Origin = session.OriginHandoff })

	for name, reason := range map[string]string{
		"running": archiveSkipLive, "cut": archiveSkipUnfinished, "working": archiveSkipUnfinished,
		"again": archiveSkipUnfinished, "codexcut": archiveSkipUnfinished, "asking": archiveSkipNeedsMember,
		"locked": archiveSkipLocked, "parented": archiveSkipChildren, "kept": archiveSkipKept,
		"stranger": archiveSkipNotChild, "forked": archiveSkipNotChild, "boss": archiveSkipNotChild,
	} {
		code, body := askArchive(t, "boss", name)
		if code != http.StatusConflict || !strings.Contains(body, "archive_child_"+reason+`"`) {
			t.Errorf("%s: %d %s, want %s", name, code, body, reason)
		}
		if archivedOnDisk(t, name) {
			t.Errorf("%s was archived", name)
		}
	}
	if code, _ := askArchive(t, "nobody", "cut"); code != http.StatusForbidden {
		t.Errorf("an unknown parent: %d", code)
	}
}

// What the member restores is theirs: the parent does not fold it up again.
func TestARestoredChildStays(t *testing.T) {
	childEnv(t)
	childMeta(t, "done", nil)
	if code, body := askArchive(t, "boss", "done"); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	r := httptest.NewRequest(http.MethodPost, "/sessions/done/restore", nil)
	r.SetPathValue("name", "done")
	w := httptest.NewRecorder()
	HandleRestoreSession(w, r)
	m, _ := session.ReadMeta("done")
	if w.Code != http.StatusOK || m.Archived || !m.ArchiveKept || m.ArchivedBy != "" {
		t.Fatalf("restore: %d %+v", w.Code, m)
	}
	if n := countChildren("boss"); n != 1 {
		t.Errorf("a restored child takes %d slots", n)
	}
	if code, body := askArchive(t, "boss", "done"); !strings.Contains(body, archiveSkipKept) {
		t.Errorf("%d %s", code, body)
	}
}

// fakeCodex gives the "codex" kind a runtime whose answers the test sets.
func fakeCodex(t *testing.T) *fakeRuntimeAgent {
	t.Helper()
	f := &fakeRuntimeAgent{Agent: AgentOf("codex")}
	t.Cleanup(agentreg.SwapForTest("codex", f))
	return f
}

func managedChild(t *testing.T, name string) session.Meta {
	t.Helper()
	return childMeta(t, name, func(m *session.Meta) {
		m.Kind, m.Driver, m.StoppedAt, m.FinishedStopAt = "codex", session.DriverManaged, "", ""
	})
}

// A stop leaves the evidence only when it found the runtime there, idle, after an ended turn.
func TestAHaltRecordsAFinishedTurn(t *testing.T) {
	childEnv(t)
	f := fakeCodex(t)
	for name, tc := range map[string]struct {
		state                 string
		alive, busy, inFlight bool
		want                  bool
	}{
		"idle1":     {state: "idle", alive: true, want: true},
		"working1":  {state: "working", alive: true},
		"busy1":     {state: "idle", alive: true, busy: true},
		"inflight1": {state: "idle", alive: true, inFlight: true},
		"nohandle1": {state: "idle"},
	} {
		m := managedChild(t, name)
		sid := session.UUID(m.Dir, m.Name)
		if tc.state == "idle" {
			status.PersistTurnEnd(sid, tc.state)
		} else {
			status.Persist(sid, tc.state)
		}
		f.name, f.alive, f.busy, f.inFlight = name, tc.alive, tc.busy, tc.inFlight
		if _, err := haltProving(m); err != nil {
			t.Fatal(err)
		}
		after := readChildMeta(t, name)
		if got := turnFinished(after); got != tc.want {
			t.Errorf("%s: finished = %v (%+v)", name, got, after)
		}
	}
	// A second stop finds nothing to look at and keeps what the first one saw; a new process ends that.
	f.name, f.alive, f.busy, f.inFlight = "idle1", false, false, false
	if _, err := haltProving(readChildMeta(t, "idle1")); err != nil {
		t.Fatal(err)
	}
	if m := readChildMeta(t, "idle1"); !turnFinished(m) {
		t.Errorf("a second stop lost the proof: %+v", m)
	}
	if err := forgetFinishedStop("idle1", true); err != nil {
		t.Fatal(err)
	}
	if m := readChildMeta(t, "idle1"); turnFinished(m) {
		t.Errorf("the proof outlived a new process: %+v", m)
	}
}

// An ended turn in the status record says nothing about a Managed runtime that outlives the Agent.
func TestAStatusRecordAloneDoesNotProveAManagedStop(t *testing.T) {
	childEnv(t)
	fakeCodex(t)
	m := childMeta(t, "lost", func(m *session.Meta) {
		m.Kind, m.Driver, m.FinishedStopAt = "codex", session.DriverManaged, ""
	})
	status.PersistTurnEnd(session.UUID(m.Dir, m.Name), "idle")
	if code, body := askArchive(t, "boss", "lost"); code == http.StatusOK {
		t.Fatalf("archived: %s", body)
	}
}

// The stop waits for an input that is on its way in, and then sees it.
func TestAHaltWaitsForAnInputBeforeItJudges(t *testing.T) {
	childEnv(t)
	f := fakeCodex(t)
	m := managedChild(t, "raced")
	status.PersistTurnEnd(session.UUID(m.Dir, m.Name), "idle")
	f.name, f.alive = "raced", true
	lease, err := lifegate.Enter(context.Background(), "raced")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := haltProving(m); done <- err }()
	for lifegate.WritersWaiting("raced") == 0 {
		select {
		case <-done:
			t.Fatal("the halt did not wait for the input")
		case <-time.After(time.Millisecond):
		}
	}
	f.busy = true // the input became a turn
	lease.Release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if after := readChildMeta(t, "raced"); turnFinished(after) {
		t.Errorf("the stop of a turn that had just begun counts as finished: %+v", after)
	}
}

// Input that cannot be read is input: archiving would drop it.
func TestAnUnreadableQueueKeepsTheChild(t *testing.T) {
	childEnv(t)
	childMeta(t, "queued", nil)
	dir := filepath.Join(paths.AgentStateDir(), "pending-peer", "queued")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, "x.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, body := askArchive(t, "boss", "queued"); !strings.Contains(body, archiveSkipQueued) {
		t.Errorf("an undecodable message: %s", body)
	}
	if _, err := os.Stat(bad); err != nil {
		t.Errorf("the message was removed: %v", err)
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if code, body := askArchive(t, "boss", "queued"); code == http.StatusOK || archivedOnDisk(t, "queued") {
		t.Errorf("an unreadable directory: %d %s", code, body)
	}
}

// The start is on the parent's meta before anything launches, and a create that fails gives it back
// only to the count it came from.
func TestAStartIsCountedBeforeTheLaunch(t *testing.T) {
	childEnv(t)
	starts := func() int { return readChildMeta(t, "boss").ChildStarts }
	slot, err := reserveSpawnSlot("boss")
	if err != nil || starts() != 1 {
		t.Fatalf("reserved: %d %v", starts(), err)
	}
	slot.release()
	slot.release()
	if starts() != 0 {
		t.Fatalf("a failed create left %d", starts())
	}
	inFlight, err := reserveSpawnSlot("boss")
	if err != nil {
		t.Fatal(err)
	}
	memberWrote("boss")
	if starts() != 1 {
		t.Errorf("a child still being created is not in the new count: %d", starts())
	}
	inFlight.release()
	if starts() != 0 {
		t.Errorf("its failure left %d", starts())
	}
	meta := filepath.Join(session.MetaDir(), "boss.json")
	if err := os.WriteFile(meta, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reserveSpawnSlot("boss"); err == nil {
		t.Error("a start that cannot be counted was let through")
	}
}

func TestTypingAndSendingInTheTerminalCounts(t *testing.T) {
	childEnv(t)
	starts := func() int { return readChildMeta(t, "boss").ChildStarts }
	for _, tc := range []struct {
		keys []string
		want int
	}{
		{[]string{"\r"}, 7},
		{[]string{"\x1b[B", "\r"}, 7},
		{[]string{"\x1b[I", "\x1b[12;40R", "\r"}, 7},
		{[]string{"\x1b[200~a\rb\x1b[201~"}, 7},
		{[]string{"ab", "\x1b\r"}, 7},
		{[]string{"ab", "\x15", "\r"}, 7},
		{[]string{"\x1b[200~a", "b", "\r", "c"}, 7},
		{[]string{"a", "\x7f", "\r"}, 7},
		{[]string{"続", "\x7f", "\r"}, 7},
		{[]string{"ab", "\x17", "\r"}, 7},
		{[]string{"\x1b[200~a", "\r", "b\x1b[201~", "\r"}, 0},
		{[]string{"ab", "\x7f", "\r"}, 0},
		{[]string{"g", "o", "\r"}, 0},
		{[]string{"\x1b[200~go on\x1b[201~", "\r"}, 0},
		{[]string{"続けて\r"}, 0},
	} {
		UpdateSessionMeta("boss", func(m *session.Meta) bool { m.ChildStarts = 7; return true })
		forgetTypedInput("boss")
		for _, k := range tc.keys {
			NoteMemberTyped("boss", []byte(k))
		}
		if got := starts(); got != tc.want {
			t.Errorf("%q: %d, want %d", tc.keys, got, tc.want)
		}
	}
}

// Archiving does not lower the count of starts; only the member's own message does.
func TestTheStartsOfAParentAreCapped(t *testing.T) {
	childEnv(t)
	if _, ok := UpdateSessionMeta("boss", func(m *session.Meta) bool {
		m.ChildStarts = session.SpawnStartsPerMember - 1
		return true
	}); !ok {
		t.Fatal("no parent")
	}
	slot, err := reserveSpawnSlot("boss")
	if err != nil {
		t.Fatalf("the last start: %v", err)
	}
	if _, err := reserveSpawnSlot("boss"); err == nil {
		t.Fatal("one more than the cap was let through")
	}
	if err := slot.publish(session.Meta{Name: "last", Kind: session.KindClaude, Origin: session.OriginSession, OriginSession: "boss"}); err != nil {
		t.Fatal(err)
	}
	starts := func() int { m, _ := session.ReadMeta("boss"); return m.ChildStarts }
	if got := starts(); got != session.SpawnStartsPerMember {
		t.Fatalf("counted %d", got)
	}
	if fork := forkMeta(readChildMeta(t, "boss"), "fork1", "", "boss", ""); fork.ChildStarts != session.SpawnStartsPerMember {
		t.Errorf("a fork starts over: %d", fork.ChildStarts)
	}
	say := func(query, body string) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := httptest.NewRequest(http.MethodPost, "/sessions/boss/input"+query, strings.NewReader(body)).WithContext(ctx)
		r.SetPathValue("name", "boss")
		HandleSessionInput(httptest.NewRecorder(), r)
	}
	// Nothing but the member's own text: no schedule, no assistant, no keys.
	say("", `{"prompt":"go","source":"schedule"}`)
	say("", `{"prompt":"go","report_to":"conv1"}`)
	say("?by=assistant", `{"prompt":"go"}`)
	say("", `{"keys":["Enter"]}`)
	if got := starts(); got != session.SpawnStartsPerMember {
		t.Errorf("reset by input that is not the member's: %d", got)
	}
	say("", `{"prompt":"go on"}`)
	if got := starts(); got != 0 {
		t.Errorf("the member's message left %d", got)
	}
}

func readChildMeta(t *testing.T, name string) session.Meta {
	t.Helper()
	m, ok := session.ReadMeta(name)
	if !ok {
		t.Fatalf("no session %s", name)
	}
	return m
}

// A mark that cannot be cleared keeps the session stopped.
func TestNothingStartsWhileTheStopMarkStands(t *testing.T) {
	childEnv(t)
	m := managedChild(t, "marked")
	UpdateSessionMeta("marked", func(m *session.Meta) bool { m.StoppedAt, m.FinishedStopAt = childStopped, childStopped; return true })
	if err := os.Chmod(session.MetaDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(session.MetaDir(), 0o700) })
	d := &launchCounter{}
	if _, err := resumeManagedFor(d, readChildMeta(t, m.Name), true); err == nil || d.resumed != 0 {
		t.Errorf("resumed %d times, err %v", d.resumed, err)
	}
}

type launchCounter struct {
	agents.Driver
	resumed int
}

func (d *launchCounter) Resume(session.Meta) (agents.ThreadHandle, error) {
	d.resumed++
	return nil, errors.New("launched")
}

// An armed stop judges again once it holds the gate.
func TestAnArmReleasedWhileTheStopWaitsStopsNothing(t *testing.T) {
	childEnv(t)
	f := fakeCodex(t)
	m := managedChild(t, "armed")
	f.name, f.alive = "armed", true
	arm := time.Now().Format(time.RFC3339)
	UpdateSessionMeta("armed", func(m *session.Meta) bool { m.StopAfterTurnAt = arm; return true })
	lease, err := lifegate.Enter(context.Background(), "armed")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	old := armKey(t, "armed")
	go func() { done <- StopArmedSession("armed", old) }()
	for lifegate.WritersWaiting("armed") == 0 {
		time.Sleep(time.Millisecond)
	}
	UpdateSessionMeta("armed", func(m *session.Meta) bool { m.StopAfterTurnAt = ""; return true })
	lease.Release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if after := readChildMeta(t, m.Name); after.StoppedAt != "" {
		t.Errorf("stopped by an arm that was released: %+v", after)
	}
	// Nor by an arm set while it waited, in the same second: that one is for the turn beginning.
	setStopArm("armed", true)
	old = armKey(t, "armed")
	if lease, err = lifegate.Enter(context.Background(), "armed"); err != nil {
		t.Fatal(err)
	}
	go func() { done <- StopArmedSession("armed", old) }()
	for lifegate.WritersWaiting("armed") == 0 {
		time.Sleep(time.Millisecond)
	}
	setStopArm("armed", true)
	lease.Release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if after := readChildMeta(t, m.Name); after.StoppedAt != "" || after.StopAfterTurnAt == "" {
		t.Errorf("stopped by a newer arm: %+v", after)
	}
	// Without the gate it stops nothing and keeps the arm.
	UpdateSessionMeta("armed", func(m *session.Meta) bool { m.StopAfterTurnAt, m.StopArmID = arm, ""; return true })
	lease, err = lifegate.Enter(context.Background(), "armed")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	prev := haltProveWait
	haltProveWait = 10 * time.Millisecond
	defer func() { haltProveWait = prev }()
	if err := StopArmedSession("armed", armKey(t, "armed")); err == nil {
		t.Error("the stop went ahead without the gate")
	}
	if after := readChildMeta(t, "armed"); after.StoppedAt != "" || after.StopAfterTurnAt != arm {
		t.Errorf("%+v", after)
	}
}

func armKey(t *testing.T, name string) string {
	t.Helper()
	return session.StopArmKey(readChildMeta(t, name))
}

// The arm the caller judged is the one that stops; one set between the judgement and the stop, within
// the same second too, does not. An arm stored without an id stops while it is unchanged.
func TestAReplacedArmStopsNothing(t *testing.T) {
	childEnv(t)
	f := fakeCodex(t)
	m := managedChild(t, "rearmed")
	f.name, f.alive = "rearmed", true
	at := time.Now().Format(time.RFC3339)
	UpdateSessionMeta("rearmed", func(m *session.Meta) bool { m.StopAfterTurnAt = at; return true })
	legacy := armKey(t, "rearmed")
	setStopArm("rearmed", true)
	judged := armKey(t, "rearmed")
	setStopArm("rearmed", true)
	for _, old := range []string{legacy, judged} {
		if err := StopArmedSession("rearmed", old); err != nil {
			t.Fatal(err)
		}
		if after := readChildMeta(t, m.Name); after.StoppedAt != "" || after.StopAfterTurnAt == "" {
			t.Errorf("stopped by an arm nobody judged (%s): %+v", old, after)
		}
	}
	UpdateSessionMeta("rearmed", func(m *session.Meta) bool { m.StopAfterTurnAt, m.StopArmID = at, ""; return true })
	if err := StopArmedSession("rearmed", armKey(t, "rearmed")); err != nil {
		t.Fatal(err)
	}
	if after := readChildMeta(t, m.Name); after.StoppedAt == "" {
		t.Errorf("an arm without an id did not stop: %+v", after)
	}
}

// A line typed and never sent goes with its process.
func TestTypedTextDoesNotOutliveItsProcess(t *testing.T) {
	childEnv(t)
	UpdateSessionMeta("boss", func(m *session.Meta) bool { m.ChildStarts = 7; return true })
	forgetTypedInput("boss")
	NoteMemberTyped("boss", []byte("abc"))
	recordProcessStarted(readChildMeta(t, "boss"))
	NoteMemberTyped("boss", []byte("\r"))
	if got := readChildMeta(t, "boss").ChildStarts; got != 7 {
		t.Errorf("an empty Enter in a new process counted as a message: %d", got)
	}
}

// A stop drops the typed line too: an Enter into the empty box afterwards sends nothing.
func TestAStopDropsTheTypedLine(t *testing.T) {
	childEnv(t)
	UpdateSessionMeta("boss", func(m *session.Meta) bool { m.ChildStarts = 7; return true })
	NoteMemberTyped("boss", []byte("abc"))
	if _, err := haltSessionMeta(readChildMeta(t, "boss")); err != nil {
		t.Fatal(err)
	}
	NoteMemberTyped("boss", []byte("\r"))
	if got := readChildMeta(t, "boss").ChildStarts; got != 7 {
		t.Errorf("an empty Enter after a stop counted as a message: %d", got)
	}
}
