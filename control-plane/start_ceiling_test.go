package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// TestHelperControlPlaneStart is no test of its own: startControlPlane re-executes the test
// binary into it to run the real main.
func TestHelperControlPlaneStart(t *testing.T) {
	if os.Getenv("AF_TEST_RUN_CONTROL_PLANE") != "1" {
		t.Skip("helper process")
	}
	os.Args = []string{"control-plane"}
	main()
}

// lockedBuffer is a child's output, readable while it runs.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// startControlPlane is a Control Plane process over dbPath whose operator ceiling is
// classes=provided. It inherits nothing from the environment but PATH, so no deployment setting or
// credential of the machine running the test reaches it.
func startControlPlane(t *testing.T, dbPath string, env ...string) (*exec.Cmd, *lockedBuffer) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	dir := t.TempDir()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestHelperControlPlaneStart$")
	cmd.Env = append([]string{"AF_TEST_RUN_CONTROL_PLANE=1", "PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir,
		"WS_DATA=" + dir, "AF_DB=" + dbPath, "AUTH=dev", "AF_ALLOW_INSECURE_DEV_AUTH=1", "CP_ADDR=127.0.0.1:0", "AF_MODEL_ROUTE_CEILING=classes=provided",
		"AF_MCP_CATALOG=off", "AF_IDLE_SWEEP_INTERVAL=0", "AF_SCHEDULER_INTERVAL=0", "AF_USAGE_SAMPLE_INTERVAL=0",
		"AF_GIT_GC_INTERVAL=0"}, env...)
	out := &lockedBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd, out
}

