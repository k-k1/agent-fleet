package main

import (
	"fmt"
	"io"
	"log"
	"runtime"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/afclean"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/afmemory"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/agy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/cursor"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/grok"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/kiro"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/muse"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/bootinstall"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/browserx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cpuprof"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/ghrun"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/jirax"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/keepsignins"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/svnx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watchhook"
)

// subcommand is one entry in this binary's argument contract.
//
// The table below is the single source of truth: dispatch reads it, usage prints from it, and
// anything it does not name is rejected. That last part is the point. A chain of
// `os.Args[1] == "…"` tests with no default lets an unrecognised argument — `--version`, a typo —
// fall through into the boot path, and a second Agent rotates af's MCP server name and rewrites
// every CLI's config with it (measured 2026-09-10: the name the running sessions had been given
// was replaced and the old one removed). Inspecting the binary must never cost that.
type subcommand struct {
	name    string
	aliases []string
	// operands sketches the arguments for usage ("" when it takes none).
	operands string
	summary  string
	// hidden keeps internal plumbing (hooks, PATH shims, launchers the Agent execs itself)
	// dispatchable but out of the usage a human reads.
	hidden bool
	run    func(args []string)
}

func (s subcommand) matches(name string) bool {
	if s.name == name {
		return true
	}
	for _, a := range s.aliases {
		if a == name {
			return true
		}
	}
	return false
}

