package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistants"
)

// deleteOnRead deletes the assistant while the update reads its body.
type deleteOnRead struct {
	io.Reader
	del func()
}

func (d *deleteOnRead) Read(p []byte) (int, error) {
	if d.del != nil {
		d.del()
		d.del = nil
	}
	return d.Reader.Read(p)
}

func TestAssistantUpdateDoesNotBringBackADeletedOne(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const id = "11111111-2222-4333-8444-555555555555"
	if err := assistants.SaveUser(&assistants.Assistant{ID: id, Name: "a"}); err != nil {
		t.Fatal(err)
	}
	body := &deleteOnRead{Reader: strings.NewReader(`{"name":"b","agent":"claude"}`), del: func() {
		r := httptest.NewRequest("DELETE", "/", nil)
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		handleAssistantDelete(w, r)
		if w.Code != http.StatusOK {
			t.Errorf("delete: %d %s", w.Code, w.Body)
		}
	}}
	r := httptest.NewRequest("PUT", "/", body)
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	handleAssistantUpdate(w, r)
	if w.Code != http.StatusNotFound {
		t.Errorf("update of a deleted assistant: %d %s", w.Code, w.Body)
	}
	if _, err := os.Lstat(assistants.PathFor(id)); !os.IsNotExist(err) {
		t.Errorf("the deleted assistant is back: %v", err)
	}
}

func TestTranslationRemovalWaitsForASave(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	putTranslation("sabc", &sessionTranslation{Hash: "h", Lang: "ja", Text: "t"})
	if len(readSessionTranslations("sabc")) != 1 {
		t.Fatal("the translation was not saved")
	}
	translateStoreMu.Lock()
	done := make(chan struct{})
	go func() { removeSessionTranslations("sabc"); close(done) }()
	select {
	case <-done:
		t.Error("the removal did not wait for the save")
	case <-time.After(50 * time.Millisecond):
	}
	translateStoreMu.Unlock()
	<-done
	if len(readSessionTranslations("sabc")) != 0 {
		t.Error("the translation is still there")
	}
}
