package awsx

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudbridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudexec"
)

const ssmUsage = `usage: af-ssm [--profile <name>] [--login|--no-login] <alias>
       af-ssm --list | --help | --version

Opens an AWS Systems Manager Session Manager shell on one of the instances you registered under
Settings > AWS profiles/SSM > "SSM hosts (per instance)", from any terminal of this workspace
(an Agent Fleet shell session, or a Workspace SSH terminal). It runs

  af-aws-exec --profile <the host's profile> --region <the host's region> -- \
      aws ssm start-session --target <the instance> [--document-name <the host's run-as document>]

so the login, the "confirm before use" gate and what is recorded under "Recent runs" are those of
af-aws-exec, and an SSO login is shared with the Console's SSM sessions. A missing or expired login
is handled by af-aws-exec's rules for where the command runs (af-aws-exec --help): at a Workspace
SSH terminal the device-code login is in that terminal; approve only a code you started yourself
just now.

  <alias>            the host's alias in Settings, compared whole and ignoring case. An unknown
                     alias prints the hosts near it (all of them when none is) and exits 2.
  --profile <name>   when several hosts share the alias: the profile name --list shows (or its
                     Settings label) of the host you mean
  --list             pull your hosts from Settings now and list them, one per line and tab
                     separated: alias, instance id, region, profile, run-as document ("-" when
                     there is none). A flag, not a subcommand, so a host called "list" can be
                     opened
  --login, --no-login  as for af-aws-exec: always, or never, run the in-terminal login
  -h, --help         print this help
  --version          print the version

Only your own hosts are known: the list comes from the Control Plane through this workspace's
Agent (cached, so --list also works while the Control Plane is down), and a Workspace SSH terminal
reads it through the running Agent. No token or credential is ever printed.

Exit status: the session's own after it started; 2 usage error or unknown or ambiguous alias;
otherwise af-aws-exec's: 3 an SSO login is needed and was not started, 4 the profile asks for
confirmation before use and it was not given, 1 any other failure (no hosts known, the host's
profile is not exported, ...).
`

// SSMPulled is one pull of Settings as af-ssm sees it. Opaque is the caller's own record of the
// pull, handed back to ExecAWS untouched.
type SSMPulled struct {
	Res    SyncResult
	Err    error
	Opaque any
}

// SSMDeps is what af-ssm borrows from the command that hosts it.
type SSMDeps struct {
	// Pull pulls Settings once (the way af-aws-exec does, so a Workspace SSH shell asks the Agent).
	Pull func() SSMPulled
	// ExecAWS runs af-aws-exec with args on that same pull and does not return.
	ExecAWS func(args []string, pulled SSMPulled)
	// Version is the line after "af-ssm, part of " for --version.
	Version func() string
}

// ssmCmd is af-ssm's skeleton, built per run because its version line comes from the host.
func ssmCmd(d SSMDeps) cloudexec.Wrapper {
	return cloudexec.Wrapper{Name: "af-ssm", Usage: ssmUsage, Version: d.Version}
}

// ssmArgs is af-ssm's command line.
type ssmArgs struct {
	list     bool
	profile  string
	login    string // "", "--login" or "--no-login"
	operands []string
}

func parseSSMArgs(w cloudexec.Wrapper, args []string) ssmArgs {
	var a ssmArgs
	rest := w.Parse(args, map[string]*string{"--profile": &a.profile}, func(arg string) bool {
		switch {
		case arg == "--list":
			a.list = true
		case arg == "--login" || arg == "--no-login":
			a.login = arg
		case !strings.HasPrefix(arg, "-"):
			a.operands = append(a.operands, arg)
		default:
			return false
		}
		return true
	})
	a.operands = append(a.operands, rest...)
	return a
}

// ssmView is what one pull of Settings says about the member's hosts.
type ssmView struct {
	hosts    []SSMHost
	settings map[string]Profile
	// problem is why there is no usable host list ("" when there is one); notice is a line to
	// print first (the last copy is in use).
	problem, notice string
	// listOnly is true when the list is not one this pull just got from the Control Plane: the
	// last copy (the Control Plane could not be asked, or the pull failed before it had a list and
	// the hosts and the profiles were read separately). Good for --list. A host is not opened from
	// it: the copy may hold a host or a profile that has since been deleted or changed, and a
	// cache that could not be rewritten would bring such a host back on every later run.
	listOnly bool
}

// SafeSyncError is err without what it may carry of the Control Plane (its address and the
// transport's or the server's own words) and of local paths: af-ssm prints it on a terminal.
// The classes a caller acts on keep their own fixed text.
func SafeSyncError(err error) error {
	// The sentinels themselves are returned, never the error that wraps one: what a wrapper carries
	// is exactly what this function is for to leave out.
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrBridgeOff):
		return ErrBridgeOff
	case errors.Is(err, ErrAgentNoAnswer):
		return ErrAgentNoAnswer
	case errors.Is(err, cloudbridge.ErrOlderCP):
		return cloudbridge.ErrOlderCP
	case err.Error() == agentSyncFailed:
		return err
	}
	return errors.New("the Control Plane could not be reached, refused the request, or the local copy could not be updated; the Agent's log has the reason")
}

