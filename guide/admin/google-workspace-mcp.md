---
audience: "Tenant administrators who distribute Google Workspace to members and must meet Google's terms for AI tools"
source_of_truth: "Google's Workspace AI Tools Addendum and Google's Workspace MCP setup pages (current text); the Console's Tenant settings → \"Operations\" → \"MCP distribution\" → \"Google Workspace preset\""
---

# Use Google Workspace with agents: what Google requires of you

English | [日本語](google-workspace-mcp.ja.md)

Google allows AI agents to reach Workspace data only through its MCP servers or its command line tool, and attaches terms to that access.
This page says what that means when your tenant distributes Google Workspace to members, and what you set up and decide.
The steps to distribute it are in [Distribute an MCP server to everyone](mcp-distribute.md#distribute-google-workspace).

> [!IMPORTANT]
> This page is Agent Fleet's understanding of Google's terms. It is not legal advice and it is not settled.
> Read the current text yourself before you rely on a clause: the
> [Workspace AI Tools Addendum](https://workspace.google.com/terms/ai-tools/) (the page showed "Last modified: November 24, 2026" when this page was written).

## How it works

| Who | What carries the obligation |
|---|---|
| The tenant that owns the Google Cloud project and its agent-flagged OAuth client | The Addendum's "you": the party that uses the Google APIs under Google's API terms. For the preset, that is your tenant. For a server a member registers with their own client, it is that member |
| Agent Fleet | The Addendum's "AI Harness": the software layer that deploys agents, invokes tools and orchestrates tasks. Agent Fleet gives you this guide and keeps its own stores clean. It does not run a retention or purge system |
| Members | Their transcripts are their own record of tasks they asked for |

Clause 4 of the Addendum puts the risk of a third-party tool, including one run through a third-party AI Harness, on the customer, not on Google.

## Set up the Google Cloud project

The setup follows [Google's Workspace MCP setup guide](https://developers.google.com/workspace/guides/configure-mcp-servers). Check that page for the current list.

1. **Enable each product's MCP service** for every service you distribute: for example `gmailmcp.googleapis.com`, `drivemcp.googleapis.com`, `docsmcp.googleapis.com`, `sheetsmcp.googleapis.com`, `slidesmcp.googleapis.com`, `calendarmcp.googleapis.com`, `chatmcp.googleapis.com` and `tasksmcp.googleapis.com`. People uses `people.googleapis.com`
2. **Enable the product's own API** where Google lists one (`gmail.googleapis.com`, `drive.googleapis.com` and so on). **Slides needs `slides.googleapis.com`**: in a live run Docs, Sheets, Chat and Tasks worked with the MCP service alone, and Slides did not
3. **Create a Web application OAuth client and select "Use this client for an AI-powered agent".** An existing client that also serves non-agent features needs a separate new one
4. **Allow the hosts** if outbound traffic is restricted: each service's host and `accounts.google.com`, as in [Distribute an MCP server to everyone](mcp-distribute.md#distribute-google-workspace)

> [!WARNING]
> **A service whose Google API is not enabled does not say so.** In the live run the sign-in read as connected and the connection test passed, while the agents showed "Needs authentication" or no tools. If a service shows no tools after sign-in, check its API first.

## Decide how the app is published

The Gmail scopes the preset asks for (for example `gmail.readonly` and `gmail.compose`) are **restricted scopes** in [Google's Gmail scope list](https://developers.google.com/workspace/gmail/api/auth/scopes).
Google's [restricted scope verification](https://developers.google.com/identity/protocols/oauth2/production-readiness/restricted-scope-verification) page says an app that requests them needs Google's verification, and a security assessment when it can reach the data through a third-party server, repeated at least every 12 months.

| Your OAuth app | What Google asks |
|---|---|
| **Internal** (user type Internal, in a Workspace or Cloud Identity organisation, used only by people in it) | An exception to verification. Domain-wide installation is different and still needs it |
| **Testing** | No verification, but only the test users you list (up to 100), and [authorisations expire after seven days](https://support.google.com/cloud/answer/15549945), so members sign in again weekly |
| **Published outside your organisation** | Verification and the security assessment |

Choose the first for a tenant whose members are all in one Workspace organisation. Check the pages above when you decide: Google can change them.

## What each clause means for Agent Fleet

The table is Agent Fleet's reading of the Addendum's clauses and what each asks of you. It is not complete, and it is not a substitute for the text.

| Clause | In short | In Agent Fleet |
|---|---|---|
| 1 | Agents must use Google's MCP | The preset registers Google's MCP servers. Do not point agents at the REST APIs, or at a community MCP server that calls them |
| 2(a) | Store user data only for active, user-authorised tasks | Transcripts are the member's own history of tasks they asked for. [Archive and delete them](#delete-transcripts-after-a-disconnect) when you no longer need them |
| 2(b), 2(c) | Keep "Google Technical Information" at most 30 days, only for those tasks | The Addendum defines it as information derived from calls to Google, "including vector embeddings, memory indexes, user profiles, organizational graphs, and findings", and not user data. Agent memory is the store that matches. [Keep Workspace content out of it](#keep-workspace-content-out-of-agent-memory) |
| 2(d) | Nothing kept after disconnect or revocation | The strictest clause. Archived transcripts stay until someone deletes them. [How to delete them](#delete-transcripts-after-a-disconnect) |
| 2(e) | No scraping, no probing beyond the task | Agent Fleet makes no automated sweeps of the servers. A connection test runs when a person presses it. Do not instruct agents to sweep a mailbox or a drive |
| 2(f) | No training on user data or Google Technical Information | [Restrict the servers to agents whose provider does not train](#restrict-which-agents-get-the-servers) |
| 3 | Google may restrict or end access if it believes a clause was broken | Google can see the agent-flagged client, MCP use and call behaviour. It cannot see what you store |
| 4 | Third-party tool risks are the customer's | You carry them: training on data, unauthorised access, credential compromise |

## What to do

### Keep Workspace content out of agent memory

Agent memory (**⚙ Settings → Agent memory**) and the memory each agent keeps by itself hold notes that outlive a session. Under the Addendum's wording they can hold Google Technical Information, and a 30-day limit would apply.
Tell members not to save mail, file or calendar content there. Agent Fleet does not filter it, so say it in the instructions every agent reads: members add it under **⚙ Settings → Agent instructions** ([Write down how you work, once](../user/agents/instructions.md)), for example

> Do not save the content of mail, documents, spreadsheets, chats or calendar events from Google Workspace into memory. Notes that are about a task and contain no such content are fine.

Which memory exists is in [Choose which memory your agents use](../user/memory/which-memory.md).

### Restrict which agents get the servers

Clause 2(f) forbids training on the data. Whether a model's provider trains on its inputs depends on the plan the member uses, so read each provider's current terms for the plans you allow.

- Give a Google Workspace server only to the agent kinds you have checked: open the server's row and set **Agents** under **Advanced** ([Distribute an MCP server to everyone](mcp-distribute.md)). Leaving it empty hands it to every agent
- Limit which routes members may use with [Choose which models members may use](access/model-access.md): the type of credential and where prompts go

### Delete transcripts after a disconnect

Disconnecting a member's sign-in deletes the saved grant. It does not delete what the agent read: that stays in the session's transcript, and archived sessions stay until they are deleted.

1. The member opens the session, archives it if needed, and deletes it. See [Clear away finished sessions](../user/sessions/cleanup.md)
2. Then the member deletes it permanently from the **"Trash (restore)"** tab
3. For kinds other than claude, the conversation files stay in the agent's own store even after a permanent delete (the same page has the table). Delete those in the agent's own tools if the clause needs them gone

Agent Fleet has no setting that does this for the tenant. A mark on sessions that called a Workspace server, a retention period and a purge on disconnect are possible later if a customer needs them.

## Dates

| Date | What changes | Source |
|---|---|---|
| 2027-02-01 | Technical enforcement begins: AI agents must use Workspace MCP servers or the Workspace CLI, not the REST APIs. The Addendum applies from the same day according to press reports; the Addendum page itself shows only its last-modified date | [Google Workspace Updates](https://workspaceupdates.googleblog.com/2026/11/mcp-servers-cli-standardized-usage-tiers-now-available.html) |
| 2027-04-01 | Scaled-tier billing begins for the Gmail, Calendar and Drive APIs and for the Workspace CLI and MCP servers. It is billed to the Cloud project, so to your tenant. The post says only usage above any daily free allowances is charged and does not give their size | Same post |

Google's admin controls for external AI tools and agent audit logs are under **Security → API Controls** in the Google Admin console (same post).

## How Claude Code compares

Claude Code deletes its local transcripts after 30 days by default (`cleanupPeriodDays`, [settings reference](https://code.claude.com/docs/en/settings-reference.md#cleanupperioddays)) and its memory has no expiry.
It does not act on clause 2(d) either. Agent Fleet is no stricter than that today, and keeps transcripts until a person deletes them.

## Related

- [Distribute an MCP server to everyone](mcp-distribute.md): the steps to distribute Google Workspace
- [Sign in to Google Workspace](../user/integrations/mcp-servers.md#sign-in-to-google-workspace): what members do
- [Choose which models members may use](access/model-access.md)
