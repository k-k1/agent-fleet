package afdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RunAFDB is the entry point for `workspace-agent af-db <args>`.
func RunAFDB(args []string) {
	if len(args) == 0 {
		printUsage()
		os.Exit(2)
	}
	verb := args[0]
	rest := args[1:]

	var err error
	switch verb {
	case "up":
		err = cmdUp(rest)
	case "url":
		err = cmdURL(rest)
	case "env":
		err = cmdEnv(rest)
	case "connect":
		err = cmdConnect(rest)
	case "create":
		err = cmdCreate(rest)
	case "drop":
		err = cmdDrop(rest)
	case "reset":
		err = cmdReset(rest)
	case "down":
		err = cmdDown(rest)
	case "status":
		err = cmdStatus(rest)
	default:
		fmt.Fprintf(os.Stderr, "af-db: unknown verb %q\n", verb)
		printUsage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "af-db:", err)
		if isExitErr(err) {
			os.Exit(exitCode(err))
		}
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, `usage: af-db <verb> [engine] [options]

Engines: postgres (default), mysql

Verbs:
  up [engine] [--major N] [--durable|--no-durable] [--ephemeral]
                                                         ensure engine is installed and running
  url [engine] [--major N] [--db=NAME] [--tcp]          print connection URL (installs/starts if needed)
      [--format=go-dsn]
  env [engine] [--major N] [--db=NAME] [--tcp]          print export lines for AF_DB_URL_* / DATABASE_URL
  connect [engine] [--major N] [--db=NAME]               open psql / mysql on the database
  create [engine] [--major N] --db=NAME                  create a named database
  drop [engine] [--major N] --db=NAME                    drop a named database
  reset [engine] [--major N] [--db=NAME]                 DROP + CREATE the database
  down [engine] [--major N] [--purge]                    stop the server; --purge removes the datadir
  status [engine] [--major N] [--json]                   show instance state (omit engine for all)

  --major defaults to 17 for postgres, 8.4 for mysql

  The datadir lives in ~/.local/state/af-db and survives a workspace stop.
  PostgreSQL runs with fsync on by default. --no-durable turns it off: faster, but
  a crash can leave the whole cluster unable to start. Use it for data you can
  recreate. --durable flushes every commit on MySQL too, and undoes --no-durable.
  --ephemeral moves the datadir to the task-local disk, which is faster and is
  WIPED when the workspace stops; fsync is off there unless --durable is set.
  These choices are remembered for later starts.

Exit codes: 0=ok  2=usage  3=install failed  4=server failed  5=not running  6=memory gate`)
}

// afdbErr carries an exit code.
type afdbErr struct {
	code int
	msg  string
}

func (e *afdbErr) Error() string { return e.msg }

func isExitErr(err error) bool {
	_, ok := err.(*afdbErr)
	return ok
}

func exitCode(err error) int {
	if e, ok := err.(*afdbErr); ok {
		return e.code
	}
	return 1
}

func errUsage(msg string) error   { return &afdbErr{2, msg} }
func errInstall(msg string) error { return &afdbErr{3, msg} }
func errStart(msg string) error   { return &afdbErr{4, msg} }
func errNotRun(msg string) error  { return &afdbErr{5, msg} }
func errMemGate(msg string) error { return &afdbErr{6, msg} }

// defaultMajorForEngine returns the default major version string for an engine.
func defaultMajorForEngine(engine string) string {
	if engine == "mysql" {
		return DefaultMySQLMajor
	}
	return DefaultMajor
}

// parseEngineAndMajor extracts the optional engine positional arg and --major N flag.
// Returns (engine, major, rest, error). Unrecognised args remain in rest.
func parseEngineAndMajor(args []string, defaultEngine string) (engine, major string, rest []string, err error) {
	engine = defaultEngine
	engineSet := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case (a == "postgres" || a == "mysql") && !engineSet:
			engine = a
			engineSet = true
		case strings.HasPrefix(a, "--major="):
			major = strings.TrimPrefix(a, "--major=")
			if major == "" {
				return "", "", nil, errUsage("--major requires a value")
			}
		case a == "--major":
			if i+1 >= len(args) {
				return "", "", nil, errUsage("--major requires a value")
			}
			i++
			major = args[i]
		default:
			rest = append(rest, a)
		}
	}
	if major == "" {
		major = defaultMajorForEngine(engine)
	}
	return engine, major, rest, nil
}

// checkMemoryGate returns exit-6 if the cgroup memory limit is below 1 GiB.
// Disabled by AF_DB_MEM_GATE=0.
func checkMemoryGate() error {
	if os.Getenv("AF_DB_MEM_GATE") == "0" {
		return nil
	}
	b, err := os.ReadFile("/sys/fs/cgroup/memory.max")
	if err != nil {
		return nil
	}
	s := strings.TrimSpace(string(b))
	if s == "max" {
		return nil
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return nil
	}
	const oneGiB = 1024 * 1024 * 1024
	if n < oneGiB {
		return errMemGate(fmt.Sprintf(
			"memory.max=%d < 1 GiB; MySQL requires at least 1 GiB (set AF_DB_MEM_GATE=0 to skip)", n,
		))
	}
	return nil
}

// ---- verb implementations ----