// subcommands is the whole argument contract, in usage order.
var subcommands = []subcommand{
	{
		name:     "af-db",
		operands: "<verb>",
		summary:  "per-working-copy Postgres for tests: up|url|env|reset|down|status",
		run:      runAFDB,
	},
	{
		// Behind the af-clean PATH shim (#3882, phase 7 of #3079): the Console's low-disk cleanup
		// from a terminal, through this workspace's own Agent. A subcommand and a shim rather
		// than a script, like af-memory: it needs the Agent's loopback address and AGENT_TOKEN,
		// and the logic is Go with tests.
		name:     "af-clean",
		operands: "[--dry-run | --apply] [--json]",
		summary:  "list (default) or remove the regenerable items the Console's low-disk cleanup offers",
		run:      afclean.Run,
	},
	{
		// Behind the af-memory PATH shim (ADR 0108): the command-line side of AF memory, talking
		// to this workspace's own Agent.
		name:     "af-memory",
		operands: "<verb>",
		summary:  "AF agent memory: changes|import-sources|import --project <slug> [--dry-run]",
		run:      afmemory.Run,
	},
	{
		// What the resident Agent spends its CPU on, for a report about a busy host (#7430).
		name:     "cpu-profile",
		operands: "[--seconds N] [-o FILE]",
		summary:  "record a CPU profile of this workspace's running Agent (function names only)",
		run:      cpuprof.Run,
	},
	{
		// Behind the af-watch-hook PATH shim (ADR 0133 step 4): a webhook hook for a private
		// repository, installed at the forge with the member's own token.
		name:     "watch-hook",
		operands: "add <github|bitbucket> <owner/name> | list | rm <id>",
		summary:  "create, list and remove a webhook hook that pokes this workspace's watches",
		run:      watchhook.Run,
	},
	{
		// Behind the af-aws-exec PATH shim (issue #998): one command under one SSO
		// profile's short-lived credentials, never the container's workload role.
		name:     "aws-exec",
		operands: "--profile <name> -- <command>",
		summary:  "run a command with one SSO profile's short-lived credentials",
		run:      runAWSExec,
	},
	{
		// Behind the af-ssm PATH shim (issue #6775): a Session Manager shell on one of the member's
		// registered SSM hosts, through af-aws-exec's code path.
		name:     "ssm",
		operands: "<alias> | --list",
		summary:  "open a Session Manager shell on a registered SSM host, or list the hosts",
		run:      runSSM,
	},
	{
		// Behind the af-gcloud-exec PATH shim (ADR 0107 decision 2): one command with one
		// Google Cloud profile's access token, never the VM's or node's identity.
		name:     "gcloud-exec",
		operands: "--profile <name> --project <id> -- <command>",
		summary:  "run a command with one Google Cloud profile's access token",
		run:      runGCloudExec,
	},
	{
		// credential_process of the one-profile config af-aws-exec writes for its child.
		name:    "aws-env-credentials",
		summary: "print the af-aws-exec credentials in this environment as credential_process JSON",
		hidden:  true,
		run:     runAWSEnvCredentials,
	},
	// On-demand pinned installers (docs/log/35 §35.7.2, jdk.go / install_tools.go /
	// agents/kiro/install.go / install_postgres.go / install_pg_client.go / install_mysql.go): a lean
	// rootfs deployment installs these into the per-user home on first use, so the entrypoint
	// and the launch programs run them on demand as well as the member from a terminal.
	{
		name:     "install-jdk",
		operands: "<major>|corretto-<major>",
		summary:  "download the latest GA Temurin (or Corretto) for this arch into the home volume",
		run:      runInstallJDK,
	},
	{
		name:     "java-home",
		operands: "<major>|corretto-<major>",
		summary:  "print the JAVA_HOME a JDK resolves to (newest patch across both JDK dirs)",
		run:      runJavaHome,
	},
	{
		name:    "install-chromium",
		summary: "download the pinned chromium + CJK font for the browser pane",
		run:     runInstallChromium,
	},
	{
		name:    "install-node",
		summary: "download the pinned node major",
		run:     runInstallNode,
	},
	{
		name:     "install-go",
		operands: "[version]",
		summary:  "download the pinned Go toolchain",
		run:      runInstallGo,
	},
	{
		name:    "install-awscli",
		summary: "download the AWS CLI + Session Manager plugin",
		run:     runInstallAWSCLI,
	},
	{
		// The Google Cloud SDK (~0.5 GB unpacked) is installed on demand, never baked
		// (ADR 0107 decision 4).
		name:    "install-gcloud",
		summary: "download the pinned Google Cloud SDK (core + gke-gcloud-auth-plugin)",
		run:     runInstallGCloud,
	},
	{
		// kiro is ~855MB extracted, so unlike the other agent CLIs it is not baked for
		// everyone: the launch program and the connection card run this on demand.
		name:    "install-kiro",
		summary: "download the pinned Kiro CLI into the home volume",
		run:     kiro.RunInstall,
	},
	{
		name:    "install-grok",
		summary: "download the pinned Grok Build binary into the home volume",
		run:     grok.RunInstall,
	},
	{
		// Muse Code is proprietary (never in the distributed image) and ~299MB, so it takes
		// kiro's on-demand shape. Unlike kiro there is no launch guard behind it: muse is
		// managed-only, so there is no pane program to prepend one to — the driver's Resume
		// refuses and names this subcommand instead (ADR 0095 decision 8).
		name:    "install-muse",
		summary: "download the pinned Muse Code binary into the home volume",
		run:     muse.RunInstall,
	},
	{
		// One CLI of the lean boot-install, moved out of entrypoint.sh a CLI at a time (#3894).
		name:     "boot-install",
		operands: "rtk|npm [--repin] | npm-recover | npm-verify [--present] [cli...]",
		summary:  "install one pinned agent CLI into ~/.local and record the outcome",
		hidden:   true,
		run:      bootinstall.Run,
	},
	{
		// The entrypoint runs it before any agent CLI, where a volume outlives the home
		// (AF_WS_KEEP): copies the sign-ins the entrypoint cannot link there, or puts them back
		// into a home built new.
		name:    "keep-sign-ins",
		summary: "copy the sign-ins to the volume that outlives the home, or back from it",
		hidden:  true,
		run:     keepsignins.Run,
	},
	{
		// Removes superseded copilot / cursor versions from home. The entrypoint runs it ahead of
		// the boot-install when free space is short; the Agent runs the same pass at its own boot.
		name:    "prune-cli-versions",
		summary: "remove old copilot and cursor versions left in home",
		hidden:  true,
		run:     runPruneCLIVersions,
	},
	{
		// Removes Node.js patches install-node installed that a newer patch of the same
		// major supersedes. The entrypoint runs it after install-node, before any session.
		name:    "prune-node-versions",
		summary: "remove superseded Node.js patches install-node left in home",
		hidden:  true,
		run:     runPruneNodeVersions,
	},
	{
		name:     "install-postgres",
		operands: "[major]",
		summary:  "download the Zonky embedded-postgres binaries for this arch",
		run:      runInstallPostgres,
	},
	{
		name:     "install-pg-client",
		operands: "[major]",
		summary:  "download psql + libpq into ~/.local/bin",
		run:      runInstallPgClient,
	},
	{
		name:     "install-mysql",
		operands: "[major]",
		summary:  "download the MySQL tarball for this arch",
		run:      runInstallMySQL,
	},

	// --- internal plumbing: dispatched, not advertised ---

	{
		// git invokes this binary as its credential helper (`workspace-agent cred get`),
		// backed by the encrypted store. `bitbucket-cred` is kept as an alias for any git
		// config left over from before the unified helper.
		name:    "cred",
		aliases: []string{"bitbucket-cred"},
		summary: "git credential helper backed by the encrypted store",
		hidden:  true,
		run:     runCredHelper,
	},
	{
		// The pasted-API-token REST credential for the PATH wrapper at /usr/local/bin/bkt;
		// the one case `git credential fill` cannot express. See bkt_cred.go.
		name:    "bkt-cred",
		summary: "Bitbucket API-token email and token for the bkt wrapper",
		hidden:  true,
		run:     runBktCred,
	},
	{
		// The GitLab or Gitea / Forgejo connection a command of the PATH wrappers at
		// /usr/local/bin/glab and /usr/local/bin/tea is about. See internal/gitx/forge_cli.go.
		name:    "forge-cred",
		summary: "forge base URL and token for the glab and tea wrappers",
		hidden:  true,
		run:     gitx.RunForgeCred,
	},
	{
		// The Jira connection for the PATH wrapper at /usr/local/bin/jira, renewed when an
		// OAuth token is about to expire. See internal/jirax/jira_cred.go.
		name:    "jira-cred",
		summary: "Jira site, login and token for the jira wrapper",
		hidden:  true,
		run:     jirax.RunCred,
	},
	{
		// The same Atlassian connection for the PATH wrapper at /usr/local/bin/confluence. See
		// internal/jirax/confluence_cred.go.
		name:    "confluence-cred",
		summary: "Confluence API host, path and token for the confluence wrapper",
		hidden:  true,
		run:     jirax.RunConfluenceCred,
	},
	{
		// The project's issue types for `jira issue create`, which reads them from the config
		// only. See internal/jirax/jira_issue_types.go.
		name:    "jira-issue-types",
		summary: "Jira project issue types as a jira config fragment",
		hidden:  true,
		run:     jirax.RunIssueTypes,
	},
	{
		// Candidate issues after a timed-out `jira issue create`, for the PATH wrapper at
		// /usr/local/bin/jira. See internal/jirax/jira_find_created.go.
		name:    "jira-find-created",
		summary: "recently created Jira issues with an exact summary",
		hidden:  true,
		run:     jirax.RunFindCreated,
	},
	{
		// `jira issue comment add|edit|delete` for the PATH wrapper at /usr/local/bin/jira:
		// edit and delete are missing from jira-cli, add is sent as ADF. See internal/jirax/jira_comment.go.
		name:    "jira-comment",
		summary: "Jira comment add / edit / delete for the jira wrapper",
		hidden:  true,
		run:     jirax.RunComment,
	},
	{
		// `jira issue attachment add|list|download|delete` for the PATH wrapper at
		// /usr/local/bin/jira: jira-cli has no attachment command. See internal/jirax/jira_attachment.go.
		name:    "jira-attachment",
		summary: "Jira attachment add / list / download / delete for the jira wrapper",
		hidden:  true,
		run:     jirax.RunAttachment,
	},
	{
		// The description of `jira issue create|edit`, set as ADF for the PATH wrapper at
		// /usr/local/bin/jira. See internal/jirax/jira_description.go.
		name:    "jira-description",
		summary: "Jira issue description for the jira wrapper",
		hidden:  true,
		run:     jirax.RunDescription,
	},
	{
		// Whether a create must carry its description, asked before the wrapper creates an issue
		// without one. See internal/jirax/jira_description_required.go.
		name:    "jira-description-required",
		summary: "whether a Jira issue type requires a description at create",
		hidden:  true,
		run:     jirax.RunDescriptionRequired,
	},
	{
		// Transparent SVN auth: the PATH shim at /usr/local/bin/svn re-enters this binary,
		// which fills in the credential and execs the real svn — so the process svn's caller
		// sees is still svn. See internal/svnx/svn_wrapper.go.
		name:    "svn-run",
		summary: "credential-injecting svn wrapper behind the PATH shim",
		hidden:  true,
		run:     svnx.RunWrapper,
	},
	{
		// The PATH shim at /usr/local/bin/gh: runs the real gh and, when GitHub answered with a
		// 5xx, names the status watch on stderr. See internal/ghrun.
		name:    "gh-run",
		summary: "runs gh for the PATH shim and hints at a status watch after a GitHub 5xx",
		hidden:  true,
		run:     ghrun.Run,
	},
	{
		// Arch self-repair's Console face: what af-arch-repair could NOT put back only ever
		// reached the container's stdout. See arch_residue.go.
		name:    "notify-arch-residue",
		summary: "turn arch self-repair residue into a Console notification",
		hidden:  true,
		run:     runNotifyArchResidue,
	},
	{
		name:    "session-status",
		summary: "claude hook: record working/idle/question state",
		hidden:  true,
		run:     sessionx.RunSessionStatusHook,
	},
	{
		name:    agy.HookSubcommand,
		summary: "agy hook: record the conversation id and working/idle state",
		hidden:  true,
		run:     agy.RunHook,
	},
	{
		name:    cursor.HookSubcommand,
		summary: "cursor hook: record a completed Terminal turn's token usage in the ledger",
		hidden:  true,
		run:     cursor.RunHook,
	},
	{
		name:    grok.HookSubcommand,
		summary: "grok hook: capture the conversation id and Terminal turn state",
		hidden:  true,
		run:     grok.RunHook,
	},
	{
		name:    claude.PushHookSubcommand,
		summary: "claude hook: forward a PushNotification to the notification center",
		hidden:  true,
		run:     sessionx.RunPushNotificationHook,
	},
	{
		name:    claude.ProjectHookSubcommand,
		summary: "claude hook: present a coordinator's project again after a compaction",
		hidden:  true,
		run:     sessionx.RunProjectBlockHook,
	},
	{
		name:    claude.ProjectGuardSubcommand,
		summary: "claude hook: refuse a coordinator's edit of a repository file",
		hidden:  true,
		run:     sessionx.RunProjectGuardHook,
	},
	{
		// The pane program of an opencode 2 Terminal session on af's shared serve: PUTs the
		// pane's environment as the session's shell environment, then becomes the TUI.
		name:    "opencode-attach",
		summary: "put this pane's environment on an opencode session, then start the TUI",
		hidden:  true,
		run:     opencode.RunAttach,
	},
	{
		// Called by the opencode TUI plugin for a session its pane shows: one winner per session.
		name:    "opencode-claim",
		summary: "claim an opencode session for a Terminal slot (environment, then tag)",
		hidden:  true,
		run:     opencode.RunClaim,
	},
	{
		// Called by the opencode shared-serve plugin before a shell command whose session has no
		// confirmed environment on this server generation.
		name:    "opencode-put-env",
		summary: "put an opencode Terminal slot's pane environment on one of its sessions",
		hidden:  true,
		run:     opencode.RunPutEnv,
	},
	{
		// Called by the opencode shared-serve plugin: the engine token scoped to one session,
		// which the server's own (workspace-scoped) environment cannot carry.
		name:    "opencode-engine-token",
		summary: "print the engine token scoped to an opencode Terminal session",
		hidden:  true,
		run:     runOpencodeEngineToken,
	},
	{
		// Appended after the agent CLI by startSessionTmux, so a crash / OOM is recorded.
		name:    "record-exit",
		summary: "record why a session's pane terminated",
		hidden:  true,
		run:     runRecordExit,
	},
	{
		name:    "record-terminal",
		summary: "bounded terminal-output sink fed by tmux pipe-pane",
		hidden:  true,
		run:     runRecordTerminal,
	},
	{
		// Assistant chat tools, or the narrowly scoped interactive-session builtin,
		// selected by args.
		name:    "mcp-stdio",
		summary: "local stdio MCP server",
		hidden:  true,
		run:     mcpx.RunStdio,
	},
	{
		// Loads the encrypted store, injects the provider key as env and execs the real MCP
		// server — which keeps API keys out of any MCP config file.
		name:    "mcp-run",
		summary: "credential-injecting launcher for external MCP servers",
		hidden:  true,
		run:     mcpx.RunSubcommand,
	},
	{
		// claude pipes the session JSON (incl. rate_limits) on stdin every render; we persist
		// the 5h/weekly usage locally for the WsBar chip.
		name:    "statusline",
		summary: "claude statusLine capture",
		hidden:  true,
		run:     claude.RunStatusLine,
	},
	{
		// Exercises the production BrowserManager — pipe CDP, sandbox, two simultaneous Pages,
		// capture pacing — without booting the rest of the Agent. deploy/local/e2e-smoke.sh
		// is the caller.
		name:    "browser-smoke",
		summary: "image-only browser verification",
		hidden:  true,
		run:     runBrowserSmoke,
	},
}

