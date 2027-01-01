---
audience: "anyone who wants to work with AWS from their workspace"
---

# Use AWS SSO

English | [日本語](aws-sso.ja.md)

Register AWS SSO (IAM Identity Center) profiles and log in so agents can run AWS commands with your permissions.

## Overview

| User action | Agent action |
|---|---|
| Register a profile. | Runs commands through `af-aws-exec`. |
| Approve the login. | Requests a login and waits when the login has expired. |

`af-aws-exec` runs a single command with the permissions of the specified profile. Agents already know how to use it, so prompts such as "cdk deploy to staging" are sufficient.

> [!NOTE]
> **Cursor is the only agent that does not know this tool.** When asking Cursor, include the tool and profile explicitly, such as "run it with `af-aws-exec --profile Staging`".

## Register a profile

Open **⚙ Settings → Connections → "AWS profiles"** and select "**Add profile**". Until you have a profile, the page is under "**Add a connection**". Profiles can be added and changed with the workspace stopped; logging in needs it running.

![The "AWS profiles" page of Settings. Three profiles, Production, Staging and Sandbox, each with its login state and Log in, Edit and Delete buttons](../../assets/aws-settings-en-light.webp)

| Field | Value |
|---|---|
| Label | The name shown in the list and passed to commands. |
| start URL | The access portal URL (`https://….awsapps.com/start`). |
| SSO region | The region of the access portal. |
| Account ID, Role name | The target account and role. Both are required for logging in and running commands. |
| Default region | Optional. The region used by default. |

> [!TIP]
> The command profile name replaces any character in the label other than letters, digits, and `. _ @ -` (including spaces) with `-` (for example, `prod app` becomes `prod-app`). Run `af-aws-exec --list` to verify.

### Import from your own ~/.aws/config

If you already use the AWS CLI on your local computer, you can import existing settings. Select "**Import from ~/.aws/config**" below the profile list, then pick the file or paste its contents.

