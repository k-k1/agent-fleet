---
audience: "anyone who wants agents to work with Jira issues"
source_of_truth: "the jira command in a session (Agent Fleet's wrapper) and the Console's Settings > Connections > \"Jira / Confluence\""
---

# Use Jira

English | [日本語](jira.ja.md)

Connect Jira so agents can read, create, comment on, and transition issues with the `jira` command. No agent needs to log in inside a session.

`jira` runs with the permissions of your connected Jira account. Agents already know how to use it, so no command instructions are needed. An OAuth token is checked on every call and renewed before expiration, so you never have to restart a session for token renewal.

## Prerequisites

Connect Jira in **⚙ Settings → Connections → "Jira / Confluence"**. See [Connect an issue tracker](issue-tracker.md#connect-jira) for the steps.

- Both OAuth and API tokens are supported. API tokens must be classic tokens ("Create API token"); scoped tokens are rejected.
- Only Jira Cloud (`….atlassian.net`) can be connected from Settings. For Jira Data Center, see [Use Jira Data Center](#use-jira-data-center).

## Ask an agent

Ask in a prompt as usual.

> Read PROJ-123 and comment with a proposed fix

> File an issue in PROJ for what we are working on. Its parent is PROJ-100

> Move PROJ-123 to "In Progress" and assign it to me

Agents can run operations such as the following:

| Task | Example |
|---|---|
| Read and find issues | `jira issue view PROJ-1`, `jira issue list -p PROJ` |
| Create an issue | `jira issue create -p PROJ` (parent: `-P PROJ-100`) |
| Add a comment | `jira issue comment add PROJ-1 "…"` |
| Edit or delete a comment | `jira issue comment edit PROJ-1 10001 -b "…"`, `jira issue comment delete PROJ-1 10001` |
| Attach, list, download, or delete attachments | `jira issue attachment add PROJ-1 shot.png`, `jira issue attachment list PROJ-1`, `jira issue attachment download PROJ-1 10010`, `jira issue attachment delete PROJ-1 10010` |
| Transition an issue | `jira issue move PROJ-1 "In Progress"` |
| Assign an issue | `jira issue assign PROJ-1 <user>` |

- **Actions are recorded under your account.** Agents can perform only what your Jira account permits.
- **Comments and descriptions support Markdown.** `code` and **bold** adjacent to Japanese text, lists, and tables render in Jira as written.
- **Find a comment ID** with `jira issue view PROJ-1 --raw` (`.fields.comment.comments[].id`).
- **Editing and deleting comments is scoped.** Agents are instructed to edit or delete only comments they posted in the current session or ones you explicitly specify.
- **Attachments are uploaded as files.** Images are attached to the issue rather than embedded inline in comments or descriptions. Agents are instructed to delete only attachments they added in the current session or ones you explicitly specify.
- **Verify the parent on issues created with one.** Agent Fleet adjusts the call so the parent field is sent whenever possible. If `jira` prints a warning that it could not do so (for example, when `-c` is passed), check the parent on the created issue.

## Use boards, sprints and epics

To work with boards, sprints, and epics, configure the project and board once. Ask an agent and it runs this command for you:

```sh
jira init --project PROJ --board "PROJ board"
```

- Run `jira board list -p PROJ` to look up the exact board name.
- Pass `--force` to overwrite an existing configuration.
- Without this setup, issue commands still work as long as each command passes `-p PROJ`.

A second board requires its own configuration file. The saved connection applies only to configuration files stored under `~/.config/agent-fleet/jira/`.

```sh
jira init -c ~/.config/agent-fleet/jira/other-board.yml --project PROJ --board "Other board"
jira -c ~/.config/agent-fleet/jira/other-board.yml sprint list
```

> [!NOTE]
> With an OAuth connection, the tenant's Atlassian app requires the Jira Software scopes. Without them, the Jira card in Settings → Connections → "Jira / Confluence" shows "**Boards, sprints and epics: not available.**", and those commands and `jira init` fail. Ask a tenant administrator to add the scopes, then reconnect Jira.

## Have agents use the Atlassian MCP tool

Agents normally use `jira` and fall back to an MCP tool only for operations `jira` cannot perform. To make them prefer the MCP tool, add the instruction in **⚙ Settings → "Agent instructions"**:

> For Jira, use the Atlassian MCP tool instead of the `jira` CLI.

Agents that have the connector follow this instruction; others continue using `jira`. An MCP connector must be configured per agent, and when its login expires the session must be restarted.

## Use it yourself

It works the same way from a terminal:

```sh
jira issue list -p PROJ
jira issue view PROJ-1 --comments 5
```

- `jira init` never prompts for a token.
- Running with `--debug` does not use the saved connection so debug output cannot expose credentials.

## Troubleshooting

### "the Jira connection is unusable"

The connection has expired or been revoked. Reconnect Jira in **⚙ Settings → Connections → "Jira / Confluence"**.

### Creating an issue exited with status 3

The issue exists; only its description failed to save. **Do not create the issue again.** Set the description with `jira issue edit PROJ-1 --no-input -b "…"`. The same applies when `issue edit -b` exits with status 3: all other field changes were applied.

### A write exited with status 124

Jira did not respond in time and the command was stopped. In non-interactive runs (such as an agent session), writes time out after about 2 minutes. Check Jira to see whether the issue or comment was created before running it again.

- For `issue create`, issues created with the same summary in the last 15 minutes are printed under "possible matches".
- Read commands are automatically retried up to twice after a connection drop; write commands are never retried.

### "this config has no issue types"

`jira` could not fetch the project's issue types needed by `jira issue create`. Run `jira init` as instructed in the printed hint.

### Assigning someone asks for a project

Looking up an assignee requires a project. Pass `-p PROJ`, or run `jira init --project PROJ --board "PROJ board"`. `jira issue assign PROJ-1 <user>` infers the project from the issue key.

### Boards, sprints or epics fail with an authorization error

The OAuth connection lacks Jira Software scopes. Ask your tenant administrator to add them as noted in [the note above](#use-boards-sprints-and-epics). In this state, links printed by `jira` point to `api.atlassian.com` instead of your site.

### Use Jira Data Center

It cannot be connected from Settings. Configure it yourself using `jira init` with your own `--server`, your own config file, or `JIRA_API_TOKEN`. `jira` then uses your configuration instead of the saved connection.

## Related

- [Connect an issue tracker](issue-tracker.md): the Jira connection and the Issue tracker view list
- [Use Confluence](confluence.md): Confluence pages over the same connection