func cmdUp(args []string) error {
	engine, major, args, err := parseEngineAndMajor(args, "postgres")
	if err != nil {
		return err
	}
	var opts startOpts
	for _, a := range args {
		switch a {
		case "--durable":
			opts.Durable = true
		case "--no-durable":
			opts.NoDurable = true
		case "--persist":
			// The old spelling of --durable. It used to mean "home datadir and fsync
			// on"; home is now the default (decision 4″), so only the fsync half is
			// left. Kept working rather than removed: it is in members' shell history
			// and in this repository's own docs, and failing on it would teach nothing.
			fmt.Fprintln(os.Stderr,
				"af-db: --persist is now --durable; the datadir is in the home by default and survives a workspace stop")
			opts.Durable = true
		case "--ephemeral":
			opts.Ephemeral = true
		default:
			return errUsage(fmt.Sprintf("unknown option: %s", a))
		}
	}
	if opts.Durable && opts.NoDurable {
		return errUsage("--durable and --no-durable cannot be used together")
	}
	if opts.Ephemeral && os.Getenv("AF_WS_SCRATCH") == "" {
		fmt.Fprintln(os.Stderr,
			"af-db: --ephemeral ignored: this workspace has no task-local disk (AF_WS_SCRATCH unset); the datadir stays in the home")
	}
	if engine == "mysql" {
		if err := checkMemoryGate(); err != nil {
			return err
		}
	}
	inst, err := ensureUp(engine, major, opts)
	if err != nil {
		return err
	}
	fmt.Printf("%s-%s running on port %d\n", engine, major, inst.Port)
	return nil
}

func cmdURL(args []string) error {
	engine, major, args, err := parseEngineAndMajor(args, "postgres")
	if err != nil {
		return err
	}
	dbName := ""
	tcp := false
	goDSN := false
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "--db="):
			dbName = strings.TrimPrefix(a, "--db=")
		case a == "--tcp":
			tcp = true
		case a == "--format=go-dsn":
			goDSN = true
		default:
			return errUsage(fmt.Sprintf("unknown option: %s", a))
		}
	}
	if dbName != "" {
		if err := validateExplicitDB(dbName); err != nil {
			return err
		}
	}
	url, err := urlFor(engine, major, dbName, tcp, goDSN)
	if err != nil {
		return err
	}
	fmt.Println(url)
	return nil
}

func cmdEnv(args []string) error {
	engine, major, args, err := parseEngineAndMajor(args, "postgres")
	if err != nil {
		return err
	}
	dbName := ""
	tcp := false
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "--db="):
			dbName = strings.TrimPrefix(a, "--db=")
		case a == "--tcp":
			tcp = true
		default:
			return errUsage(fmt.Sprintf("unknown option: %s", a))
		}
	}
	if dbName != "" {
		if err := validateExplicitDB(dbName); err != nil {
			return err
		}
	}
	url, err := urlFor(engine, major, dbName, tcp, false)
	if err != nil {
		return err
	}
	if engine == "mysql" {
		fmt.Printf("export AF_DB_URL_MYSQL=%q\n", url)
	} else {
		fmt.Printf("export AF_DB_URL_POSTGRES=%q\n", url)
	}
	fmt.Printf("export DATABASE_URL=%q\n", url)
	return nil
}

// parseRequiredDB reads the --db=NAME every named-database verb needs. Unlike
// reset, create and drop have no working-copy default to fall back to: a create
// that guessed its own directory's name would make a database nobody asked for,
// and a drop that guessed would destroy one.
func parseRequiredDB(args []string) (string, error) {
	dbName := ""
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "--db="):
			dbName = strings.TrimPrefix(a, "--db=")
		default:
			return "", errUsage(fmt.Sprintf("unknown option: %s", a))
		}
	}
	if dbName == "" {
		return "", errUsage("--db=NAME is required")
	}
	if err := validateExplicitDB(dbName); err != nil {
		return "", err
	}
	return dbName, nil
}

// cmdConnect replaces this process with an interactive client already pointed at
// the database — what the Console's Connect button runs, and the one spelling
// that works from any shell.
//
// It resolves the socket, the password, the user and the database at exec time
// rather than trusting the environment: a shell opened before the server was
// started carries none of ShellEnv's variables, and telling a member to open a
// new terminal because they pressed Start in the wrong order is not an answer.
// It installs and starts the engine if it has to (urlFor's contract), so the
// button works on a workspace that has never run a database.
func cmdConnect(args []string) error {
	engine, major, args, err := parseEngineAndMajor(args, "postgres")
	if err != nil {
		return err
	}
	dbName := ""
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "--db="):
			dbName = strings.TrimPrefix(a, "--db=")
		default:
			return errUsage(fmt.Sprintf("unknown option: %s", a))
		}
	}
	if dbName != "" {
		if err := validateExplicitDB(dbName); err != nil {
			return err
		}
	}
	if engine == "mysql" {
		if err := checkMemoryGate(); err != nil {
			return err
		}
	}
	// Ensure the server is up and the database exists; this also puts the client on
	// PATH (ensureClientTools) the first time round.
	inst, err := ensureUp(engine, major, startOpts{})
	if err != nil {
		return err
	}
	if dbName == "" {
		dbName = DBNameFor(ResolveDir())
	}
	pw := readPass(passPath(engine, major))
	if engine == "mysql" {
		if err := ensureMySQLDatabase(inst, pw, dbName); err != nil {
			return fmt.Errorf("create mysql database: %w", err)
		}
	} else {
		if err := ensureDatabase(buildURL(inst, "postgres", pw, false), dbName); err != nil {
			return fmt.Errorf("create database: %w", err)
		}
	}
	if err := registerDatabase(engine, major, dbName, connectRecordDir(dbName)); err != nil {
		return err
	}

	bin, argv, env := clientInvocation(inst, engine, major, dbName, pw)
	if _, err := os.Stat(bin); err != nil {
		return errInstall(fmt.Sprintf("%s not found at %s; run 'workspace-agent install-pg-client %s'",
			filepath.Base(bin), bin, major))
	}
	// Replace this process: the member is talking to the client from here on, and an
	// af-db sitting in the middle would only add a process to kill.
	return syscall.Exec(bin, argv, env)
}

