---
audience: "anyone who wants to work with Google Cloud from the workspace"
---

# Use Google Cloud

English | [日本語](gcloud.ja.md)

Register a Google Cloud profile and log in so agents can run `gcloud`, `kubectl`, Terraform, and other commands with your Google account's permissions.

## Overview

| User action | Agent action |
|---|---|
| Register a profile. | Runs commands through `af-gcloud-exec`. |
| Log in in the Console. | Requests a login and waits when a login is needed. |

`af-gcloud-exec` runs a single command using a short-lived token for the specified profile. Agents already know how to use it, so prompts such as "list the Cloud Run services in staging" are sufficient.

> [!NOTE]
> **Cursor is the only agent that does not know this tool.** When asking Cursor, include the tool and arguments explicitly, such as "run it with `af-gcloud-exec --profile staging --project acme-shop-staging`".

## Register a profile

Open **⚙ Settings → Connections → "Google Cloud"** and select "**Add profile**". Until you have a profile, the page is under "**Add a connection**". Profiles can be added and changed with the workspace stopped; logging in needs it running.

![The "Google Cloud" page of Settings. Three profiles, prod, staging and analytics, each with its project, account and region, and Log in, Edit and Delete buttons](../../assets/gcp-settings-en-light.webp)

| Field | Value |
|---|---|
| Label | The name shown in the list. The command profile name is generated from it and shown beside it. |
| Login method | A Google account (including Google Workspace and Cloud Identity accounts). |
| Project | The default target project ID for commands (not the project number). |
| Quota project | Optional. The project billed for API quota. Defaults to the project when blank. |
| Account | Optional. The Google account allowed to log in; any other account is refused. When blank, you pick at login. |
| Impersonate service account | Optional. Commands act as this service account through the signed-in account. |
| Region, Zone | Optional. |

- **Service-account keys are not accepted.** To act as a service account, configure impersonation. Your account needs the Service Account Token Creator role on that service account.
- Some APIs require a quota project when using a personal account. Your account needs permission to use services in the quota project.
- Changes reach the workspace within about 5 minutes, or immediately when `af-gcloud-exec` runs.
- Changing the account, renaming the label so the command name changes, or deleting and recreating the profile resets the selected account. If that account is not logged in yet, the next run prompts for a login.

> [!TIP]
> The command profile name reduces the label to lowercase letters, digits, and `-` (for example, `Prod App` becomes `prod-app`). When two labels produce the same name (`Prod` and `prod`), **neither** can be used. The entry displays a warning; rename one of them. You can also check with `af-gcloud-exec --list`.

### Import from your own gcloud configurations

If you already use gcloud locally, import configurations using "**Import from gcloud configurations**" below the profile list and pick `config_<name>` files in `~/.config/gcloud/configurations`. For a single configuration, you can paste its contents and provide a name.

- The preview marks each configuration as "**Create**", "**Already registered**", or "**Not importable**" (with the reason). Only checked entries are registered.
- The configuration name becomes the label and can be edited before importing.
- Files are read locally in the browser and never sent; gcloud credentials and key files are not read.
- Importing does not log you in. Select "**Log in**" on each profile.

| Carried over | Not importable |
|---|---|
| `core/project`, `core/account`, `billing/quota_project`, `compute/region`, `compute/zone`, and a single `auth/impersonate_service_account` | Missing project, a service account as `core/account`, a delegation chain of service accounts, other `auth/` settings (such as credential files), proxy or API endpoint overrides, or a universe domain |

Importing a configuration without those settings would target a different environment than on your local machine, so such entries are excluded with a reason.

## Log in

Select "**Log in**" on the profile entry to open the login window.

1. Select "**Log in**" in the window to start the login flow.
2. Select "**Open Google sign-in**": Google's sign-in page opens in a new tab (always on `accounts.google.com`). Sign in.
3. Paste the verification code Google displays into "**Verification code**" in the same window and select "**Submit code**".

Setup is complete when the window reads "**Logged in.**" and the entry shows "**Logged in as …**".

> [!WARNING]
> **Paste a code only into a login you started yourself, just now.** Nothing proves who initiated a login. Never paste a code into a field, terminal, or chat message presented by someone else (including an agent).

- If the workspace already holds a login for that account, the login completes immediately without a sign-in page.
- A login not finished within 15 minutes stops. Select "**Start again**" to begin a new one.
- Selecting "**Log in**" again in another window cancels the earlier login and invalidates its code.
- Logins are stored in the workspace's own gcloud, separate from the `gcloud` you run in a terminal. Logging in to one does not log in the other.

### The Google Cloud badge in the WS bar

While the workspace is running and has at least one profile, a Google Cloud badge appears in the workspace action bar at the top of the screen. Select it to open the profile list, where you can also log in or log out.

![The Google Cloud badge in the WS bar, opened. staging is logged in; analytics and prod are not logged in](../../assets/gcp-badge-en-light.webp)

| Badge display | Meaning |
|---|---|
| Profile name (green) | Exactly one profile is logged in. |
| Count such as "1/3" (green) | One of three profiles is logged in. |
| Count such as "0/3" (outline, no fill) | No profile is logged in. |
| Amber | An agent is waiting for a login. Its entry says "**An agent is waiting for this login**". |

