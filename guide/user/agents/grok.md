---
audience: "anyone who wants to run Grok Build in sessions"
source_of_truth: "the Grok Build page in the Console's Settings > Agents, the session launch dialog, and Agent usage"
---

# Connect Grok Build

English | [日本語](grok.ja.md)

Use your Cursor account to authorize Grok Build (`grok`). Grok Build and Cursor each keep their own sign-in. To use both, sign in on each agent's page.

## Connect

1. Start your workspace and open **⚙Settings → Agents → Grok Build**.
2. If Grok Build needs to be installed, select **Install Grok Build** and wait until the installation finishes.
3. Select **Sign in to Grok Build** under **Sign-in**.
4. Open the approval link and authorize the sign-in in your browser. The card changes to **Connected** when approval completes.

To renew the sign-in, select **Re-authenticate** on the Grok Build card. Agent Fleet keeps the current connection until the new sign-in succeeds.

## Start a session

Select **Grok Build** when starting a session. The model list is fetched from Grok Build, and a session launched on the default uses `grok-4.7`. Select a specific model at launch to use it for that session.

Grok Build defaults to **Managed**. Choose **Terminal (CLI)** in the launch details to work directly in the Grok Build terminal. Both execution methods support stopping and resuming a conversation. A stopped Terminal (CLI) session keeps its history available in the mirror. Resume a Managed session to load its history into the mirror. See [Start a session](../sessions/start.md#choose-the-execution-method).

## Update

When the installed version differs from the pinned version, **⚙Settings → Agents → Grok Build** shows both versions and "**Update Grok Build**".

- The installed version remains active until you press "**Update Grok Build**".
- Your sign-in is kept.
- Running Grok Build sessions use the previous version until they are restarted.
- No update is offered when Grok Build does not report a version that can be compared.

## Instructions, skills, and tools

- **Agent instructions** writes your instructions into `~/.grok/AGENTS.md`. See [Write down how you work, once](instructions.md).
- Grok Build reads personal skills from `~/.grok/skills/` and project skills from `.grok/skills/`.
- MCP servers enabled for Grok Build sessions are added to `~/.grok/config.toml`. The repository's MCP panel marks Grok Build project configuration as unverified. See [Add an MCP server to your sessions](../integrations/mcp-servers.md).
- Enable **RTK (token savings)** in **⚙Settings → Agents → Grok Build** to add an instruction asking Grok Build to use RTK for new sessions.

## Check usage

Managed and Terminal (CLI) sessions report turn tokens in **⚙Settings → Agent usage**. Use the Cursor account dashboard for plan and billing information. See [Check prices and usage](usage.md#grok-build-token-tracking).

## Troubleshooting

- If the installation fails, check the workspace network connection and retry in **⚙Settings → Agents → Grok Build**.
- If Grok Build is missing from the list, check that the workspace is running and that your agent settings and organization policy allow Grok Build.