// lookupSubcommand resolves a name or alias against the table.
func lookupSubcommand(name string) (subcommand, bool) {
	for _, sc := range subcommands {
		if sc.matches(name) {
			return sc, true
		}
	}
	return subcommand{}, false
}

// versionLine is what `workspace-agent --version` prints. buildVersion alone is ambiguous on a
// two-architecture image, and "which arch is this container" is the other question asked of a
// binary nobody may run bare.
func versionLine() string {
	return fmt.Sprintf("workspace-agent %s (%s/%s)", buildVersion, runtime.GOOS, runtime.GOARCH)
}

func writeUsage(w io.Writer) {
	var b strings.Builder
	b.WriteString("workspace-agent — the in-container Agent the Control Plane drives.\n\n")
	b.WriteString("Usage:\n")
	b.WriteString("  workspace-agent                       start the Agent (the container's CMD; not a way to inspect it)\n")
	b.WriteString("  workspace-agent serve                 the same, said explicitly\n")
	b.WriteString("  workspace-agent <subcommand> [args…]\n")
	b.WriteString("  workspace-agent --version | --help\n\n")
	b.WriteString("Subcommands:\n")
	for _, sc := range subcommands {
		if sc.hidden {
			continue
		}
		left := "  " + sc.name
		if sc.operands != "" {
			left += " " + sc.operands
		}
		// One space even when the left column overflows, or the two run together.
		b.WriteString(fmt.Sprintf("%-37s %s\n", left, sc.summary))
	}
	b.WriteString("\nInternal subcommands (hooks, PATH shims, launchers the Agent execs itself) are\n")
	b.WriteString("dispatched but not listed here; the full table is cli.go.\n")
	fmt.Fprint(w, b.String())
}

// dispatchCLI runs whatever os.Args[1:] names and reports the process exit code.
//
// handled=false means "boot the Agent", and only two inputs produce it: no arguments at all
// (the container's CMD, the native runtime's exec) and the explicit `serve`. Everything else
// either matches the table or is rejected with usage and exit 2 — before main touches the
// encrypted store, the MCP registry or any CLI's config.
func dispatchCLI(args []string, stdout, stderr io.Writer) (code int, handled bool) {
	if len(args) == 0 {
		return 0, false
	}
	switch args[0] {
	case "serve":
		return 0, false
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, versionLine())
		return 0, true
	case "help", "--help", "-h":
		writeUsage(stdout)
		return 0, true
	}
	if sc, ok := lookupSubcommand(args[0]); ok {
		sc.run(args[1:])
		return 0, true
	}
	fmt.Fprintf(stderr, "workspace-agent: unknown subcommand %q\n\n", args[0])
	writeUsage(stderr)
	return 2, true
}

func runBrowserSmoke([]string) {
	if err := browserx.RunBrowserImageSmoke(); err != nil {
		log.Fatal(err)
	}
}
