---
audience: "users checking AWS profile configuration and behavior"
source_of_truth: "the AWS profiles/SSM tab of the Console's Settings, and af-aws-exec in the workspace"
---

# AWS profiles reference

English | [日本語](aws-profiles.ja.md)

This reference describes the profiles in **Settings** → **AWS profiles/SSM**, including login states, import and export, shared sign-ins, and role assumption. For setup and usage, see [Use AWS SSO](../user/integrations/aws-sso.md).

## Login and states

Select **Log in** next to a profile to open the IAM Identity Center login window in the Console. Select **Log in** in that window to generate the sign-in code. The code appears only in that window. The login is available to the profile's SSM sessions and `af-aws-exec` commands.

The button is disabled if the account or role is missing or if two profile labels resolve to the same AWS profile name. See [af-aws-exec](cli/af-aws-exec.md).

| State | Meaning |
|---|---|
| **Signed in** | The profile has a current login. |
| **Renews on use** | The access token has expired. The next use renews it if the portal session is still active. |
| **Not signed in** | The profile has no usable or renewable login. |

### Expiry notifications

The workspace knows when the access token expires (typically after about an hour). It cannot determine the portal session's end time. For a renewable login, the state badge shows no countdown. If the portal session ends, the next command requests a login. See [Ask an agent](../user/integrations/aws-sso.md#ask-an-agent).

When the cached login lacks a refresh token or its sign-in client registration has expired, the Console can use the known expiry. It sends one notification per profile approximately 10–15 minutes before expiry, with a countdown toast titled "Your AWS login ends at {time}". **Log in** opens the same login window.

Signing in again clears the warning. Dismissing the toast hides that expiry in the current tab. Expiry notifications apply only to profiles in the managed block. Use `af-aws-exec --list` to check whether a profile is in that block.

### Logout

