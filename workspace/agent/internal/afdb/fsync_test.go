package afdb

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestStickyOpts(t *testing.T) {
	cases := []struct {
		name string
		cur  Instance
		ask  startOpts
		want startOpts
	}{
		{"nothing remembered, nothing asked", Instance{}, startOpts{}, startOpts{}},
		{"durable is kept", Instance{Durable: true}, startOpts{}, startOpts{Durable: true}},
		{"no-durable is kept", Instance{NoDurable: true}, startOpts{}, startOpts{NoDurable: true}},
		{"no-durable undoes durable", Instance{Durable: true}, startOpts{NoDurable: true}, startOpts{NoDurable: true}},
		{"durable undoes no-durable", Instance{NoDurable: true}, startOpts{Durable: true}, startOpts{Durable: true}},
		{"ephemeral keeps the durability choice", Instance{NoDurable: true}, startOpts{Ephemeral: true}, startOpts{Ephemeral: true, NoDurable: true}},
		{"ephemeral is kept", Instance{Ephemeral: true}, startOpts{Durable: true}, startOpts{Ephemeral: true, Durable: true}},
	}
	for _, c := range cases {
		if got := stickyOpts(&c.cur, c.ask); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestUpRefusesContradictingDurability(t *testing.T) {
	// Without the refusal cmdUp would go on to install and start a real server.
	_, calls := fakePostgres(t)
	err := cmdUp([]string{"--durable", "--no-durable"})
	if err == nil || exitCode(err) != 2 {
		t.Errorf("got %v, want a usage error", err)
	}
	if got := calls(); got != "" {
		t.Errorf("ran %q before refusing", got)
	}
}

// fakePostgres is a postgres root whose tools only record how they were called, with
// AF_DB_POSTGRES_ROOT, HOME and the client install pointed away from the real ones.
func fakePostgres(t *testing.T) (home string, calls func() string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_WS_SCRATCH", "")
	stubPgClientInstall(t)
	root := filepath.Join(home, "pg")
	t.Setenv("AF_DB_POSTGRES_ROOT", root)
	log := filepath.Join(home, "calls")
	t.Setenv("FAKE_LOG", log)
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"postgres": "",
		"initdb": `for a; do d=$a; done
case "$*" in
*--sync-only*) echo "sync $d" >> "$FAKE_LOG"; [ -z "$FAKE_SYNC_ERR" ] || echo "initdb: error: $FAKE_SYNC_ERR" >&2; exit ${FAKE_SYNC_RC:-0} ;;
*) echo init >> "$FAKE_LOG" ;;
esac`,
		// As the real server does: the command line goes to postmaster.opts, quoted.
		"pg_ctl": `while [ $# -gt 0 ]; do case $1 in -D) d=$2; shift ;; -o) o=$2; shift ;; esac; shift; done
printf '/pg/bin/postgres "-D" "%s"' "$d" > "$d/postmaster.opts"
for a in $o; do printf ' "%s"' "$a" >> "$d/postmaster.opts"; done
echo "start ${o##* }" >> "$FAKE_LOG"
exit ${FAKE_START_RC:-0}`,
	} {
		if err := os.WriteFile(filepath.Join(root, "bin", name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return home, func() string {
		b, _ := os.ReadFile(log)
		os.Remove(log)
		return strings.Join(strings.Split(strings.TrimSpace(string(b)), "\n"), ",")
	}
}

// Every start goes through ensureUp, and the fake server is never found running, so
// each step is a cold start that knows only what the registry kept.
func TestPostgresFsyncAcrossStarts(t *testing.T) {
	home, calls := fakePostgres(t)
	datadir := filepath.Join(home, ".local", "state", "af-db", "postgres-17", "data")
	sync := "sync " + datadir
	start := func(ask startOpts) error {
		_, err := ensureUp("postgres", "17", ask)
		return err
	}
	step := func(name string, ask startOpts, want string) {
		t.Helper()
		if err := start(ask); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := calls(); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
	step("a new cluster", startOpts{}, "init,start fsync=on")
	step("again, already synced", startOpts{}, "start fsync=on")
	step("opted out", startOpts{NoDurable: true}, "start fsync=off")
	step("the opt-out is remembered", startOpts{}, "start fsync=off")
	step("back on flushes what the off run left", startOpts{Durable: true}, sync+",start fsync=on")
	step("and only once", startOpts{}, "start fsync=on")

	// pg_ctl gave up waiting: the server may still come up, and the choice stays.
	t.Setenv("FAKE_START_RC", "1")
	if err := start(startOpts{NoDurable: true}); err == nil {
		t.Error("a failed pg_ctl was reported as a success")
	}
	calls()
	t.Setenv("FAKE_START_RC", "0")
	step("the choice survives a start that timed out", startOpts{}, "start fsync=off")

	// A flush that did not cover everything must not be followed by a start that
	// claims fsync=on, whichever way initdb reports it.
	t.Setenv("FAKE_SYNC_RC", "1")
	if err := start(startOpts{Durable: true}); err == nil {
		t.Error("exit 1 from the sync was ignored")
	}
	t.Setenv("FAKE_SYNC_RC", "0")
	t.Setenv("FAKE_SYNC_ERR", `could not open directory "base/5": Input/output error`)
	if err := start(startOpts{}); err == nil || !strings.Contains(err.Error(), "Input/output error") {
		t.Errorf("an error reported with exit 0 was ignored: %v", err)
	}
	if got := calls(); got != sync+","+sync {
		t.Errorf("failed syncs: got %q, want no start", got)
	}
	t.Setenv("FAKE_SYNC_ERR", "")
	step("the next start tries again", startOpts{}, sync+",start fsync=on")
}

// A cluster and a registry from the time fsync was off by default, where neither
// durability key exists: the first plain start flushes it, the second does not.
func TestPostgresFsyncFirstStartAfterUpgrade(t *testing.T) {
	home, calls := fakePostgres(t)
	datadir := filepath.Join(home, ".local", "state", "af-db", "postgres-17", "data")
	if err := os.MkdirAll(datadir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(datadir, "postmaster.opts"),
		[]byte(`/pg/bin/postgres "-D" "`+datadir+`" "-c" "fsync=off"`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// An older agent's entry, as it wrote it: neither durability key.
	if err := withLock(func() error {
		r, err := readRegistry()
		if err != nil {
			return err
		}
		old := &Instance{}
		if err := json.Unmarshal([]byte(`{"engine":"postgres","major":"17","root":"`+os.Getenv("AF_DB_POSTGRES_ROOT")+
			`","datadir":"`+datadir+`","sockdir":"","port":0,"preferredPort":5432}`), old); err != nil {
			return err
		}
		r.Instances[instanceKey("postgres", "17")] = old
		return writeRegistry(r)
	}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"sync " + datadir + ",start fsync=on", "start fsync=on"} {
		inst, err := ensureUp("postgres", "17", startOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if inst.Durable || inst.NoDurable {
			t.Errorf("a plain start recorded a choice nobody made: %+v", inst)
		}
		if got := calls(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestRanWithoutFsync(t *testing.T) {
	for name, c := range map[string]struct {
		opts string
		want bool
	}{
		"on":                       {`/pg/bin/postgres "-D" "/d" "-c" "fsync=on"`, false},
		"off":                      {`/pg/bin/postgres "-D" "/d" "-c" "fsync=off"`, true},
		"off, in a misleading dir": {`/pg/bin/postgres "-D" "/tmp/fsync=on/d" "-c" "fsync=off"`, true},
		"both":                     {`/pg/bin/postgres "-c" "fsync=on" "-c" "fsync=off"`, true},
		"turned off by -F":         {`/pg/bin/postgres "-D" "/d" "-c" "fsync=on" "-F"`, true},
		"turned off by --fsync":    {`/pg/bin/postgres "-D" "/d" "-c" "fsync=on" "--fsync=off"`, true},
		"not stated":               {`/pg/bin/postgres "-D" "/d"`, true},
		"only in the path":         {`/pg/bin/postgres "-D" "/tmp/fsync=on/d"`, true},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "postmaster.opts"), []byte(c.opts+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := ranWithoutFsync(dir); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
	if !ranWithoutFsync(t.TempDir()) {
		t.Error("no record must count as unsynced")
	}
}

func TestPostgresFsyncOnScratch(t *testing.T) {
	_, calls := fakePostgres(t)
	if _, err := ensureUp("postgres", "17", startOpts{}); err != nil { // a datadir in the home too
		t.Fatal(err)
	}
	calls()
	scratch := t.TempDir()
	t.Setenv("AF_WS_SCRATCH", scratch)
	for _, step := range []struct {
		ask  startOpts
		want string
	}{
		{startOpts{Ephemeral: true}, "init,start fsync=off"},
		{startOpts{Durable: true}, "sync SCRATCH,start fsync=on"},
	} {
		inst, err := ensureUp("postgres", "17", step.ask)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(inst.Datadir, scratch) {
			t.Fatalf("datadir %q is not on the scratch disk", inst.Datadir)
		}
		if got := strings.ReplaceAll(calls(), inst.Datadir, "SCRATCH"); got != step.want {
			t.Errorf("%+v: got %q, want %q", step.ask, got, step.want)
		}
	}
}

// The real server reports the setting, and the real initdb accepts --sync-only.
func TestPostgresFsyncRealServer(t *testing.T) {
	root := skipIfNoBinary(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_DB_POSTGRES_ROOT", root)
	t.Setenv("AF_WS_SCRATCH", "")
	stubPgClientInstall(t)
	t.Cleanup(func() { _ = stopInstance("postgres", "17", true) })

	for _, step := range []struct {
		ask  startOpts
		want string
	}{
		{startOpts{}, "on"},
		{startOpts{NoDurable: true}, "off"},
		{startOpts{}, "off"},
		{startOpts{Durable: true}, "on"},
	} {
		if _, err := ensureUp("postgres", "17", step.ask); err != nil {
			t.Fatalf("%+v: %v", step.ask, err)
		}
		url, err := urlFor("postgres", "17", "", false, false)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := pgx.Connect(context.Background(), url)
		if err != nil {
			t.Fatal(err)
		}
		var got string
		err = conn.QueryRow(context.Background(), "SHOW fsync").Scan(&got)
		conn.Close(context.Background())
		if err != nil || got != step.want {
			t.Errorf("%+v: fsync=%q (%v), want %q", step.ask, got, err, step.want)
		}
		inst, err := runningInstance("postgres", "17")
		if err != nil {
			t.Fatal(err)
		}
		if off := ranWithoutFsync(inst.Datadir); off != (step.want == "off") {
			t.Errorf("%+v: ranWithoutFsync=%v with fsync=%s", step.ask, off, step.want)
		}
		if err := stopInstance("postgres", "17", false); err != nil {
			t.Fatal(err)
		}
	}
}
