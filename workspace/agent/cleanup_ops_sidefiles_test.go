package main

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

// Deleting a session drops the files that hold its text: the kiro ACP recorder (the whole ACP
// traffic), the stored first prompt of a project and the prompts Agent Fleet sent.
func TestRemoveSessionSideFilesDropsItsText(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	files := []string{
		filepath.Join(paths.AgentStateDir(), "kiro-acp", "sdel1.jsonl"),
		filepath.Join(paths.AgentStateDir(), "session-project-prompt", "sdel1.json"),
		filepath.Join(paths.AgentStateDir(), "session-injections", "sdel1.json"),
	}
	for _, p := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removeSessionSideFiles("sdel1")
	for _, p := range files {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s survived the deletion, stat err=%v", filepath.Base(filepath.Dir(p)), err)
		}
	}
}

// promptSession is a stopped session of a project with a stored first prompt.
func promptSession(t *testing.T, name, state string, attempts int) (file string, body []byte) {
	t.Helper()
	cacheTestHome(t)
	tmuxSays(t, tmuxNoServer)
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: "codex", ProjectID: "prj_1", InitialPromptState: state})
	file = filepath.Join(paths.AgentStateDir(), "session-project-prompt", name+".json")
	body = fmt.Appendf(nil, `{"id":"pp_1","project":"prj_1","task":"only here","attempts":%d}`, attempts)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return file, body
}

// A first task that waits for its files is stored nowhere else, so the trash carries it. Whatever
// the session's state says, a prompt never attempted has not arrived.
func TestTrashCarriesAnUnsentProjectPrompt(t *testing.T) {
	for name, state := range map[string]string{"sprompt1": "", "sprompt4": session.InitialPromptDelivered} {
		file, body := promptSession(t, name, state, 0)
		m, _ := session.ReadMeta(name)
		id, _, err := trashSession(m, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatalf("%s: the prompt outlived its session: %v", name, err)
		}
		if _, err := restoreCleanupArchive(id); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, body) {
			t.Fatalf("%s: restored prompt = %q, %v", name, got, err)
		}
	}
}

// Nothing settles a delivery that was under way when its session was deleted, and "pending" would
// refuse to send the task again for good.
func TestRestoredProjectPromptIsNotPending(t *testing.T) {
	promptSession(t, "sprompt5", session.InitialPromptPending, 1)
	m, _ := session.ReadMeta("sprompt5")
	id, _, err := trashSession(m, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restoreCleanupArchive(id); err != nil {
		t.Fatal(err)
	}
	if m, _ := session.ReadMeta("sprompt5"); m.InitialPromptState != session.InitialPromptUnknown {
		t.Fatalf("restored state = %q", m.InitialPromptState)
	}
}

// Once the task has arrived it is part of the conversation, and the project's text beside it goes.
func TestTrashLeavesADeliveredProjectPrompt(t *testing.T) {
	file, _ := promptSession(t, "sprompt2", session.InitialPromptDelivered, 1)
	m, _ := session.ReadMeta("sprompt2")
	id, _, err := trashSession(m, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restoreCleanupArchive(id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("a delivered prompt came back: %v", err)
	}
}

// A delivery that begins or ends while the archive is written makes the archived copy wrong.
func TestTrashStopsForAProjectPromptBeingSent(t *testing.T) {
	for name, c := range map[string]struct {
		state     string
		attempts  int
		meanwhile func(t *testing.T, name, file string)
	}{
		"sprompt3": {"", 0, func(t *testing.T, _, file string) {
			if err := os.WriteFile(file, []byte(`{"id":"pp_1","project":"prj_1","task":"only here","attempts":1}`), 0o600); err != nil {
				t.Error(err)
			}
		}},
		"sprompt6": {session.InitialPromptPending, 1, func(_ *testing.T, name, _ string) {
			sessionx.UpdateSessionMeta(name, func(m *session.Meta) bool {
				m.InitialPromptState = session.InitialPromptUnknown
				return true
			})
		}},
	} {
		file, _ := promptSession(t, name, c.state, c.attempts)
		prev := trashAfterArchive
		trashAfterArchive = func(session.Meta) { c.meanwhile(t, name, file) }
		m, _ := session.ReadMeta(name)
		_, _, err := trashSession(m, false)
		trashAfterArchive = prev
		if err == nil {
			t.Fatalf("%s: the session was deleted under a delivery", name)
		}
		if _, ok := session.ReadMeta(name); !ok {
			t.Fatalf("%s: the session is gone", name)
		}
		if trashHolds(t, name) {
			t.Fatalf("%s: the aborted trash left its archive behind", name)
		}
	}
}

// The record of injected prompts leaves the disk with its session, for a deleted shell too, and a
// restore brings it back as it was, for the badges and folds of the chat view.
func TestTrashCarriesTheInjectedPrompts(t *testing.T) {
	for name, kind := range map[string]string{"sinject1": session.KindClaude, "sinject2": "codex", "sinject3": session.KindShell} {
		cacheTestHome(t)
		tmuxSays(t, tmuxNoServer)
		session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: kind})
		file := sessionx.SessionInjectionsPath(name)
		body := []byte(`[{"text":"do it","source":"operator"},{"text":"rules\n\ntask","source":"","block":"rules"}]`)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, body, 0o600); err != nil {
			t.Fatal(err)
		}
		m, _ := session.ReadMeta(name)
		id, _, err := trashSession(m, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatalf("%s: the injected prompts outlived their session: %v", name, err)
		}
		if _, err := restoreCleanupArchive(id); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, body) {
			t.Fatalf("%s: restored record = %q, %v", name, got, err)
		}
	}
}

