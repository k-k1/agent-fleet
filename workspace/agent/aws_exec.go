package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/awsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudexec"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudruns"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/kinds"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const awsExecUsage = `usage: af-aws-exec --profile <name> [--account <id>] [--region <region>] [--login|--no-login]
                   [--keep-aws-config] [-q] -- <command> [args...]
       af-aws-exec --list | --help | --version

Runs <command> with short-lived credentials of one SSO profile (Settings > AWS
profiles/SSM, exported into ~/.aws/config). The credentials are passed to that one child process through its
environment only. The container's workload role is blocked for the child: a missing or
expired SSO login fails instead of silently running as another principal.

A profile of your own that assumes a role from a source_profile, or runs a
credential_process, is run too when --account names its account: the command gets its
temporary credentials only if AWS reports them in that account. Long-lived keys,
credential_source, web identity and mfa_serial are refused.

  --region <region>  the region for the command; without it a region already exported in
                     the shell (AWS_REGION, then AWS_DEFAULT_REGION) wins over the profile's
  --account <id>     refuse unless the profile is this AWS account (required for a profile
                     that is not one of your Settings profiles, and so for every
                     role_arn / credential_process profile)
  --keep-aws-config  give the child your own ~/.aws files and AWS_ENDPOINT_URL* settings.
                     By default its config defines only the chosen profile, so a tool that
                     names another one fails with "could not be found": fix the tool rather
                     than reaching for this flag.
  --login            always run the device-code login in this terminal when the SSO login is
                     not usable
  --no-login         never prompt; exit 3 with the login command instead
  --list             pull the profiles from Settings now and list them with account and role
  -q                 do not print the principal the command runs as
  -h, --help         print this help
  --version          print the version (the workspace-agent build it belongs to)

Without --login or --no-login, a missing or expired SSO login is handled by where the
command runs:
  - a terminal that arrived over Workspace SSH (stdin and stderr are terminals and sshd's
    SSH_CONNECTION, SSH_CLIENT or SSH_TTY is set): the device-code login in that terminal,
    URL and code printed there, the Console is not asked. The URL is also a clickable link
    where TERM suggests the terminal draws them (set AF_AWS_EXEC_NO_HYPERLINKS to turn the
    links off). An SSH login has none of the Agent's environment, so the profiles of Settings
    are read through the running Agent.
  - any other terminal inside a workspace (a shell or SSM session in the Console): the Agent
    Fleet Console is asked to show the login, and the member approves it there; Ctrl-C stops
    waiting with exit 3. An agent session's own run with a terminal logs in in the terminal.
  - no terminal inside a workspace (an agent's run, a script, a plain "ssh host command"): the
    same Console request, for a shorter time; exit 3 if nobody approved it.
  - outside a workspace: the device-code login in the terminal when stdin and stderr are
    terminals, otherwise exit 3 with the login command.
A profile set to "confirm before use" is still allowed in the Console, from an SSH terminal
too, and only for a run that belongs to an Agent Fleet session: a direct SSH login has none
and exits 4.
Approve only a code you started yourself just now.

Each run leaves one line in the calling session's conversation (Settings > AWS
profiles/SSM lists them all under "Recent runs"): the profile, account, role, region,
the program and, for aws, the service and operation, or why the run was refused. Never
the arguments.

Exit status: the command's own on success; 2 usage error; 3 SSO login required but not
started (--no-login, no Console
answer in time, or Ctrl-C while waiting for it); 4 the profile asks for confirmation
before use and it was denied in the Console, not given in time, or the run belongs to no
Agent Fleet session (it stays pending in the Console: run again once it is allowed); 1 any
other refusal or failure.

