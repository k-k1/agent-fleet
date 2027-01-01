package settingsbackup

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheScanNamesWhatItFlags(t *testing.T) {
	body, _ := json.Marshal(map[string]any{"values": map[string]any{
		"dict": "ghp_" + strings.Repeat("a1B2c3D4", 5), "plain": "hello",
		"nested": map[string]any{"password": "hunter2hunter2hunter2"},
	}})
	w := httptest.NewRecorder()
	HandleScan(w, httptest.NewRequest("POST", "/settings-scan", strings.NewReader(string(body))))
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"flagged":["dict","nested"]}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestOnlyACopyIsRead(t *testing.T) {
	clock(t)
	name, err := Before(ReasonImport, prefs("termSize", 12))
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "x.json")
	if err := os.WriteFile(outside, []byte(`{"secret":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := "settings-000000000099-20270101T000000.000000000Z-import.json"
	if err := os.Symlink(outside, filepath.Join(Dir(), link)); err != nil {
		t.Fatal(err)
	}
	get := func(name string) (int, string) {
		w := httptest.NewRecorder()
		HandleCopy(w, httptest.NewRequest("GET", "/settings-backup/copy?name="+url.QueryEscape(name), nil))
		return w.Code, w.Body.String()
	}
	if code, body := get(name); code != http.StatusOK || !strings.Contains(body, `termSize`) {
		t.Fatalf("%d %s", code, body)
	}
	for _, bad := range []string{link, "../user-notes.md", "", "last-change"} {
		if code, body := get(bad); code < 400 || strings.Contains(body, "secret") {
			t.Fatalf("%q: %d %s", bad, code, body)
		}
	}
}

// A link in the place of the folder itself would serve any JSON that is named like a copy.
func TestACopyIsNotReadThroughALinkedFolder(t *testing.T) {
	clock(t)
	name, err := Before(ReasonImport, prefs("termSize", 12))
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Rename(Dir(), moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, Dir()); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	HandleCopy(w, httptest.NewRequest("GET", "/settings-backup/copy?name="+url.QueryEscape(name), nil))
	if w.Code < 400 || strings.Contains(w.Body.String(), "termSize") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