// A record the trash cannot hold costs the restored session its badges, never the delete.
func TestTrashGoesOnWithoutAnUnreadableInjectionRecord(t *testing.T) {
	cacheTestHome(t)
	tmuxSays(t, tmuxNoServer)
	session.WriteMeta(session.Meta{Name: "sinject4", Dir: t.TempDir(), Kind: "codex"})
	if err := os.MkdirAll(sessionx.SessionInjectionsPath("sinject4"), 0o700); err != nil { // reads fail
		t.Fatal(err)
	}
	m, _ := session.ReadMeta("sinject4")
	id, _, err := trashSession(m, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restoreCleanupArchive(id); err != nil {
		t.Fatal(err)
	}
	if _, ok := session.ReadMeta("sinject4"); !ok {
		t.Fatal("the session did not come back")
	}
}

// Some senders record a prompt only once it was delivered. A record that lands after the archive was
// written is in no archive, so the delete stops, for a session on its own and with its folder.
func TestTrashStopsForAPromptRecordedMeanwhile(t *testing.T) {
	for _, before := range []string{"", `[{"text":"first","source":"slack"}]`} {
		for name, trash := range map[string]func(m session.Meta) error{
			"sinject5": func(m session.Meta) error { _, _, err := trashSession(m, false); return err },
			"sinject6": func(m session.Meta) error {
				_, err := removeWithShellTrash([]session.Meta{m}, func(session.Meta) bool { return true }, func() error { return nil })
				return err
			},
		} {
			cacheTestHome(t)
			tmuxSays(t, tmuxNoServer)
			session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindShell})
			file := sessionx.SessionInjectionsPath(name)
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			if before != "" {
				if err := os.WriteFile(file, []byte(before), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			after := []byte(`[{"text":"first","source":"slack"},{"text":"late","source":"slack"}]`)
			prev := trashAfterArchive
			trashAfterArchive = func(session.Meta) {
				if err := os.WriteFile(file, after, 0o600); err != nil {
					t.Error(err)
				}
			}
			m, _ := session.ReadMeta(name)
			err := trash(m)
			trashAfterArchive = prev
			if err == nil {
				t.Fatalf("%s: deleted with a record that is in no archive", name)
			}
			if _, ok := session.ReadMeta(name); !ok {
				t.Fatalf("%s: the session is gone", name)
			}
			if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, after) {
				t.Fatalf("%s: record = %q, %v", name, got, err)
			}
			if trashHolds(t, name) {
				t.Fatalf("%s: the aborted trash left its archive behind", name)
			}
		}
	}
}

// A record that could not be removed is the text still on disk: the delete is done by then, so it
// has to be said.
func TestTrashReportsAnInjectionRecordLeftBehind(t *testing.T) {
	cacheTestHome(t)
	if err := os.MkdirAll(filepath.Join(sessionx.SessionInjectionsPath("sinject7"), "x"), 0o700); err != nil { // not removable
		t.Fatal(err)
	}
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	removeSessionSideFiles("sinject7")
	if !strings.Contains(out.String(), "trash sinject7: could not remove the record of injected prompts") {
		t.Fatalf("log = %q", out.String())
	}
}