func storedCeiling(t *testing.T, st *store.SQL) store.RoutePolicyRow {
	t.Helper()
	row, err := st.GetRoutePolicy(context.Background(), store.RoutePolicyCeiling, "")
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// The operator ceiling is the last thing a start records (#4720): a Control Plane that fails its
// start-up validation, or cannot bind a listener, leaves the row of the one still running alone,
// which would otherwise answer every policy read 503 with nothing to take over. One that does
// start has recorded it by the time it answers.
func TestFailedStartLeavesTheRecordedCeiling(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	dbPath := filepath.Join(t.TempDir(), "cp.db")
	st, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.PutCeiling(ctx, `{"classes":["member-key"]}`, "operator", store.CeilingWriterKey(1, "old"), nil); err != nil {
		t.Fatal(err)
	}
	old := storedCeiling(t, st)

	for name, c := range map[string]struct{ env, want string }{
		"login configuration": {"AUTH=oauth", "AUTH=oauth requires"},
		"PAT limit":           {"AF_PAT_MAX_DAYS=soon", "AF_PAT_MAX_DAYS"},
		"main port":           {"CP_ADDR=" + busy.Addr().String(), "address already in use"},
		"workspace port":      {"AF_CP_INTERNAL_LISTEN=" + busy.Addr().String(), "AF_CP_INTERNAL_LISTEN=" + busy.Addr().String() + "): "},
	} {
		t.Run(name, func(t *testing.T) {
			cmd, out := startControlPlane(t, dbPath, c.env)
			if err := cmd.Wait(); err == nil || !strings.Contains(out.String(), c.want) {
				t.Fatalf("start = %v, want it to fail naming %q:\n%s", err, c.want, out)
			}
			if row := storedCeiling(t, st); row != old {
				t.Errorf("the failed start changed the ceiling: %+v -> %+v", old, row)
			}
		})
	}

	_, out := startControlPlane(t, dbPath, "AF_CP_INTERNAL_LISTEN=127.0.0.1:0")
	client := &http.Client{Timeout: 10 * time.Second}
	for _, l := range []struct {
		logged *regexp.Regexp
		want   int
	}{
		{regexp.MustCompile(`(?m) listening on (127\.0\.0\.1:\d+)$`), http.StatusOK},
		// The workspace listener serves no health check.
		{regexp.MustCompile(` workspace listener on (127\.0\.0\.1:\d+) `), http.StatusNotFound},
	} {
		var m []string
		for deadline := time.Now().Add(time.Minute); m == nil; time.Sleep(20 * time.Millisecond) {
			if m = l.logged.FindStringSubmatch(out.String()); m == nil && time.Now().After(deadline) {
				t.Fatalf("the Control Plane did not log %s:\n%s", l.logged, out)
			}
		}
		resp, err := client.Get("http://" + m[1] + "/healthz")
		if err != nil {
			t.Fatalf("%s: %v\n%s", l.logged, err, out)
		}
		resp.Body.Close()
		if resp.StatusCode != l.want {
			t.Errorf("%s: status %d, want %d", l.logged, resp.StatusCode, l.want)
		}
	}
	if row := storedCeiling(t, st); row.Rule != `{"classes":["provided"]}` || row.Revision <= old.Revision {
		t.Errorf("a served Control Plane had not recorded its ceiling: %+v", row)
	}
}

// Neither listener is served before the record is done; a failed record serves neither and frees
// both ports.
func TestRecordThenServe(t *testing.T) {
	for name, recordErr := range map[string]error{"recorded": nil, "not recorded": errors.New("no database")} {
		t.Run(name, func(t *testing.T) {
			// Roomy, so a wrong or repeated send shows as a count rather than blocking.
			served := make(chan net.Listener, 8)
			recording, finish := make(chan struct{}), make(chan struct{})
			done := make(chan error, 1)
			go func() {
				done <- recordThenServe("127.0.0.1:0", "127.0.0.1:0",
					func() error { close(recording); <-finish; return recordErr },
					func(ln net.Listener) { served <- ln },
					func(ln net.Listener) error { served <- ln; return http.ErrServerClosed })
			}()
			<-recording
			if len(served) != 0 {
				t.Error("a listener was served before the record")
			}
			close(finish)
			err := <-done
			if recordErr != nil {
				if !errors.Is(err, recordErr) || len(served) != 0 {
					t.Errorf("failed record: %v, %d listeners served", err, len(served))
				}
				return
			}
			if !errors.Is(err, http.ErrServerClosed) || len(served) != 2 {
				t.Errorf("recorded: %v, %d listeners served, want both", err, len(served))
			}
		})
	}
}

// A failed record or a busy workspace port closes what was bound.
func TestRecordThenServeFreesThePorts(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	addr := strings.Replace(busy.Addr().String(), "127.0.0.1", "127.0.0.2", 1)
	if probe, err := net.Listen("tcp", addr); err != nil {
		t.Skipf("no second loopback address: %v", err)
	} else {
		probe.Close()
	}
	never := func(net.Listener) { t.Error("the workspace listener was served") }
	fail := func(net.Listener) error { t.Error("the main listener was served"); return nil }
	for name, c := range map[string]struct {
		wsAddr string
		record func() error
	}{
		"record fails":   {"", func() error { return errors.New("no database") }},
		"workspace busy": {busy.Addr().String(), func() error { t.Error("recorded without the workspace port"); return nil }},
	} {
		if err := recordThenServe(addr, c.wsAddr, c.record, never, fail); err == nil {
			t.Errorf("%s: no error", name)
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("%s: the main port is still held: %v", name, err)
		}
		ln.Close()
	}
}

// stuckStore never answers the ceiling read.
type stuckStore struct{ store.Store }

func (stuckStore) GetRoutePolicy(ctx context.Context, _, _ string) (store.RoutePolicyRow, error) {
	<-ctx.Done()
	return store.RoutePolicyRow{}, ctx.Err()
}

// A database that does not answer fails the record instead of holding the bound ports for ever.
func TestRecordCeilingIsBounded(t *testing.T) {
	old := recordCeilingTimeout
	recordCeilingTimeout = 10 * time.Millisecond
	t.Cleanup(func() { recordCeilingTimeout = old })
	if err := recordCeiling(context.Background(), stuckStore{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("recordCeiling = %v, want a deadline error", err)
	}
}
