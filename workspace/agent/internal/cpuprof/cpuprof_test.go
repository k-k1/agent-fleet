package cpuprof

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
	"time"
)

func server(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agents/cpu-profile", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		Handle(w, r)
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s.URL
}

func TestCommandWritesAProfile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p")
	var out, errw bytes.Buffer
	if rc := run(server(t), "tok", []string{"--seconds", "1", "-o", file}, &out, &errw); rc != 0 {
		t.Fatalf("rc = %d: %s", rc, errw.String())
	}
	b, err := os.ReadFile(file)
	if err != nil || !bytes.HasPrefix(b, []byte{0x1f, 0x8b}) { // pprof's format is gzipped
		t.Fatalf("no profile written: %d bytes, %v", len(b), err)
	}
	// Nothing listens there: a file that cannot be used is refused before the Agent is asked.
	for _, f := range []string{file, filepath.Join(t.TempDir(), "no", "such", "dir")} {
		errw.Reset()
		if rc := run("http://127.0.0.1:1", "tok", []string{"-o", f}, &out, &errw); rc != 1 || !strings.Contains(errw.String(), "open "+f) {
			t.Errorf("%s: rc = %d, %s", f, rc, errw.String())
		}
	}
	if after, _ := os.ReadFile(file); !bytes.Equal(after, b) {
		t.Error("the existing file was changed")
	}
}

// A profile that broke off must not stay behind as if it were one, nor block the next try.
func TestAFailedDownloadLeavesNoFile(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("half"))
	}))
	defer s.Close()
	file := filepath.Join(t.TempDir(), "p")
	var out, errw bytes.Buffer
	if rc := run(s.URL, "tok", []string{"-o", file}, &out, &errw); rc != 1 || out.Len() > 0 {
		t.Errorf("rc = %d, %s%s", rc, out.String(), errw.String())
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("the broken file was left behind")
	}
}

func TestRefusals(t *testing.T) {
	base := server(t)
	for _, c := range []struct {
		name, token string
		args        []string
		rc          int
	}{
		{"wrong token", "x", []string{"--seconds", "1"}, 1},
		{"too long", "tok", []string{"--seconds", "61"}, 2},
		{"zero", "tok", []string{"--seconds", "0"}, 2},
		{"operand", "tok", []string{"x"}, 2},
	} {
		file := filepath.Join(t.TempDir(), "p")
		var out, errw bytes.Buffer
		if rc := run(base, c.token, append([]string{"-o", file}, c.args...), &out, &errw); rc != c.rc {
			t.Errorf("%s: rc = %d, want %d (%s)", c.name, rc, c.rc, errw.String())
		}
		if _, err := os.Stat(file); err == nil {
			t.Errorf("%s: a file was written", c.name)
		}
	}
	for _, q := range []string{"0", "61", "-1", "x"} {
		rec := httptest.NewRecorder()
		Handle(rec, httptest.NewRequest(http.MethodGet, "/agents/cpu-profile?seconds="+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("seconds=%s = %d, want 400", q, rec.Code)
		}
	}
}

func TestOneAtATimeAndACallerThatLeft(t *testing.T) {
	var b bytes.Buffer
	if err := pprof.StartCPUProfile(&b); err != nil {
		t.Skip("a profile of the tests is running")
	}
	rec := httptest.NewRecorder()
	Handle(rec, httptest.NewRequest(http.MethodGet, "/agents/cpu-profile?seconds=1", nil))
	pprof.StopCPUProfile()
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "profile_running") {
		t.Errorf("while one is running = %d %s, want 409", rec.Code, rec.Body)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	Handle(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/agents/cpu-profile?seconds=60", nil).WithContext(ctx))
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("a caller that left held the profiler for %v", d)
	}
	if err := pprof.StartCPUProfile(&b); err != nil {
		t.Errorf("the profiler is still taken: %v", err)
	}
	pprof.StopCPUProfile()
}