- The preview lists importable profiles alongside those that cannot be imported and why. Only checked entries are registered.
- The file is read locally in the browser; secrets such as access keys are not imported.
- Profiles that shared one login locally are proposed to share one login here as well ([Use several profiles with one login](#use-several-profiles-with-one-login)).

See [AWS profiles reference](../../ref/aws-profiles.md#import-rules) for formats that cannot be imported.

## Use a role in another account

To access another account through a role that trusts your IAM Identity Center sign-in, add a profile with **Type** set to "**Assume a role from another profile**". No long-lived access keys are required.

| Field | Value |
|---|---|
| Source profile | The SSO profile from which the role is assumed. |
| Role ARN | The role to assume (for example, `arn:aws:iam::123456789012:role/deploy`). Determines the target account. |
| External ID, Session name, Duration (seconds) | Optional. Duration ranges from 900 to 3600 seconds. |
| Default region | Optional. Uses the source profile's region when blank. |

- **It uses the source profile's login.** The role profile has no login of its own, and the AWS badge displays the source profile name (for example, "**Follows Staging's login**").
- Invoke it like an SSO profile: `af-aws-exec --profile <name> -- …`.
- The assumed role's trust policy must allow your Identity Center role in the source account (`AWSReservedSSO_<permission set>_…`).

## Log in

Select "**Log in**" on the profile entry to open the login screen.

1. Select "**Log in**" on that screen to display a verification code.
2. Verify the code and select "**Sign in and approve**".
3. On the page that opens, confirm the code matches and approve.

Setup is complete when the entry badge changes to **Signed in**.

You can check login state at any time from the **AWS badge** in the workspace action bar at the top. Selecting it opens the profile list, where you can also log in or log out. An SSO profile entry also offers **Open console** to open the AWS Management Console for that account and role (for eligibility rules, see [AWS badge](../../ref/aws-profiles.md#aws-badge)).

![The AWS badge in the WS bar, opened. Staging is Signed in, Sandbox Renews on use, Production Not signed in](../../assets/aws-badge-en-light.webp)

| Badge | Meaning |
|---|---|
| Signed in | Ready to use. |
| Renews on use | Renewed automatically on next use while the portal session remains active. |
| Not signed in | Login required. |
| Source unavailable | The source profile of a role profile cannot be found. Fix it in Settings. |

A profile assuming a role shows "**Follows Staging's login**" or similar instead of a status.

### When the login expires

A normal login renews automatically on each use while the portal session lasts. Once the portal session ends, the next command prompts you to log in (via the toast described in [Ask an agent](#ask-an-agent)).

Only non-renewable logins display an advance warning: a "**Your AWS login ends at …**" toast appears about 10 to 15 minutes before expiry. Select "**Log in**" to sign in again.

### Log out

Select "**Log out**" on the profile entry or in the AWS badge list. The session ends on AWS as well, and stored credentials in the workspace are deleted. Role profiles that follow the profile are logged out together.

> [!WARNING]
> Do not run `aws sso logout` in a terminal. It logs out every profile, even when `--profile` is specified.

## Use several profiles with one login

Profiles with different accounts or roles often share the same portal (start URL). Grouping them into one **shared sign-in** lets a single login cover all of them.

- **Create a new shared sign-in**: In the profile form, select "**New shared sign-in…**" under **Sign-in** and enter a name and portal URL. For subsequent profiles, select that sign-in from the list.
- **Group existing profiles**: Check the box next to each entry in the list and select "**Share one sign-in**". Naming the shared sign-in after a currently signed-in profile avoids logging in again.

Grouped profiles appear under one heading, where login and logout actions are performed. **Logging out signs out every profile in the shared sign-in.** To detach a profile, choose "**Its own sign-in**" under **Sign-in**. Renaming a sign-in or changing its portal marks the list **Log in again**, requiring a fresh login.

See [AWS profiles reference](../../ref/aws-profiles.md#shared-sign-ins) for naming rules and validation restrictions.

## Ask an agent

Ask in a prompt as usual.

> Show me the S3 buckets in Staging

If the login has expired, a toast reading "**An agent is waiting for an AWS login**" appears at the bottom of the screen, showing the waiting session and command. For `aws`, the toast displays the service and operation when known to the CLI (`aws s3 cp`); other programs show only the executable name and never its arguments.

![The "An agent is waiting for an AWS login" toast. It shows the Production profile, the session that asked and its command (npx cdk deploy), a Log in button, and the time left before the request is withdrawn](../../assets/aws-toast-en-light.webp)

Select "**Log in**" to open the login screen. Once approved, the waiting command resumes; if the request timed out before you approved, the agent retries it.

Each invocation is recorded in the session conversation (without arguments), and all sessions' invocations appear under "**Recent runs**" in Settings.

## Use it yourself

It works the same way from a terminal:

```sh
af-aws-exec --profile Staging -- aws s3 ls
af-aws-exec --list   # List available profiles
```

If the login has expired, the command asks you in the Console, as for an agent. When you are in a terminal that came in over [Workspace SSH](../workspace/ssh.md), you are not at the Console, so it runs the device-code login in that terminal instead:

```
af-aws-exec: SSO login needed. Approve only a code you started yourself just now.
af-aws-exec: this terminal came in over Workspace SSH, so the login runs here and the Agent Fleet Console is not asked (--no-login never prompts)
…
https://device.sso.<region>.amazonaws.com/
…
ABCD-EFGH
```

Open the URL in the browser on your own computer (it is a link in terminals that support them), check that the code on the page is the one printed, and approve. The command then continues, without the Console open. The login is shared with the SSM sessions of the same profile. Approve only a code you started yourself just now. `--no-login` never prompts, and `--login` runs this login in any terminal.

Options, exit statuses, and notes for build tools and SDKs are documented in [af-aws-exec](../../ref/cli/af-aws-exec.md); [Login prompts](../../ref/cli/af-aws-exec.md#login-prompts) says which terminal gets which login.

## Use the same profiles on your own computer

Select "**Export as ~/.aws/config**" below the list to download registered profiles in AWS CLI config format.

- **The download is a fragment to paste into your local `~/.aws/config`.** Replacing the entire file removes your existing profiles.
- Profiles that cannot be exported are listed in the dialog with the reason.

## Use it more safely

- **Turn on "Confirm before use"**: Available in the profile form and recommended for production profiles. When enabled, a session about to use the profile for the first time prompts "**This session wants to use an AWS profile that asks for confirmation**".
  - Selecting "**Allow for this session**" grants access for 8 hours or until the session ends.
  - The card displays the command (`aws` shows the service and operation when the CLI knows them, never the arguments); when shown as a notification, clicking the session name opens that session.
- **Add `--account`**: Aborts without executing anything if the account ID does not match. Include it in deploy runbooks and agent instructions.

  ```sh
  af-aws-exec --profile Production --account 111111111111 -- npx cdk deploy
  ```

## Troubleshooting

### "Unable to locate credentials"

The command ran without a profile. Re-run it using `af-aws-exec --profile <name> -- …`. Do not configure static keys with `aws configure`.

### "The config profile (…) could not be found"

A tool such as Terraform or CDK is requesting a different profile than the one passed to `af-aws-exec`. Remove the tool's own profile override or pass that profile to `--profile`.

### The Log in button is disabled

Verify that both **Account ID** and **Role name** are filled in on the profile.

### A change in Settings does not take effect

Changes reach the workspace within 5 minutes. Selecting "**Log in**" or running `af-aws-exec` applies changes immediately. Already open sessions retain the previous configuration.

## Related

- [Log in to EC2 with SSM](aws-ssm.md)
- [AWS profiles reference](../../ref/aws-profiles.md): detailed rules for import, export, and shared sign-ins
