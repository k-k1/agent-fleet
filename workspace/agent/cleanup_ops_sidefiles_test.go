package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Deleting a session drops the files that hold its text: the kiro ACP recorder (the whole ACP
// traffic) and the stored first prompt of a project.
func TestRemoveSessionSideFilesDropsItsText(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	files := []string{
		filepath.Join(paths.AgentStateDir(), "kiro-acp", "sdel1.jsonl"),
		filepath.Join(paths.AgentStateDir(), "session-project-prompt", "sdel1.json"),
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
func promptSession(t *testing.T, name, state string) (file string, body []byte) {
	t.Helper()
	cacheTestHome(t)
	tmuxSays(t, tmuxNoServer)
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: "codex", ProjectID: "prj_1", InitialPromptState: state})
	file = filepath.Join(paths.AgentStateDir(), "session-project-prompt", name+".json")
	body = []byte(`{"id":"pp_1","project":"prj_1","task":"only here","attempts":0}`)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return file, body
}

// A first task that waits for its files is stored nowhere else, so the trash carries it.
func TestTrashCarriesAnUnsentProjectPrompt(t *testing.T) {
	file, body := promptSession(t, "sprompt1", "")
	m, _ := session.ReadMeta("sprompt1")
	id, _, err := trashSession(m, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("the prompt outlived its session: %v", err)
	}
	if _, err := restoreCleanupArchive(id); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("restored prompt = %q, %v", got, err)
	}
}

// Once the task has arrived it is part of the conversation, and the project's text beside it goes.
func TestTrashLeavesADeliveredProjectPrompt(t *testing.T) {
	file, _ := promptSession(t, "sprompt2", session.InitialPromptDelivered)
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

// A delivery that begins while the archive is written makes the archived copy wrong.
func TestTrashStopsForAProjectPromptBeingSent(t *testing.T) {
	file, _ := promptSession(t, "sprompt3", "")
	prev := trashAfterArchive
	t.Cleanup(func() { trashAfterArchive = prev })
	trashAfterArchive = func(session.Meta) {
		if err := os.WriteFile(file, []byte(`{"id":"pp_1","project":"prj_1","task":"only here","attempts":1}`), 0o600); err != nil {
			t.Error(err)
		}
	}
	m, _ := session.ReadMeta("sprompt3")
	if _, _, err := trashSession(m, false); err == nil {
		t.Fatal("the session was deleted under a delivery")
	}
	if _, ok := session.ReadMeta("sprompt3"); !ok {
		t.Fatal("the session is gone")
	}
	if trashHolds(t, "sprompt3") {
		t.Fatal("the aborted trash left its archive behind")
	}
}