func viewSSM(p SSMPulled) ssmView {
	p.Err = SafeSyncError(p.Err)
	v := ssmView{settings: p.Res.Settings}
	if errors.Is(p.Err, ErrBridgeOff) {
		v.problem = "this deployment does not export Settings profiles, so there are no registered hosts to open"
		return v
	}
	hosts, known := p.Res.SSMHosts, p.Res.SSMHostsKnown
	switch {
	case p.Err == nil || p.Res.Fetched || p.Res.FromCache:
		if p.Err != nil && p.Res.FromCache {
			v.notice = fmt.Sprintf("could not refresh from Settings (%v); using the last copy", p.Err)
		}
		v.listOnly = !p.Res.Fetched
	default:
		// The pull failed before it had a list; the last copy of an earlier one may still be there.
		if h, ok := CachedSSMHosts(); ok {
			hosts, known = h, true
			if m, _, mok := CachedSettings(); mok {
				v.settings = m
			}
			v.notice = fmt.Sprintf("could not refresh from Settings (%v); using the last copy", p.Err)
			v.listOnly = true
		} else {
			v.problem = fmt.Sprintf("could not read your hosts from Settings (%v) and there is no earlier copy", p.Err)
			return v
		}
	}
	if p.Res.SSMHostsUnavailable {
		v.problem = "the Control Plane could not read your SSM hosts this time (your profiles are fine); try again, or open the host from the Console's SSM screen"
		return v
	}
	if !known {
		v.problem = "this Control Plane does not send SSM hosts yet (it is older than this workspace); open the host from the Console's SSM screen"
		return v
	}
	v.hosts = hosts
	return v
}

// ssmRow is one line of --list and of a candidate list.
func ssmRow(t SSMTarget) string {
	dash := func(s string) string {
		if s == "" {
			return "-"
		}
		return PrintableText(s)
	}
	row := strings.Join([]string{dash(t.Host.Alias), dash(t.Host.InstanceID), dash(t.Region), dash(t.Profile), dash(t.Host.DocumentName)}, "\t")
	if t.Profile == "" {
		row += "\t(its profile is not among the exported Settings profiles: deleted, or its name is shared by two labels; see af-aws-exec --list)"
	}
	return row
}

var accountRe = regexp.MustCompile(`^[0-9]{12}$`)

// sameProfile reports whether every target uses one profile, so --profile cannot tell them apart.
func sameProfile(ts []SSMTarget) bool {
	for _, t := range ts[1:] {
		if t.Profile != ts[0].Profile {
			return false
		}
	}
	return true
}

// RunSSM is `workspace-agent ssm`, reached through the af-ssm PATH shim. It exits.
func RunSSM(args []string, d SSMDeps) {
	ssmCmd := ssmCmd(d)
	a := parseSSMArgs(ssmCmd, args)
	if a.list && (len(a.operands) > 0 || a.profile != "") {
		ssmCmd.Fail(cloudexec.ExitUsage, "--list takes no alias or --profile")
	}
	if !a.list && len(a.operands) != 1 {
		ssmCmd.FailUsage()
	}
	pulled := d.Pull()
	v := viewSSM(pulled)
	if v.notice != "" {
		fmt.Fprintln(os.Stderr, "af-ssm: "+v.notice)
	}
	if v.problem != "" {
		ssmCmd.Fail(cloudexec.ExitRefused, v.problem)
	}
	targets := SSMTargets(v.hosts, v.settings)
	if v.listOnly && !a.list {
		ssmCmd.Fail(cloudexec.ExitRefused, "the Control Plane could not be asked just now, and a host is not opened from the last copy of the list, which may hold a host or a profile since deleted or changed; run it again when it can, or use --list to see the last copy")
	}
	if a.list {
		for _, t := range targets {
			fmt.Println(ssmRow(t))
		}
		if len(targets) == 0 {
			fmt.Fprintln(os.Stderr, "af-ssm: you have no SSM hosts; add one under Settings > AWS profiles/SSM")
		}
		os.Exit(0)
	}

	alias := a.operands[0]
	pick, ok := PickSSMHost(targets, alias, a.profile)
	if !ok {
		var msg string
		switch {
		case pick.Ambiguous && sameProfile(pick.Candidates):
			msg = fmt.Sprintf("several hosts are called %q and use the same profile, so af-ssm cannot tell them apart; rename one of them in Settings", PrintableText(alias))
		case pick.Ambiguous:
			msg = fmt.Sprintf("several hosts are called %q; choose one with --profile <name>", PrintableText(alias))
		case len(targets) == 0:
			ssmCmd.Fail(cloudexec.ExitUsage, fmt.Sprintf("no host %q: you have no SSM hosts; add one under Settings > AWS profiles/SSM", PrintableText(alias)))
		default:
			msg = fmt.Sprintf("no host %q; yours are:", PrintableText(alias))
		}
		fmt.Fprintln(os.Stderr, "af-ssm: "+msg)
		for _, t := range pick.Candidates {
			fmt.Fprintln(os.Stderr, "  "+ssmRow(t))
		}
		os.Exit(cloudexec.ExitUsage)
	}
	t := pick.Target
	if t.Profile == "" {
		ssmCmd.Fail(cloudexec.ExitRefused, fmt.Sprintf("the profile of host %q is not among the exported Settings profiles (deleted, or its name is shared by two labels); see af-aws-exec --list",
			PrintableText(t.Host.Alias)))
	}
	if !SSMRegionOK(t.Region) {
		ssmCmd.Fail(cloudexec.ExitRefused, fmt.Sprintf("host %q has no usable region (%q); set one on the host or the profile in Settings", PrintableText(t.Host.Alias), PrintableText(t.Region)))
	}
	start, err := SSMStartArgs(t)
	if err != nil {
		ssmCmd.Fail(cloudexec.ExitRefused, err.Error())
	}
	argv := []string{"--profile", t.Profile, "--region", t.Region}
	if accountRe.MatchString(t.Account) {
		// The profile Settings named when the host was picked must still be that account when the
		// credentials are fetched: a relabel in between refuses instead of running as another one.
		argv = append(argv, "--account", t.Account)
	}
	if a.login != "" {
		argv = append(argv, a.login)
	}
	argv = append(argv, "--")
	d.ExecAWS(append(argv, start...), pulled)
}