// The record compared before the removal is the one the archive holds: a prompt recorded again from
// another source while the archive is written, and then as before, must not leave the archive with
// the state in between.
func TestTrashArchivesTheRecordItCompares(t *testing.T) {
	cacheTestHome(t)
	tmuxSays(t, tmuxNoServer)
	session.WriteMeta(session.Meta{Name: "sinject8", Dir: t.TempDir(), Kind: session.KindClaude})
	file := sessionx.SessionInjectionsPath("sinject8")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	put := func(source string) {
		if err := os.WriteFile(file, []byte(`[{"text":"go","source":"`+source+`"}]`), 0o600); err != nil {
			t.Error(err)
		}
	}
	put("slack")
	prevMatch, prevArchive := archiveAfterMatch, trashAfterArchive
	defer func() { archiveAfterMatch, trashAfterArchive = prevMatch, prevArchive }()
	during := false
	archiveAfterMatch = func(session.Meta) { during = true; put("operator") }
	trashAfterArchive = func(session.Meta) { put("slack") }
	m, _ := session.ReadMeta("sinject8")
	id, _, err := trashSession(m, false)
	if err != nil || !during {
		t.Fatalf("trash: %v, changed during the archive: %v", err, during)
	}
	if _, err := restoreCleanupArchive(id); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(file); err != nil || !strings.Contains(string(got), `"slack"`) {
		t.Fatalf("restored record = %q, %v", got, err)
	}
}

