---
audience: "People who want to take their settings to another environment or account"
source_of_truth: "The Console's Settings > Export / import"
---

# Export and import your settings

English | [日本語](export-import.ja.md)

Put your settings into one file, and import it into another Agent Fleet or another account.

## Migration workflow

1. Download the parts you pick as `af-settings-<date>-<time>.json`.
2. Pick the file where you moved to. Each difference from what is there is shown, and only what you tick changes.
3. Sign in again at the destination to reconnect services the file does not hold.

## What the file holds

| Part | Contents |
|---|---|
| Personal settings | Display, keyboard, notifications, agent defaults and so on |
| Learned replies and prompt history | Text you once sent. **Not ticked** unless you choose it. |
| AWS profiles | Profiles and SSM hosts |
| Google Cloud profiles | Profiles |
| Agent instructions | The text, its switch and where it is delivered |
| Workspace settings | Toolchains, time zone, start and update choices, preview |
| Notification choices | What is switched off for push. Never a browser's push address. |

**Connections are not in it.** Git, agent and AWS tokens and API keys, and Google logins: log in again where you moved to.
Projects and the Assistant's sources are not in it either.

A scan leaves out a field that looks like a secret, and the screen names what it left out. A scan does not find
everything: **read the file before you give it to anyone**.

The workspace reads and scans what goes into the file, cloud profiles included, so start it before you download: while it is stopped the file holds no cloud profile, and the screen names what was
left out. A part
that could not be read or checked is named, in the file and on the screen, and is not written as empty. A cloud profile
or host the scan flags is left out whole and named by its place in the list, with the rows that depend on it.

## Download

1. Open **⚙ Settings → Export / import**.
2. Under **Export**, tick the parts to include.
3. Press **Export**, and the file downloads.

## Compare and change

1. Open **Import** on the same tab and pick a file, or press **Compare** on one of the automatic copies.
2. Read the differences. Ordinary settings are ticked. Settings that cost money or take effect later are not.
   Settings only you can change, and the agent instructions, are listed apart and each needs its own tick.
3. Press **Change the ticked ones**, and confirm.

A file is never applied as a whole, and nothing in it is trusted: the workspace checks every value again, and that each
present value is still the one you saw. If one differs, nothing is written and the differences are shown again. Before
it writes, it keeps a copy of the present settings and instructions; if it cannot, it writes nothing.

| Part | What happens |
|---|---|
| Personal settings and agent instructions | The ticked differences are written. The workspace must be running. |
| Learned replies and prompt history | Only what you do not have is added; nothing is replaced. The workspace must be running. |
| AWS profiles and SSM hosts | Only added; one with the same name or the same host is left. Works while the workspace is stopped. |
| AWS profiles that assume a role | Added only when the source profile, with the same label and sign-in, exists or is in the same file |
| Google Cloud profiles | Only added; one with the same label is left, one without a label or a project is skipped |
| Workspace settings and notification choices | Shown beside the present ones with a link. You change them there. |

**Never brought back from a file:** skipping permission prompts, and the Assistant's approvals, sources, session
extracts, unasked messages and pause. Hidden models, launch templates and other settings the screen cannot check, and
model routes that need a connection or an AWS profile, are listed as not brought back.

## Automatic copies

Your workspace keeps copies of your personal settings and agent instructions by itself, in
`~/.config/agent-fleet/settings-backup/`, with no browser open. Recreate and Clean home keep the folder.
**Settings → Export / import → Automatic copies** lists them while the workspace is running.

| A copy is made | How many stay |
|---|---|
| Just before the first change after an hour without one | The last 50 |
| Before an import or a restore that changes the personal settings or the instructions | The last 20 |

- Learned replies and prompt history are not in a copy, and saving them makes none.
- Nor are connections, tokens, keys, MCP servers, the CLIs' own settings, workspace settings, cloud profiles or the theme of one browser. Each file names these kinds.
- A preference that has no item in Settings (launch templates, for example) is not in a copy either. Each file names the ones it left out.
- A field that a scan for secrets flags is left out. A scan does not find everything, so treat the files as private.
- If a copy cannot be made before an import or a restore (for example the disk is full), nothing is written. A change in Settings is still saved, and the list says that the copy failed.

**Compare** on a copy opens it on the screen above.

## Move from your own computer's settings

When you move from your own computer rather than another Agent Fleet, each page reads the file directly.

| Your file | Where to read it |
|---|---|
| `~/.aws/config` | The AWS profiles page (**Import from ~/.aws/config** on this tab opens it too). [Use AWS SSO](../integrations/aws-sso.md#import-from-your-own-awsconfig) |
| `~/.config/gcloud/configurations/config_<name>` | The Google Cloud page. [Use Google Cloud](../integrations/gcloud.md#import-from-your-own-gcloud-configurations) |

## Troubleshooting

### "AWS profiles: the current profiles could not be read, so nothing was added"

Your current AWS profiles could not be read, so nothing AWS was added: carrying on without them would duplicate every
one. Try again.

### "This is not a settings export file" or "This file's format version is unknown to this Console"

The file was not made by Export, or it was made by a newer Agent Fleet. Import it into an Agent Fleet of the same
version as the one that exported it, or newer.

### Parts are missing from the downloaded file

The screen names them under the button. Start the workspace and download again.

### "This workspace is older than the screen"

Restart the workspace, then try again.

## Related

- [Use AWS SSO](../integrations/aws-sso.md)
- [Use Google Cloud](../integrations/gcloud.md)
- [Log in to EC2 with SSM](../integrations/aws-ssm.md)
