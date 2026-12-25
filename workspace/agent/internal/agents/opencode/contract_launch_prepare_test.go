//go:build contract

// A Zen-only member's first launch after a Workspace restart (#7049), against the REAL opencode
// binary on PATH: no serve is running and nothing is known about the account. No model turn is sent.
//
//	go test -tags contract -run ContractPrepareLaunchEvidence ./internal/agents/opencode/
package opencode

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestContractPrepareLaunchEvidence(t *testing.T) {
	requireOpencode(t)
	freeMember(t)
	home := os.Getenv("HOME")
	for k, dir := range map[string]string{"XDG_CONFIG_HOME": ".config", "XDG_DATA_HOME": ".local/share",
		"XDG_STATE_HOME": ".local/state", "XDG_CACHE_HOME": ".cache"} {
		t.Setenv(k, filepath.Join(home, dir))
	}
	t.Setenv("OPENCODE_DISABLE_AUTOUPDATE", "true") // CI pins the binary; the child must not replace it
	t.Setenv("AF_OPENCODE_SERVE_DISABLE", "")
	t.Setenv(serveAddrEnv, "http://127.0.0.1:"+freePort(t))
	resetAccountView(t)
	t.Cleanup(func() { Serve().Shutdown(); resetServeAuth("") })

	managed := session.Meta{Kind: session.KindOpencode, Driver: session.DriverManaged, Dir: realTemp(t)}
	named := managed
	named.Model = "opencode/any-free-model"
	if l := (agentImpl{}).ResolveLaunch(named); l != (routes.Launch{}) {
		t.Fatalf("control: resolved with no serve: %+v", l)
	}
	if l := resolveDefault(managed); l != (routes.Launch{}) {
		t.Fatalf("control: the default resolved with no serve: %+v", l)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	start := time.Now()
	if err := (agentImpl{}).PrepareLaunchEvidence(ctx, managed); err != nil {
		t.Fatalf("PrepareLaunchEvidence: %v (opencode %s)", err, opencodeVersion(t))
	}
	t.Logf("prepared in %v", time.Since(start).Round(time.Millisecond))
	if l := resolveDefault(managed); l != freeLaunch {
		t.Errorf("the default model resolves to %+v, want %+v", l, freeLaunch)
	}
	if l := (agentImpl{}).ResolveLaunch(named); l != freeLaunch {
		t.Errorf("a named free model resolves to %+v, want %+v", l, freeLaunch)
	}
}