// connectRecordDir mirrors urlFor's rule: a database named with --db= is shared and
// belongs to no directory (reconcile must never drop it), while the default one is
// this working copy's.
func connectRecordDir(dbName string) string {
	dir := ResolveDir()
	if dbName != DBNameFor(dir) {
		return ""
	}
	return dir
}

// clientInvocation builds the exec for the engine's interactive client.
func clientInvocation(inst *Instance, engine, major, dbName, pw string) (bin string, argv []string, env []string) {
	env = os.Environ()
	if engine == "mysql" {
		bin = filepath.Join(inst.Root, "bin", "mysql")
		argv = []string{"mysql", "--socket=" + mysqlSockFile(inst), "-uroot", dbName}
		// MYSQL_PWD rather than -p<pw>: argv is world-readable through /proc on a
		// container every session of this member shares.
		env = append(env, "MYSQL_PWD="+pw)
		return bin, argv, env
	}
	bin = filepath.Join(homeDir(), ".local", "bin", "psql")
	argv = []string{"psql", "-h", inst.Sockdir, "-p", strconv.Itoa(inst.Port), "-U", "postgres", dbName}
	env = append(env, "PGPASSWORD="+pw)
	return bin, argv, env
}

func cmdCreate(args []string) error {
	engine, major, args, err := parseEngineAndMajor(args, "postgres")
	if err != nil {
		return err
	}
	dbName, err := parseRequiredDB(args)
	if err != nil {
		return err
	}
	if err := createDB(engine, major, dbName); err != nil {
		return err
	}
	fmt.Printf("database %q created\n", dbName)
	return nil
}

func cmdDrop(args []string) error {
	engine, major, args, err := parseEngineAndMajor(args, "postgres")
	if err != nil {
		return err
	}
	dbName, err := parseRequiredDB(args)
	if err != nil {
		return err
	}
	if err := dropDB(engine, major, dbName); err != nil {
		return err
	}
	fmt.Printf("database %q dropped\n", dbName)
	return nil
}

func cmdReset(args []string) error {
	engine, major, args, err := parseEngineAndMajor(args, "postgres")
	if err != nil {
		return err
	}
	dbName := ""
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "--db="):
			dbName = strings.TrimPrefix(a, "--db=")
		default:
			return errUsage(fmt.Sprintf("unknown option: %s", a))
		}
	}
	if dbName != "" {
		if err := validateExplicitDB(dbName); err != nil {
			return err
		}
	}
	return resetDB(engine, major, dbName)
}

func cmdDown(args []string) error {
	engine, major, args, err := parseEngineAndMajor(args, "postgres")
	if err != nil {
		return err
	}
	purge := false
	for _, a := range args {
		if a == "--purge" {
			purge = true
		} else {
			return errUsage(fmt.Sprintf("unknown option: %s", a))
		}
	}
	return stopInstance(engine, major, purge)
}

func cmdStatus(args []string) error {
	// If no engine arg and no --major, show all instances.
	engine, major, args2, err := parseEngineAndMajor(args, "")
	if err != nil {
		return err
	}
	asJSON := false
	for _, a := range args2 {
		if a == "--json" {
			asJSON = true
		} else {
			return errUsage(fmt.Sprintf("unknown option: %s", a))
		}
	}
	if engine == "" {
		return showAllStatus(asJSON)
	}
	return showStatus(engine, major, asJSON)
}

// ---- core logic ----

// startOpts carries the two things a start decides that a later start must not
// silently undo: where the datadir goes, and whether writes are flushed.
type startOpts struct {
	// Ephemeral puts the datadir on the task-local scratch disk (wiped on stop).
	Ephemeral bool
	// Durable asks for fsync / flush-at-commit on.
	Durable bool
	// NoDurable asks for fsync off on Postgres. Never set together with Durable.
	NoDurable bool
}

// stickyOpts merges what this start asks for with what the instance remembers. A
// later plain `af-db up` keeps every switch. For Ephemeral that matters most:
// forgetting it between restarts would move the datadir to home and initdb an empty
// one over a database the member could still see a moment ago. Durable and NoDurable
// undo each other, so the newest request wins.
func stickyOpts(current *Instance, opts startOpts) startOpts {
	eff := startOpts{
		Ephemeral: current.Ephemeral || opts.Ephemeral,
		Durable:   opts.Durable,
		NoDurable: opts.NoDurable,
	}
	if !opts.Durable && !opts.NoDurable {
		eff.Durable, eff.NoDurable = current.Durable, current.NoDurable
	}
	return eff
}

// pgFsync decides fsync for a Postgres start. It is on unless the member opted out:
// with it off, losing the disk or the host before the dirty pages are written can
// leave the cluster without a valid checkpoint, and it then never starts again. A
// datadir on the scratch disk is wiped by the stop anyway, so there it stays off
// unless asked for.
func pgFsync(opts startOpts, onScratch bool) bool {
	if opts.Durable {
		return true
	}
	return !opts.NoDurable && !onScratch
}

