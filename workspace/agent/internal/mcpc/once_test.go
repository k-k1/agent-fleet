package mcpc

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

func boundedCall(t *testing.T, msg string, maxMessage int) (Answer, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := ConnectBounded(ctx, fakeStdioDef(t, "one", "modern"), maxMessage)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer s.Close()
	args, _ := json.Marshal(map[string]string{"msg": msg})
	return s.ReadTool(ctx, "echo", args)
}

func TestBoundedStdio(t *testing.T) {
	if a, err := boundedCall(t, "hello", 64<<10); err != nil || a.Text != "hello" {
		t.Fatalf("echo: %+v %v", a, err)
	}
	if _, err := boundedCall(t, strings.Repeat("x", 100<<10), 64<<10); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	if _, err := boundedCall(t, "ask", 64<<10); !errors.Is(err, ErrConfirmation) {
		t.Fatalf("a server asking for input: %v", err)
	}
}

// Closing a bounded connection ends what the server started too, and does not wait for it.
func TestBoundedStdioEndsTheProcessGroup(t *testing.T) {
	old := stdioKillGrace
	stdioKillGrace = 200 * time.Millisecond
	t.Cleanup(func() { stdioKillGrace = old })
	pidFile := t.TempDir() + "/pid"
	def := mcpreg.ServerDef{Name: "w", Origin: mcpreg.OriginUser, Transport: mcpreg.TransportStdio, Command: "sh",
		Args: []string{"-c", "sleep 60 & echo $! > $OUT; sleep 60"}, Env: map[string]string{"OUT": pidFile}}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := ConnectBounded(ctx, def, 1<<10); err == nil {
		t.Fatal("a server that never answers connected")
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("connect took %s", time.Since(start))
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	for i := 0; i < 100; i++ {
		if err := syscall.Kill(pid, 0); err != nil || zombie(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatal("the server's child is still running")
}

// zombie: the process ended and waits for a parent that has not reaped it.
func zombie(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return err == nil && strings.Contains(string(b), ") Z ")
}
