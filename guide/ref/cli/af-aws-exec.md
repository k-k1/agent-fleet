---
audience: "anyone looking up af-aws-exec's options, output, exit codes and exact behaviour"
source_of_truth: "af-aws-exec --help, from the workspace-agent in the workspace"
---

# af-aws-exec

English | [日本語](af-aws-exec.ja.md)

`af-aws-exec` runs one command with temporary credentials from an AWS profile. The credentials are provided only to that command. For setup and usage, see [Use AWS SSO](../../user/integrations/aws-sso.md). To open a Session Manager shell on a registered SSM host, use [af-ssm](af-ssm.md), which runs this command for you.

## Synopsis

```sh
af-aws-exec --profile <name> [--account <id>] [--region <region>] [--login | --no-login]
            [--keep-aws-config] [-q] -- <command> [args...]
af-aws-exec --list
af-aws-exec --help
af-aws-exec --version
```

Everything after `--` is the command to run. Give only one of `--login` and `--no-login`: when both are given, the last one wins.

## Options

| Option | Meaning |
|---|---|
| `--profile <name>` | The profile to use. Required. `--list` shows the names. |
| `--account <id>` | Refuse, running nothing, unless the profile is this AWS account. Required for a profile that is **not** one of your Settings profiles (one you defined in `~/.aws` yourself). |
| `--region <region>` | The region for the command. How it is chosen: [Region](#region). |
| `--login` | When the SSO login is not usable, run the device-code login in this terminal, wherever the command runs. |
| `--no-login` | Never prompt: print the login command and exit with status 3. |
| `--keep-aws-config` | Give the command your own `~/.aws` files and `AWS_ENDPOINT_URL*` settings as well. |
| `-q` | Do not print the identity the command runs as. |
| `--list` | Pull the profiles from Settings now and list the names you can use. |
| `-h`, `--help` | Print the help. |
| `--version` | Print the version. |

Without `--login` or `--no-login`, who is asked for a missing login depends on where the command runs: [Login prompts](#login-prompts). Setting `AF_AWS_EXEC_NO_HYPERLINKS` turns off the links in the login's output ([At a Workspace SSH terminal](#at-a-workspace-ssh-terminal)).

## Exit status

| Status | Meaning |
|---|---|
| Command exit status | When the command ran, its own exit status is returned as is |
| 1 | Any other refusal or failure (the account differs from `--account`, for example) |
| 2 | Usage error |
| 3 | The SSO login was needed but not started (`--no-login`, no approval in the Console in time, or Ctrl-C while waiting) |
| 4 | The profile asks for confirmation before use, and it was denied in the Console, not given in time, or the run belongs to no Agent Fleet session |

With status 4 the request stays in the Console. Allow it, then run the command again.

## Output

Before running the command, it prints one line to standard error (`-q` turns it off):

```
af-aws-exec: running as arn:aws:sts::222222222222:assumed-role/AWSReservedSSO_Developer_…/you@example.com in region ap-northeast-1 (expires …)
```

That line shows which account and role the command actually runs as. `(expires …)` appears only when the credentials carry an expiry; with no region set, the line reads `in region (none)`.

## Profile discovery

```
$ af-aws-exec --list
Sandbox      333333333333  Developer  ("Sandbox")
Staging      222222222222  Developer  ("Staging")
Deploy       444444444444  deploy     ("Deploy", role assumed from Staging)
Production   111111111111  Deployer   ("Production", asks for confirmation before use: usable through af-aws-exec only, not in ~/.aws/config)
prod-app     (not exported: Settings labels prod app / prod-app all map to this name; rename all but one)
```

Actual output uses tabs. The example uses spaces for alignment.

One profile per line, tab-separated: name, account, role and label. The label is quoted inside parentheses.

- A profile that assumes a role shows `("label", role assumed from <source>)`.
- A profile set to confirm before use says after its label that it is not written to `~/.aws/config`.
- A profile that was not written to `~/.aws/config` is listed after the others as `name  (not exported: reason)`, with
  no account or role columns. The reasons include two labels that map to the same name, a definition of the same name
  in your own `~/.aws`, a missing account or role, and a clash with a `[DEFAULT]` line.

## Profile names and ~/.aws/config

Settings exports eligible profiles to `~/.aws/config` for use by `aws --profile <name>`, AWS SDKs and tools such as Gradle, Maven, CDK and Terraform. Select the profile with `--profile` or the tool’s profile setting. Already exported credentials such as `AWS_ACCESS_KEY_ID` can take precedence over `AWS_PROFILE`, so that variable alone cannot fix the command’s identity.

### Profile names

The exported name replaces each character other than letters, digits and `._@-` with `-`. For example, `prod app` becomes `prod-app`. Check the name, account, role and label with `af-aws-exec --list`.

If two Settings labels map to the same name, neither profile is exported because the name does not identify a single account. `--list` reports the conflict. Rename one of the profiles in Settings.

### Export rules

Agent Fleet exports profile entries between two `# agent-fleet` markers at the end of the file. Update profiles in Settings. A sync replaces the entire marked block, including entries written there by `aws configure set`. Content outside the block is preserved.

- Export requires both an account and a role. With neither, `aws --profile <name>` can skip SSO and use the workspace role. With just one, it fails. `--list` identifies the missing field.
- A conflicting `[DEFAULT]` entry, such as a different region or a `role_arn` that applies to every profile, suppresses export. `--list` identifies the entry.
- A same-name profile in the user’s `~/.aws/config` or `~/.aws/credentials` takes precedence. Agent Fleet does not export its own entry under that name.
- The label `default` is excluded because exporting it would change the identity of every command that runs without a profile.

Changes take effect within about five minutes, at the next workspace start, or immediately when `af-aws-exec` runs.

## Logging in from a terminal

The profile row's **Log in** (above) does this in the Console. In a terminal, plain
`aws sso login` opens a callback on `127.0.0.1` inside the workspace, which
your browser cannot reach. Use the device-code flow instead:

```sh
aws sso login --profile <name> --use-device-code --no-browser
```

Open the URL it prints and approve the code. Approve only a code you started yourself just now. The login is shared with
SSM sessions of the same profile, so logging in once covers both.

## Credential isolation

In a container workspace (docker or AWS ECS, Agent Fleet 0.26.0 or later), your sessions and terminals get no AWS
identity of their own:

- The workspace's own role (the *workload role*) is withheld: the Agent keeps its credentials variables out of
  everything it starts.
- The machine's identity is withheld too: the SDKs' instance metadata lookup is switched off
  (`AWS_EC2_METADATA_DISABLED=true`). A tool that ignores that variable is stopped only by the host's network block,
  which holds once your administrator has finished the 0.26.0 migration
  ([Other operational controls](../../operate/secure/controls.md#restrict-access-to-host-cloud-credentials)).
- A workspace that runs directly on your own machine is left as it is: an instance role there is your machine's, and
  the SDKs still find it.

So what a command runs as depends on whether it names a profile:

| Profile selection | Behavior |
|---|---|
| Names no profile (a bare `aws …`, an SDK's default credential chain, a build tool with no profile setting) | Fails with "Unable to locate credentials", or its SDK's wording. |
| Names a profile that is misspelled or logged out | Fails with that profile's own error. |
| Names no profile, where your administrator lets the workspace use its own task role again (AWS ECS) | Quietly runs as that role, in another account. |

"Unable to locate credentials" means **name your profile**, not "configure credentials". Do not answer it with
`aws configure`, `aws login` (the CLI's own hint) or keys in a `[default]` section of `~/.aws`, and do not look for
credentials elsewhere. For deployments, writes and anything else whose account matters, pass your credentials
explicitly:

```sh
af-aws-exec --profile <name> -- ./gradlew deploy
af-aws-exec --profile <name> -- npx cdk deploy
```

## Example: Gradle and S3

A Gradle deploy task built on an AWS plugin (an S3 upload task, for instance) with no profile in the build script asks
the SDK's default chain, in this order: environment variables, JVM system properties, the `default` profile in
`~/.aws`, then the container credentials and instance metadata. In a session, `./gradlew uploadArtifact` therefore
stops with "Unable to load AWS credentials from any provider in the chain" instead of uploading as the workspace's
role. Run it as you, naming the account:

```sh
af-aws-exec --profile <name> --account <id> --region <region> -- ./gradlew uploadArtifact
```

- The plugin finds the profile's short-lived credentials in its environment, the first place the chain looks.
- The "running as" line shows who uploads.
- If the build script names a profile itself (`profileName = "prod"`, say), see
  [AWS configuration passed to the command](#aws-configuration-passed-to-the-command).

## Run history

Each `af-aws-exec` invocation records an entry in the session conversation. It records the profile, account, role, region and command summary (for example, `aws s3 ls` or just the program name), or the reason it declined to run. It omits all command arguments because they can contain secrets.

- Entries appear under the shell call in the turn. Multiple invocations in a call collapse into one entry with a count. Expand it to see each invocation. A red count indicates refused invocations.
- A folded tool group or **Working steps** block that holds entries says so on its summary line: the cloud's icon, the number of runs, and any refused runs in red.
- A run that a background command starts after your next prompt has no call of its own in that turn. It appears under a call of the nearest earlier turn that has one: the call that names `af-aws-exec` with the run's profile, otherwise the latest shell call. This is a best guess, because a script does not name the wrapper.
- The search does not go back past a turn that may have started the run another way (a subagent, a Codex command, or your own `!`). A call in that turn that names `af-aws-exec` still takes the run.
- Entries stay between turns, by their start time, when there is no such call: a run you started yourself (including with `!`), a run that may come from a subagent, or a session type whose conversation has no timestamps. A new run can also stand there until the reply to your prompt appears, or while the agent is working, until the conversation catches up.
- Expand a truncated shell call to display its full command.

`af-aws-exec` replaces itself with the command, so the exit status is available to the shell and is absent from the run history. **Settings → AWS profiles/SSM → Recent runs** lists recent runs across sessions.

> [!NOTE]
> Run history is for inspection. The command can change the session it reports, and direct `aws` invocations create no entry, so this history cannot serve as an audit log.

## Confirm before use

A profile can be set to "Confirm before use" in its form in Settings > AWS profiles/SSM. `af-aws-exec` then asks you
before that profile's first use in each session, before it fetches any credential.

- **Where it asks**: a card in the session's conversation, or a toast when that conversation is not on screen. It
  names the session, the profile, its account and role, with **Allow for this session** and **Deny**.
- **An approval** lasts 8 hours or until the session ends, and only for the profile as it is now: editing its
  account, role or portal asks again.
- **Denied, or not answered in time**: the command does not run and af-aws-exec exits with status 4. An unanswered request
  stays up for 15 minutes, so you can still allow it and the agent's next run goes through.
- A role chained from such a profile asks for that profile too.
- Such a profile is not written to `~/.aws/config`, so a plain `aws --profile` cannot use it: run it with
  `af-aws-exec`.

**What it does not do.** It catches mistakes and use you would not notice, not an agent that sets out to get around
it:

- An agent can answer the request through the workspace's own interface (the conversation line then says "approved
  without the Console").
- An agent can reuse a login that another profile on the same sign-in keeps open. A profile that stays behind a
  sign-in of its own, logged out after use, still needs your device-code approval every time.

## Model route

Using a profile for claude's Amazon Bedrock model calls (the "Model route" mark in the profile's form) is in
[Amazon Bedrock route](../bedrock-route.md).

## Read-only lookups with `aws --profile`

Use `af-aws-exec` for deployments, writes, build tools, SDK programs and scripts. The following safeguards are specific to the wrapper.

- It verifies the account with `--account`.
- It passes temporary credentials to tools whose SDK cannot read an SSO profile (older SDKs such as the AWS SDK for
  Java v1, common in Gradle/Maven plugins).
- It requests a login in the Console when required.
- It refuses a profile name that resolves to different identities across tools.
- It sets the region with `--region` and removes endpoint overrides.

A quick look-up with the AWS CLI itself (`describe-*`, `list-*`, `s3 ls`) may name one of your Settings profiles
directly, but only in a shell where this check prints `isolated`. It prints one word and nothing of the environment
or of the error:

```sh
if err=$(env -u AWS_PROFILE -u AWS_DEFAULT_PROFILE AWS_IGNORE_CONFIGURED_ENDPOINT_URLS=true \
           aws sts get-caller-identity 2>&1 >/dev/null); then st=0; else st=$?; fi
err=${err#"${err%%[![:space:]]*}"}
if [ "$st" = 253 ] && [ "$(printenv AWS_EC2_METADATA_DISABLED)" = true ] && [ "${AF_WS_WORKLOAD_AWS:-}" != 1 ] \
   && [ -z "$(env | cut -d= -f1 | grep -E '^AWS_(CONTAINER_|CONFIG_FILE$|SHARED_CREDENTIALS_FILE$|ENDPOINT_URL)')" ] \
   && case $err in "Unable to locate credentials"* | \
        "aws: [ERROR]: An error occurred (NoCredentials): Unable to locate credentials"*) true ;; *) false ;; esac
then echo isolated; else echo not-isolated; fi; unset err st
```

**`isolated`** means all of these hold, so a misspelled or logged-out profile fails instead of answering for another
account:

- `AWS_EC2_METADATA_DISABLED=true` is exported, so the CLI does not ask instance metadata.
- The environment holds no workload credentials and no AWS config-file or endpoint overrides.
- The CLI's default chain (with `AWS_PROFILE` set aside and configured endpoints ignored) ended in its own "no
  credentials" error (exit status 253).

**`not-isolated`** is anything else: your own default credentials, an expired session, a failing
`credential_process`, a network error. A workspace on your own machine, a deployment that hands the task role back and
a workspace not started again since the upgrade normally print it too. Where it prints `not-isolated`, run lookups
through `af-aws-exec` too.

The check reads what this shell would hand the CLI; it does not prove the runtime, the version or the host's network
block. Where it prints `isolated`, a direct lookup still needs **all** of these, or it goes through `af-aws-exec`:

- The profile is one `af-aws-exec --list` shows as exported, chosen there by its account and role (not by the name
  alone). If you do not know which account, find out first.
  - When `--list` warns that its names come "from an earlier sync; not checked against Settings now", nothing is
    verified: use `af-aws-exec`.
  - A profile `--list` does not show, marks as not exported, or one you defined yourself (`role_arn`,
    `credential_process`): use `af-aws-exec`.
- Name the region and ignore configured endpoints, with no `--endpoint-url`:
  `AWS_IGNORE_CONFIGURED_ENDPOINT_URLS=true aws --profile <name> --region <region> ec2 describe-instances`.
  A stale `AWS_REGION` in your shell beats the profile's region, and an `endpoint_url` in your `~/.aws/config` (left
  by an emulator setup, say) would send the request somewhere other than AWS.
- Run it in the same shell you checked.
- An SSO token error means the login is missing. Plain `aws --profile` does not ask the Console: rerun with
  `af-aws-exec`, which does.
- A profile `af-aws-exec` refused is refused here too; plain `--profile` is no way around it.

Agents in the workspace follow the same rule.

## Temporary credentials

- The profile's **short-lived** credentials, through that one command's environment only. `af-aws-exec` itself writes
  them nowhere and prints nothing but the identity the command runs as. (The AWS CLI keeps its own login and role
  caches under `~/.aws`, as it always does.)
- **No way to the workload role.** If the login is missing or expired, the command fails instead of falling back.
  Inside a workspace it asks you in the Console, except at a terminal that arrived over Workspace SSH, where it logs in
  in that terminal ([Login prompts](#login-prompts)); `--login` runs the device-code login in the terminal anywhere.
- **Credentials last** as long as the SSO role session, or the assumed role's session (often one hour). A longer
  command fails when they expire rather than switching identity.

## Profiles from Settings

A Settings profile must have an **account and role**. The credentials are obtained through the profile's SSO login
alone (from a minimal config holding only its SSO settings, with endpoint overrides ignored), then checked with AWS to
be a session of that profile's permission-set role in that account.

It is refused when the profile also carries:

| Setting | Reason for refusal |
|---|---|
| `role_arn` (even empty), or a `web_identity_token_file` path | The AWS CLI would then not use the SSO login. |
| `source_profile`, `credential_source`, `credential_process`, static keys (in `~/.aws/config` or `~/.aws/credentials`), or an empty `web_identity_token_file` (next to `role_arn` or not) | The AWS CLI would still use SSO, but other SDKs and tools use those first, so the one name would mean different identities to different tools. |

- Keys under a `[DEFAULT]` section count, since the CLI applies them to every profile, and so does an empty value.
- A tool that syncs credentials into `~/.aws/credentials` under the same name (yawsso, for example) causes this: sync
  to another name.
- `--profile default` is refused: name the SSO profile.
- A name that means two things is refused: two Settings labels that map to it, or your own `~/.aws` definition of a
  Settings profile's name with a different account, role or sign-in portal.

## User-defined profiles

Some accounts are reached only through a profile of your own in `~/.aws`: one that assumes a role from a
`source_profile` (`role_arn` + `source_profile`), or one with a `credential_process`. `af-aws-exec` runs such a profile
when you name its account with `--account`, which is required here:

```sh
af-aws-exec --profile deploy-target --account <id> --region <region> -- ./deploy.sh
```

### Credential resolution
AWS CLI resolves the profile from your own files, with its own ways to the workload role (the
container credentials variables, IMDS) and endpoint overrides switched off. The command runs only if AWS reports the
credentials in that account (and, for a role, as a session of that role).

- A `credential_process` is your own program and runs as you wrote it: `af-aws-exec` checks the account of what it
  returns, not where it came from. When it fails, its output is not shown; run it yourself to see why.
- Only temporary credentials are passed. A profile that resolves to long-lived keys is refused: use the keys to
  assume a role instead.
- If the chain ends in an SSO profile whose login is missing, the command exits with status 3 and the `aws sso login`
  command for that SSO profile (at a terminal it starts the login itself). The Console is not asked.
- These profiles do not appear in `af-aws-exec --list`, and they cannot share a name with a Settings profile.
- The source keys stay in your `~/.aws` files as before; `af-aws-exec` never hands them to the command.

### Rejected configurations

Credential resolution stops before fetching credentials in these cases.

- The profile, or any profile in its `source_profile` chain (including a `[DEFAULT]` section), sets
  `credential_source` (that takes the workspace's own credentials), `web_identity_token_file`, `login_session` or
  `mfa_serial` (nobody can answer the MFA prompt when an agent runs the command).
- A profile in the chain specifies multiple credential sources. For example, a `credential_process` or role profile also defines keys. A session token alone or keys in `~/.aws/config` also count. The AWS CLI and other SDKs can choose different sources.
- The SSO profile at the end of the chain is incomplete, or the chain is broken.

Keep one way per profile: keys go in a profile of their own, named as `source_profile`. The one exception is a role
profile you name that is its own `source_profile` and holds the keys itself.

## Login prompts

When a command needs the login and you gave neither `--login` nor `--no-login`, what happens depends on where it runs:

| Where the command runs | What happens |
|---|---|
| A terminal that arrived over [Workspace SSH](../../user/workspace/ssh.md) | The device-code login runs in that terminal, and the Console is not asked ([below](#at-a-workspace-ssh-terminal)). |
| Any other terminal in a workspace (a shell or SSM session in the Console) | It asks you in the Console ([below](#at-your-own-terminal-in-the-console)). |
| No terminal (an agent's command, a script, a plain `ssh <host> <command>`) | It asks you in the Console and waits a short time. |
| Outside a workspace | The device-code login in the terminal, or exit status 3 without one. |

The Console request covers your Settings profiles. A profile you defined yourself is not covered: at a terminal the command
logs in in that terminal, and without one it exits with status 3 and the login command to run. With `--no-login` it never
prompts anywhere and exits with status 3 and that command. An agent session's own run that has a terminal logs in in the
terminal too, whatever the agent.

A toast at the bottom of the screen names the profile, its account and role from Settings, and the session that asks.
It counts down until the request is withdrawn: 15 minutes after a command last asked (no countdown while a sign-in for
it runs).

1. Press **Log in** on the toast to open the login window, and check what it is for.
2. Press **Log in** there. Only then is a sign-in code created, and only that window shows it.
3. Check the code, press **Sign in and approve**, and approve it on the page that opens.

The agent's command waits about a minute and a half (a few seconds when it is not run by an agent session, such as a
script in a shell session) and continues once you approve. If it has given up by then, the agent runs it again.

| On the toast | What happens |
|---|---|
| **Close** | Keeps the request: it stays in the Console on your other devices too. On a device whose browser cannot sign in, close it and press **Log in** in the Console on another one. |
| **Cancel the request** | For a login you do not want: withdraws the request, and for about a minute that profile is not asked for again. |
| Closing the toast | Only hides it in that tab. |

**Log in** on the profile's row in Settings works at any time, also during that minute.

### At your own terminal in the Console

A shell or SSM session in the Console:

- The command prints that it asked the Console and waits up to ten minutes, as long as the device code lives, for you
  to approve there, then carries on without a rerun.
- **Ctrl-C** stops waiting: the command exits with status 3 and the request stays in the Console.
- `--login` runs the device-code login in that terminal instead (it prints the URL and code there). That is also what
  happens when the Console cannot be asked at all, and for the profiles the Console does not cover.
- Outside a workspace, the terminal login starts at a terminal, and the command exits with status 3
  without one.

### At a Workspace SSH terminal

You are at `ssh` on your own computer, not at the Console, so a Console request would wait for an approval you are not
looking at. Here the command logs in in the terminal, as if you had given `--login`:

- It applies when stdin and stderr are both terminals and sshd's variables are in the environment: `SSH_CONNECTION` or
  `SSH_CLIENT` (sshd sets both for every session) or `SSH_TTY` (a session with a terminal). They are read from the
  process's own environment, which any process can set; they only choose between two ways to log in. A shell that you
  start inside tmux or screen, or one you attach to later from another place, keeps the environment it was started
  with, so what it decides follows that.
- A plain `ssh <host> <command>` has no terminal, so it keeps the Console request: the command waits a few seconds and
  exits with status 3, and the request stays open in the Console. Approve it there and run the command again, or use
  `ssh -t` to get a terminal.
- An SSH login has none of the Agent's environment (sshd starts it with `PATH`, `HOME` and `LANG` only), so
  `af-aws-exec` reads your Settings profiles through the running Agent: it asks over a socket in your own state directory
  that only your user can open, and no token or address is handed to the SSH shell. Without a running Agent that has a
  Control Plane, the profiles of Settings are not known and a profile needs `--account`, as outside a workspace. An Agent
  that is there but does not answer in time is reported as such, with the reason in the Agent's log, not as "no Control
  Plane".
- It prints the URL and the code in the terminal, after the line "Approve only a code you started yourself just now." and a
  line saying the Console is not asked. Open the URL in the browser on your own computer, check that the code on the page
  is the one printed, and approve. The command then continues; the login is shared with the SSM sessions of the same
  profile.
- The URLs are also links where `TERM` suggests the terminal draws them (OSC 8; only for the URLs the profile's own login may print: its region's device page and its portal):
  the visible text is the URL itself, so it can always be read, copied and compared. A terminal that cannot draw links
  shows the same plain URL. `TERM` is only a hint: if you record the session with a tool that keeps escape sequences, or
  your terminal looks like xterm but does not draw links, set `AF_AWS_EXEC_NO_HYPERLINKS=1` in your shell.
- Nothing opens a browser on your computer. The connection helper only carries the encrypted SSH stream and never reads
  the session.
- `--no-login` still never prompts, and `--login` is the same login as the default here. An agent's own run keeps its
  own path.
- A profile set to [Confirm before use](#confirm-before-use) is still allowed in the Console, never in a terminal, and
  only for a run that belongs to an Agent Fleet session. A direct SSH login has no session, so such a profile exits with
  status 4 there; run it from a session.

## AWS configuration passed to the command

The command gets an AWS config that defines **only the profile you chose** (it hands back the same short-lived
credentials), no credentials file, and no `AWS_ENDPOINT_URL*` overrides.

| The tool inside the command | Result |
|---|---|
| Names no profile, or the same profile | Works. |
| Names a different one (Terraform's `profile = "staging"`, `cdk deploy --profile staging`, `AWS_PROFILE=staging` in a script) | Fails with "The config profile (staging) could not be found", instead of quietly running as that other profile. |
| Replaces `AWS_ACCESS_KEY_ID` (after an `assume-role`, say) | The chosen profile stops resolving there rather than quietly meaning the new account: use the new credentials without `--profile`. |

- **When you see "could not be found"**, remove that profile setting from the tool, or run it under that profile
  (`af-aws-exec --profile staging …`).
- **Do not add `--keep-aws-config` to get past it**: that hands the tool your own `~/.aws` files and endpoint settings
  again, and it would then run as the profile it names. Keep `--keep-aws-config` for tools that need other settings
  from those files.
- If `af-aws-exec` cannot keep that config private (a home directory other users can write to, for example), it gives
  the command an empty AWS config instead, with a warning. The command stays isolated; only a tool naming the same
  profile will not find it.

## Region

The region is selected in this order.

1. The `--region` option
2. The shell environment (`AWS_REGION`, then `AWS_DEFAULT_REGION`)
3. The profile’s region

The command gets it in both `AWS_REGION` and `AWS_DEFAULT_REGION`, and the "running as" line shows it. A stale
`AWS_REGION` in your shell beats the profile's region, so give `--region` for deployments.

## `--account`

`--account <id>` refuses to run unless the profile is that AWS account. Put it in scripts, runbooks and agent
instructions for anything that deploys, so a wrong profile name stops before anything happens. For a profile that is
**not** one of your Settings profiles (one you defined yourself), `--account` is required.
