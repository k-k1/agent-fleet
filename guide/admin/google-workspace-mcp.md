---
audience: "Tenant administrators who distribute Google Workspace to members and need to know what Google's terms for AI tools ask"
source_of_truth: "Google's Workspace AI Tools Addendum and Google's Workspace MCP setup pages (current text); the Console's Tenant settings → \"Operations\" → \"MCP distribution\" → \"Google Workspace preset\""
---

# Check Google's terms before you distribute Google Workspace

English | [日本語](google-workspace-mcp.ja.md)

Google's Workspace AI Tools Addendum takes effect on 2027-02-01, and Google's guidance directs AI agents to its MCP servers or its command line tool instead of the REST APIs.
Review the requirements for distributing the Google Workspace preset, configuring the Google Cloud project, and handling data accessed by members and agents. Compliance depends on how members and agents use the tools.
The steps to distribute it, including the hosts to allow, are in [Distribute an MCP server to everyone](mcp-distribute.md#distribute-google-workspace).

> [!IMPORTANT]
> This page summarizes Agent Fleet's provisional interpretation of Google's terms. The summary is informational. Consult the current
> [Workspace AI Tools Addendum](https://workspace.google.com/terms/ai-tools/) before applying a clause.

## Scope and responsibilities

Agent Fleet treats the tenant that configures and distributes the preset as the party the Addendum calls "you". Agent Fleet acts as the "AI Harness", the software layer that deploys agents and invokes tools. Members' agents call Google's MCP servers with members' individual sign-ins.

The Addendum does not define the OAuth client owner. Under [section 1(b) of Google's API terms](https://developers.google.com/terms#section_1_account_and_registration), the organization is the party when someone accepts the terms on its behalf. A member who registers a server with their own client and accepts the terms personally is the party for that server.

Tenant administrators choose the publication mode, limit which agents receive the servers, and communicate retention and deletion procedures. Agent Fleet does not enforce these instructions, filter what agents write, or apply a retention or purge policy to Google content.

## Set up the Google Cloud project

Use [Google's Workspace MCP setup guide](https://developers.google.com/workspace/guides/configure-mcp-servers) for the current service list.

1. Enable each service's MCP service, such as `gmailmcp.googleapis.com`, and any product APIs listed in Google's guide. Docs, Sheets, and Chat have separate APIs. Slides requires `slides.googleapis.com`. Tasks requires only its MCP service.
2. Create a Web application OAuth client and select the AI-agent option ("Use this client for an AI-powered agent" in Google's English console, 「このクライアントを AI 搭載エージェントに使用する」 in the Japanese one). A client that also serves non-agent features needs a separate new one.
3. If outbound traffic is restricted, add the [required hosts](mcp-distribute.md#distribute-google-workspace) to the allowlist.
4. If members will write to Chat, configure a Chat app as Google's setup guide describes. Reads do not need one.

> [!WARNING]
> The connection test checks public metadata. If a product API is disabled, sign-in can show as connected and the test can pass even if some agent CLIs show "Needs authentication" or no tools. After the first sign-in, ask an agent to call one tool per service. If no tools appear, check that service's API first.

## Decide how the app is published

Google's [restricted scope verification](https://developers.google.com/identity/protocols/oauth2/production-readiness/restricted-scope-verification) page applies to an app that requests restricted scopes. All the Gmail scopes the preset uses (such as `gmail.readonly` and `gmail.compose`) are restricted in [Google's Gmail scope list](https://developers.google.com/workspace/gmail/api/auth/scopes), and so can be scopes of other services: `drive.readonly`, which Docs, Sheets and Slides also use, is [restricted](https://developers.google.com/workspace/drive/api/guides/api-specific-auth). Check the scopes of the services you chose on Google Auth Platform → **Data Access**.

| OAuth app type | Verification and access |
|---|---|
| **Internal**: the organisation owns the project, the user type is Internal, and only people in it use the app | The app is exempt from verification. It may still require approval from an organization administrator. |
| **Testing** (External, for development and testing) | Verification is unnecessary. Only listed test users (up to 100) can connect. They see a tester warning, and [authorization expires seven days after consent](https://support.google.com/cloud/answer/15549945). |
| **Published for external users** and requesting restricted scopes | Google requires verification. Apps that can access data through a third-party server also require a security assessment at least every 12 months. |

Tenants whose members all belong to the same Workspace organization can usually select **Internal**. Check Google's current verification requirements before selecting a publication mode.

## Addendum requirements

The table summarizes the Addendum and how its requirements apply to the preset.

| Clause | Requirement | Application in Agent Fleet |
|---|---|---|
| 1 | A tool that is, or is driven by, an AI agent, AI harness or AI model must use a Google MCP. You may not disguise a tool to avoid this. | The preset registers Google's MCP servers. Do not point agents at the REST APIs, or at a community MCP server built on them. Google's Workspace CLI is a separate matter in Google's own guidance; the Addendum's text names it only as a kind of access point. |
| 2(a) | Do not store user data in a way the GWS API Policies prohibit, and do not process it for anything beyond active, user-authorised tasks. | Transcripts hold what agents read for the tasks members asked for. They can hold user data, so [delete them when they are no longer needed](#delete-transcripts-after-a-disconnect). |
| 2(b), 2(c) | Keep "Google Technical Information" at most 30 days, and process it only for active, user-authorised tasks. | The Addendum defines it by where it comes from: information about the Workspace services obtained or derived from access to, or interaction with, Google's access points (it lists vector embeddings, memory indexes, user profiles, organizational graphs and findings) or from failure patterns established from calls to them. User data is excluded. [What to keep out of memory](#keep-workspace-content-out-of-agent-memory). |
| 2(d) | Do not keep user data obtained through the tool, or any Google Technical Information, after you disconnect it or revoke its access. | Both kinds count; it does not ask you to delete the original Workspace data or unrelated history. [What a disconnect leaves behind](#delete-transcripts-after-a-disconnect). |
| 2(e) | No scraping or systematic probing of the access points, Google's MCPs, or their skills, documentation or outputs, beyond what a user-authorised task needs. | Agent Fleet makes no automated sweeps of the servers; a connection test runs when a person presses it. Do not tell agents to sweep a mailbox or a drive. |
| 2(f) | No model training, fine-tuning, building evaluation datasets or distillation on user data or Google Technical Information. | [Restrict server access to verified agent plans](#restrict-server-access-to-verified-agent-plans). |
| 2(g) | No using that data to develop a product or service similar to a Google Workspace service. | Agent Fleet does not use the data to develop similar services and cannot verify members' use. Members are responsible for how they use the data. |
| 3 | If Google reasonably believes the tool did something in 2(a)–(g), it may restrict or remove the tool's access, or suspend or end yours. | Google determines whether to impose these restrictions. |
| 4 | You acknowledge the risks of a third-party tool, including one run through a third-party AI Harness (training on user data, unauthorised access, compromised credentials), and that Google has no responsibility or liability for them. | Consider these risks before distributing the preset. |

## Data handling procedures

### Keep Workspace content out of agent memory

Agent memory (**⚙ Settings → Agent memory**) and each agent's own memory persist beyond a session. Ask members to keep both types of information out of memory.

- Google Workspace user data is subject to clauses 2(a) and 2(d).
- Information that meets the Addendum's definition of Google Technical Information, such as memory indexes, user profiles, and findings, is subject to clauses 2(b), 2(c), and 2(d), including the 30-day limit.

Agent Fleet does not filter memory. Members can add guidance under [**⚙ Settings → Agent instructions**](../user/agents/instructions.md) and can disable it. [Cursor does not support these instructions](../ref/agents.md).

After saving the instructions, check for **In effect** on each agent the member uses. See the agent instructions page for when edits reach running sessions.

> Do not save Google Workspace content to memory, including email, documents, spreadsheets, chats, events, attachments, or summaries, indexes, profiles, and findings derived from them.

For the available memory types, see [Choose which memory your agents use](../user/memory/which-memory.md).

### Restrict server access to verified agent plans

Whether a provider's plan uses inputs for training, fine-tuning, evaluation datasets or distillation (the uses clause 2(f) names) depends on the contract, so read each provider's current terms for the plans you allow and confirm it does none of them. An agent's name does not tell you its contract or its route.

- By default, the preset is available to every agent in the assistant and sessions. To restrict access, edit each server and select **"Advanced"** → **"Agents"** ([Distribute an MCP server to everyone](mcp-distribute.md), and [when changes arrive](mcp-distribute.md#when-changes-arrive): members get it in the workspace, then in new sessions). Until you do, it is not restricted.
- Limit the routes members may use with [Choose which models members may use](access/model-access.md): the type of credential and where prompts go.

### Delete transcripts after a disconnect

A disconnect (**"Disconnect"** on the member's row or shared panel, [Add an MCP server to your sessions](../user/integrations/mcp-servers.md)) deletes the saved sign-in in the workspace and tries to revoke it at Google. It does not delete what the agent read: that stays in transcripts, and any copies the agent made in memory or files. Archived sessions stay until someone deletes them.

1. Delete the session from the archive list (it moves to the trash). Archive the session first.
2. Open **"Clean up"** → **"Trash (restore)"** and select **"Delete permanently"**.
3. Check the agent's own store, memory and any files it wrote. For kinds other than claude the conversation can stay in the agent's own store after a permanent delete ([the table](../user/sessions/cleanup.md#what-stays-and-what-goes)). Check the deletion procedure for the agent you use to determine whether its tools can remove these copies.

Follow the same manual cleanup procedure if access is revoked in Google.

The preset also goes to the assistant. A chat in which it read Google content stays in Agent Fleet's conversation record until it is deleted with **"Delete this chat"** in the conversation menu. That is separate from the session trash above; check the agent's own store, memory and files the same way (step 3).

Each member must delete their own records manually. Agent Fleet has no tenant-wide deletion setting for this data.

## Enforcement and billing dates

| Date | Change | Source |
|---|---|---|
| 2027-02-01 | Technical enforcement begins. Agents that call the REST APIs directly are limited to Standard-tier quotas whatever tier is selected, and Google's developer material states that the Addendum takes effect the same day. | [Quota and usage tiers](https://developers.google.com/workspace/guides/quota-usage-tiers), [release notes](https://developers.google.com/workspace/release-notes), [Workspace Updates](https://workspaceupdates.googleblog.com/2026/11/mcp-servers-cli-standardized-usage-tiers-now-available.html). |
| 2027-04-01 | Scaled-tier billing begins for projects enrolled in it (a linked billing account; the whole project, not one server). Gmail, Calendar and Drive MCP usage has no daily free allowance. Eligible REST APIs are billed above a daily free allowance. | [Quota and usage tiers](https://developers.google.com/workspace/guides/quota-usage-tiers). |

Google bills the Cloud Billing account linked to the project. The Workspace Updates post also describes the admin controls for external AI tools and agent audit logs, under **Security → API Controls** in Google's Admin console.

## Claude Code transcript retention

Claude Code deletes transcripts older than `cleanupPeriodDays` (default 30 days) in a background sweep after a session starts, with exceptions such as sessions begun or last continued in Claude Desktop or Cowork ([settings reference](https://code.claude.com/docs/en/settings-reference.md#cleanupperioddays)). Its auto memory is excluded from that sweep ([memory](https://code.claude.com/docs/en/memory#storage-location)). Agent Fleet keeps transcripts until a person deletes them.

## Related

- [Distribute an MCP server to everyone](mcp-distribute.md): the steps and the hosts to allow
- [Sign in to Google Workspace](../user/integrations/mcp-servers.md#sign-in-to-google-workspace): what members do
- [Choose which models members may use](access/model-access.md)
