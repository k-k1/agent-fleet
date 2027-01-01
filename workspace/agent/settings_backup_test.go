package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin/memberorigintest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/settingsbackup"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

func backups(t *testing.T) []settingsbackup.File {
	t.Helper()
	copies, _, err := settingsbackup.Status()
	if err != nil {
		t.Fatal(err)
	}
	var out []settingsbackup.File
	for _, c := range copies {
		b, err := os.ReadFile(filepath.Join(settingsbackup.Dir(), c.Name))
		if err != nil {
			t.Fatal(err)
		}
		var f settingsbackup.File
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatal(err)
		}
		out = append(out, f)
	}
	return out
}

// The two writes the Agent has: each makes the copy of the state before it.
func TestTheSavesOfTheAgentCopyWhatTheyReplace(t *testing.T) {
	for _, tc := range []struct {
		name string
		save func(t *testing.T) int
	}{
		{"preferences", func(t *testing.T) int {
			return serveSigned(t, "/env/ui-prefs/edit", `{"changes":[{"path":["termSize"],"was":12,"now":15}]}`)
		}},
		{"instructions", func(t *testing.T) int {
			return serveSigned(t, "/user-notes/edit", `{"text":{"was":"","now":"new\n"}}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			instrEnv(t)
			writeUIPrefsFile(t, `{"termSize":12,"launchHistory":["x"]}`)
			if code := tc.save(t); code != http.StatusOK {
				t.Fatalf("status %d", code)
			}
			got := backups(t)
			if len(got) != 1 || got[0].Prefs["termSize"] != 12.0 || got[0].Prefs["launchHistory"] != nil ||
				got[0].Instructions.Text == nil || *got[0].Instructions.Text != "" {
				t.Fatalf("copies: %+v", got)
			}
		})
	}
}

func TestTheCopyBeforeAnImport(t *testing.T) {
	instrEnv(t)
	post := func(body string) int {
		w := httptest.NewRecorder()
		settingsbackup.HandlePost(w, httptest.NewRequest("POST", "/settings-backup", strings.NewReader(body)))
		return w.Code
	}
	if code := post(`{"reason":"restore"}`); code != http.StatusBadRequest {
		t.Fatalf("restore through this route: %d", code)
	}
	writeUIPrefsFile(t, `{"termSize":12}`)
	if code := post(`{"reason":"import"}`); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	writeUIPrefsFile(t, `{not json`)
	if code := post(`{"reason":"import"}`); code != http.StatusInternalServerError {
		t.Fatalf("an unreadable file: %d", code)
	}
	if got := backups(t); len(got) != 1 || got[0].Reason != "import" {
		t.Fatalf("copies: %+v", got)
	}
}

// serveSigned sends body the way the Control Plane relays a member's save.
func serveSigned(t *testing.T, path, body string) int {
	t.Helper()
	signer := memberorigintest.Install(t)
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	signer.Sign(r, []byte(body))
	w := httptest.NewRecorder()
	buildMux().ServeHTTP(w, r)
	return w.Code
}

func writeUIPrefsFile(t *testing.T, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(uiprefs.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(uiprefs.Path(), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
