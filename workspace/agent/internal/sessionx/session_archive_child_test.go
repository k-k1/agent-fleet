package sessionx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

// A stop leaves the evidence only when it found the session idle after an ended turn.
func TestAHaltRecordsAFinishedTurn(t *testing.T) {
	childEnv(t)
	for name, state := range map[string]string{"idle1": "idle", "busy1": "working"} {
		m := childMeta(t, name, func(m *session.Meta) {
			m.Kind, m.Driver, m.StoppedAt, m.FinishedStopAt = "codex", session.DriverManaged, "", ""
		})
		sid := session.UUID(m.Dir, m.Name)
		if state == "idle" {
			status.PersistTurnEnd(sid, state)
		} else {
			status.Persist(sid, state)
		}
		if _, err := haltSessionMeta(m); err != nil {
			t.Fatal(err)
		}
		after, _ := session.ReadMeta(name)
		if got := turnFinished(after); got != (state == "idle") {
			t.Errorf("%s: finished = %v (%+v)", name, got, after)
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
	if err := reserveSpawnSlot("boss"); err != nil {
		t.Fatalf("the last start: %v", err)
	}
	if err := reserveSpawnSlot("boss"); err == nil {
		t.Fatal("one more than the cap was let through")
	}
	slot := &spawnSlot{parent: "boss"}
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