A profile set to "confirm before use" in Settings is not written to ~/.aws/config: run it
through af-aws-exec.
`

// awsExec is af-aws-exec's skeleton: its name, usage text and version line.
var awsExec = cloudexec.Wrapper{Name: "af-aws-exec", Usage: awsExecUsage, Version: versionLine}

// runAWSExec is `workspace-agent aws-exec`, reached through the af-aws-exec PATH shim.
// Exit codes: 2 usage, 3 SSO login required but not attempted, 4 confirmation before use not
// given, 1 anything else.
func runAWSExec(args []string) {
	// --help, --version and a bad option end here, before anything pulls Settings.
	parseAWSExecArgs(args)
	runAWSExecWith(args, pullSettings())
}

// runSSM is `workspace-agent ssm`: af-ssm, which borrows af-aws-exec's pull and code path.
func runSSM(args []string) {
	awsx.RunSSM(args, awsx.SSMDeps{
		Pull: func() awsx.SSMPulled {
			p := pullSettings()
			// af-aws-exec prints the error it is handed again, and this is af-ssm's: neither shows
			// the Control Plane's address or the server's words.
			p.err = awsx.SafeSyncError(p.err)
			return awsx.SSMPulled{Res: p.res, Err: p.err, Opaque: p}
		},
		ExecAWS: func(awsArgs []string, p awsx.SSMPulled) { runAWSExecWith(awsArgs, p.Opaque.(settingsPulled)) },
		Version: versionLine,
	})
}

// settingsPulled is one pull of Settings: what syncSettings answered.
type settingsPulled struct {
	res      awsx.SyncResult
	err      error
	viaAgent bool
}

// pullSettings pulls Settings once (see syncSettings).
func pullSettings() settingsPulled {
	res, err, viaAgent := syncSettings()
	return settingsPulled{res, err, viaAgent}
}

// runAWSExecWith is runAWSExec for a caller that has pulled Settings already (af-ssm reads its
// host list from the same pull), so the two see one list and the Control Plane is asked once.
func runAWSExecWith(args []string, pulled settingsPulled) {
	o, list := parseAWSExecArgs(args)

	res, serr, viaAgent := pulled.res, pulled.err, pulled.viaAgent
	fresh := serr == nil
	switch {
	case errors.Is(serr, awsx.ErrBridgeOff):
	case serr != nil && res.Fetched:
		// The CP answered but ~/.aws/config could not be written: its answer still
		// decides what is ambiguous or shadowed.
		fmt.Fprintf(os.Stderr, "af-aws-exec: could not update ~/.aws/config (%v)\n", serr)
	case serr != nil && res.FromCache:
		fmt.Fprintf(os.Stderr, "af-aws-exec: could not refresh profiles from Settings (%v); using the last copy\n", serr)
	case serr != nil:
		if m, c, ok := awsx.CachedSettings(); ok {
			res.Settings, res.Conflicts = m, c
			fmt.Fprintf(os.Stderr, "af-aws-exec: could not refresh profiles from Settings (%v); checking against the last copy\n", serr)
		} else {
			fmt.Fprintf(os.Stderr, "af-aws-exec: could not refresh profiles from Settings (%v) and there is no earlier copy; "+
				"only profiles run with --account are allowed\n", serr)
		}
	}
	o.Settings, o.Conflicts, o.DefaultClash, o.ChainBroken, o.Exported = res.Settings, res.Conflicts, res.DefaultClash, res.ChainBroken, res.Usable()
	if exe, err := os.Executable(); err == nil {
		o.CredentialHelper = exe + " aws-env-credentials"
	}

	if list {
		if errors.Is(serr, awsx.ErrBridgeOff) {
			fmt.Fprintln(os.Stderr, "af-aws-exec: this deployment does not export Settings profiles; ~/.aws/config is used as is")
		}
		names := res.Exported
		unverified := ""
		if !fresh && !res.FromCache && !errors.Is(serr, awsx.ErrBridgeOff) {
			// Neither the CP nor a cached copy of this member's list: the block is from an
			// earlier sync (possibly another membership's, in a shared home) and nothing
			// here can say whether it still matches Settings or the files.
			names = awsx.ExportedIn(awsx.ConfigPath())
			unverified = "\t(in ~/.aws/config from an earlier sync; not checked against Settings now)"
		}
		for _, n := range names {
			acct, role := awsx.DescribeProfile(n)
			label := unverified
			if sp, ok := res.Settings[n]; ok && unverified == "" {
				label = "\t(" + strconv.Quote(sp.Label) + ")"
				if sp.Chained() {
					label = "\t(" + strconv.Quote(sp.Label) + ", role assumed from " + sp.SourceProfile + ")"
				}
			}
			fmt.Printf("%s\t%s\t%s%s\n", n, acct, role, label)
		}
		if fresh || res.FromCache {
			for _, n := range res.Withheld {
				sp := res.Settings[n]
				role := sp.RoleName
				if sp.Chained() {
					role = awsx.RoleNameOf(sp.RoleARN)
				}
				fmt.Printf("%s\t%s\t%s\t(%q, asks for confirmation before use: usable through af-aws-exec only, not in ~/.aws/config)\n",
					n, sp.AccountID, role, sp.Label)
			}
		}
		for _, n := range res.Shadowed {
			if n == "default" {
				fmt.Printf("%s\t(not exported: a Settings profile never becomes the default profile)\n", n)
				continue
			}
			// Show both sides: a shadowing definition with another account is exactly
			// the mix-up to see before a run, not after af-aws-exec refuses it.
			acct, role := awsx.DescribeProfile(n)
			if sp, ok := res.Settings[n]; ok && (sp.AccountID != acct || sp.RoleName != role) {
				fmt.Printf("%s\t(not exported: your own definition in ~/.aws is used: account %s, role %s; "+
					"Settings %q is account %s, role %s; rename one)\n", n, orNone(acct), orNone(role), sp.Label, orNone(sp.AccountID), orNone(sp.RoleName))
				continue
			}
			fmt.Printf("%s\t(not exported: your own definition in ~/.aws is used: account %s, role %s)\n", n, orNone(acct), orNone(role))
		}
		for n, reason := range res.Invalid {
			fmt.Printf("%s\t(not exported: %s)\n", n, reason)
		}
		for n, reason := range res.Incomplete {
			fmt.Printf("%s\t(not exported: %s)\n", n, reason)
		}
		for n, reason := range res.ChainBroken {
			fmt.Printf("%s\t(not exported: %s)\n", n, reason)
		}
		for _, n := range res.SessionShadowed {
			fmt.Printf("%s\t(not exported: your [sso-session af-%s] in ~/.aws/config uses the name this profile's sso-session "+
				"needs; rename that section)\n", n, n)
		}
		for n, reason := range res.DefaultClash {
			fmt.Printf("%s\t(not exported: [DEFAULT] %s (in ~/.aws/config); remove that line from [DEFAULT])\n", n, reason)
		}
		for _, c := range res.Conflicts {
			fmt.Printf("%s\t(not exported: Settings labels %s all map to this name; rename all but one)\n", c.Name, strings.Join(c.Labels, " / "))
		}
		os.Exit(0)
	}

	// Every run that names a command leaves a row in its session's mirror (ADR 0126), refused
	// runs included; --list and --help leave none.
	run := cloudruns.BeginAWS(os.Getenv("AF_SESSION_NAME"), o.Profile, o.Argv, os.Getenv("CODEX_TOOL_CALL_ID"))
	if o.Profile == "" || len(o.Argv) == 0 {
		run.Refuse(cloudruns.RefusedUsage)
		awsExec.FailUsage()
	}
	source := ""
	if sp, ok := o.Settings[o.Profile]; ok && sp.Chained() {
		source = sp.SourceProfile
	}
	o.Resolved = func(account, role, region string) {
		run.Resolved(cloudruns.Identity{Account: account, Role: role, Region: region, Source: source})
	}
	// A profile that asks for confirmation before use is held here until the member allows it
	// in the Console (ADR 0126 decision 5): before the CLI is installed, before any credential
	// is fetched, and before the command runs.
	sessionName := os.Getenv("AF_SESSION_NAME")
	interactive := cloudexec.IsTerminal(os.Stdin) && cloudexec.IsTerminal(os.Stderr)
	if awsx.NeedsConfirmation(o.Settings, o.Profile) {
		wait, _ := consoleLoginWaitFor(sessionName, interactive)
		// The card names the aws service and operation, so the member can tell a read from a
		// write; Describe keeps no word of the arguments besides names the pinned CLI knows.
		cr, cerr := awsx.ConfirmGate(awsx.ConfirmOptions{Settings: o.Settings, Profile: o.Profile, Session: sessionName,
			Wait: wait, Command: cloudruns.Describe(o.Argv), Stderr: os.Stderr})
		if cerr != nil {
			run.Refuse(cloudruns.RefusedConfirm)
			awsExec.Fail(cloudexec.ExitConfirmRequired, cerr.Error())
		}
		run.Confirmed(cr.OutsideConsole)
	}
	withheld := res.Withheld
	if !res.Fetched && !res.FromCache {
		withheld = awsx.WithheldNow()
	}
	gated := slices.Contains(withheld, o.Profile)
	if gated {
		o.GatedConfig = awsx.GatedConfigPath(o.Profile)
	}
	awsBin, err := ensureAWSCLI()
	if err != nil {
		run.Refuse(cloudruns.RefusedOther)
		awsExec.Fail(cloudexec.ExitRefused, err.Error())
	}
	o.Interactive = interactive
	o.Hyperlinks = awsHyperlinks(interactive, os.Environ())
	// Inside a workspace the Agent can show the login in the Console (ADR 0102): this process
	// has the CP's address, or (a shell that arrived over Workspace SSH has none of the Agent's
	// environment) the Agent answered for it and has a bridge.
	if consoleReachable(os.Getenv("AF_CP_BASE_URL"), viaAgent, serr) {
		name := os.Getenv("AF_SESSION_NAME")
		o.ConsoleLogin = true
		o.ConsoleWait, o.TerminalConsole, o.SSHTerminal = awsLoginRoute(name, o.Interactive, o.Login, os.Environ())
		// Named as on the confirmation card: "aws <service> <operation>" from known names only.
		o.Waiter = awsx.LoginWaiter{Session: name, Command: cloudruns.Describe(o.Argv), Profile: o.Profile}
	}
	if gated {
		// The wait for the member's confirmation can be long: the member's own files may define
		// the profile, its sso-session or its source by now, and theirs wins (ADR 0126 decision
		// 6). Checked once more right before the credentials are fetched.
		usable := awsx.UsableNow()
		if !slices.Contains(usable, o.Profile) {
			run.Refuse(cloudruns.RefusedOther)
			awsExec.Fail(cloudexec.ExitRefused, fmt.Sprintf("profile %q is no longer usable from Settings: your own ~/.aws files define it, "+
				"its sso-session or its source now, or [DEFAULT] conflicts with it (`af-aws-exec --list` says why)", o.Profile))
		}
		o.Exported = usable
	}
	// A key whose owner or portal changed is retired before the CLI reads it (ADR 0125 decision 10).
	// One that cannot be retired is refused: its token or role credentials may still be read.
	if err := awsx.VetKeyOf(o.Settings, o.Profile); err != nil {
		run.Refuse(cloudruns.RefusedOther)
		awsExec.Fail(cloudexec.ExitRefused, err.Error())
	}
	prog, argv, env, err := awsx.PlanExec(awsBin, os.Environ(), o)
	if err != nil {
		if errors.Is(err, awsx.ErrLoginRequired) {
			run.Refuse(cloudruns.RefusedLogin)
		} else {
			run.Refuse(cloudruns.RefusedOther)
		}
		awsExec.FailPlan(err, awsx.ErrLoginRequired)
	}
	// The wrapper becomes the command, so signals, process groups and a parent's SIGKILL reach
	// it exactly as before. Supervising it as a child would let the row record the exit
	// status, but a signal sent to the process group then reaches the command twice, once
	// directly and once forwarded, and a child that ignores SIGTERM outlives a killed wrapper
	// with the credentials (ADR 0126 note of 2026-10-31).
	awsExec.Exec(prog, argv, env)
}

// syncSettings is awsx.Sync for a process that may not have the Agent's environment. With the
// bridge in its own environment it pulls itself, as always. Without it (a shell that arrived
// over Workspace SSH: sshd starts sessions with PATH, HOME and LANG only) it asks the running
// Agent, which holds the bridge, to pull and report; viaAgent says the Agent answered. With no
// Agent to ask, the answer is Sync's own (ErrBridgeOff outside a deployment with a bridge).
func syncSettings() (res awsx.SyncResult, err error, viaAgent bool) {
	if !awsx.BridgeConfigured() {
		if r, ok, aerr := awsx.SyncViaAgent(); ok {
			return r, aerr, true
		}
	}
	res, err = awsx.Sync()
	return res, err, false
}

// consoleReachable reports whether a login can be shown in the Console from this run: the
// CP's address is in this environment, or the Agent answered the sync and has a bridge.
func consoleReachable(cpBaseURL string, viaAgent bool, syncErr error) bool {
	return cpBaseURL != "" || (viaAgent && !errors.Is(syncErr, awsx.ErrBridgeOff))
}

// noHyperlinksEnv turns the OSC 8 links of the in-terminal login off when set to anything.
const noHyperlinksEnv = "AF_AWS_EXEC_NO_HYPERLINKS"

// awsHyperlinks reports whether the in-terminal login prints its URLs as OSC 8 links: at a
// terminal that arrived over sshd, where TERM is all there is to go on and the member's own
// terminal draws the link, and TERM suggests it does. A Console terminal links URLs itself,
// and a PTY log that keeps escapes (script, a recorder) or a terminal that only looks like
// xterm can switch it off with AF_AWS_EXEC_NO_HYPERLINKS.
func awsHyperlinks(interactive bool, env []string) bool {
	return interactive && cloudexec.SSHLogin(env) && cloudexec.HyperlinkTerm(env) && !cloudexec.EnvHas(env, noHyperlinksEnv)
}

// consoleLoginWaits is how long af-aws-exec waits for a Console login, per agent kind,
// from measurements of that kind's shell tool (ADR 0102 decision 5): the wait has to end
// before the tool gives up on the command, unless the tool keeps the output of a command
// it stops waiting for. A kind not listed has not been measured. The measurements are in
// docs/log/120-aws-console-login.md §1.1 (all 2026-09-27).
var consoleLoginWaits = map[string]time.Duration{
	// 120 s default, then the command moves to the background with its output kept.
	session.KindClaude: 90 * time.Second,
	// Returns the output so far after 10 s and keeps the command running for the model to poll.
	session.KindCodex: 90 * time.Second,
	// 120 s default, then SIGTERM; the tool result keeps the output printed before it.
	session.KindOpencode: 90 * time.Second,
	// Both return the output so far after 30 s and keep the command running in the background.
	session.KindCopilot: 90 * time.Second,
	session.KindCursor:  90 * time.Second,
	// Managed (muse serve): moves the command to the background with the output so far, and
	// delivers the rest when it ends.
	session.KindMuse: 90 * time.Second,
	// No timeout within 400 s (agy measured with the RDRAND mask of agents/agy/fips.go).
	session.KindKiro: 90 * time.Second,
	session.KindAgy:  90 * time.Second,
	// Our own bash tool (harness/tools_bash.go): 300 s default, output kept on timeout.
	session.KindLcpp: 90 * time.Second,
}

// consoleLoginUnmeasuredWait is the wait of a kind nobody has measured, and so the
// shortest of all kinds: short enough that no tool's timeout plausibly cuts it, so the
// run still files the request, says so, and ends with exit 3 for a rerun.
const consoleLoginUnmeasuredWait = 5 * time.Second

// consoleLoginWait picks the wait for the session that runs this command. An unknown
// caller gets the shortest wait of all kinds, which is the unmeasured one while any kind
// is unmeasured (ADR 0102 decision 5).
func consoleLoginWait(sessionName string) time.Duration {
	if session.ValidName(sessionName) {
		if m, ok := session.ReadMeta(sessionName); ok {
			if d, ok := consoleLoginWaits[m.Kind]; ok {
				return d
			}
		}
	}
	return consoleLoginUnmeasuredWait
}

// consoleLoginTerminalWait is how long a run at a member's own terminal waits for the
// Console login: about the device-code lifetime (ten minutes), because a person is at the
// keyboard and no agent tool is timing the command out; Ctrl-C ends it earlier.
const consoleLoginTerminalWait = 10 * time.Minute

// consoleLoginWaitFor is consoleLoginWait for a run that may be at a terminal. A run with
// a terminal that is not an agent's (a Shell or SSM pane, an ssh login: no session, or a
// session of a kind that is no agent) asks the Console and waits the long time. An
// agent's own run keeps its per-kind wait and, if it somehow has a terminal, its
// in-terminal login, so what an agent does does not depend on this path.
func consoleLoginWaitFor(sessionName string, interactive bool) (time.Duration, bool) {
	if interactive && !agentSession(sessionName) {
		return consoleLoginTerminalWait, true
	}
	return consoleLoginWait(sessionName), false
}

// awsLoginRoute is consoleLoginWaitFor for af-aws-exec's default login: a run at a terminal
// that reached the Workspace over sshd does not ask the Console either. The member at an SSH
// terminal is not at the Console, so nothing would tell them a request is waiting; the
// in-terminal device-code login (the --login path) is the default there instead.
//
// login is the parsed flag ("auto", "always", "never"). An explicit flag wins over the
// detection: awsx reads --login and --no-login before it reads terminalConsole, and
// sshTerminal (which only makes the login say why it ran here) is set just for "auto", when
// the detection changed the answer. An agent's own run is not a member's terminal, so
// consoleLoginWaitFor has already left terminalConsole false for it.
func awsLoginRoute(sessionName string, interactive bool, login string, env []string) (wait time.Duration, terminalConsole, sshTerminal bool) {
	wait, terminalConsole = consoleLoginWaitFor(sessionName, interactive)
	if terminalConsole && agentKindSession(sessionName) {
		// An agent of a kind with no measured wait: its run with a terminal logs in in the
		// terminal, like the measured kinds' (awsx reads TerminalConsole false as that).
		wait, terminalConsole = consoleLoginWait(sessionName), false
	}
	if terminalConsole && cloudexec.SSHLogin(env) {
		return wait, false, login == "auto"
	}
	return wait, terminalConsole, false
}

// agentSession reports whether the session is of a kind with a measured wait, an agent. It is
// the shared answer of consoleLoginWaitFor, which af-gcloud-exec uses too, and stays what it was
// for it.
func agentSession(sessionName string) bool {
	if !session.ValidName(sessionName) {
		return false
	}
	m, ok := session.ReadMeta(sessionName)
	if !ok {
		return false
	}
	_, agent := consoleLoginWaits[m.Kind]
	return agent
}

// agentKindSession reports whether the session is an agent's: a registered kind that is not a
// plain terminal (shell, ssm), measured wait or not. Only af-aws-exec's own route asks it, so a
// kind nobody has measured (Grok) is an agent there without changing what af-gcloud-exec does
// with the same session. The session name comes from the process's own environment, so this
// says which path to take and is not an authorization.
func agentKindSession(sessionName string) bool {
	if !session.ValidName(sessionName) {
		return false
	}
	m, ok := session.ReadMeta(sessionName)
	if !ok {
		return false
	}
	return kinds.Known(m.Kind) && m.Kind != session.KindShell && m.Kind != session.KindSSM
}

// parseAWSExecArgs reads the flags up to "--"; everything after it is the command.
func parseAWSExecArgs(args []string) (awsx.ExecOptions, bool) {
	o := awsx.ExecOptions{Login: "auto", Stderr: os.Stderr}
	list := false
	value := map[string]*string{"--profile": &o.Profile, "--region": &o.Region, "--account": &o.Account}
	o.Argv = awsExec.Parse(args, value, func(a string) bool {
		switch a {
		case "--login":
			o.Login = "always"
		case "--no-login":
			o.Login = "never"
		case "--keep-aws-config":
			o.KeepConfig = true
		case "-q", "--quiet":
			o.Quiet = true
		case "--list":
			list = true
		default:
			return false
		}
		return true
	})
	return o, list
}

// runAWSEnvCredentials is `workspace-agent aws-env-credentials`: the credential_process
// of the one-profile config af-aws-exec gives its child. It prints the credentials in its
// own environment, and only while they are still the ones af-aws-exec handed over
// (AF_AWS_EXEC_KEY_ID); after a script swaps them it refuses rather than let the
// profile name stand for another account.
func runAWSEnvCredentials(args []string) {
	b, err := awsx.EnvCredentials(os.Environ())
	if err != nil {
		fmt.Fprintln(os.Stderr, "aws-env-credentials: "+err.Error())
		os.Exit(1)
	}
	os.Stdout.Write(append(b, '\n'))
}

// ensureAWSCLI finds aws, installing the pinned CLI into the home first on a lean
// rootfs (the same on-demand path an SSM session takes).
func ensureAWSCLI() (string, error) {
	if p, err := exec.LookPath("aws"); err == nil {
		return p, nil
	}
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	cmd := exec.Command(self, "install-awscli")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("the AWS CLI is not installed and `workspace-agent install-awscli` failed: %v", err)
	}
	return exec.LookPath("aws")
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}
