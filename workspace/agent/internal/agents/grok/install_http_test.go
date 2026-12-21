package grok

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
)

func TestInstallHandlerPollAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		result := make(chan error)
		present, attempts := false, 0
		handler := newInstallHandler(func() bool { return present }, func() error {
			attempts++
			err := <-result
			present = err == nil
			return err
		})
		request := func(method, want string) installStatus {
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