There is no default profile. All logged-in profiles are usable concurrently, and each command specifies one. "**Google Cloud settings**" at the bottom of the list opens that page of Settings.

> [!NOTE]
> "**Logged in**" indicates a login is stored in the workspace. The workspace does not validate it with Google, so a login revoked on Google's side still reads "**Logged in**". If a command is refused, select "**Log in again**".

### Log in again

"**Log in again**" forces a fresh sign-in without reusing the stored login. Use it when you know the login was revoked.

Google rejects a stored login when it is revoked or when your organization requires periodic re-authentication. The workspace **cannot warn you in advance**; the next command requests a login (via the toast in [Ask an agent](#ask-an-agent)).

However, commands continue to succeed until an already issued token has less than 10 minutes left, so the login prompt can appear up to about 50 minutes after the login ended.

### Log out

Select "**Log out**" on the profile entry or in the badge list.

- Logins are tracked per Google account. **All profiles sharing the same account are logged out together.** The confirmation dialog lists them.
- Your Google sign-in in the browser and `gcloud` on other machines are unaffected.
- Tokens already handed to running commands remain valid until expiry (at most 1 hour).
- Any in-progress login waiting for a code on those profiles' login windows is also stopped.

## Ask an agent

Ask in a prompt as usual.

> List the pods in the staging GKE cluster

When a login is required, a toast reading "**An agent is waiting for a Google Cloud login**" appears at the bottom of the screen, showing the profile, waiting session, and command.

![The toast "An agent is waiting for a Google Cloud login": the prod profile with its project and account, the session and command that asked (terraform), a Log in button, and the time left before the request is withdrawn](../../assets/gcp-toast-en-light.webp)

Select "**Log in**" to open the login window.

- The agent's command waits about 90 seconds and continues if the login finishes in time.
- Otherwise, the command exits with status 3. Log in, tell the agent you finished, and it retries the command.
- To decline, select "**Cancel the request**" in the login window. Selecting "**Close**" or dismissing the toast leaves the request open.
- Logging in from the profile entry in Settings or from the badge list also settles the waiting request.

For `gcloud`, the toast and run log display the command known to the SDK (`gcloud compute instances list`); for other programs, only the executable name appears. Arguments such as `--filter` values are never shown.

Each invocation is recorded in the session conversation (without arguments), and all sessions' runs appear under "**Recent runs**" on the "Google Cloud" page of Settings.

## Use it yourself

It works the same way from a terminal:

```sh
af-gcloud-exec --list   # List available profiles
af-gcloud-exec --profile staging --project acme-shop-staging -- gcloud run services list
```

- Pass the profile's project to `--project`; any other project is refused.
- In a workspace terminal, a needed login is requested in the Console and waited on for up to 10 minutes. Pass `--login` to log in directly in that terminal.
- The first run downloads the Google Cloud SDK (about 85 MB) into your home directory. Running bare `gcloud` in a terminal uses your own login, not the profile.

Options, exit statuses, and notes for `kubectl`, Terraform, `bq`, and client libraries are documented in [af-gcloud-exec](../../ref/cli/af-gcloud-exec.md).

## Troubleshooting

### A command exits with status 3

Exit status 3 indicates a login issue when `af-gcloud-exec` prints a login-related message like those below. If there is no such message, status 3 is the wrapped command's own exit status. Check that command's error output.

| Message | Resolution |
|---|---|
| `the login was requested in the Agent Fleet Console and is waiting …` | Log in from the toast or Settings, then re-run the command. |
| `the login request was cancelled in the Agent Fleet Console` | The request was cancelled. Log in from Settings if needed. |
| `the token of profile … has ended and could not be renewed, so the command was stopped: …` with a reason that calls for a new login | Run the terminal command shown in the message, or log in from the Console if no command is shown. |
| `Google Cloud login required … log in from a terminal with:` | The Console could not be reached (`--no-login` or outside a workspace). Run the printed command in your own terminal. |

### "is for project X, not Y"

The profile belongs to a different project. Check the project and account with `af-gcloud-exec --list` and pick the matching profile.

### "gcloud could not mint a token"

This is not a login issue. The cause is a missing permission (including on the impersonated service account), a disabled API, or a network error; the message specifies which.

### "no Google Cloud profile" or "not exported"

No usable profile exists with that name. Add it in Settings or resolve the warning shown on the entry.

### A long `terraform apply` fails partway

Terraform retains the token it started with and fails when that token expires (after at most about 1 hour). Split the work into shorter runs; see [af-gcloud-exec](../../ref/cli/af-gcloud-exec.md#token-lifetime).

### The login does not finish on a Compute Engine VM

On a workspace running directly on a Google Cloud VM, gcloud asks whether to use a personal account on that VM. The Console login cannot answer that prompt, so log in from a workspace terminal:

```sh
af-gcloud-exec --profile <name> --project <project-id> --login -- true
```

Open the printed URL in your browser, sign in, and paste the verification code from the page into **that** terminal.

## Related

- [af-gcloud-exec](../../ref/cli/af-gcloud-exec.md): options, exit statuses, supported tools, and error messages
- [Use AWS SSO](aws-sso.md)