// A session taken out of the trash is not its project's coordinator again (ADR 0158 decision 9).
func TestRestoreDoesNotReinstateACoordinator(t *testing.T) {
	cacheTestHome(t)
	tmuxSays(t, tmuxNoServer)
	m := session.Meta{Name: "scoord1", Dir: t.TempDir(), Kind: "codex", ProjectID: "prj_1", CoordinatorKey: "k"}
	session.WriteMeta(m)
	id, _, err := trashSession(m, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restoreCleanupArchive(id); err != nil {
		t.Fatal(err)
	}
	if got, ok := session.ReadMeta(m.Name); !ok || got.CoordinatorKey != "" || got.ProjectID != "prj_1" {
		t.Errorf("restored as %+v, %v", got, ok)
	}
}

// orphanRecord writes a record of injected prompts for a session that may have no meta.
func orphanRecord(t *testing.T, name string) (file string) {
	t.Helper()
	file = sessionx.SessionInjectionsPath(name)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(`[{"text":"do it","source":"operator"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// After a boot the store holds the records of the sessions that exist or can be restored. One in
// the trash can be the only copy: an older archive has none.
func TestBootRemovesTheInjectedPromptsOfGoneSessions(t *testing.T) {
	cacheTestHome(t)
	gone, live, trashed := orphanRecord(t, "sorph1"), orphanRecord(t, "sorph2"), orphanRecord(t, "sorph3")
	session.WriteMeta(session.Meta{Name: "sorph2", Dir: t.TempDir(), Kind: session.KindClaude})
	man := writeSessionArchive(t, session.Meta{Name: "sorph3", Kind: session.KindClaude}, 0)

	sweepOrphanInjections()
	if onDisk(t, gone) {
		t.Error("the record of a session that is gone stayed")
	}
	if !onDisk(t, live) || !onDisk(t, trashed) {
		t.Fatal("a record of a session that exists or can be restored was removed")
	}

	if _, err := purgeCleanupArchive(man.ID); err != nil {
		t.Fatal(err)
	}
	sweepOrphanInjections()
	if onDisk(t, trashed) {
		t.Error("the record stayed after its session was purged from the trash")
	}
	if !onDisk(t, live) {
		t.Error("the record of a session that exists was removed")
	}
}

func TestBootKeepsTheInjectedPromptsWhenTheTrashIsUnreadable(t *testing.T) {
	cacheTestHome(t)
	file := orphanRecord(t, "sorph4")
	if err := os.MkdirAll(filepath.Dir(cleanupStoreDir()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cleanupStoreDir(), nil, 0o600); err != nil { // not a directory
		t.Fatal(err)
	}
	sweepOrphanInjections()
	if !onDisk(t, file) {
		t.Fatal("a record was removed although the trash could not be read")
	}
}

// A delete that fails puts the meta back and drops its archive while it holds the session's name.
// The sweep, which found the session without a meta, waits for it and looks again.
func TestBootSweepWaitsForADeleteUnderWay(t *testing.T) {
	cacheTestHome(t)
	const name = "sorph5"
	file := orphanRecord(t, name)
	waiting := make(chan string, 1)
	trashNameBusy = func(name string) { waiting <- name }
	t.Cleanup(func() { trashNameBusy = nil })
	unlock := lockTrashName(name)
	done := make(chan struct{})
	go func() { defer close(done); sweepOrphanInjections() }()
	select {
	case <-waiting:
	case <-done:
		t.Error("the sweep did not wait for the holder of the name")
	}
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindShell})
	unlock()
	<-done
	if !onDisk(t, file) {
		t.Fatal("the record of a session whose delete failed was removed")
	}
}

// A restore goes by the manifest in the tarball. A sidecar that names another session must not
// cost the archived one its record, and neither may a tarball that cannot be read right now.
func TestBootKeepsTheInjectedPromptsTheTarballNames(t *testing.T) {
	cacheTestHome(t)
	file := orphanRecord(t, "sorph6")
	man := writeSessionArchive(t, session.Meta{Name: "sorph6", Dir: t.TempDir(), Kind: session.KindClaude}, 0)
	sidecar := filepath.Join(cleanupStoreDir(), man.ID+".json")
	b, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	other := bytes.ReplaceAll(b, []byte(`"name":"sorph6"`), []byte(`"name":"sother"`))
	other = bytes.ReplaceAll(other, []byte(`"name": "sorph6"`), []byte(`"name": "sother"`))
	other = bytes.ReplaceAll(other, []byte(`\"name\":\"sorph6\"`), []byte(`\"name\":\"sother\"`))
	if bytes.Contains(bytes.ReplaceAll(other, []byte(man.ID), nil), []byte("sorph6")) {
		t.Fatalf("the sidecar still names the session: %s", other)
	}
	if err := os.WriteFile(sidecar, other, 0o600); err != nil {
		t.Fatal(err)
	}
	sweepOrphanInjections()
	if !onDisk(t, file) {
		t.Fatal("the record of a session the tarball can restore was removed")
	}

	if os.Geteuid() != 0 { // root reads it anyway
		tarball := filepath.Join(cleanupStoreDir(), man.ID+".tar.gz")
		if err := os.Chmod(tarball, 0); err != nil {
			t.Fatal(err)
		}
		sweepOrphanInjections()
		if err := os.Chmod(tarball, 0o600); err != nil {
			t.Fatal(err)
		}
		if !onDisk(t, file) {
			t.Fatal("a record was removed although a tarball could not be read")
		}
	}
	if _, err := restoreCleanupArchive(man.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := session.ReadMeta("sorph6"); !ok || !onDisk(t, file) {
		t.Fatal("the session did not come back with its record")
	}
}

// An archive without a sidecar that is replaced while it is opened was not read: it can still be
// restored, so its session keeps the record.
func TestBootKeepsTheInjectedPromptsOfAnArchiveBeingReplaced(t *testing.T) {
	cacheTestHome(t)
	file := orphanRecord(t, "sorph7")
	man := writeSessionArchive(t, session.Meta{Name: "sorph7", Dir: t.TempDir(), Kind: session.KindClaude}, 0)
	if err := os.Remove(filepath.Join(cleanupStoreDir(), man.ID+".json")); err != nil {
		t.Fatal(err)
	}
	tarball := filepath.Join(cleanupStoreDir(), man.ID+".tar.gz")
	replaced := false
	archiveBeforeOpen = func(name string) {
		if name != filepath.Base(tarball) || replaced {
			return
		}
		replaced = true
		b, err := os.ReadFile(tarball)
		if err == nil {
			err = os.WriteFile(tarball+".new", b, 0o600)
		}
		if err == nil {
			err = os.Rename(tarball+".new", tarball)
		}
		if err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { archiveBeforeOpen = nil })
	sweepOrphanInjections()
	if !replaced {
		t.Fatal("the tarball was not opened")
	}
	if !onDisk(t, file) {
		t.Fatal("the record of a session that can be restored was removed")
	}
	if _, err := restoreCleanupArchive(man.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := session.ReadMeta("sorph7"); !ok || !onDisk(t, file) {
		t.Fatal("the session did not come back with its record")
	}
}
