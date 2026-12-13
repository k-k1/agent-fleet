// Package cloudruns keeps one row per cloud-wrapper run (af-aws-exec, af-gcloud-exec) in a spool the
// Agent serves to the Console: the session's mirror shows its own rows, and Settings shows
// the recent rows of every session (ADR 0126 decisions 1 and 2).
//
// A row names the identity a command ran as and never the command's arguments (except the SSM target, the one argument a row may carry),
// environment or output: arguments can carry secrets. Everything that reaches a row is either resolved by
// the wrapper (account, role, region) or passes an allowlist (profile, program, a service and
// operation the CLI itself knows).
//
// The rows are visibility, not an audit: the session is the one the run reports through
// AF_SESSION_NAME, which the agent can change, and a command run without the wrapper leaves
// no row.
package cloudruns

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const (
	// perSession is how many rows a session's spool keeps, oldest out first.
	perSession = 200
	// workspaceDir holds the rows of runs that named no session the Agent knows. The leading
	// dot keeps it out of the session namespace (session.ValidName refuses it).
	workspaceDir = ".workspace"
	// workspaceKeep is how long a row in workspaceDir is kept.
	workspaceKeep = 7 * 24 * time.Hour
	// workspaceMax bounds workspaceDir between two prunes by age.
	workspaceMax = 500
)

// Reasons a run was refused before the command started.
const (
	RefusedLogin = "login_required" // exit 3
	RefusedUsage = "usage"          // exit 2
	RefusedOther = "refused"        // exit 1
	// RefusedConfirm: the profile asks for confirmation before use, and it was denied, not
	// answered in time, or had no session to be tied to (exit 4, ADR 0126 decision 5).
	RefusedConfirm = "confirm_required"
)

// Row is one run, as stored and as served.
type Row struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	// Session is the session the run reported, when its name is a valid one.
	Session   string `json:"session,omitempty"`
	StartedAt string `json:"startedAt"`
	// CodexExecID correlates an AWS run with the nested shell that launched it.
	CodexExecID string `json:"codexExecId,omitempty"`
	// EndedAt is set for a refused run, and for a run whose wrapper supervised the command
	// (af-gcloud-exec), together with Exit. An af-aws-exec run that started has no end here: the
	// wrapper becomes the command, so nothing is left to see how it ended.
	EndedAt string `json:"endedAt,omitempty"`
	// Exit is the command's exit status, when a supervising wrapper saw it end.
	Exit    *int   `json:"exit,omitempty"`
	Profile string `json:"profile,omitempty"`
	Account string `json:"account,omitempty"`
	Role    string `json:"role,omitempty"`
	Region  string `json:"region,omitempty"`
	// Source is the profile a chained profile authenticates through; Account and Role are
	// then the chain's target role.
	Source    string `json:"source,omitempty"`
	Program   string `json:"program,omitempty"`
	Service   string `json:"service,omitempty"`
	Operation string `json:"operation,omitempty"`
	// ApprovedOutsideConsole is set when the run was let through by an approval that did not
	// come through the Control Plane's relay (an agent calling the Agent's route itself).
	ApprovedOutsideConsole bool `json:"approvedOutsideConsole,omitempty"`
	// Refused is set when the wrapper refused the run before the command started.
	Refused string `json:"refused,omitempty"`
	// SignIn is the shared sign-in (ADR 0125) the profile logs in through, by name.
	SignIn string `json:"signIn,omitempty"`
	// Project, Principal and Impersonates are a Google Cloud run's identity: the profile's
	// project, the account the token was minted for, and the service account it impersonates.
	Project      string `json:"project,omitempty"`
	Principal    string `json:"principal,omitempty"`
	Impersonates string `json:"impersonates,omitempty"`
	// Target is the SSM target of a session start; the one argument a row may carry.
	Target string `json:"target,omitempty"`
	// IdentityFromSettings marks a row whose identity is what Settings says the pane will use,
	// not what STS confirmed: an SSM pane resolves its credentials in its own shell, which the
	// Agent does not see. Such a row has no exit status either. Never mistake it for the
	// resolved identity of an af-aws-exec run.
	IdentityFromSettings bool `json:"identityFromSettings,omitempty"`
}

