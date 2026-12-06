---
audience: "anyone checking exactly how SSM hosts behave"
source_of_truth: "the SSM hosts of Settings > AWS profiles/SSM, the SSM screen of Start, and the SSM session in the workspace"
---

# SSM reference

English | [日本語](aws-ssm.ja.md)

This reference covers host configuration, region selection, connection behavior, AWS search, and SSH config import. For setup and usage, see [Log in to EC2 with SSM](../user/integrations/aws-ssm.md).

## Hosts

| Field | Behavior |
|---|---|
| Profile to use | Required. Hosts reference profiles by internal ID. If a profile is deleted and registered again, select it again in the host settings. |
| Alias | Required. Hosts can share an alias. The session name then includes the profile name or, if absent, the account ID in parentheses. |
| Instance ID | Required. |
| Region | Optional. See [Region](#region) for the selection order. |
| run-as document | Optional. Agent Fleet passes the value to `aws ssm start-session --document-name`. Leave it empty to use the default Session Manager shell. |
| Terminal color | Defaults to **Auto**, which assigns a color per host. Changes apply to newly created sessions. |

- An edited host applies to the sessions you open from then on. Sessions already open keep their host.
- A profile in use by a host cannot be deleted. The error identifies the host.
- An SSO profile used as the source for role assumption cannot be deleted or converted to an assume-role profile.
- When a host references a deleted profile, it displays "Deleted profile". Edit the host and select another profile.

## Region

The region a session connects to is the first of these that is set:

1. The host's region
2. The profile's default region
3. For a profile that assumes a role from another profile, the source profile's default region
4. The SSO region of the SSO profile (for a role profile, of its source)

Profiles written to `~/.aws/config` resolve their region in the same order, so `aws`, an SDK and an SSM session reach
the same region.

## Connection behavior

- The terminal first checks the login with `aws sts get-caller-identity` and, when you are not logged in, starts a
  device-code login. The code appears on the "SSM login" screen. For a profile that assumes a role, the login is the
  source profile's.
- **Force re-login** (for a stopped session, **Re-login and resume**) discards the profile's login and then logs in.
- **Cancel** on the "SSM login" screen moves a session you just created to the trash. A stopped session you were
  reopening stays, stopped.
- **Resume** on a stopped SSM session checks the login again from the start.

Before connecting, the terminal prints the identity configured in Settings. This display does not verify the identity with AWS. The terminal omits empty fields, adds `via <source profile>` for an assume-role profile, and adds `sign-in <name>` for a shared sign-in.

```text
[Agent Fleet] AWS profile <name> (identity from Settings, not confirmed) · account … · role … · region … · target …
```

## AWS instance search

**Search AWS** on the SSM screen of Start runs `aws ssm describe-instance-information` with the chosen profile.

- The results are limited to online EC2 instances (`i-…`). The search excludes on-premises managed nodes (`mi-…`).
- The name is the instance's EC2 Name tag. When the role lacks `ec2:DescribeInstances`, instances are listed without
  a name.
- Without `ssm:DescribeInstanceInformation` the screen says "You don't have permission to search AWS instances".
- With two or more profiles you choose the one to search with; with one, that profile is used. A host you
  **Register** connects with that profile too.
- The search uses the saved login. If it has expired, connect to a registered host to log in again.
- The search times out after 25 seconds. Other AWS errors appear as "AWS search failed".
- A host made with **Register** takes the Name tag as its alias, or the computer name, or else the instance ID. Its
  region is empty (the profile's default), and so is its run-as document.
- Agent Fleet does not keep the search results.

## ssh config import

Select **Import from ~/.ssh/config** next to the profile import to create SSM hosts from SSH configuration.

The original SSH entry opens an SSH session through an SSM tunnel using
`ProxyCommand aws ssm start-session … --document-name AWS-StartSSHSession`. The imported host opens a Session Manager
shell directly with `aws ssm start-session`. The preview lists SSH settings that the import omits, including
`User`, `IdentityFile`, `Port`, and forwarding settings.

The browser reads the file locally. Agent Fleet skips execution, display, transmission, and storage of `ProxyCommand`. It saves only the alias, instance ID, AWS profile, and region of selected entries, using the same operation as manual host creation.

### Supported syntax

The importer accepts a single static form.

- A `Host` with **one literal hostname**
- A `ProxyCommand` of `aws ssm start-session` (optionally wrapped as `sh -c "…"`)
- Only these options, each at most once:
  - `--target`: an instance ID (`i-…` / `mi-…`), or `%h`. `%h` is the entry's `HostName`, or the `Host` name itself
    when there is no `HostName`, and it must be an instance ID
  - `--document-name AWS-StartSSHSession`
  - `--parameters portNumber=%p` (or `portNumber=22`)
  - `--profile`
  - `--region`

Everything else cannot be imported, with a reason: other documents (port forwarding, custom), other options, other `%`
tokens, shell syntax (`;`, `|`, `$(…)`, quoting beyond the whole word), `ProxyJump`, `CanonicalizeHostname`, wildcards
(`*`, `?`), negations (`!`), `Match` and `Include`.

### Overlapping Host blocks

OpenSSH uses the **first** value it finds for each keyword across every block that applies to a name, so the blocks
are not independent. A host can be imported only if its `ProxyCommand` (and its `HostName`, when `%h` needs it) is the
first value and comes from **a block that names the host exactly**. A value inherited from `Host *` or an earlier
pattern, or one that follows a `Match` that sets such a keyword or any `Include` (its text is not in what you pasted),
is refused. To import such a host, paste the included files' text above it and write its entry out in full.

### Profile and alias

- The **AWS profile** is the Settings profile whose AWS name equals the command's `--profile`. When there is no
  `--profile`, or none matches, choose a profile in the row.
- An alias may use letters, digits and `. _ @ -`, up to 64 characters.
- Rows that already exist (same alias and instance) show as **Already registered**. An alias already used for
  another instance is refused.
- A file can hold at most 500 entries.
- Text that looks like an access key or token is warned about and not used.
- Select **Import** to create the selected hosts. If the current host list cannot be read, the import sends nothing.
