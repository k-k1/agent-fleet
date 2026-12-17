package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

// startControlPlane is a Control Plane process over dbPath whose operator ceiling is
// classes=provided. It inherits nothing from the environment but PATH, so no deployment setting or
// credential of the machine running the test reaches it.
func startControlPlane(t *testing.T, dbPath string, env ...string) (*exec.Cmd, *bytes.Buffer) {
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
	out := &bytes.Buffer{}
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

	// A free port for the one that starts: it is released just before, so nothing else is likely
	// to take it.
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	cmd, out := startControlPlane(t, dbPath, "CP_ADDR="+addr)
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait() // the output is complete, and safe to read, only then
			t.Fatalf("the Control Plane did not answer: %v\n%s", err, out)
		}
	}
	if row := storedCeiling(t, st); row.Rule != `{"classes":["provided"]}` || row.Revision <= old.Revision {
		t.Errorf("a served Control Plane had not recorded its ceiling: %+v", row)
	}
}
