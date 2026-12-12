package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
)

func TestLanguageInstallStatusAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var job languageInstall
		if got := job.snapshot(); got.State != "idle" {
			t.Fatalf("initial status = %+v", got)
		}
		release := make(chan struct{})
		first := job.start("1.27.5", func() error {
			<-release
			return errors.New("download failed")
		})
		other := job.start("1.28.0", func() error {
			return errors.New("second install started during the first")
		})
		if first.State != "installing" || other != first {
			t.Errorf("start = %+v, competing request = %+v", first, other)
		}
		close(release)
		synctest.Wait()
		if got := job.snapshot(); got.State != "error" || got.Error != "download failed" {
			t.Fatalf("failed status = %+v", got)
		}
		job.start("1.28.0", func() error { return nil })
		synctest.Wait()
		if got := job.snapshot(); got.State != "done" || got.Version != "1.28.0" || got.Error != "" {
			t.Fatalf("retry status = %+v", got)
		}
	})
}

func TestLanguageInstallRejectsUnsupportedInputs(t *testing.T) {
	for _, tt := range []struct {
		language string
		version  string
		code     int
	}{
		{"node", "22", http.StatusNotFound},
		{"go", "system", http.StatusBadRequest},
		{"go", "../1.27.5", http.StatusBadRequest},
		{"go", "1000.999.999", http.StatusBadRequest},
		{"rust", "", http.StatusBadRequest},
		{"rust", "nightly", http.StatusBadRequest},
	} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"version":"`+tt.version+`"}`))
		req.SetPathValue("language", tt.language)
		w := httptest.NewRecorder()
		handleLanguageInstall(w, req)
		if w.Code != tt.code {
			t.Errorf("install %s %q = %d, want %d: %s", tt.language, tt.version, w.Code, tt.code, w.Body)
		}
	}
}

func TestActivateInstalledGoPreservesSettings(t *testing.T) {
	for _, tt := range []struct {
		name, previous, current, want string
	}{
		{"fresh workspace", "", "", "1.27.5"},
		{"workspace with previous image default", "system", "system", "1.27.5"},
		{"another version selected during download", "system", "1.28.0", "1.28.0"},
		{"system selected during download", "", "system", "system"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			settings := toolchains{Go: tt.current, Node: "24", Timezone: "UTC"}
			if err := saveToolchains(settings); err != nil {
				t.Fatal(err)
			}
			if err := activateInstalledGo("1.27.5", tt.previous); err != nil {
				t.Fatal(err)
			}
			settings.Go = tt.want
			if got := readToolchains(); got != settings {
				t.Fatalf("settings = %+v, want %+v", got, settings)
			}
		})
	}
}
