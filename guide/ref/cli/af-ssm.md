---
audience: "anyone looking up af-ssm's options, output, exit codes and exact behaviour"
source_of_truth: "af-ssm --help, from the workspace-agent in the workspace"
---

# af-ssm

English | [日本語](af-ssm.ja.md)

`af-ssm` lists the SSM hosts you registered in Settings and opens a Session Manager shell on one of them from a terminal. It works in any terminal of the workspace: a shell session in the Console, or a Workspace SSH terminal. For registering hosts, see [Log in to EC2 with SSM](../../user/integrations/aws-ssm.md).

## Synopsis

```sh
af-ssm [--profile <name>] [--login | --no-login] <alias>
af-ssm --list
af-ssm --help
af-ssm --version
```

The listing is a flag, not a subcommand, so a host whose alias is `list` can still be opened with `af-ssm list`.

## Options

| Option | Meaning |
|---|---|
| `<alias>` | The host's alias in Settings, compared as a whole and ignoring case. |
| `--profile <name>` | When several hosts share the alias: the profile name that `--list` shows, or its Settings label, of the host you mean. |
| `--login` | When the SSO login is not usable, run the device-code login in this terminal, wherever the command runs. |
| `--no-login` | Never prompt: print the login command and exit with status 3. |
| `--list` | Pull your hosts from Settings now and list them. |
| `-h`, `--help` | Print the help. |
| `--version` | Print the version. |

## What it runs

`af-ssm <alias>` runs the same command the Console's SSM screen runs, through [af-aws-exec](af-aws-exec.md):

```sh
af-aws-exec --profile <the host's profile> --region <the host's region> -- \
    aws ssm start-session --target <the instance> [--document-name <the host's run-as document>]
```

Everything af-aws-exec does applies, so you do not log in twice:

- The login is the profile's, shared with the Console's SSM sessions and with `af-aws-exec`.
- A missing or expired login follows [Login prompts](af-aws-exec.md#login-prompts). At a Workspace SSH terminal the device-code login runs in that terminal. Approve only a code you started yourself just now.
- A profile set to "confirm before use" asks in the Console as for `af-aws-exec`. A direct SSH login has no session to ask for, so it exits with status 4.
- The run is recorded under "Recent runs" like any `af-aws-exec` run.
- The run is pinned to the profile's AWS account (`--account`), so a profile that Settings has since changed to another account is refused instead of opening the host as the wrong one.

The region is the host's own when it has one, otherwise the profile's, otherwise its SSO region.

## The list

`af-ssm --list` prints one host per line, separated by tabs: alias, instance ID, region, profile, run-as document. An empty field is `-`.

```text
db	i-0123456789abcdef1	eu-west-1	prod	-
web	i-0123456789abcdef0	us-west-2	prod	AF-RunAs
```

Only your own hosts are listed. A host whose profile is not among your exported Settings profiles (deleted, or its name is shared by two labels) is listed with a note and cannot be opened until you fix it in Settings.

The hosts come with the profiles from the Control Plane, through the workspace's Agent, and are cached with them, so `--list` also works while the Control Plane is down (it then says it is using the last copy; opening a host needs a list fetched just now). A Workspace SSH terminal has none of the Agent's environment and reads them through the running Agent, as `af-aws-exec` does. Neither a token nor a credential is ever printed.

An alias that matches no host prints the hosts near it, or all of them when none is near, and exits with status 2. An alias is compared the way the Console compares them (ignoring case, Unicode included). An alias shared by several hosts does the same and asks for `--profile`; two hosts with the same alias and the same profile cannot be told apart, so rename one in Settings.

When the Control Plane cannot be asked, `--list` shows the last copy of your hosts and `af-ssm <alias>` refuses: a host is opened only from a list fetched just now, because the copy may hold a host or profile you have since deleted or changed. When the Control Plane could not read your hosts this time, both say so and your profiles are unaffected. Neither prints the Control Plane's address or its error text; the Agent's log has them.

## Exit status

| Status | Meaning |
|---|---|
| the session's own | The session ran; this is its exit status. |
| `2` | Usage error, or an unknown or ambiguous alias. |
| `3` | An SSO login is needed and was not started: `--no-login`, no Console answer in time, or Ctrl-C while waiting. |
| `4` | The profile asks for confirmation before use and it was not given. |
| `1` | Anything else: no hosts known, the host's profile is not exported, an older Control Plane that sends no hosts, or a failure of `aws`. |

## Related

- [af-aws-exec](af-aws-exec.md): the command `af-ssm` runs, and the login rules
- [Log in to EC2 with SSM](../../user/integrations/aws-ssm.md): registering hosts