var (
	programRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)
	profileRe = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)
	accountRe = regexp.MustCompile(`^[0-9]{12}$`)
	roleRe    = regexp.MustCompile(`^[A-Za-z0-9+=,.@_-]{1,64}$`)
	regionRe  = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	fileRe    = regexp.MustCompile(`^[0-9]{19}-[0-9a-f]{8}\.json$`)
	// Code Mode generates an exec-prefixed UUID for each nested tool invocation.
	codexExecRe = regexp.MustCompile(`^exec-[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	// projectRe admits a project id, the domain-scoped form ("example.com:p") included.
	projectRe = regexp.MustCompile(`^[a-z0-9.:-]{1,64}$`)
	emailRe   = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9.-]{1,253}$`)
)

// keep returns v when it matches re, "" otherwise.
func keep(v string, re *regexp.Regexp) string {
	if re.MatchString(v) {
		return v
	}
	return ""
}

// CodexExecID hashes a nested call ID so the spool does not retain the environment
// value. The agent controls the shell environment, so this is only a display hint.
func CodexExecID(id string) string {
	if !codexExecRe.MatchString(id) {
		return ""
	}
	digest := sha256.Sum256([]byte(id))
	return hex.EncodeToString(digest[:])
}

// Identity is what the wrapper resolved the run to.
type Identity struct {
	Account, Role, Region, Source string
}

// Run is one row being written.
type Run struct {
	path string
	row  Row
}

// root is the spool's root; a variable so tests can move it.
var root = func() string { return filepath.Join(paths.AgentStateDir(), "cloud-runs") }

// now is the clock; a variable for tests.
var now = time.Now

// dirFor is the spool a run reporting sessionName writes to: that session's, when the Agent
// has a session of that name, and the workspace's otherwise.
func dirFor(sessionName string) string {
	if session.ValidName(sessionName) {
		if _, ok := session.ReadMeta(sessionName); ok {
			return filepath.Join(root(), sessionName)
		}
	}
	return filepath.Join(root(), workspaceDir)
}

// Begin writes the row of a run that is about to start (or that the wrapper refuses, which
// Refuse completes at once). argv is the command; only its program name and, for aws and
// gcloud, the command words the pinned CLI knows are kept. A failure to write is not the run's
// failure: the row is visibility, and the command still runs.
func Begin(provider, sessionName, profile string, argv []string) *Run {
	return begin(provider, sessionName, profile, argv, "")
}

// BeginAWS records a wrapper invocation with the ID supplied by its own shell.
func BeginAWS(sessionName, profile string, argv []string, codexCallID string) *Run {
	return begin("aws", sessionName, profile, argv, CodexExecID(codexCallID))
}

func begin(provider, sessionName, profile string, argv []string, codexExecID string) *Run {
	t := now()
	row := Row{Provider: provider, StartedAt: t.UTC().Format(time.RFC3339Nano), Profile: keep(profile, profileRe)}
	if session.ValidName(sessionName) {
		row.Session = sessionName
	}
	row.Program, row.Service, row.Operation = describe(argv)
	var b [4]byte
	_, _ = rand.Read(b[:])
	row.ID = fmt.Sprintf("%019d-%s", t.UnixNano(), hex.EncodeToString(b[:]))
	dir := dirFor(sessionName)
	if dir != workspacePath() {
		row.CodexExecID = codexExecID
	}
	r := &Run{path: filepath.Join(dir, row.ID+".json"), row: row}
	if err := os.MkdirAll(dir, 0o700); err == nil {
		withLock(dir, func() {
			r.writeLocked(true)
			prune(dir, dir == workspacePath(), t)
		})
	}
	// The workspace's spool keeps its age limit even while only sessions' runs are written.
	if dir != workspacePath() {
		pruneWorkspace(t)
	}
	return r
}

func workspacePath() string { return filepath.Join(root(), workspaceDir) }

// pruneWorkspace applies the workspace spool's limits now.
func pruneWorkspace(t time.Time) {
	dir := workspacePath()
	if _, err := os.Stat(dir); err != nil {
		return
	}
	withLock(dir, func() { prune(dir, true, t) })
}

// lockWait bounds how long a writer waits for a spool's lock. A row is visibility: the
// command must never wait on it, and a wrapper stopped (Ctrl-Z) while it holds the lock must not
// stall every later run.
var lockWait = 200 * time.Millisecond

// withLock runs fn under the spool directory's lock, and reports whether it did. Every writer
// takes it, so a prune and the update of a row it evicts cannot interleave: an evicted row is
// never written back. When the lock cannot be had within lockWait, fn does not run at all: an
// unlocked prune or update would lose that guarantee, and a skipped row costs less than a
// spool over its limit.
func withLock(dir string, fn func()) bool {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	deadline := time.Now().Add(lockWait)
	for syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	fn()
	return true
}

