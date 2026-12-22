package grok

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
)

func installRequest(t *testing.T, handler http.HandlerFunc, method, want string) installStatus {
	t.Helper()
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(method, "/connections/grok/install", nil))
	var got installStatus
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || got.State != want {
		t.Fatalf("%s got HTTP %d, state %q, want HTTP 200, state %q", method, w.Code, got.State, want)
	}
	return got
}

func TestInstallHandlerPollAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		result := make(chan error)
		present, attempts := false, 0
		handler := newInstallHandler(func() cliState { return cliState{installed: present} }, func() error {
			attempts++
			err := <-result
			present = err == nil
			return err
		})
		request := func(method, want string) installStatus {
			t.Helper()
			return installRequest(t, handler, method, want)
		}

		if got := request(http.MethodHead, "idle"); got.Installed == nil || *got.Installed {
			t.Fatalf("missing install status = %+v", got)
		}
		request(http.MethodPost, "installing")
		request(http.MethodPost, "installing")
		if got := request(http.MethodGet, "installing"); got.Installed != nil {
			t.Fatalf("in-progress install status = %+v", got)
		}
		synctest.Wait()
		if attempts != 1 {
			t.Fatalf("install started %d times", attempts)
		}

		result <- errors.New("download failed")
		synctest.Wait()
		if got := request(http.MethodGet, "error"); got.Error != "download failed" || got.Installed == nil || *got.Installed {
			t.Fatalf("failed install status = %+v", got)
		}
		request(http.MethodPost, "installing")
		result <- nil
		synctest.Wait()
		if got := request(http.MethodGet, "done"); got.Error != "" || got.Installed == nil || !*got.Installed {
			t.Fatalf("completed install status = %+v", got)
		}
		request(http.MethodPost, "done")
		if attempts != 2 {
			t.Fatalf("install started %d times", attempts)
		}
	})
}

// An update is the same route with a CLI already there. Progress polls must not
// run the CLI that is being replaced.
func TestInstallHandlerUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		result := make(chan error)
		stale := cliState{installed: true, version: "2.0.21", pin: "2.0.25", updateAvailable: true}
		found, checks := stale, 0
		handler := newInstallHandler(func() cliState { checks++; return found }, func() error { return <-result })

		if got := installRequest(t, handler, http.MethodGet, "idle"); !got.UpdateAvailable || got.Version != "2.0.21" || got.Pin != "2.0.25" {
			t.Fatalf("stale status = %+v", got)
		}
		installRequest(t, handler, http.MethodPost, "installing")
		synctest.Wait()
		before := checks
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			got := installRequest(t, handler, method, "installing")
			if got.Installed == nil || !*got.Installed || !got.UpdateAvailable || got.Version != "2.0.21" || got.Pin != "2.0.25" {
				t.Fatalf("%s during the update = %+v", method, got)
			}
		}
		if checks != before {
			t.Fatal("a progress request probed the CLI during the download")
		}
		result <- errors.New("download failed")
		synctest.Wait()
		if got := installRequest(t, handler, http.MethodGet, "error"); got.Error != "download failed" || !got.UpdateAvailable {
			t.Fatalf("failed update status = %+v", got)
		}
		installRequest(t, handler, http.MethodPost, "installing")
		found = cliState{installed: true, version: "2.0.25", pin: "2.0.25"}
		result <- nil
		synctest.Wait()
		if got := installRequest(t, handler, http.MethodGet, "done"); got.UpdateAvailable || got.Version != "2.0.25" {
			t.Fatalf("updated status = %+v", got)
		}
	})
}

// check can take as long as the CLI does; a second request must still be answered.
func TestInstallHandlerAnswersWhileAnotherRequestChecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		blocked := true
		handler := newInstallHandler(func() cliState {
			if blocked {
				blocked = false
				<-release
			}
			return cliState{}
		}, func() error { <-release; return nil })

		go handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/connections/grok/install", nil))
		synctest.Wait()
		installRequest(t, handler, http.MethodPost, "installing")
		installRequest(t, handler, http.MethodGet, "installing")
		close(release)
	})
}
