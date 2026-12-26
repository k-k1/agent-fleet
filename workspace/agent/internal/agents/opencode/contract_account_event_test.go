//go:build contract

// The serve reports a credential stored or deleted past the Agent on its event stream (#7068),
// against the REAL opencode binary on PATH, with an isolated HOME and a dummy key that is never
// used. No model turn is sent.
//
//	go test -tags contract -run ContractCredentialEvent ./internal/agents/opencode/
package opencode

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestContractCredentialEvent(t *testing.T) {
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

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := (agentImpl{}).PrepareLaunchEvidence(ctx, session.Meta{Model: "opencode/x"}); err != nil {
		t.Fatalf("PrepareLaunchEvidence: %v (opencode %s)", err, opencodeVersion(t))
	}
	if st := oauthHeld(); !st.known || st.connected {
		t.Fatalf("the account of an empty home is held as %+v, want signed out", st)
	}
	time.Sleep(time.Second) // the event stream connects in the background
	// Straight to the daemon, as an attached TUI does: no Agent flow invalidates anything. The
	// reading stays within its TTL, so only the event can bring the change here this fast.
	if err := daemonJSON[struct{}]("POST", serveAddr(), "/api/integration/"+oauthIntegrationID+"/connect/key",
		map[string]string{"key": "contract-dummy"}, nil); err != nil {
		t.Fatal(err)
	}
	waitHeld(t, "a stored credential", func(st oauthState) bool { return st.known && st.connected })
	id, err := credentialID(serveAddr())
	if err != nil || id == "" {
		t.Fatalf("credential id %q: %v", id, err)
	}
	if err := daemonJSON[struct{}]("DELETE", serveAddr(), "/api/credential/"+id, nil, nil); err != nil {
		t.Fatal(err)
	}
	waitHeld(t, "a deleted credential", func(st oauthState) bool { return st.known && !st.connected })
}
