package mcpx

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// withFileSSMConfig makes renderSSMConfig render the account id alone, so a test can tell which
// connection a config names.
func withFileSSMConfig(t *testing.T) {
	t.Helper()
	prev := deps.RenderSSMConfig
	deps.RenderSSMConfig = func(m session.SSMMeta) (string, error) { return m.AccountID, nil }
	t.Cleanup(func() { deps.RenderSSMConfig = prev })
}

func sso(account string) secrets.AWSProfileRef {
	return secrets.AWSProfileRef{Profile: "ops", StartURL: "https://sso.example.test/start", SSORegion: "us-east-1", AccountID: account}
}

func readCfg(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// A launch reads a file nothing else writes: removing another connection rewrites the login
// files, and a later launch of the same connection with another account writes a file of its
// own, so neither changes what a launch already chose.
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
	if w, c := SyncOpsAWSConfigs("aws", []OpsAWSConn{{ID: "bbbb2222", Ref: sso("222222222222")}}); w != nil || c != nil {
		t.Fatal(w, c)
	}
	if got := readCfg(opsAWSConfigPath("aws")); got != "222222222222" {
		t.Fatalf("login file = %q", got)
	}
	// A edited to another account and launched again.
	runA2, err := writeOpsRunAWSConfig("aws", "aaaa1111", sso("333333333333"))
	if err != nil {
		t.Fatal(err)
	}
	if runA2 == runA || readCfg(runA) != "111111111111" || readCfg(runA2) != "333333333333" {
		t.Fatalf("launch configs %s=%q %s=%q", runA, readCfg(runA), runA2, readCfg(runA2))
	}
	if again, _ := writeOpsRunAWSConfig("aws", "aaaa1111", sso("111111111111")); again != runA {
		t.Fatalf("the same content got another file: %s", again)
	}
}

// The sync removes only login files it owns: the tool's own file and the tool's files in the
// Agent's folder, including one whose connection never reached the store. A member's file next
// to them stays, and so does another tool's.
func TestOpsSyncRemovesOnlyItsOwnFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	withFileSSMConfig(t)
	dir := filepath.Dir(opsAWSConfigPath("aws"))
	for _, n := range []string{"aws-mine.config", "aws-0000ffff.config", "aws.config", "conn/aws-bbbb2222.config", "conn/aws-unsaved1.config", "conn/cloudwatch-bbbb2222.config"} {
		p := filepath.Join(dir, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	conns := []OpsAWSConn{{ID: "aaaa1111", Ref: secrets.AWSProfileRef{Profile: "manual"}}, {ID: "cccc3333", Ref: sso("333333333333")}}
	if w, c := SyncOpsAWSConfigs("aws", conns); w != nil || c != nil {
		t.Fatal(w, c)
	}
	var left []string
	for _, d := range []string{dir, opsAWSLoginDir()} {
		ents, _ := os.ReadDir(d)
		for _, e := range ents {
			if !e.IsDir() {
				left = append(left, e.Name())
			}
		}
	}
	if got := strings.Join(left, " "); got != "aws-0000ffff.config aws-mine.config aws-cccc3333.config cloudwatch-bbbb2222.config" {
		t.Fatalf("files after the sync = %s", got)
	}
}

// A login file a connection needs stays when it cannot be rewritten, and the failure is told
// for that connection alone.
func TestOpsSyncKeepsANeededFileItCannotWrite(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	withFileSSMConfig(t)
	conns := []OpsAWSConn{{ID: "aaaa1111", Ref: secrets.AWSProfileRef{Profile: "manual"}}, {ID: "bbbb2222", Ref: sso("222222222222")}}
	if w, c := SyncOpsAWSConfigs("aws", conns); w != nil || c != nil {
		t.Fatal(w, c)
	}
	b := filepath.Join(opsAWSLoginDir(), "aws-bbbb2222.config")
	if err := os.Chmod(opsAWSLoginDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(opsAWSLoginDir(), 0o700) })
	conns[1].Ref = sso("333333333333")
	w, _ := SyncOpsAWSConfigs("aws", conns)
	if len(w) != 1 || w["bbbb2222"] == nil {
		t.Fatalf("write errors = %v", w)
	}
	if got := readCfg(b); got != "222222222222" {
		t.Fatalf("the file B needs = %q", got)
	}
}