// ranWithoutFsync reports whether the last server on this datadir may have left
// unflushed files. Postgres writes its command line to postmaster.opts at every
// start, each argument in double quotes, so this holds whatever the registry says.
// Only the exact ending startServer produces counts as synced: a server started by
// hand can turn fsync off again with a later -F or --fsync=off, and a path may
// contain "fsync=on". When in doubt, answer true: the cost is one extra sync. The file itself is not fsynced, but
// a host crash that loses it also loses the page cache this is about.
func ranWithoutFsync(datadir string) bool {
	b, err := os.ReadFile(filepath.Join(datadir, "postmaster.opts"))
	return err != nil || !strings.HasSuffix(strings.TrimSpace(string(b)), ` "-c" "fsync=on"`)
}

// syncDatadir flushes a whole datadir to disk. The exit status is not enough: initdb
// prints an error and still exits 0 when it cannot open or list something (measured
// on 17 with a dangling tablespace link), so a reported error counts as a failure.
func syncDatadir(binDir, datadir string) error {
	cmd := exec.Command(filepath.Join(binDir, "initdb"), "--sync-only", "-D", datadir)
	// The messages are matched below, so they must not be translated.
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var stderr bytes.Buffer
	cmd.Stdout = os.Stderr
	cmd.Stderr = io.MultiWriter(os.Stderr, &stderr)
	err := cmd.Run()
	for _, line := range strings.Split(stderr.String(), "\n") {
		if strings.Contains(line, "error: ") {
			return errors.New(strings.TrimSpace(line))
		}
	}
	return err
}