// Resolved records the identity the wrapper resolved, just before the command starts.
func (r *Run) Resolved(id Identity) {
	if r == nil {
		return
	}
	r.row.Account = keep(id.Account, accountRe)
	r.row.Role = keep(id.Role, roleRe)
	r.row.Region = keep(id.Region, regionRe)
	r.row.Source = keep(id.Source, profileRe)
	r.write()
}

// GCPIdentity is what af-gcloud-exec resolved the run to.
type GCPIdentity struct {
	Project, Principal, Impersonates, Region string
}

// ResolvedGCP records a Google Cloud run's identity, just before the command starts.
func (r *Run) ResolvedGCP(id GCPIdentity) {
	if r == nil {
		return
	}
	r.row.Project = keep(id.Project, projectRe)
	r.row.Principal = keep(id.Principal, emailRe)
	r.row.Impersonates = keep(id.Impersonates, emailRe)
	r.row.Region = keep(id.Region, regionRe)
	r.write()
}

// Ended records the exit status of a command its wrapper supervised.
func (r *Run) Ended(code int) {
	if r == nil {
		return
	}
	r.row.EndedAt = now().UTC().Format(time.RFC3339Nano)
	r.row.Exit = &code
	r.write()
}

// Settings is the identity an SSM pane is about to use as Settings describes it.
type Settings struct {
	Profile, Account, Role, Region, Source, SignIn, Target string
}

// targetMax bounds a target kept in a row or a pane line.
const targetMax = 128