// A write that stops half way leaves the published file whole: a reader never sees it emptied.
func TestOpsLoginFileIsReplacedWhole(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	withFileSSMConfig(t)
	conns := []OpsAWSConn{{ID: "aaaa1111", Ref: sso("111111111111")}}
	if w, c := SyncOpsAWSConfigs("aws", conns); w != nil || c != nil {
		t.Fatal(w, c)
	}
	// The temporary file is written, the rename does not go through.
	prevRename := renameFile
	renameFile = func(string, string) error { return errors.New("disk full") }
	conns[0].Ref = sso("222222222222")
	w, _ := SyncOpsAWSConfigs("aws", conns)
	renameFile = prevRename
	if w["aaaa1111"] == nil {
		t.Fatalf("write errors = %v", w)
	}
	if got := readCfg(opsAWSConfigPath("aws")); got != "111111111111" {
		t.Fatalf("login file after a failed write = %q", got)
	}
	ents, _ := os.ReadDir(filepath.Dir(opsAWSConfigPath("aws")))
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("temporary file left: %s", e.Name())
		}
	}
}

// A launch file that was damaged is written again by the next launch with the same settings.
func TestOpsRunConfigIsRepaired(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	withFileSSMConfig(t)
	run, err := writeOpsRunAWSConfig("aws", "aaaa1111", sso("111111111111"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(run, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := writeOpsRunAWSConfig("aws", "aaaa1111", sso("111111111111"))
	if err != nil || again != run || readCfg(run) != "111111111111" {
		t.Fatalf("relaunch = %s %v, content %q", again, err, readCfg(run))
	}
}

// When ~/.aws/af-ops is read-only the front file keeps naming the removed connection. The file
// the member is sent to is the connection's own, which is right, so nothing is refused.
func TestOpsSyncOwnFileIsRightBesideAStuckFrontFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	withFileSSMConfig(t)
	conns := []OpsAWSConn{{ID: "aaaa1111", Ref: sso("111111111111")}, {ID: "bbbb2222", Ref: sso("222222222222")}}
	if w, c := SyncOpsAWSConfigs("aws", conns); w != nil || c != nil {
		t.Fatal(w, c)
	}
	top := filepath.Dir(opsAWSConfigPath("aws"))
	if err := os.Chmod(top, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(top, 0o700) })
	w, c := SyncOpsAWSConfigs("aws", conns[1:])
	if w != nil || c == nil {
		t.Fatalf("write errors = %v, cleanup = %v", w, c)
	}
	if got := readCfg(filepath.Join(opsAWSLoginDir(), "aws-bbbb2222.config")); got != "222222222222" {
		t.Fatalf("B's own file = %q", got)
	}
}

// When the write fails but the folder can be changed, the front file, which still names the
// removed connection's account, is removed.
func TestOpsSyncRemovesTheFrontFileOfAMoveThatFailed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	withFileSSMConfig(t)
	conns := []OpsAWSConn{{ID: "aaaa1111", Ref: sso("111111111111")}, {ID: "bbbb2222", Ref: sso("222222222222")}}
	if w, c := SyncOpsAWSConfigs("aws", conns); w != nil || c != nil {
		t.Fatal(w, c)
	}
	prev := deps.RenderSSMConfig
	deps.RenderSSMConfig = func(session.SSMMeta) (string, error) { return "", errors.New("render failed") }
	w, _ := SyncOpsAWSConfigs("aws", conns[1:])
	deps.RenderSSMConfig = prev
	if w["bbbb2222"] == nil {
		t.Fatalf("write errors = %v", w)
	}
	if _, err := os.Stat(opsAWSConfigPath("aws")); !os.IsNotExist(err) {
		t.Fatalf("the front file of the removed connection is still there: %v", err)
	}
	if got := readCfg(filepath.Join(opsAWSLoginDir(), "aws-bbbb2222.config")); got != "222222222222" {
		t.Fatalf("B's own file = %q", got)
	}
}

