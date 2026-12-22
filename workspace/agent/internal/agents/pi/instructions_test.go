package pi

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func instructionFixture(t *testing.T, fleet string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "workspace-notes.md")
	if err := os.WriteFile(path, []byte(fleet), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AF_WORKSPACE_NOTES", path)
}

func writePiInstructions(t *testing.T, body string) {
	t.Helper()
	if err := (agentImpl{}).Instructions().User(body); err != nil {
		t.Fatal(err)
	}
}

func TestManagedPiCopiesInstructionsAtChildStart(t *testing.T) {
	const fleet = "fixture workspace guide"
	const notes = "fixture member notes"
	instructionFixture(t, fleet)
	d, m := managedPiFixture(t)
	writePiInstructions(t, notes)
	start := func() string {
		t.Helper()
		if _, err := d.Resume(m); err != nil {
			t.Fatal(err)
		}
		docs, err := filepath.Glob(filepath.Join(openStore(m).dir, "run-*", "af-instructions.json"))
		if err != nil || len(docs) != 1 {
			t.Fatalf("private Pi instructions = %v, %v", docs, err)
		}
		return docs[0]
	}
	check := func(path string, wantMember bool) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("private instructions mode = %o", info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var snapshot launchInstructions
		if err := json.Unmarshal(data, &snapshot); err != nil {
			t.Fatal(err)
		}
		body := snapshot.Document
		if strings.Count(body, fleet) != 1 || snapshot.Memory != "" || snapshot.MemoryTool != "" {
			t.Fatalf("unexpected fleet or memory block in %q", body)
		}
		if wantMember {
			if strings.Count(body, notes) != 1 || strings.Index(body, notes) < strings.Index(body, fleet) {
				t.Fatalf("member notes missing, repeated, or out of order in %q", body)
			}
		} else if strings.Contains(body, notes) {
			t.Fatal("disabled member instructions were copied to the new child")
		}
	}

	first := start()
	writePiInstructions(t, "")
	check(first, true)
	dropHandle(m.Name)
	if _, err := os.Stat(first); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stopped child instructions still present: %v", err)
	}
	check(start(), false)
}
