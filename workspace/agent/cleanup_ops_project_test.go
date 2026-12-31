package main

import (
	"slices"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A schedule that reuses a deleted session still learns that it belonged to a project.
func TestTrashNotesTheProjectOfASession(t *testing.T) {
	promptSession(t, "sproject1", "", 0)
	m, _ := session.ReadMeta("sproject1")
	m.ProjectID, m.UnderProjects = "prj_a", []string{"prj_b"}
	session.WriteMeta(m)
	if _, _, err := trashSession(m, false); err != nil {
		t.Fatal(err)
	}
	if got, err := projectx.ProjectsOfDeleted("sproject1"); err != nil || !slices.Equal(got, []string{"prj_a", "prj_b"}) {
		t.Errorf("projects %v, %v", got, err)
	}
}
