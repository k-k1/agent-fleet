package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	var last string
	post := func(body string) int {
		w := httptest.NewRecorder()
		settingsbackup.HandlePost(w, httptest.NewRequest("POST", "/settings-backup", strings.NewReader(body)))
		last = w.Body.String()
		return w.Code
	}
	if code := post(`{"reason":"restore"}`); code != http.StatusBadRequest {
		t.Fatalf("restore through this route: %d", code)
	}
	writeUIPrefsFile(t, `{"termSize":12}`)
	if code := post(`{"reason":"import"}`); code != http.StatusOK || !strings.Contains(last, `"made":"settings-`) {
		t.Fatalf("status %d: %s", code, last)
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
	code, _ := postSigned(t, path, body)
	return code
}

func postSigned(t *testing.T, path, body string) (int, string) {
	t.Helper()
	signer := memberorigintest.Install(t)
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	signer.Sign(r, []byte(body))
	w := httptest.NewRecorder()
	buildMux().ServeHTTP(w, r)
	return w.Code, w.Body.String()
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

// Two first saves at once, of the two stores: one copy, and it holds the state before both. A save
// that is refused gives the turn back.
func TestSavesAtOnceMakeOneCopy(t *testing.T) {
	instrEnv(t)
	writeUIPrefsFile(t, `{"termSize":12}`)
	signer := memberorigintest.Install(t)
	mux := buildMux()
	send := func(path, body string) int {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		signer.Sign(r, []byte(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code
	}
	for _, refused := range [][2]string{
		{"/env/ui-prefs/edit", `{"changes":[{"path":["termSize"],"was":1,"now":2}]}`},
		{"/user-notes/edit", `{"text":{"was":"other","now":"x"}}`},
	} {
		if code := send(refused[0], refused[1]); code != http.StatusConflict {
			t.Fatalf("%s: %d", refused[0], code)
		}
	}
	// The turn is held while both are sent: each waits for it, whichever lock of its own it has.
	release := settingsbackup.Serialize()
	var wg sync.WaitGroup
	var done atomic.Int32
	for _, req := range [][2]string{
		{"/env/ui-prefs/edit", `{"changes":[{"path":["termSize"],"was":12,"now":15}]}`},
		{"/user-notes/edit", `{"text":{"was":"","now":"new\n"}}`},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer done.Add(1)
			if code := send(req[0], req[1]); code != http.StatusOK {
				t.Errorf("%s: %d", req[0], code)
			}
		}()
	}
	time.Sleep(5 * time.Second) // far longer than an unhindered save takes, also on a busy host
	if n := done.Load(); n != 0 {
		t.Errorf("%d saves did not wait for the turn", n)
	}
	release()
	wg.Wait()
	if got := backups(t); len(got) != 1 || got[0].Prefs["termSize"] != 12.0 || *got[0].Instructions.Text != "" {
		t.Fatalf("copies: %+v", got)
	}
}

// A file cut to nothing is not "nothing was ever saved".
func TestABlankPreferencesFileIsNotCopied(t *testing.T) {
	for name, tc := range map[string]struct {
		body *string
		ok   bool
	}{"none": {nil, true}, "empty object": {strp("{}"), true}, "no bytes": {strp(""), false}, "blanks": {strp(" \n\t"), false}} {
		t.Run(name, func(t *testing.T) {
			instrEnv(t)
			if tc.body != nil {
				writeUIPrefsFile(t, *tc.body)
			}
			_, err := settingsbackup.CopyBefore(settingsbackup.ReasonImport)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func strp(s string) *string { return &s }

func TestTheCopyRouteRefusesAnUnsignedRequest(t *testing.T) {
	instrEnv(t)
	memberorigintest.Install(t)
	r := httptest.NewRequest("POST", "/settings-backup", strings.NewReader(`{"reason":"import"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	buildMux().ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || len(backups(t)) != 0 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}
