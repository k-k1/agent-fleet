package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A schedule that reuses a deleted session still learns that it belonged to a project.
func TestTrashNotesTheProjectOfASession(t *testing.T) {
	promptSession(t, "sproject1", "", 0)
	m, _ := session.ReadMeta("sproject1")
	m.ProjectID, m.UnderProjects = "prj_a", []string{"prj_b"}
	session.WriteMeta(m)
	trashAfterArchive = func(session.Meta) {
		locked := m
		locked.Locked = true
		session.WriteMeta(locked)
	}
	_, code, _ := trashSession(m, false)
	trashAfterArchive = nil
	if got, err := projectx.ProjectsOfDeleted("sproject1"); code != errCodeLocked || err != nil || len(got) != 0 {
		t.Errorf("not deleted (%s), and noted as %v, %v", code, got, err)
	}
	session.WriteMeta(m)
	if _, _, err := trashSession(m, false); err != nil {
		t.Fatal(err)
	}
	if got, err := projectx.ProjectsOfDeleted("sproject1"); err != nil || !slices.Equal(got, []string{"prj_a", "prj_b"}) {
		t.Errorf("projects %v, %v", got, err)
	}
}

func TestTrashWaitsForTheNoteOfTheProject(t *testing.T) {
	promptSession(t, "sproject2", "", 0)
	m, _ := session.ReadMeta("sproject2")
	m.ProjectID = "prj_a"
	session.WriteMeta(m)
	store := filepath.Join(paths.AgentConfigDir(), "projects.json")
	if err := os.MkdirAll(filepath.Dir(store), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := trashSession(m, false); err == nil {
		t.Error("deleted without the note")
	}
	if _, ok := session.ReadMeta("sproject2"); !ok {
		t.Error("the record is gone")
	}
}
