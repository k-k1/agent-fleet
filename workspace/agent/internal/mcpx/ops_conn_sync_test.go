package mcpx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// withFileSSMConfig makes writeSSMConfig write the account id into the file, so a test can
// tell which connection a config names.
func withFileSSMConfig(t *testing.T) {
	t.Helper()
	prev := deps.WriteSSMConfig
	deps.WriteSSMConfig = func(path string, m session.SSMMeta) error {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(m.AccountID), 0o600)
	}
	t.Cleanup(func() { deps.WriteSSMConfig = prev })
}

func sso(account string) secrets.AWSProfileRef {
	return secrets.AWSProfileRef{Profile: "ops", StartURL: "https://sso.example.test/start", SSORegion: "us-east-1", AccountID: account}
}

func readCfg(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// A launch reads a file of its own connection's: removing another connection rewrites the
// login files, never the file a launch of a connection that stays is reading.
func TestOpsRunConfigIsNotTheLoginFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	withFileSSMConfig(t)
	runA, err := writeOpsRunAWSConfig("aws", "aaaa1111", sso("111111111111"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writeOpsRunAWSConfig("aws", "Bad!", sso("1")); err == nil {
		t.Fatal("an id that cannot name a file was accepted")
	}
	// A was first; B is first after A is removed.
	if w, c := SyncOpsAWSConfigs("aws", []OpsAWSConn{{ID: "bbbb2222", Ref: sso("222222222222")}}, []string{"aaaa1111", "bbbb2222"}); w != nil || c != nil {
		t.Fatal(w, c)
	}
	if got := readCfg(runA); got != "111111111111" {
		t.Fatalf("A's launch config = %q", got)
	}
	if got := readCfg(opsAWSConfigPath("aws")); got != "222222222222" {
		t.Fatalf("login file = %q", got)
	}
}

// The sync removes only the login files it could have written: a member's own file in the same
// folder stays, also one shaped like a connection's that no connection before or after has.
func TestOpsSyncRemovesOnlyItsOwnFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	withFileSSMConfig(t)
	dir := filepath.Dir(opsAWSConfigPath("aws"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"aws-mine!.config", "aws-0000ffff.config", "aws-bbbb2222.config", "cloudwatch-bbbb2222.config"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// An id that is not one (never stored, but the sync must not trust it) names no file.
	escape := filepath.Join(dir, "x.config")
	if err := os.WriteFile(escape, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	conns := []OpsAWSConn{{ID: "aaaa1111", Ref: secrets.AWSProfileRef{Profile: "manual"}}, {ID: "cccc3333", Ref: sso("333333333333")}}
	if w, c := SyncOpsAWSConfigs("aws", conns, []string{"bbbb2222", "../../x"}); w != nil || c != nil {
		t.Fatal(w, c)
	}
	if _, err := os.Stat(escape); err != nil {
		t.Fatalf("a file named by a path in an id was removed: %v", err)
	}
	var left []string
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		left = append(left, e.Name())
	}
	if got := strings.Join(left, " "); got != "aws-0000ffff.config aws-cccc3333.config aws-mine!.config cloudwatch-bbbb2222.config x.config" {
		t.Fatalf("files after the sync = %s", got)
	}
}