// ensureUp installs the engine if needed and starts it if stopped.
// Concurrent calls are serialized by a per-(engine,major) start lock.
func ensureUp(engine, major string, opts startOpts) (*Instance, error) {
	var root string
	if engine == "mysql" {
		root = mysqlRoot(major)
		if err := ensureInstalledMySQL(root, major); err != nil {
			return nil, err
		}
	} else {
		root = postgresRoot(major)
		if err := ensureInstalled(root, major); err != nil {
			return nil, err
		}
	}
	// The client belongs with the server: a member who pressed Start in the Console
	// and then opened a shell used to find no `psql` and no `mysql` at all.
	ensureClientTools(engine, major, root)
	key := instanceKey(engine, major)

	// Ensure a registry entry exists before the start lock.
	if err := withLock(func() error {
		r, err := readRegistry()
		if err != nil {
			return err
		}
		if r.Instances[key] == nil {
			r.Instances[key] = &Instance{
				Engine:    engine,
				Major:     major,
				Root:      root,
				Databases: make(map[string]string),
			}
			return writeRegistry(r)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	// Serialize concurrent starts.
	if err := withStartLock(engine, major, func() error {
		var current *Instance
		_ = withLock(func() error {
			r, _ := readRegistry()
			if i, ok := r.Instances[key]; ok {
				cp := *i
				current = &cp
			}
			return nil
		})
		if current == nil {
			current = &Instance{Engine: engine, Major: major, Root: root,
				Databases: make(map[string]string)}
		}
		if isInstanceRunning(current) {
			return nil
		}
		eff := stickyOpts(current, opts)
		// Record the durability choice before the start: pg_ctl can give up waiting on a
		// server that then comes up anyway, and the next start must not go back to the
		// setting the member has just changed.
		if err := withLock(func() error {
			r, err := readRegistry()
			if err != nil {
				return err
			}
			if i, ok := r.Instances[key]; ok && (i.Durable != eff.Durable || i.NoDurable != eff.NoDurable) {
				i.Durable, i.NoDurable = eff.Durable, eff.NoDurable
				return writeRegistry(r)
			}
			return nil
		}); err != nil {
			return err
		}
		if engine == "mysql" {
			return startMySQLServer(current, eff)
		}
		return startServer(current, eff)
	}); err != nil {
		return nil, err
	}

	// Re-read the final state after start.
	var inst *Instance
	_ = withLock(func() error {
		r, _ := readRegistry()
		if i, ok := r.Instances[key]; ok {
			cp := *i
			inst = &cp
		}
		return nil
	})
	if inst == nil {
		return nil, fmt.Errorf("%s-%s: not in registry after start", engine, major)
	}

	pw := readPass(passPath(engine, major))
	if engine == "mysql" {
		if err := reconcileMySQL(inst, pw); err != nil {
			fmt.Fprintf(os.Stderr, "af-db: reconcile warning: %v\n", err)
		}
	} else {
		if err := reconcile(inst, pw); err != nil {
			fmt.Fprintf(os.Stderr, "af-db: reconcile warning: %v\n", err)
		}
	}

	return inst, nil
}

// urlFor ensures an instance is up, a database exists, bumps lastUsedAt, and
// returns the connection URL. goDSN=true returns a go-sql-driver DSN for MySQL
// (for Postgres the URL and DSN are identical).
func urlFor(engine, major, explicitDB string, tcp, goDSN bool) (string, error) {
	inst, err := ensureUp(engine, major, startOpts{})
	if err != nil {
		return "", err
	}

	dir := ResolveDir()
	pw := readPass(passPath(engine, major))

	var dbName string
	explicitlyNamed := explicitDB != ""
	if explicitlyNamed {
		dbName = explicitDB
	} else {
		dbName = DBNameFor(dir)
	}

	if engine == "mysql" {
		if err := ensureMySQLDatabase(inst, pw, dbName); err != nil {
			return "", fmt.Errorf("create mysql database: %w", err)
		}
	} else {
		connStr := buildURL(inst, "postgres", pw, false)
		if err := ensureDatabase(connStr, dbName); err != nil {
			return "", fmt.Errorf("create database: %w", err)
		}
	}

	// Record the database and bump lastUsedAt.
	recordedDir := dir
	if explicitlyNamed {
		recordedDir = ""
	}
	if err := registerDatabase(engine, major, dbName, recordedDir); err != nil {
		return "", err
	}

	if engine == "mysql" {
		if goDSN {
			return buildMySQLGoDSN(inst, dbName, pw, tcp), nil
		}
		return buildMySQLURL(inst, dbName, pw, tcp), nil
	}
	// For Postgres, go-dsn and URL are the same (pgx accepts both).
	return buildURL(inst, dbName, pw, tcp), nil
}

// runningInstance returns the registered instance for (engine, major), or
// errNotRun when there is none or its server is down. Every verb that speaks SQL
// needs the same check and the same sentence.
func runningInstance(engine, major string) (*Instance, error) {
	var inst *Instance
	if err := withLock(func() error {
		r, err := readRegistry()
		if err != nil {
			return err
		}
		if i, ok := r.Instances[instanceKey(engine, major)]; ok {
			cp := *i
			inst = &cp
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if inst == nil || !isInstanceRunning(inst) {
		return nil, errNotRun(fmt.Sprintf("%s is not running; run 'af-db up' first", engine))
	}
	return inst, nil
}

// registerDatabase records name → dir in the instance's database map and bumps
// lastUsedAt. dir=="" marks an explicitly named database, which reconcile never
// drops.
func registerDatabase(engine, major, name, dir string) error {
	return withLock(func() error {
		r, err := readRegistry()
		if err != nil {
			return err
		}
		if inst, ok := r.Instances[instanceKey(engine, major)]; ok {
			if inst.Databases == nil {
				inst.Databases = make(map[string]string)
			}
			inst.Databases[name] = dir
			inst.LastUsedAt = time.Now()
		}
		return writeRegistry(r)
	})
}

// unregisterDatabase forgets a database the member dropped.
func unregisterDatabase(engine, major, name string) error {
	return withLock(func() error {
		r, err := readRegistry()
		if err != nil {
			return err
		}
		if inst, ok := r.Instances[instanceKey(engine, major)]; ok {
			delete(inst.Databases, name)
			inst.LastUsedAt = time.Now()
		}
		return writeRegistry(r)
	})
}

// createDB creates a named database and registers it as explicitly named, so
// reconcile leaves it alone. Creating one that already exists succeeds: the
// member asked for the database to be there, and it is.
func createDB(engine, major, name string) error {
	inst, err := runningInstance(engine, major)
	if err != nil {
		return err
	}
	pw := readPass(passPath(engine, major))
	if engine == "mysql" {
		if err := ensureMySQLDatabase(inst, pw, name); err != nil {
			return err
		}
	} else {
		if err := ensureDatabase(buildURL(inst, "postgres", pw, false), name); err != nil {
			return err
		}
	}
	return registerDatabase(engine, major, name, "")
}

// dropDB removes a database and its registry entry.
//
// Postgres refuses to drop a database that anything is connected to, and the
// thing connected is usually a psql the member forgot in another pane — so the
// drop is FORCE (available since Postgres 13; the offered majors are 16+). The
// member pressed a button labelled with the database's name after a confirmation
// that named it; leaving them with "database is being accessed by other users"
// and no way to act on it from the Console would be the worse answer.
func dropDB(engine, major, name string) error {
	inst, err := runningInstance(engine, major)
	if err != nil {
		return err
	}
	pw := readPass(passPath(engine, major))
	if engine == "mysql" {
		if _, err := mysqlQuery(inst, pw, "DROP DATABASE IF EXISTS `"+name+"`"); err != nil {
			return fmt.Errorf("drop mysql database %q: %w", name, err)
		}
	} else {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, buildURL(inst, "postgres", pw, false))
		if err != nil {
			return fmt.Errorf("connect: %w", err)
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx,
			"DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			return fmt.Errorf("drop database %q: %w", name, err)
		}
	}
	return unregisterDatabase(engine, major, name)
}

// resetDB drops and recreates the working-copy (or explicit) database.
func resetDB(engine, major string, explicitDB string) error {
	inst, err := runningInstance(engine, major)
	if err != nil {
		return err
	}
	pw := readPass(passPath(engine, major))
	var dbName string
	if explicitDB != "" {
		dbName = explicitDB
	} else {
		dbName = DBNameFor(ResolveDir())
	}

	if engine == "mysql" {
		if _, err := mysqlQuery(inst, pw, "DROP DATABASE IF EXISTS `"+dbName+"`"); err != nil {
			return fmt.Errorf("drop mysql database: %w", err)
		}
		if _, err := mysqlQuery(inst, pw, "CREATE DATABASE `"+dbName+"`"); err != nil {
			return fmt.Errorf("create mysql database: %w", err)
		}
	} else {
		connStr := buildURL(inst, "postgres", pw, false)
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, connStr)
		if err != nil {
			return fmt.Errorf("connect: %w", err)
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{dbName}.Sanitize()); err != nil {
			return fmt.Errorf("drop database: %w", err)
		}
		if _, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{dbName}.Sanitize()); err != nil {
			return fmt.Errorf("create database: %w", err)
		}
	}
	fmt.Printf("database %q reset\n", dbName)
	return nil
}

// stopInstance stops the server; if purge=true, removes the datadir after the pid is gone.
//
// It runs under the same per-(engine, major) start lock as ensureUp, in the same
// order (start lock outside, registry lock inside). Without it a `down --purge`
// lands in the middle of another caller's initdb / --initialize-insecure and
// removes a half-formed datadir under a server that is still booting — the
// failure this ADR already measured once as a mysqld looping on errors after its
// datadir vanished. The Agent's HTTP stop/reset and the idle loop reach the same
// removal through this one function, so the lock belongs here.
func stopInstance(engine, major string, purge bool) error {
	return withStartLock(engine, major, func() error {
		return stopInstanceLocked(engine, major, purge)
	})
}

// stopInstanceLocked is stopInstance's body; the caller holds the start lock.
func stopInstanceLocked(engine, major string, purge bool) error {
	var inst *Instance
	if err := withLock(func() error {
		r, err := readRegistry()
		if err != nil {
			return err
		}
		if i, ok := r.Instances[instanceKey(engine, major)]; ok {
			cp := *i
			inst = &cp
		}
		return nil
	}); err != nil {
		return err
	}
	if inst == nil {
		fmt.Println("af-db: no instance found; nothing to stop")
		return nil
	}
	if engine == "mysql" {
		if err := stopMySQLServer(inst); err != nil {
			return err
		}
	} else {
		if err := stopServer(inst); err != nil {
			return err
		}
	}
	if purge && inst.Datadir != "" {
		// For mysql, datadir is <base>/mysql-<major>/data; remove <base>/mysql-<major>/ entirely.
		var target string
		if engine == "mysql" {
			target = filepath.Dir(inst.Datadir)
		} else {
			target = inst.Datadir
		}
		if err := os.RemoveAll(target); err != nil {
			fmt.Fprintf(os.Stderr, "af-db: purge: %v\n", err)
		} else {
			fmt.Printf("datadir %s removed\n", target)
		}
	}
	return withLock(func() error {
		r, err := readRegistry()
		if err != nil {
			return err
		}
		key := instanceKey(engine, major)
		if i, ok := r.Instances[key]; ok {
			i.PID = 0
			i.Port = 0
			if purge {
				i.Databases = make(map[string]string)
			}
		}
		return writeRegistry(r)
	})
}

func showStatus(engine, major string, asJSON bool) error {
	var inst *Instance
	if err := withLock(func() error {
		r, err := readRegistry()
		if err != nil {
			return err
		}
		if i, ok := r.Instances[instanceKey(engine, major)]; ok {
			cp := *i
			inst = &cp
		}
		return nil
	}); err != nil {
		return err
	}
	if inst == nil {
		if asJSON {
			fmt.Println(`{"state":"not-configured"}`)
		} else {
			fmt.Printf("%s-%s: not configured\n", engine, major)
		}
		return nil
	}
	running := isInstanceRunning(inst)
	state := "stopped"
	if running {
		state = "running"
		pw := readPass(passPath(engine, major))
		if engine == "mysql" {
			if err := reconcileMySQL(inst, pw); err != nil {
				fmt.Fprintf(os.Stderr, "af-db: reconcile warning: %v\n", err)
			}
		} else {
			if err := reconcile(inst, pw); err != nil {
				fmt.Fprintf(os.Stderr, "af-db: reconcile warning: %v\n", err)
			}
		}
	}
	if asJSON {
		out := map[string]any{
			"engine":     inst.Engine,
			"major":      inst.Major,
			"state":      state,
			"pid":        inst.PID,
			"port":       inst.Port,
			"sockdir":    inst.Sockdir,
			"datadir":    inst.Datadir,
			"databases":  inst.Databases,
			"lastUsedAt": inst.LastUsedAt,
		}
		if running {
			out["version"] = instanceVersion(inst)
			out["rssBytes"] = rssForInstance(inst)
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Printf("%s-%s: %s", engine, major, state)
		if running {
			fmt.Printf("  port=%d  sock=%s  pid=%d", inst.Port, inst.Sockdir, inst.PID)
		}
		fmt.Println()
		for name, dir := range inst.Databases {
			if dir == "" {
				fmt.Printf("  db: %s (shared)\n", name)
			} else {
				fmt.Printf("  db: %s  dir=%s\n", name, dir)
			}
		}
	}
	return nil
}

func showAllStatus(asJSON bool) error {
	var instances []*Instance
	_ = withLock(func() error {
		r, err := readRegistry()
		if err != nil {
			return err
		}
		for _, i := range r.Instances {
			cp := *i
			instances = append(instances, &cp)
		}
		return nil
	})
	if len(instances) == 0 {
		if asJSON {
			fmt.Println(`{"instances":[]}`)
		} else {
			fmt.Println("af-db: no instances configured")
		}
		return nil
	}
	if asJSON {
		var rows []map[string]any
		for _, inst := range instances {
			running := isInstanceRunning(inst)
			state := "stopped"
			if running {
				state = "running"
			}
			row := map[string]any{
				"engine":  inst.Engine,
				"major":   inst.Major,
				"state":   state,
				"port":    inst.Port,
				"datadir": inst.Datadir,
			}
			if running {
				row["version"] = instanceVersion(inst)
				row["rssBytes"] = rssForInstance(inst)
			}
			rows = append(rows, row)
		}
		b, _ := json.MarshalIndent(map[string]any{"instances": rows}, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	for _, inst := range instances {
		if err := showStatus(inst.Engine, inst.Major, false); err != nil {
			return err
		}
	}
	return nil
}

// instanceVersion returns the server version string for a running instance.
func instanceVersion(inst *Instance) string {
	if inst.Engine == "mysql" {
		return mysqlVersion(inst)
	}
	return postgresVersion(inst)
}

// postgresVersion queries the Postgres server version.
func postgresVersion(inst *Instance) string {
	pw := readPass(passPath(inst.Engine, inst.Major))
	connStr := buildURL(inst, "postgres", pw, false)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, connStr)
	if err != nil {
		return ""
	}
	defer conn.Close(ctx)
	// SHOW server_version returns the short form ("17.11"), unlike SELECT version()
	// which returns the long build string.
	var v string
	if err := conn.QueryRow(ctx, "SHOW server_version").Scan(&v); err != nil {
		return ""
	}
	return v
}

// CountClientBackends returns the number of client backends for an instance.
// Dispatches to the engine-specific implementation.
func CountClientBackends(inst *Instance) int {
	if inst.Engine == "mysql" {
		return countMySQLClientBackends(inst)
	}
	return countPGClientBackends(inst)
}

// ---- install ----

// ensureInstalled checks that <root>/bin/postgres exists; if not, runs
// workspace-agent install-postgres <major> to install it.
func ensureInstalled(root, major string) error {
	bin := filepath.Join(root, "bin", "postgres")
	if _, err := os.Stat(bin); err == nil {
		return nil
	}
	fmt.Fprintf(os.Stderr, "af-db: postgres-%s not installed; installing...\n", major)
	self, err := os.Executable()
	if err != nil {
		self = "/usr/local/bin/workspace-agent"
	}
	cmd := exec.Command(self, "install-postgres", major)
	var log tailWriter
	cmd.Stdout = io.MultiWriter(os.Stderr, &log)
	cmd.Stderr = cmd.Stdout
	if err := cmd.Run(); err != nil {
		return errInstall(fmt.Sprintf("install-postgres %s failed: %v%s", major, err, log.reason()))
	}
	if _, err := os.Stat(bin); err != nil {
		return errInstall(fmt.Sprintf("install-postgres %s completed but %s not found", major, bin))
	}
	return nil
}

// ---- server lifecycle (Postgres) ----

// startServer runs initdb (if datadir absent), then pg_ctl start.
// Caller must hold the start lock.
func startServer(inst *Instance, opts startOpts) error {
	major := inst.Major
	root := inst.Root
	binDir := filepath.Join(root, "bin")

	base, onScratch := datadirBase(opts.Ephemeral)
	datadir := filepath.Join(base, fmt.Sprintf("postgres-%s", major), "data")
	sockdir := filepath.Join(sockBase(), fmt.Sprintf("postgres-%s", major))
	logFile := filepath.Join(base, fmt.Sprintf("postgres-%s.log", major))

	inst.Datadir = datadir
	inst.Sockdir = sockdir
	inst.Durable = opts.Durable
	inst.NoDurable = opts.NoDurable
	inst.Ephemeral = onScratch

	newInit := false
	if _, err := os.Stat(datadir); os.IsNotExist(err) {
		newInit = true
		if err := os.MkdirAll(datadir, 0o700); err != nil {
			return errStart(fmt.Sprintf("create datadir: %v", err))
		}
		if err := os.MkdirAll(sockdir, 0o700); err != nil {
			return errStart(fmt.Sprintf("create sockdir: %v", err))
		}

		pp := passPath("postgres", major)
		if _, err := generatePass(pp); err != nil {
			return errStart(fmt.Sprintf("generate password: %v", err))
		}

		cmd := exec.Command(filepath.Join(binDir, "initdb"),
			"--auth=scram-sha-256",
			"--auth-local=scram-sha-256",
			"-U", "postgres",
			fmt.Sprintf("--pwfile=%s", pp),
			"-D", datadir,
		)
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return errStart(fmt.Sprintf("initdb: %v (log: %s)", err, logFile))
		}
	} else if err != nil {
		return errStart(fmt.Sprintf("stat datadir: %v", err))
	}

	// Keep the port the server had last time when it is still free (decision 7's
	// idle-stop makes restarts routine, and a moving port moves the member's
	// connection string with it).
	port, err := stablePort("postgres", inst.PreferredPort)
	if err != nil {
		return errStart(fmt.Sprintf("pick port: %v", err))
	}
	inst.Port = port
	inst.PreferredPort = port

	fsync := "off"
	if pgFsync(opts, onScratch) {
		fsync = "on"
	}
	// fsync stays last: ranWithoutFsync reads the end of this line back.
	serverFlags := fmt.Sprintf(
		"-k %s -h 127.0.0.1 -p %d -c shared_buffers=32MB -c max_connections=50 -c fsync=%s",
		sockdir, port, fsync)

	if err := os.MkdirAll(sockdir, 0o700); err != nil {
		return errStart(fmt.Sprintf("create sockdir: %v", err))
	}

	// A workspace stopped as a container never ran the shutdown path, so the
	// datadir still holds postmaster.pid from the previous boot. Clear it when it
	// names no live postgres of ours; otherwise pg_ctl only warns
	// ("another server might be running; trying to start server anyway") and the
	// day that number is reused it refuses instead, with nothing the member can do
	// from the Console.
	clearStalePIDFile(filepath.Join(datadir, "postmaster.pid"), "postgres", datadir)

	// Turning fsync on protects only what is written from then on. Files an earlier
	// fsync=off run left in the page cache have to be flushed first, or a crash can
	// still break the cluster. initdb has already synced a new one.
	if fsync == "on" && !newInit && ranWithoutFsync(datadir) {
		if err := syncDatadir(binDir, datadir); err != nil {
			return errStart(fmt.Sprintf("the server was not started: flushing its files to disk failed: %v (check the disk, then start again)", err))
		}
	}

	cmd := exec.Command(filepath.Join(binDir, "pg_ctl"),
		"-w", "start",
		"-D", datadir,
		"-l", logFile,
		"-o", serverFlags,
	)
	cmd.Env = withoutSessionName(os.Environ())
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return errStart(fmt.Sprintf("pg_ctl start: %v (log: %s)", err, logFile))
	}

	pid, err := readPostmasterPID(datadir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "af-db: warning: could not read postmaster.pid: %v\n", err)
	}
	inst.PID = pid
	inst.StartedAt = time.Now()
	inst.LastUsedAt = time.Now()

	return withLock(func() error {
		r, err := readRegistry()
		if err != nil {
			return err
		}
		key := instanceKey(inst.Engine, inst.Major)
		r.Instances[key] = inst
		return writeRegistry(r)
	})
}

// stopServer runs pg_ctl stop -m fast and waits for the postmaster pid to disappear.
func stopServer(inst *Instance) error {
	if inst.Datadir == "" {
		return nil
	}

	livePID, pidErr := readPostmasterPID(inst.Datadir)
	if pidErr != nil || livePID <= 0 {
		livePID = inst.PID
	}

	binDir := filepath.Join(inst.Root, "bin")
	cmd := exec.Command(filepath.Join(binDir, "pg_ctl"),
		"stop", "-m", "fast",
		"-D", inst.Datadir,
	)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if !isPGRunning(livePID, inst.Datadir) {
			return nil
		}
		if livePID <= 0 {
			return fmt.Errorf("pg_ctl stop failed and no postmaster pid known; datadir may be unsafe to remove: %w", err)
		}
		return fmt.Errorf("pg_ctl stop: %w", err)
	}
	if livePID > 0 {
		if !waitPIDGone(livePID, 15*time.Second) {
			return fmt.Errorf("postmaster pid %d did not disappear within 15 s", livePID)
		}
	}
	return nil
}

// readPostmasterPID parses the first line of <datadir>/postmaster.pid.
func readPostmasterPID(datadir string) (int, error) {
	b, err := os.ReadFile(filepath.Join(datadir, "postmaster.pid"))
	if err != nil {
		return 0, err
	}
	line := strings.SplitN(strings.TrimSpace(string(b)), "\n", 2)[0]
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		return 0, fmt.Errorf("parse postmaster.pid: %w", err)
	}
	return pid, nil
}