// plainTarget keeps a target printable: control characters (a terminal escape) become "?" and
// the length is bounded. Spaces, quotes and "$" stay: the target is text here, never code.
func plainTarget(v string) string {
	var b strings.Builder
	n := 0
	for _, r := range v {
		if n == targetMax {
			break
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029 ||
			(r >= 0x200b && r <= 0x200f) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2060 && r <= 0x2069) || r == 0xfeff {
			r = '?'
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// Clean returns s with every field passed through the row's allowlists, so what a pane line
// prints is exactly what the row keeps.
func (s Settings) Clean() Settings {
	return Settings{Profile: keep(s.Profile, profileRe), Account: keep(s.Account, accountRe), Role: keep(s.Role, roleRe),
		Region: keep(s.Region, regionRe), Source: keep(s.Source, profileRe), SignIn: keep(s.SignIn, profileRe),
		Target: plainTarget(s.Target)}
}

// BeginFromSettings writes the row of an SSM session start (aws ssm start-session) and returns
// the cleaned identity for the pane's line. The row is marked IdentityFromSettings and is never
// completed: the pane runs the command, so there is no exit status to record.
func BeginFromSettings(sessionName string, in Settings) Settings {
	c := in.Clean()
	r := Begin("aws", sessionName, c.Profile, nil)
	r.row.Program, r.row.Service, r.row.Operation = "aws", "ssm", "start-session"
	r.row.Account, r.row.Role, r.row.Region, r.row.Source = c.Account, c.Role, c.Region, c.Source
	r.row.SignIn, r.row.Target, r.row.IdentityFromSettings = c.SignIn, c.Target, true
	r.write()
	return c
}

// Confirmed records that the run passed the confirmation gate, and whether by an approval from
// outside the Console.
func (r *Run) Confirmed(outsideConsole bool) {
	if r == nil || !outsideConsole {
		return
	}
	r.row.ApprovedOutsideConsole = true
	r.write()
}

// Refuse records that the wrapper refused the run before it started.
func (r *Run) Refuse(reason string) {
	if r == nil {
		return
	}
	r.row.EndedAt = now().UTC().Format(time.RFC3339Nano)
	r.row.Refused = reason
	r.write()
}

// write updates the row's file, unless a prune has evicted it meanwhile: a run that outlives
// its place in the spool stays out, so the spool never holds more than its limit.
func (r *Run) write() {
	withLock(filepath.Dir(r.path), func() { r.writeLocked(false) })
}

// writeLocked writes the row; create is true for the first write only. The caller holds
// the directory's lock.
func (r *Run) writeLocked(create bool) {
	if !create {
		if _, err := os.Stat(r.path); err != nil {
			return
		}
	}
	b, err := json.Marshal(r.row)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(r.path), ".row-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), r.path) != nil {
		os.Remove(tmp.Name())
	}
}

// describe keeps the program's base name and, for `aws <service> <operation>`, the two
// names when the CLI knows both; for `gcloud`, the longest command path the pinned SDK knows
// (service is its first word, operation the rest). A first argument that starts with "-" (a
// global option before the command) keeps nothing: its value may sit where a command would.
func describe(argv []string) (program, service, operation string) {
	if len(argv) == 0 {
		return "", "", ""
	}
	program = keep(filepath.Base(argv[0]), programRe)
	if len(argv) < 2 || strings.HasPrefix(argv[1], "-") {
		return program, "", ""
	}
	switch program {
	case "aws":
		if len(argv) >= 3 && knownAWSCommand(argv[1], argv[2]) {
			return program, argv[1], argv[2]
		}
	case "gcloud":
		if p := gcloudCommandPath(argv[1:]); len(p) > 0 {
			return program, p[0], strings.Join(p[1:], " ")
		}
	}
	return program, "", ""
}

// Describe is the command as describe keeps it, its words joined by spaces: "aws ec2
// describe-instances", "gcloud compute instances list", "aws" when the operation is not one
// the CLI knows, "terraform" for another program, "" when the name is not plain characters. Nothing an argument holds besides
// those names gets through, so the result may be shown where only Settings' words are trusted.
func Describe(argv []string) string {
	program, service, operation := describe(argv)
	return strings.TrimSpace(program + " " + service + " " + operation)
}

// prune keeps the newest rows of dir: perSession of them, or, for the workspace's spool,
// those younger than workspaceKeep and at most workspaceMax.
func prune(dir string, workspace bool, t time.Time) {
	names := rowFiles(dir)
	max := perSession
	if workspace {
		max = workspaceMax
		cut := t.Add(-workspaceKeep).UnixNano()
		kept := names[:0]
		for _, n := range names {
			if stamp(n) < cut {
				os.Remove(filepath.Join(dir, n))
				continue
			}
			kept = append(kept, n)
		}
		names = kept
	}
	for len(names) > max {
		os.Remove(filepath.Join(dir, names[0]))
		names = names[1:]
	}
}

// rowFiles lists the row files of dir, oldest first (the name starts with the start time).
func rowFiles(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && fileRe.MatchString(e.Name()) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func stamp(name string) int64 {
	var n int64
	fmt.Sscanf(name[:19], "%d", &n)
	return n
}

func readRows(dir string, names []string) []Row {
	out := make([]Row, 0, len(names))
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			continue
		}
		var r Row
		if json.Unmarshal(b, &r) == nil && r.ID+".json" == n {
			out = append(out, r)
		}
	}
	return out
}

// ForSession returns the rows of sessionName, oldest first.
func ForSession(sessionName string) []Row {
	if !session.ValidName(sessionName) {
		return nil
	}
	dir := filepath.Join(root(), sessionName)
	return readRows(dir, rowFiles(dir))
}

// Recent returns the newest n rows across every session and the workspace's spool, newest
// first. The workspace spool's age limit is applied first, so a row past it is never listed
// even when nothing has been written since.
func Recent(n int) []Row { return RecentOf("", n) }

// RecentOf is Recent restricted to one provider's rows ("" = every provider).
func RecentOf(provider string, n int) []Row {
	t := now()
	pruneWorkspace(t)
	cut := t.Add(-workspaceKeep).UnixNano()
	ents, err := os.ReadDir(root())
	if err != nil {
		return nil
	}
	type ref struct{ dir, name string }
	var all []ref
	for _, e := range ents {
		if !e.IsDir() || (e.Name() != workspaceDir && !session.ValidName(e.Name())) {
			continue
		}
		dir := filepath.Join(root(), e.Name())
		for _, f := range rowFiles(dir) {
			// The prune above may not have had the lock; an expired row is still not listed.
			if e.Name() == workspaceDir && stamp(f) < cut {
				continue
			}
			all = append(all, ref{dir, f})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].name > all[j].name })
	out := make([]Row, 0, min(len(all), n))
	for _, a := range all {
		if len(out) == n {
			break
		}
		for _, row := range readRows(a.dir, []string{a.name}) {
			if provider == "" || row.Provider == provider {
				out = append(out, row)
			}
		}
	}
	return out
}

// Drop removes sessionName's spool, when the session is gone for good.
func Drop(sessionName string) {
	if session.ValidName(sessionName) {
		os.RemoveAll(filepath.Join(root(), sessionName))
	}
}