Use **Log out** in Settings or in the [AWS badge](#aws-badge) for a profile that is signed in or renews on use. The confirmation lists dependent [assume-role profiles](#assume-role) that will also be signed out. Unrelated profiles stay signed in.

After confirmation, the workspace ends the AWS login and removes the cached login and role credentials. Credentials already issued to a running command stay valid until expiry because AWS cannot revoke them. Stop the command if it must stop using those credentials immediately.

If the access token expired, the workspace tries to renew it before sending the logout request. AWS reporting that the login already ended is treated as a successful logout. The workspace still clears its local login if AWS is unreachable, renewal fails for another reason, AWS rejects logout, or the login cannot renew. The Console reports that result. In these cases, the AWS-side login may remain valid until expiry.

> [!WARNING]
> `aws sso logout` logs out all profiles regardless of `--profile`. Use the Console action to log out an individual profile.

## Import rules

**Import from ~/.aws/config** below the profile list accepts a file or pasted text, even while the workspace is stopped. The browser reads the contents locally and sends only the selected profile settings through the same save operation as the profile form.

### Preview and validation

The preview lists every profile in the file.

| Status | Meaning |
|---|---|
| **Create (SSO)** | The profile has a portal, SSO region, account, and role. Both the `sso_session` format and the older inline `sso_*` format are supported. |
| **Create (assume a role)** | The profile uses `role_arn` and `source_profile` with an eligible SSO source. The source can be in the file or in Settings with the same portal, SSO region, account, and role. |
| **Already registered** | Settings contains the same profile. The import leaves it unchanged. |
| **Not importable** | The preview shows the reason the profile cannot be imported. |

If the source profile is absent from the file, select the source in Settings. The preview identifies it as a manual choice whose match with the local profile was not verified.

The importer rejects profiles with the following conditions.

- Access keys, `credential_process`, `mfa_serial`, `credential_source`, `web_identity_token_file`, or `login_session`
- Multiple authentication methods, including keys inherited from `[DEFAULT]`
- Role assumption from another assume-role profile
- An SSO profile lacking an account or role
- A value that conflicts with its `sso-session` (also rejected by the AWS CLI), or a value Settings cannot represent
- A name already in use or a display name that resolves to the same AWS profile name as another profile

A duplicate section, duplicate key, or key before the first section causes a file-level error with the line number. If the text contains access keys or other secrets, the preview warns and skips those profiles. Import only `~/.aws/config`. Keep `~/.aws/credentials` and any text flagged as secret out of the import and other paste targets.

### Profile and sign-in options

- Clear a profile's selection to skip it. Edit the display name as needed, including for `[default]`, since Settings reserves `default`. Renaming a source preserves its association with the roles that use it.
- Set the role's session duration to 900–3600 seconds.
- If a region is absent, the import uses the SSO region, or the source profile's SSO region for an assumed role. An environment variable may have set the region on the source machine. The preview shows the resulting region for each profile.

The preview proposes a **Sign-in** for each SSO profile to preserve the login grouping of the original file. An entry using `[sso-session <name>]` gets the sign-in `<name>`. Legacy entries with inline `sso_start_url` are grouped by start URL and SSO region. Their sign-in name uses the first component of the portal hostname, such as `d-1234567890` from `https://d-1234567890.awsapps.com/start`.

Changing a proposed name updates the profiles that shared that login locally. Clear the value to give a profile its own sign-in. Names must contain 1–61 letters, digits, or the characters `.`, `_`, `@`, and `-`. The preview explains invalid names and conflicts with a sign-in using another start URL or SSO region, or with a profile that has its own login. Correct the name or clear the profile's selection.

The preview counts one login per new shared sign-in and one per profile with its own sign-in. If the existing sign-ins cannot be read, it reports the error and imports each profile with its own sign-in.

Running the import again with the same choices creates no duplicates. After an interrupted import, reopen the file. The preview identifies profiles already registered and allows the remainder to be imported.

## Export rules

**Export as ~/.aws/config** generates `agent-fleet-aws-profiles.aws-config-fragment.txt` in the browser without sending data. Merge the fragment into the existing `~/.aws/config` manually. The fragment includes SSO profiles and roles assumed from them. Replacing `~/.aws/config` with it would discard settings outside this scope, such as access-key, MFA, and `credential_process` profiles and the existing `[default]` section.

The export dialog lists exclusions and their reasons.

| Exclusion | Condition |
|---|---|
| Reserved name | The profile is named `default`. |
| Normalized name collision | Both profiles are excluded when their display names, such as `prod app` and `prod-app`, resolve to the same profile name. This follows workspace `~/.aws/config` behavior. Rename one profile to resolve the conflict. |
| Incomplete SSO configuration | The profile lacks an account or role. |
| Invalid configuration value | A stored value fails workspace config validation. The same validation prevents a value from inserting another setting or section. |
| Conflicting `sso-session` | The session name would also serve another sign-in, profile, or portal, including a sign-in and profile with the same name or members on different portals. All affected profiles are excluded until the names or portals are resolved. |
| Missing or unsupported role source | The source is excluded, missing, or not an SSO profile. |

A profile with its own sign-in is exported with a dedicated `sso-session` named `af-<name>` and requires a separate login locally. Members of a [shared sign-in](#shared-sign-ins) share `[sso-session af-<sign-in>]` and use one login.

## Shared sign-ins

Profiles that use the same IAM Identity Center portal can share one workspace login, including profiles for different accounts or roles. This is equivalent to using a common `[sso-session]` locally.

### Configuration

Select an option in the profile form under **Sign-in**.

| Sign-in option | Behavior |
|---|---|
| **Its own sign-in** (default) | The profile has a separate login with its own start URL and SSO region. |
| Existing sign-in | The profile uses the selected sign-in's start URL and SSO region. Those fields are inherited. |
| **New shared sign-in…** | Settings creates the sign-in with the specified name, start URL, and SSO region, and adds the profile to it. |

Names accept 1–61 letters, digits, or the characters `.`, `_`, `@`, and `-`. The workspace uses `af-<name>` for the login. If saving fails, follow the message for the applicable condition.

| Condition | Resolution |
|---|---|
| The selected sign-in uses a different start URL or SSO region. | Members use the sign-in's portal. If the portal has changed, update it from the sign-in header. |
| A profile with its own login uses the name. | Choose another sign-in name or rename the profile. |
| A sign-in with the name already exists. | Select it from the list to join it. |

The profile list groups members under a header with the sign-in name, portal, login state, and one set of **Log in** and **Log out** actions. Each member shows its account, role, and region. Member profiles use the login button in the shared header. Profiles with dedicated sign-ins remain separate and have their own login buttons.

### Grouping existing profiles

Select SSO profiles with dedicated sign-ins using the checkboxes in the profile list, then select **Share one sign-in**. The selected profiles must have matching start URLs and SSO regions. The button is disabled with an explanation if they differ.

The dialog proposes the name of a profile that is signed in to retain that login. You can enter a different name. Validation rejects invalid names, names of existing sign-ins on other portals, and names used by unselected profiles with dedicated sign-ins.

Settings uses the same save operation as the profile form for each profile. The first save creates the shared sign-in. If a save fails, the dialog remains open and reports the outcome for each profile, with the reason for any failure. Failed profiles keep their previous sign-in. The retry action moves only the profiles that did not move.

Using a currently signed-in profile's name transfers its login to the shared sign-in. A new name starts signed out and requires one login. A profile that leaves by selecting **Its own sign-in** also requires a separate login.

### Logout and profile changes

- **Log out** in the sign-in header or on a member in the AWS badge signs out all members and dependent assume-role profiles. The confirmation lists the affected profiles.
- **Edit** in the header lets you rename the sign-in or change the portal. Either change signs out all members. Renaming changes the login name. Changing the portal invalidates use of its old tokens. The confirmation explains the change and lists members, which then show **Log in again**.
- **Force re-login** on a member's SSM host discards the shared login and signs out all members.
- Logout also removes a member's pre-join dedicated login when its ownership is known and nothing else uses the name.

### Workspace configuration and import

Profiles on the same portal log in separately when they have dedicated sign-ins or belong to different shared sign-ins. Group membership is explicit. The import proposes groups and lets you edit them before saving. A profile joins an existing sign-in when its name and portal match the proposal.

A local `[sso-session af-<sign-in>]` in `~/.aws/config` prevents the members from being written to the managed block, as with local profile-name conflicts. Check `af-aws-exec --list` for the reason. A cached login is specific to its owner (sign-in or profile) and portal. When either differs, the workspace moves the cached login aside, removes its role credentials, and requests a new login.

## Assume role

When the target role trusts an IAM Identity Center role, configure **Assume a role from another profile** under **Settings** → **AWS profiles/SSM**. Long-lived keys in `~/.aws/credentials` are unnecessary. The target role's trust policy must allow the source account's IAM Identity Center role (`AWSReservedSSO_<permission set>_*`).

| Field | Value |
|---|---|
| **Source profile** (`sourceProfileId`) | Required. Select an SSO profile. A chained role cannot be the source. |
| **Role ARN** (`roleArn`) | Required. Specify `arn:aws:iam::<account>:role/<name>`. The ARN determines the account. |
| **External ID** (`externalId`), **Session name** (`sessionName`), **Duration (seconds)** (`durationSeconds`) | Optional AssumeRole parameters. Duration is 900–3600 seconds because AWS limits role chaining to one hour. |
| **Default region** (`region`) | Optional. If omitted, the source profile's region is used. |

The managed block of `~/.aws/config` contains `role_arn` and `source_profile = <source profile name>` without storing or exporting secrets. `aws --profile <name>`, SDKs, `af-aws-exec`, and SSM hosts can select the profile.

### Login and account checks

The profile shares the source's sign-in and login state. **Log in** signs in to the source. **Log out** asks for confirmation and lists the source and all dependent profiles that will be signed out. The AWS badge shows "Follows {source}'s login" or **Source unavailable** if the source is missing or absent from the managed config. Its login count excludes chained profiles.

`af-aws-exec --profile <name> -- <command>` checks the account AWS reports against the account in the role ARN. The `--account` option is optional. If a login is needed, the Console receives the request under the source profile's name.

### Source profile requirements

- The managed config includes the chained profile only when it includes the source. A conflicting source name in local `~/.aws` files or a conflicting `[DEFAULT]` entry suppresses the chain so it cannot start from local keys. Check `af-aws-exec --list` for the reason.
- A source profile in use cannot be deleted or converted to an assume-role profile.
- Settings export records the source by label. Import adds the chain only if the source exists in Settings or in the same file with the exact label and matching start URL, SSO region, account, and role. Otherwise the chain is skipped.

## AWS badge

The workspace action bar shows the AWS badge while the workspace is running and at least one AWS profile is registered. With exactly one signed-in profile, it shows the profile name. Otherwise it shows a count, such as **1/3**. **Renews on use** counts as signed in. Assume-role profiles are excluded from the count.

| Appearance | Meaning |
|---|---|
| Green | At least one profile is signed in. |
| Plain | No profile is signed in. |
| Amber | A login is about to expire under the [expiry notification rules](#expiry-notifications). The tooltip reads "AWS profiles: a login ends soon". |

### Profile list

Select the badge to view each profile's name, account, role, and [login state](#login-and-states). A known expiry displays **Ends {time}**, in amber when expiry is near. Use **Log in** when signed out or near expiry, and **Log out** when signed in. For a chained profile, those actions use the source login as described in [Assume role](#assume-role).

The list refreshes at workspace startup, when opened, after login or logout, and at a known expiry. **AWS profile settings** opens the settings tab. All signed-in profiles can be used concurrently. Select one per command with `af-aws-exec --profile <name>`. There is no default profile.

### AWS Management Console access

**Open console** appears for SSO profiles with an account ID, role, and HTTPS access portal start URL. The link opens the AWS Management Console for the account and role in a new tab using the portal shortcut (`<start URL>/#/console?account_id=…&role_name=…`). The tooltip shows the portal hostname.

The shortcut uses the browser's portal session and is available regardless of workspace login state. If needed, the portal prompts for sign-in. Profiles that assume a role, lack an account ID or role, or use an IAM Identity Center issuer URL (`https://identitycenter.amazonaws.com/ssoins-…`) do not offer the shortcut.