// ---- database management via pgx (Postgres) ----

// pgDuplicateDatabase is SQLSTATE 42P04, what Postgres answers when the database
// already exists. Postgres has no CREATE DATABASE IF NOT EXISTS (that spelling is
// MySQL's), so tolerating this code IS the atomic form.
const pgDuplicateDatabase = "42P04"

// ensureDatabase creates the database if it does not already exist.
//
// It creates first and forgives 42P04 rather than asking pg_database and then
// creating: two `af-db url` from the same purged state both saw "does not exist"
// and the loser exited 1 on the bare CREATE.
func ensureDatabase(connStr, dbName string) error {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, connStr)
	if err != nil {
		return fmt.Errorf("connect to postgres: %w", err)
	}
	defer conn.Close(ctx)

	if _, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{dbName}.Sanitize()); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgDuplicateDatabase {
			return nil
		}
		return fmt.Errorf("create database %q: %w", dbName, err)
	}
	return nil
}

// reconcile drops databases whose recorded directory no longer exists on disk (Postgres).
func reconcile(inst *Instance, pw string) error {
	if !isPGRunning(inst.PID, inst.Datadir) || len(inst.Databases) == 0 {
		return nil
	}
	var toDrop []string
	for name, dir := range inst.Databases {
		if dir == "" {
			continue
		}
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			toDrop = append(toDrop, name)
		}
	}
	if len(toDrop) == 0 {
		return nil
	}

	connStr := buildURL(inst, "postgres", pw, false)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, connStr)
	if err != nil {
		return fmt.Errorf("connect for reconcile: %w", err)
	}
	defer conn.Close(ctx)

	var dropped []string
	for _, name := range toDrop {
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()); err != nil {
			fmt.Fprintf(os.Stderr, "af-db: reconcile: drop %q: %v\n", name, err)
			continue
		}
		dropped = append(dropped, name)
	}

	if len(dropped) == 0 {
		return nil
	}
	return withLock(func() error {
		r, err := readRegistry()
		if err != nil {
			return err
		}
		key := instanceKey(inst.Engine, inst.Major)
		if i, ok := r.Instances[key]; ok {
			for _, name := range dropped {
				delete(i.Databases, name)
			}
		}
		return writeRegistry(r)
	})
}

// countPGClientBackends returns the number of client backends connected to the Postgres
// instance, excluding the monitoring connection itself. Returns -1 on any error.
func countPGClientBackends(inst *Instance) int {
	if !isPGRunning(inst.PID, inst.Datadir) {
		return -1
	}
	pw := readPass(passPath(inst.Engine, inst.Major))
	connStr := buildURL(inst, "postgres", pw, false)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, connStr)
	if err != nil {
		return -1
	}
	defer conn.Close(ctx)
	var n int
	if err := conn.QueryRow(ctx,
		`SELECT count(*) FROM pg_stat_activity
		 WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()`,
	).Scan(&n); err != nil {
		return -1
	}
	return n
}
