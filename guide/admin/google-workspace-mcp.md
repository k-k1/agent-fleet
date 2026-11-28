---
audience: "Tenant administrators who distribute Google Workspace to members and need to know what Google's terms for AI tools ask"
source_of_truth: "Google's Workspace AI Tools Addendum and Google's Workspace MCP setup pages (current text); the Console's Tenant settings → \"Operations\" → \"MCP distribution\" → \"Google Workspace preset\""
---

# Check Google's terms before you distribute Google Workspace

English | [日本語](google-workspace-mcp.ja.md)

Google's Workspace AI Tools Addendum takes effect on 2027-02-01, and Google's guidance directs AI agents to its MCP servers or its command line tool instead of the REST APIs.
This page says what the Addendum asks when your tenant distributes Google Workspace, and what you set up and decide. It does not make your tenant compliant by itself: most of it depends on what members and agents do.
The steps to distribute it, including the hosts to allow, are in [Distribute an MCP server to everyone](mcp-distribute.md#distribute-google-workspace).

> [!IMPORTANT]
> This page is Agent Fleet's understanding of Google's terms. It is not legal advice and it is not settled.
> Read the current text before you rely on a clause: the
> [Workspace AI Tools Addendum](https://workspace.google.com/terms/ai-tools/).

## The whole picture

What you do, and what follows from it:

| You | What happens |
|---|---|
| Create the Cloud project and an OAuth client flagged for AI agents, and distribute the preset | Members' agents call Google's MCP servers with their own sign-in. Under Agent Fleet's understanding, your tenant is the party the Addendum calls "you", and Agent Fleet is its "AI Harness" (the software layer that deploys agents and invokes tools) |
| Choose how the app is published | Google may need to verify it ([below](#decide-how-the-app-is-published)) |
| Tell members what to avoid saving and how to delete, and choose which agents get the servers | Instructions are guidance and nothing enforces them or the deletion ([below](#what-to-do)) |
| Delete transcripts after a disconnect | Clause 2(d) asks that nothing obtained through the tool is kept after a disconnect |

- The Addendum does not define who owns the OAuth client. Under Google's API terms ([section 1(b)](https://developers.google.com/terms#section_1_account_and_registration)), when someone accepts them on behalf of an organisation, "you" is the organisation. This page assumes the preset, which your tenant prepares and uses. A member who registers a server with their own client and accepts the terms for themselves is the party for that server
- Agent Fleet does not run a retention or purge system for Google content, and it does not filter what agents write. What it does today is described under [What to do](#what-to-do)

## Set up the Google Cloud project

Follow [Google's Workspace MCP setup guide](https://developers.google.com/workspace/guides/configure-mcp-servers); it is the current list. In outline:

1. Enable each service's MCP service (for example `gmailmcp.googleapis.com`), and the product's own API where Google lists one. Docs, Sheets and Chat have one; Tasks needs no separate product API. **Slides needs `slides.googleapis.com`**
2. Create a Web application OAuth client and select the AI-agent option ("Use this client for an AI-powered agent" in Google's English console, 「このクライアントを AI 搭載エージェントに使用する」 in the Japanese one). A client that also serves non-agent features needs a separate new one
3. Allow the hosts if outbound traffic is restricted: [Distribute an MCP server to everyone](mcp-distribute.md#distribute-google-workspace) is the list
4. If members will write to Chat, configure a Chat app as Google's setup guide describes. Reads do not need one

> [!WARNING]
> **The connection test does not prove the service works.** It checks public metadata. In a live run with a service whose API was not enabled, the sign-in read as connected and the test passed, while some agent CLIs showed "Needs authentication" or no tools. After the first sign-in, ask an agent to call one tool per service. If no tools appear, check that service's API first.

## Decide how the app is published

Google's [restricted scope verification](https://developers.google.com/identity/protocols/oauth2/production-readiness/restricted-scope-verification) page applies to an app that requests restricted scopes. All the Gmail scopes the preset uses (such as `gmail.readonly` and `gmail.compose`) are restricted in [Google's Gmail scope list](https://developers.google.com/workspace/gmail/api/auth/scopes), and so can be scopes of other services: `drive.readonly`, which Docs, Sheets and Slides also use, is [restricted](https://developers.google.com/workspace/drive/api/guides/api-specific-auth). Check the scopes of the services you chose on Google Auth Platform → **Data Access**.

| Your OAuth app | What the page says |
|---|---|
| **Internal**: the organisation owns the project, the user type is Internal, and only people in it use the app | An exception to verification. An organisation administrator's approval may still be needed |
| **Testing** (External, for development and testing) | No verification, but only the test users you list (up to 100), a tester warning screen, and [authorisation that expires seven days after consent](https://support.google.com/cloud/answer/15549945) |
| **Published for external users** and requesting restricted scopes | Google's verification. A security assessment applies when the app can reach the data through a third-party server, and is repeated at least every 12 months |

A tenant whose members are all in your own Workspace organisation can usually choose the first. Google can change these pages, so check them when you decide.

## What the clauses ask of you

The table is Agent Fleet's reading of the Addendum's clauses. It condenses them, so it is not a substitute for the text.

| Clause | What it asks | In Agent Fleet |
|---|---|---|
| 1 | A tool that is, or is driven by, an AI agent, AI harness or AI model must use a Google MCP. You may not disguise a tool to avoid this | The preset registers Google's MCP servers. Do not point agents at the REST APIs, or at a community MCP server built on them. Google's Workspace CLI is a separate matter in Google's own guidance; the Addendum's text names it only as a kind of access point |
| 2(a) | Do not store user data in a way the GWS API Policies prohibit, and do not process it for anything beyond active, user-authorised tasks | Transcripts hold what agents read for the tasks members asked for. They can hold user data, so [delete them when they are no longer needed](#delete-transcripts-after-a-disconnect) |
| 2(b), 2(c) | Keep "Google Technical Information" at most 30 days, and process it only for active, user-authorised tasks | The Addendum defines it by where it comes from: information about the Workspace services obtained or derived from access to, or interaction with, Google's access points (it lists vector embeddings, memory indexes, user profiles, organizational graphs and findings) or from failure patterns established from calls to them. User data is excluded. [What to keep out of memory](#keep-workspace-content-out-of-agent-memory) |
| 2(d) | Do not keep user data obtained through the tool, or any Google Technical Information, after you disconnect it or revoke its access | Both kinds count; it does not ask you to delete the original Workspace data or unrelated history. [What a disconnect leaves behind](#delete-transcripts-after-a-disconnect) |
| 2(e) | No scraping or systematic probing of the access points, Google's MCPs, or their skills, documentation or outputs, beyond what a user-authorised task needs | Agent Fleet makes no automated sweeps of the servers; a connection test runs when a person presses it. Do not tell agents to sweep a mailbox or a drive |
| 2(f) | No model training, fine-tuning, building evaluation datasets or distillation on user data or Google Technical Information | [Give the servers only to agents you have checked](#give-the-servers-only-to-agents-you-have-checked) |
| 2(g) | No using that data to develop a product or service similar to a Google Workspace service | Not something Agent Fleet does or can check; it is a matter of what your people do with the data |
| 3 | If Google reasonably believes the tool did something in 2(a)–(g), it may restrict or remove the tool's access, or suspend or end yours | The consequence is Google's decision, so keep the other rows true |
| 4 | You acknowledge the risks of a third-party tool, including one run through a third-party AI Harness (training on user data, unauthorised access, compromised credentials), and that Google has no responsibility or liability for them | Risks to weigh before you distribute |

## What to do

### Keep Workspace content out of agent memory

Agent memory (**⚙ Settings → Agent memory**) and the memory each agent keeps by itself hold notes that outlive a session. Keep two kinds of thing out of them. User data from Workspace falls under clauses 2(a) and 2(d). Information whose origin matches the Addendum's definition of Google Technical Information (for example memory indexes, user profiles, findings) falls under 2(b), 2(c) and 2(d), with a 30-day limit. In practice, tell members not to save either. Agent Fleet does not filter memory, and an instruction is guidance for the agent, not a control. Members set instructions themselves under **⚙ Settings → Agent instructions** ([Write down how you work, once](../user/agents/instructions.md)); each member can turn them off, and Cursor cannot receive them ([Agents — what each kind can do](../ref/agents.md)). After saving, ask members to check that the row of each agent they use reads "In effect"; when a change reaches running sessions is on that page. For example:

> Do not save Google Workspace content to memory: not the text of mail, documents, spreadsheets, chats or events, not attachments, and not summaries, indexes, profiles or findings drawn from them.

Which memory exists is in [Choose which memory your agents use](../user/memory/which-memory.md).

### Give the servers only to agents you have checked

Whether a provider's plan uses inputs for training, fine-tuning, evaluation datasets or distillation (the uses clause 2(f) names) depends on the contract, so read each provider's current terms for the plans you allow and confirm it does none of them. An agent's name does not tell you its contract or its route.

- A preset definition starts with every agent, and goes to both the assistant and sessions. Narrow it by editing each server's row: **"Advanced"** → **"Agents"** ([Distribute an MCP server to everyone](mcp-distribute.md), and [when changes arrive](mcp-distribute.md#when-changes-arrive): members get it in the workspace, then in new sessions). Until you do, it is not restricted
- Limit the routes members may use with [Choose which models members may use](access/model-access.md): the type of credential and where prompts go

### Delete transcripts after a disconnect

A disconnect (**"Disconnect"** on the member's row or shared panel, [Add an MCP server to your sessions](../user/integrations/mcp-servers.md)) deletes the saved sign-in in the workspace and tries to revoke it at Google. It does not delete what the agent read: that stays in transcripts, and any copies the agent made in memory or files. Archived sessions stay until someone deletes them.

1. Delete the session from the archive list (it moves to the trash). The session has to be archived first; opening it is not enough
2. Open **"Clean up"** → **"Trash (restore)"** and select **"Delete permanently"**
3. Check the agent's own store, memory and any files it wrote. For kinds other than claude the conversation can stay in the agent's own store after a permanent delete ([the table](../user/sessions/cleanup.md#what-stays-and-what-goes)). Agent Fleet has not confirmed that every agent can delete it with its own tools, so check how the agent you use does

The same applies when the access is revoked on Google's side instead of from the Console: clear the same records. Nothing in Agent Fleet does it for you.

The preset also goes to the assistant. A chat in which it read Google content stays in Agent Fleet's conversation record until it is deleted with **"Delete this chat"** in the conversation menu. That is separate from the session trash above; check the agent's own store, memory and files the same way (step 3).

Today this is manual, member by member. Agent Fleet has no setting that does it for the tenant.

## Dates

| Date | What changes | Source |
|---|---|---|
| 2027-02-01 | Technical enforcement begins. Agents that call the REST APIs directly are limited to Standard-tier quotas whatever tier is selected, and Google's developer material states that the Addendum takes effect the same day | [Quota and usage tiers](https://developers.google.com/workspace/guides/quota-usage-tiers), [release notes](https://developers.google.com/workspace/release-notes), [Workspace Updates](https://workspaceupdates.googleblog.com/2026/11/mcp-servers-cli-standardized-usage-tiers-now-available.html) |
| 2027-04-01 | Scaled-tier billing begins for projects enrolled in it (a linked billing account; the whole project, not one server). Gmail, Calendar and Drive MCP usage has no daily free allowance. Eligible REST APIs are billed above a daily free allowance | [Quota and usage tiers](https://developers.google.com/workspace/guides/quota-usage-tiers) |

Billing goes to the Cloud Billing account linked to the project. The Workspace Updates post also describes the admin controls for external AI tools and agent audit logs, under **Security → API Controls** in Google's Admin console.

## How Claude Code keeps things

Claude Code deletes transcripts older than `cleanupPeriodDays` (default 30 days) in a background sweep after a session starts, with exceptions such as sessions begun or last continued in Claude Desktop or Cowork ([settings reference](https://code.claude.com/docs/en/settings-reference.md#cleanupperioddays)). Its auto memory is excluded from that sweep ([memory](https://code.claude.com/docs/en/memory#storage-location)). Agent Fleet keeps transcripts until a person deletes them.

## Related

- [Distribute an MCP server to everyone](mcp-distribute.md): the steps and the hosts to allow
- [Sign in to Google Workspace](../user/integrations/mcp-servers.md#sign-in-to-google-workspace): what members do
- [Choose which models members may use](access/model-access.md)
