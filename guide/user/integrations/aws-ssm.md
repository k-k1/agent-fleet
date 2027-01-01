---
audience: "anyone who wants to log in to an EC2 host from their workspace"
source_of_truth: "the SSM hosts page of the Console's Settings, and the SSM screen of Start"
---

# Log in to EC2 with SSM

English | [日本語](aws-ssm.ja.md)

Use AWS SSM Session Manager to log in to an EC2 host from a terminal in your browser without SSH keys or open ports.

An SSM session is a user-only terminal. Agents do not drive SSM sessions, and other sessions cannot send messages to them.

## Prerequisites

A host connects using the login of an AWS profile. Register at least one profile first in [Use AWS SSO](aws-sso.md); Start displays no SSM entry until a profile exists.

The login is shared with `af-aws-exec`. Once you sign in with a profile for either, the other works without signing in again.

## Register a host

Open **⚙ Settings → Connections → "SSM hosts"** and select "**Add host**". Until you have a host, the page is under "**Add a connection**". It works with the workspace stopped.

![The "SSM hosts (per instance)" section of Settings. Three hosts, web-01, batch-01 and prod-web-01, each with its instance, region, document, profile and terminal color, and Edit and Delete buttons](../../assets/ssm-hosts-en-light.webp)

| Field | Value |
|---|---|
| Profile to use | The profile used to log in when connecting to this host. |
| Alias | The name of the host listed under Start. |
| Instance ID | The EC2 instance ID (`i-…`). |
| Region | Optional. When blank, uses the profile's default region. |
| run-as document | Optional. Specify only when the session must open with a particular Session Manager document. |

You can assign a **Terminal color** to a registered host—for example, red for production hosts—so terminals are easy to distinguish at a glance. The color applies to sessions opened afterward.

### Find a host on AWS and register it

If you do not know the instance ID, look it up on the SSM screen of Start.

1. Select "**Search AWS**". If you have two or more profiles, pick one first under **Online instances on AWS**.
2. Currently online instances appear. Filter by name, instance ID, host name, or IP.
3. Select "**Register**" on the instance you want to add.

The registered host connects with the profile used for the search. The instance's Name tag, if present, becomes the alias, and the region defaults to the profile's default region. Edit the host in Settings to change either value.

### Import from ~/.ssh/config

Hosts reached over SSM through your SSH config can be registered using "**Import from ~/.ssh/config**". Pick a file or paste its contents; the preview lists importable hosts alongside those that cannot be imported and why.

> [!WARNING]
> **The connection method changes.** SSH config opens SSH through an SSM tunnel, whereas a host registered here opens a Session Manager shell directly. SSH settings such as user, key, port, and forwarding are not carried over.

The file is read locally in the browser and `ProxyCommand` is never executed. See [SSM reference](../../ref/aws-ssm.md#ssh-config-import) for supported syntax.

## Connect

1. Select "**Start**" in the workspace action bar and choose "**SSM — log in to another host**".
2. Select a host card to connect immediately.

![The SSM screen of Start. The registered hosts as cards, then the "Force re-login" checkbox, and search results for online instances on AWS with Register buttons](../../assets/ssm-start-en-light.webp)

With nine or more hosts, only the six most used appear as cards; select any other host from the list and choose "**Connect**". The search box filters by alias or instance ID.

Connecting opens the "**SSM login**" screen. If you are already logged in, it switches directly to the terminal. A verification code appears only when login is required:

1. Verify the code and select "**Sign in and approve**".
2. On the page that opens, confirm the code matches and approve.

Once approved, the host's terminal opens. Right before connecting, one line displays the profile and target host being used.

> [!WARNING]
> Approve only codes for logins you initiated yourself. Never approve an unrecognized code.

### From a terminal

In any terminal of the workspace (a shell session, or a Workspace SSH terminal), `af-ssm` opens the same host without the Console screen:

```sh
af-ssm --list     # your registered hosts
af-ssm web        # a Session Manager shell on the host with the alias "web"
```

It runs `af-aws-exec` with the host's profile, region and run-as document, so the login is the one the Console's SSM sessions use. At a Workspace SSH terminal a missing login is done in that terminal: approve only a code you started yourself just now. See [af-ssm](../../ref/cli/af-ssm.md).

## Edit and delete

To change a host or profile, use "**Edit**" on that entry. Deleting and re-registering creates a distinct host entry.

- Editing a host affects sessions opened afterward; already open sessions keep their existing target.
- A profile referenced by a host cannot be deleted. Edit the host to pick another profile or delete the host first.

A stopped SSM session reopens with "**Resume**" in the list, or "**Re-login and resume**" to sign in again first.

When finished with an SSM session, "**Delete**" in the list moves it to the trash ([Clear away finished sessions](../sessions/cleanup.md#archive-and-restore)).

## Troubleshooting

### Start has no SSM entry

No AWS profile is registered yet. Register one in [Use AWS SSO](aws-sso.md).

### "Search AWS" fails with a permission error

The profile's role lacks `ssm:DescribeInstanceInformation`. Ask your AWS administrator to grant it. Missing instance names indicate the role lacks `ec2:DescribeInstances` (search itself still works).

### "Search AWS" fails with another error

The profile's login may have expired. Connect once to a registered host to log in, then search again.

### Re-login is needed

If you cannot connect even though the login has not expired, or want to switch roles, check "**Force re-login**" before connecting. This discards the profile's stored login and signs in again. For a stopped session, use "**Re-login and resume**".

### A host entry says "Deleted profile"

The profile the host referenced no longer exists. Edit the host and select a valid profile.

## Related

- [Use AWS SSO](aws-sso.md): registering profiles and logging in
- [SSM reference](../../ref/aws-ssm.md): region selection and import rules
- [af-aws-exec](../../ref/cli/af-aws-exec.md): running AWS commands with the same profiles
- [af-ssm](../../ref/cli/af-ssm.md): listing and opening these hosts from a terminal
