package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin/memberorigintest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

func editPrefs(t *testing.T, changes string, sign bool) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"changes":` + changes + `}`
	req := httptest.NewRequest(http.MethodPost, "/env/ui-prefs/edit", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if sign {
		memberorigintest.Install(t).Sign(req, []byte(body))
	}
	rec := httptest.NewRecorder()
	handleEditUIPrefs(rec, req)
	return rec
}

// Two tabs that both read the first state: the second one's edit of another setting keeps the
// first one's, and its edit of the same setting is refused and changes nothing.
func TestEditUIPrefsKeepsWhatAnotherTabSaved(t *testing.T) {
	writeUIPrefs(t, `{"wrap":false,"tabSize":4,"unknownKey":{"x":1}}`)
	if rec := editPrefs(t, `[{"path":["wrap"],"was":false,"now":true}]`, false); rec.Code != http.StatusOK {
		t.Fatalf("first edit: %d %s", rec.Code, rec.Body)
	}
	rec := editPrefs(t, `[{"path":["tabSize"],"was":4,"now":2}]`, false)
	want := map[string]any{"wrap": true, "tabSize": 2.0, "unknownKey": map[string]any{"x": 1.0}}
	var answer map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); rec.Code != http.StatusOK || err != nil || !reflect.DeepEqual(answer, want) {
		t.Fatalf("second edit: %d %s; want the whole preferences as stored", rec.Code, rec.Body)
	}
	if got := uiprefs.Read(); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored %v, want %v", got, want)
	}
	rec = editPrefs(t, `[{"path":["wrap"],"was":false,"now":false},{"path":["tabSize"],"was":2,"now":8}]`, false)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "prefs_conflict") {
		t.Fatalf("an edit over a newer value: %d %s", rec.Code, rec.Body)
	}
	if got := uiprefs.Read(); !reflect.DeepEqual(got, want) {
		t.Fatalf("a refused edit stored %v", got)
	}
}

// Every edit reads, compares and writes in one step: with a gap between, some of these would be
// lost although each was answered with 200.
func TestEditUIPrefsAtTheSameTimeLosesNone(t *testing.T) {
	writeUIPrefs(t, `{}`)
	const n = 24
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if rec := editPrefs(t, fmt.Sprintf(`[{"path":["ssmHostColors","h%d"],"now":"red"}]`, i), false); rec.Code != http.StatusOK {
				t.Errorf("edit %d: %d %s", i, rec.Code, rec.Body)
			}
		})
	}
	wg.Wait()
	if got, _ := uiprefs.Read()["ssmHostColors"].(map[string]any); len(got) != n {
		t.Fatalf("%d of %d edits are stored", len(got), n)
	}
}

// The switches that are the member's alone need the mark on this route as on the PUT; the rest and
// switching off do not.
func TestEditUIPrefsNeedsTheMarkForTheMembersSwitches(t *testing.T) {
	for _, key := range []string{"museContributorMode", "memoryConsolidation", "memoryLintSchedule", "agentSkillCuration"} {
		writeUIPrefs(t, `{}`)
		on := `[{"path":["` + key + `"],"now":true}]`
		if rec := editPrefs(t, on, false); rec.Code == http.StatusOK || len(uiprefs.Read()) != 0 {
			t.Errorf("%s: an unmarked edit switched it on: %d", key, rec.Code)
		}
		if rec := editPrefs(t, on, true); rec.Code != http.StatusOK || uiprefs.Read()[key] != true {
			t.Errorf("%s: a marked edit: %d %s", key, rec.Code, rec.Body)
		}
		if rec := editPrefs(t, `[{"path":["`+key+`"],"was":true,"now":false}]`, false); rec.Code != http.StatusOK || uiprefs.Read()[key] != false {
			t.Errorf("%s: switching off without a mark: %d %s", key, rec.Code, rec.Body)
		}
	}
}

// What a save does besides storing.
func TestEditUIPrefsKeepsACopyAndItsLimits(t *testing.T) {
	writeUIPrefs(t, `{"quickReplies":{"ok":{"count":9}},"memoryReview":true}`)
	if rec := editPrefs(t, `[{"path":["quickReplies"],"was":{"ok":{"count":9}},"now":{}}]`, false); rec.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body)
	}
	if b, err := os.ReadFile(uiprefs.BackupPath()); err != nil || !strings.Contains(string(b), `"count":9`) {
		t.Fatalf("no copy from before the learned data went: %q, %v", b, err)
	}
	if _, ok := uiprefs.Read()["memoryReview"]; ok {
		t.Fatal("a retired key is still stored")
	}
	big := strings.Repeat("x", uiprefs.MaxBytes)
	if rec := editPrefs(t, `[{"path":["ttsUserDict"],"now":"`+big+`"}]`, false); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("preferences over the limit: %d", rec.Code)
	}
	if rec := editPrefs(t, `[]`, false); rec.Code != http.StatusBadRequest {
		t.Fatalf("no change: %d", rec.Code)
	}
}

// While one save is between its comparison and its write, another may not write.
func TestEditUIPrefsWaitsForASaveInProgress(t *testing.T) {
	writeUIPrefs(t, `{"wrap":false}`)
	unlock := uiprefs.Lock()
	done := make(chan int, 1)
	go func() { done <- editPrefs(t, `[{"path":["wrap"],"was":false,"now":true}]`, false).Code }()
	select {
	case <-done:
		unlock()
		t.Fatal("written while another save was in progress")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	if code := <-done; code != http.StatusOK || uiprefs.Read()["wrap"] != true {
		t.Errorf("after the other save: %d, %v", code, uiprefs.Read())
	}
}

// A page from before the edit route saves its whole copy, over whatever was changed since. It is
// refused, signed or not, and the answer is not one that a Console takes for an older Agent.
func TestTheSaveOfTheWholePrefsIsRefused(t *testing.T) {
	writeUIPrefs(t, `{"wrap":true,"tabSize":2}`)
	for _, sign := range []bool{false, true} {
		body := `{"wrap":false,"tabSize":2}`
		req := httptest.NewRequest(http.MethodPut, "/env/ui-prefs", strings.NewReader(body))
		if sign {
			memberorigintest.Install(t).Sign(req, []byte(body))
		}
		rec := httptest.NewRecorder()
		handlePutUIPrefs(rec, req)
		if rec.Code != http.StatusGone || !strings.Contains(rec.Body.String(), `"reload_required"`) {
			t.Fatalf("signed %v: %d %s", sign, rec.Code, rec.Body)
		}
		if uiprefs.Read()["wrap"] != true {
			t.Fatalf("signed %v: the refused save was stored", sign)
		}
	}
}

// A client that does not read its answer must not hold up the next save.
type blockedWriter struct {
	*httptest.ResponseRecorder
	writing, release chan struct{}
}

func (b blockedWriter) Write(p []byte) (int, error) {
	close(b.writing)
	<-b.release
	return b.ResponseRecorder.Write(p)
}

func TestEditUIPrefsAnswersAfterItsSave(t *testing.T) {
	writeUIPrefs(t, `{}`)
	w := blockedWriter{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		handleEditUIPrefs(w, httptest.NewRequest(http.MethodPost, "/env/ui-prefs/edit", strings.NewReader(`{"changes":[{"path":["wrap"],"now":true}]}`)))
	}()
	<-w.writing
	next := make(chan int, 1)
	go func() { next <- editPrefs(t, `[{"path":["wrap"],"was":true,"now":false}]`, false).Code }()
	select {
	case code := <-next:
		if code != http.StatusOK {
			t.Errorf("the next save: %d", code)
		}
		close(w.release)
	case <-time.After(5 * time.Second):
		t.Error("the next save waits for the answer to the first")
		close(w.release)
		<-next
	}
	<-finished
}

// What a waiting save compares with, and what decides whether it needs the mark, is the state the
// save before it left.
func TestAWaitingPrefsSaveJudgesWhatTheOneBeforeItLeft(t *testing.T) {
	for name, c := range map[string]struct {
		save func() int
		want int
	}{
		"edit": {func() int { return editPrefs(t, `[{"path":["wrap"],"was":false,"now":true}]`, false).Code }, http.StatusConflict},
		"mark": {func() int {
			return editPrefs(t, `[{"path":["memoryConsolidation"],"was":false,"now":true}]`, false).Code
		}, http.StatusForbidden},
	} {
		memberorigintest.Install(t)
		writeUIPrefs(t, `{"wrap":false,"memoryConsolidation":true}`)
		unlock := uiprefs.Lock()
		done := make(chan int, 1)
		go func() { done <- c.save() }()
		time.Sleep(100 * time.Millisecond)
		if err := uiprefs.WriteAtomic([]byte(`{"wrap":3,"memoryConsolidation":false}`)); err != nil {
			t.Error(err)
		}
		unlock()
		if code := <-done; code != c.want {
			t.Errorf("%s: %d, want %d", name, code, c.want)
		}
		if got := uiprefs.Read(); got["wrap"] != 3.0 || got["memoryConsolidation"] != false {
			t.Errorf("%s: stored %v", name, got)
		}
	}
}

// The preferences on a storage that takes no write: the copies kept beside the link are all there is
// to go back to, and must outlive the failed save.
func TestAFailedPrefsSaveKeepsTheEarlierCopies(t *testing.T) {
	for name, c := range map[string]struct{ stored, changes, copy string }{
		"broken": {`{"wrap":tr`, `[{"path":["wrap"],"now":true}]`, ".broken"},
		"shrunk": {`{"quickReplies":{"ok":1}}`, `[{"path":["quickReplies"],"was":{"ok":1}}]`, ".prev"},
	} {
		writeUIPrefs(t, `{}`)
		store := t.TempDir()
		target := filepath.Join(store, "real.json")
		for p, b := range map[string]string{target: c.stored, uiprefs.Path() + c.copy: "older"} {
			if err := os.WriteFile(p, []byte(b), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Remove(uiprefs.Path()); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, uiprefs.Path()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(store, 0o500); err != nil {
			t.Fatal(err)
		}
		rec := editPrefs(t, c.changes, false)
		if err := os.Chmod(store, 0o700); err != nil {
			t.Fatal(err)
		}
		if os.Geteuid() == 0 {
			t.Skip("root writes anywhere")
		}
		now, _ := os.ReadFile(target)
		kept, _ := os.ReadFile(uiprefs.Path() + c.copy)
		if left, _ := filepath.Glob(filepath.Join(filepath.Dir(uiprefs.Path()), ".ui-prefs-*.tmp")); len(left) > 0 {
			t.Errorf("%s: left behind %v", name, left)
		}
		if rec.Code != http.StatusInternalServerError || string(now) != c.stored || string(kept) != "older" {
			t.Errorf("%s: %d, stored %q, kept %q", name, rec.Code, now, kept)
		}
	}
}

// A refused edit writes nothing, the copy of a broken file included.
func TestEditUIPrefsPutsABrokenFileAsideOnlyWhenItWrites(t *testing.T) {
	const damaged = `{"wrap":tr`
	writeUIPrefs(t, damaged)
	aside := uiprefs.BrokenPath()
	if err := os.WriteFile(aside, []byte("older"), 0o600); err != nil {
		t.Fatal(err)
	}
	content := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	if rec := editPrefs(t, `[{"path":["wrap"],"was":false,"now":true}]`, false); rec.Code != http.StatusConflict {
		t.Fatalf("an edit of a value the broken file does not hold: %d", rec.Code)
	}
	if content(uiprefs.Path()) != damaged || content(aside) != "older" {
		t.Fatalf("a refused edit wrote: %q, %q", content(uiprefs.Path()), content(aside))
	}
	if rec := editPrefs(t, `[{"path":["wrap"],"now":true}]`, false); rec.Code != http.StatusOK {
		t.Fatalf("an edit from nothing: %d %s", rec.Code, rec.Body)
	}
	if content(uiprefs.Path()) != `{"wrap":true}` || content(aside) != damaged {
		t.Fatalf("stored %q, put aside %q", content(uiprefs.Path()), content(aside))
	}
}

// The preferences and a copy's name may lead to each other (left by an old restore), or the name may
// be taken by something that cannot be replaced. The save stands either way, and what it replaced is
// kept: under the name when it is free to take, else beside it.
func TestThePrefsCopyNeverUndoesTheSave(t *testing.T) {
	link := func(t *testing.T, to, at string) {
		t.Helper()
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	move := func(t *testing.T, from, to string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	layouts := map[string]struct {
		set    func(t *testing.T, prefs, name string)
		beside bool
	}{
		"free":                              {func(*testing.T, string, string) {}, false},
		"the name links to the preferences": {func(t *testing.T, prefs, name string) { link(t, prefs, name) }, false},
		"the preferences are linked elsewhere": {func(t *testing.T, prefs, name string) {
			move(t, prefs, prefs+".real")
			link(t, prefs+".real", prefs)
		}, false},
		"the name is a directory": {func(t *testing.T, prefs, name string) {
			if err := os.MkdirAll(filepath.Join(name, "x"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, true},
		"the preferences link to the name": {func(t *testing.T, prefs, name string) {
			move(t, prefs, name)
			link(t, filepath.Base(name), prefs)
		}, true},
		"the name is a link on the way": {func(t *testing.T, prefs, name string) {
			move(t, prefs, prefs+".real")
			link(t, prefs+".real", name)
			link(t, name, prefs)
		}, true},
		// A hard link stands in for one entry seen under two paths, which takes a mount.
		"a link on the way is the name under another path": {func(t *testing.T, prefs, name string) {
			move(t, prefs, prefs+".real")
			link(t, prefs+".real", prefs+".mid")
			link(t, prefs+".mid", prefs)
			if err := os.Link(prefs+".mid", name); err != nil {
				t.Fatal(err)
			}
		}, true},
		"the name is a linked directory on the way": {func(t *testing.T, prefs, name string) {
			real := filepath.Join(filepath.Dir(prefs), "real")
			move(t, prefs, filepath.Join(real, "p.json"))
			link(t, real, name)
			link(t, filepath.Join(name, "p.json"), prefs)
		}, true},
	}
	for kind, c := range map[string]struct{ stored, changes, want, copy string }{
		"broken": {`{"wrap":tr`, `[{"path":["wrap"],"now":true}]`, `{"wrap":true}`, ".broken"},
		"shrunk": {`{"quickReplies":{"ok":1}}`, `[{"path":["quickReplies"],"was":{"ok":1}}]`, `{}`, ".prev"},
	} {
		for name, l := range layouts {
			t.Run(kind+"/"+name, func(t *testing.T) {
				writeUIPrefs(t, c.stored)
				at := uiprefs.Path() + c.copy
				l.set(t, uiprefs.Path(), at)
				if rec := editPrefs(t, c.changes, false); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != c.want {
					t.Fatalf("%d %s, want %s", rec.Code, rec.Body, c.want)
				}
				if b, _ := os.ReadFile(uiprefs.Path()); string(b) != c.want {
					t.Errorf("the preferences hold %s, want %s", b, c.want)
				}
				left, _ := filepath.Glob(filepath.Join(filepath.Dir(at), ".ui-prefs-*.tmp"))
				if l.beside {
					if len(left) != 1 {
						t.Fatalf("copies beside the name: %v", left)
					}
					at = left[0]
				} else if len(left) != 0 {
					t.Errorf("left behind %v", left)
				}
				if b, _ := os.ReadFile(at); string(b) != c.stored {
					t.Errorf("kept %s, want %s", b, c.stored)
				}
			})
		}
	}
}
