package afdb

import (
	"context"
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
	root, calls := fakePostgres(t)
	t.Setenv("AF_DB_POSTGRES_ROOT", root)
	stubPgClientInstall(t)
	err := cmdUp([]string{"--durable", "--no-durable"})
	if err == nil || exitCode(err) != 2 {
		t.Errorf("got %v, want a usage error", err)
	}
	if got := calls(); got != "" {
		t.Errorf("ran %q before refusing", got)
	}
}

// fakePostgres is a postgres root whose tools only record how they were called.
func fakePostgres(t *testing.T) (root string, calls func() string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_WS_SCRATCH", "")
	root = filepath.Join(home, "pg")
	log := filepath.Join(home, "calls")
	t.Setenv("FAKE_LOG", log)
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"postgres": "",
		"initdb":   `case "$*" in *--sync-only*) echo sync >> "$FAKE_LOG"; exit ${FAKE_SYNC_RC:-0} ;; *) echo init >> "$FAKE_LOG" ;; esac`,
		// As the real server does: the command line goes to postmaster.opts.
		"pg_ctl": `while [ $# -gt 0 ]; do case $1 in -D) d=$2; shift ;; -o) o=$2; shift ;; esac; shift; done
echo "postgres $o" > "$d/postmaster.opts"
echo "start ${o##* }" >> "$FAKE_LOG"`,
	} {
		if err := os.WriteFile(filepath.Join(root, "bin", name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root, func() string {
		b, _ := os.ReadFile(log)
		os.Remove(log)
		return strings.Join(strings.Split(strings.TrimSpace(string(b)), "\n"), ",")
	}
}

func TestPostgresFsyncAcrossStarts(t *testing.T) {
	root, calls := fakePostgres(t)
	inst := &Instance{Engine: "postgres", Major: "17", Root: root}
	start := func(ask startOpts) error { return startServer(inst, stickyOpts(inst, ask)) }

	for _, step := range []struct {
		name string
		ask  startOpts
		want string
	}{
		{"a new cluster", startOpts{}, "init,start fsync=on"},
		{"again, already synced", startOpts{}, "start fsync=on"},
		{"opted out", startOpts{NoDurable: true}, "start fsync=off"},
		{"the opt-out is remembered", startOpts{}, "start fsync=off"},
		{"back on flushes what the off run left", startOpts{Durable: true}, "sync,start fsync=on"},
		{"and only once", startOpts{}, "start fsync=on"},
	} {
		if err := start(step.ask); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got := calls(); got != step.want {
			t.Errorf("%s: got %q, want %q", step.name, got, step.want)
		}
	}

	// A cluster from the time fsync was off by default: the registry has neither key.
	opts := filepath.Join(inst.Datadir, "postmaster.opts")
	if err := os.WriteFile(opts, []byte("postgres -c fsync=off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inst.Durable, inst.NoDurable = false, false
	t.Setenv("FAKE_SYNC_RC", "1")
	if err := start(startOpts{}); err == nil {
		t.Error("a failed sync must not be followed by a start that claims fsync=on")
	}
	if got := calls(); got != "sync" {
		t.Errorf("failed sync: got %q, want no start", got)
	}
	t.Setenv("FAKE_SYNC_RC", "0")
	if err := start(startOpts{}); err != nil {
		t.Fatal(err)
	}
	if got := calls(); got != "sync,start fsync=on" {
		t.Errorf("cluster from an older version: got %q", got)
	}
}

func TestPostgresFsyncOnScratch(t *testing.T) {
	root, calls := fakePostgres(t)
	t.Setenv("AF_WS_SCRATCH", t.TempDir())
	inst := &Instance{Engine: "postgres", Major: "17", Root: root}
	for _, step := range []struct {
		ask  startOpts
		want string
	}{
		{startOpts{Ephemeral: true}, "init,start fsync=off"},
		{startOpts{Durable: true}, "sync,start fsync=on"},
	} {
		if err := startServer(inst, stickyOpts(inst, step.ask)); err != nil {
			t.Fatal(err)
		}
		if got := calls(); got != step.want {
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
		if err := stopInstance("postgres", "17", false); err != nil {
			t.Fatal(err)
		}
	}
}