// The first connection has a file of its own too, beside the front file.
func TestOpsSyncFirstConnectionHasItsOwnFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	withFileSSMConfig(t)
	if w, c := SyncOpsAWSConfigs("aws", []OpsAWSConn{{ID: "aaaa1111", Ref: sso("111111111111")}}); w != nil || c != nil {
		t.Fatal(w, c)
	}
	own := filepath.Join(opsAWSLoginDir(), "aws-aaaa1111.config")
	if got, front := readCfg(own), readCfg(opsAWSConfigPath("aws")); got != "111111111111" || front != "111111111111" {
		t.Fatalf("own = %q, front = %q", got, front)
	}
}

// failRenameTo makes publishing the given file fail, and no other.
func failRenameTo(t *testing.T, target string) {
	t.Helper()
	prev := renameFile
	renameFile = func(from, to string) error {
		if to == target {
			return errors.New("disk full")
		}
		return prev(from, to)
	}
	t.Cleanup(func() { renameFile = prev })
}

// An edit that reached the connection's own file but not the front one removes the front file:
// it names the account the connection no longer uses.
func TestOpsSyncDropsAFrontFileLeftBehindByAnEdit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	withFileSSMConfig(t)
	conns := []OpsAWSConn{{ID: "aaaa1111", Ref: sso("111111111111")}}
	if w, c := SyncOpsAWSConfigs("aws", conns); w != nil || c != nil {
		t.Fatal(w, c)
	}
	failRenameTo(t, opsAWSConfigPath("aws"))
	conns[0].Ref = sso("222222222222")
	if w, c := SyncOpsAWSConfigs("aws", conns); w != nil || c == nil {
		t.Fatalf("write errors = %v, cleanup = %v", w, c)
	}
	if _, err := os.Stat(opsAWSConfigPath("aws")); !os.IsNotExist(err) {
		t.Fatalf("the front file with the old account is still there: %v", err)
	}
}

// A front file written before connections had files of their own stays while the new file
// cannot be written: it is the only copy of the connection's settings.
func TestOpsSyncKeepsTheOnlyLoginFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	withFileSSMConfig(t)
	front := opsAWSConfigPath("aws")
	if err := os.MkdirAll(filepath.Dir(front), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(front, []byte("111111111111"), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := renameFile
	renameFile = func(string, string) error { return errors.New("disk full") }
	t.Cleanup(func() { renameFile = prev })
	w, _ := SyncOpsAWSConfigs("aws", []OpsAWSConn{{ID: "aaaa1111", Ref: sso("222222222222")}})
	if w["aaaa1111"] == nil || readCfg(front) != "111111111111" {
		t.Fatalf("write errors = %v, front = %q", w, readCfg(front))
	}
}

// A workspace whose login folder was read-only before connections had files of their own can
// still save what changes no login settings; the missing own file is only reported.
func TestOpsSyncDoesNotRefuseAnUnchangedLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	withFileSSMConfig(t)
	front := opsAWSConfigPath("aws")
	top := filepath.Dir(front)
	if err := os.MkdirAll(top, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(front, []byte("111111111111"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(top, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(top, 0o700) })
	w, c := SyncOpsAWSConfigs("aws", []OpsAWSConn{{ID: "aaaa1111", Ref: sso("111111111111")}})
	if len(w) != 0 || c == nil || readCfg(front) != "111111111111" {
		t.Fatalf("write errors = %v, cleanup = %v, front = %q", w, c, readCfg(front))
	}
	// A change of account still needs the file.
	if w, _ := SyncOpsAWSConfigs("aws", []OpsAWSConn{{ID: "aaaa1111", Ref: sso("222222222222")}}); w["aaaa1111"] == nil {
		t.Fatalf("write errors = %v", w)
	}
}
