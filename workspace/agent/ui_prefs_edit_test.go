package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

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
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"wrap":true`) {
		t.Fatalf("second edit: %d %s; want the whole preferences back", rec.Code, rec.Body)
	}
	want := map[string]any{"wrap": true, "tabSize": 2.0, "unknownKey": map[string]any{"x": 1.0}}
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
		if rec := editPrefs(t, `[{"path":["`+key+`"],"was":true,"now":false}]`, false); rec.Code != http.StatusOK {
			t.Errorf("%s: switching off without a mark: %d %s", key, rec.Code, rec.Body)
		}
	}
}

// What a save does besides storing is the same as for the PUT.
func TestEditUIPrefsSavesLikeThePut(t *testing.T) {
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
