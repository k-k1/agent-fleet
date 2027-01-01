# 0162. One full-screen settings screen: search, links, and agents that own their sign-ins

English | [日本語](0162-settings-screen.ja.md)

- Status: **accepted** (2026-12-30). The owner decided the two questions that shape it: a full-screen screen instead of dialogs (decision 1), and sign-ins on the agent's page (decision 4). The rest follows the prototype the owner tried and is the recommended option. It is built in the issues below
- Tracking: #7483
- Follow-ups: #7484, #7485, #7486, #7487, #7488, #7569, #4170
- Changes: [0138](0138-model-credentials.md) D16 (the two personal pages, "Model credentials" and "Agents") / [0160](0160-settings-links-backup-assistant.md) decisions 1, 2 and 6 (tenant and deployment items join the list)

## Context

Settings are spread over three dialogs: personal settings, tenant settings and Admin.

- **Nothing can be searched.** Personal settings alone has more than 30 pages in its rail. A member has to know which page holds an item.
- **Few items can be linked to.** `openSettings(section, { target })` reaches elements that carry `data-settings-target`, and no URL leads there. 0160 decides the list and the URL, for personal items only.
- **A dialog is too narrow for what it holds.** Tables, reports and forms with several steps scroll inside a box that itself lies over the work.
- **An agent is split over two pages.** 0138 D16 put every sign-in, key and endpoint on "Model credentials", grouped by who is paid, and left "Agents" with behaviour only. To repair an agent that does not start, a member needs both.
- **Most sign-ins belong to one agent.** Seven of the eleven agents run only on a sign-in, or a copy of a key, that no other agent uses. Cursor and Grok Build use the same Cursor account and still sign in separately; so do Codex and Pi with ChatGPT.
  Only five providers are shared by two agents each: the Anthropic, OpenAI and Gemini keys, Amazon Bedrock, and the deployment's engine (`console/src/features/settings/credentials/usableBy.ts`).

Thirteen similar tools were compared from their documentation in December 2026 (T3 Code from its source); none was run. Conductor, T3 Code, Zed's external agents and OpenHands' ACP agents put the login inside the agent. JetBrains AI Assistant and Paradev collect logins in one place.

## Decision

1. **One full-screen settings screen replaces the three dialogs.** Its scopes are General, Agents, Connections, Tenant, Deployment and Reports, and a member sees only those their role allows.
   - The work screen stays mounted behind it. Terminals, streams and unsent input go on, and closing the settings returns to them as they were.
   - What the Control Plane allows does not change. Hiding a scope is a convenience, not a protection.
   - The tenant being edited is always named on the screen.
   - Small dialogs stay for what interrupts one action: a confirmation, the launch dialog.
2. **The list of 0160 also covers tenant and deployment items, for links and search only.** They count as "member only": the Assistant may link to them, and they are never proposed, backed up, exported or restored.
   - `?settings=<id>&tenant=<slug>` names the tenant. A member who does not administer it gets a message and no data. As in 0160 decision 6, a link only opens.
3. **Search runs over that list, in the browser.** It matches labels, page names and search words in both languages, and treats width, case and kana as the same. Each entry keeps the former names of the item, so a member who knows the old place finds the new one.
   - It finds only what the member's role and deployment show, and never searches or shows a stored value.
4. **An agent's page holds everything that only this agent uses**: on or off, its own sign-in, the providers it can run on, its behaviour, install and update. This replaces the split in 0138 D16.
   - A sign-in that two agents use with the same account is still shown once per agent, because signing in to one does nothing for the other.
   - A key that an agent keeps as its own copy (Codex's OpenAI key) is on that agent's page and is named as its own.
   - opencode's account, its billing choice and the keys only opencode reads are on opencode's page. A member's own llama.cpp server is on llama.cpp's page. Copilot's page links to the GitHub connection it uses.
   - An agent the member switched off keeps its page, with the switch alone on it. The live catalogue names those agents (`offByOwnSettings`) only when the policy allows them, so one that is forbidden as well stays unnamed (0138 D10a).
   - The page "Model credentials" goes away. What is paid by whom stays visible: each provider carries a label (subscription, pay per use, your AWS, own server), and the reports still group by payer.
5. **A provider that two or more agents can use has its own page**, next to the agents. It lists the agents that can use it.
   - Choosing which of them may use it is 0138 D3's "Use for" (#4170). Until that is built the list is read only, because a switch that is not enforced would be a false statement: today an Anthropic key entered for Claude Code also reaches opencode.
6. **The Agents scope opens on an overview**: what needs attention, a diagram of agents (left) and providers (right), and a table of the same facts.
   - The diagram starts with the providers that several agents use, and can show all. A dashed line is a login or key kept by one agent; a faint line cannot be used yet.
   - It is for reading and moving around. Pressing a name opens its page; nothing is connected by drawing.
   - It comes from the live catalogue. What a policy forbids is absent (0138 D10a), and everything the diagram says is also in the table.
7. **How a change is saved shows in the page.** A single control saves at once. A form with several fields that belong together saves as one, and leaving it with unsaved input asks first.
8. **Each connected service has its own page in the Connections scope, and the list shows its state.** Git hosting alone was one page of six cards, and a sign-in that had expired showed only after opening the right page.
   - The list has the services that are connected or need attention, with the state in words next to the name, or the number of entries where a service holds several. The others are behind one entry, "Add a connection", in the same groups. The owner chose this over listing everything and hiding the rest with a filter (2027-01-01): a member uses a few of the services, and the list stays as long as what they use.
   - A state that is not known (workspace stopped, still checking, could not be read) keeps the service in the list. It is never shown as "not connected" and never moved to "Add a connection", because that would invite a second sign-in. What the tenant does not offer is absent.
   - A service that is a list of its own (AWS profiles, SSM hosts, Google Cloud, MCP servers, MCP tokens, connected apps, Workspace SSH) counts as not connected while that list is empty. AWS profiles and SSM hosts are two entries, and so are MCP tokens and connected apps. Built-in MCP servers, and tokens and computers that are revoked or expired, do not count: they connect nothing. When one entry needs the member (a sign-in, a permission, a credential of their own), that state stands in place of the number.
   - The Control Plane holds the AWS and Google Cloud profiles, the SSM hosts and everything that gives access from outside. They stay known and usable while the workspace is stopped; only the logins of the profiles need it, and the filter then names those pages.
   - The list is drawn at once and each state fills in as its own read answers. One read can take more than 10 seconds on a real deployment, so none waits for another.
   - A page always has this order: state and account, ways to connect, the settings of this connection, what uses it. The settings appear once it is connected.
   - The list can be narrowed to what needs attention. What the filter cannot judge it names, so that an empty list is not read as "all is well".
   - Item ids stay. The former section keys (`git`, `chat`, `tracker`, `ops`) lead to the service a link names, and without one to its group under "Add a connection", which also names the services that are in the list already. `ssm` leads to the AWS profiles; `gcp`, `mcp`, `tokens` and `ssh` are still the keys of their pages.

0138's route ids, policy, enforcement, "Use for" and the tenant and Admin "Model access" pages stay as they are. So does the launch dialog.

## Order of work

1. The list of personal items and the links (#7484, step 1 of 0160).
2. Tenant and deployment items in the list (#7485).
3. Search (#7486). It works in the present dialogs and is useful before the screen exists.
4. The full-screen screen, with today's pages moved as they are (#7487).
5. The agents' pages, the shared providers and the overview (#7488), in that order. With the first, the scope already opens on "Connection status", as a table, and "Model credentials" holds only what several agents can use.
6. One page per connected service (#7569): first the list with Git, chat and issues, then operations, cloud, tools and access from outside.
7. "Use for" (#4170), at which point the shared provider's list can be changed.

Moving first and redrawing afterwards keeps each change small enough to check. The order of items and the shared parts of the other pages follow page by page.

## Alternatives set aside

- **Keep the dialogs and add search.** The smallest change, and step 3 delivers it on the way. It leaves three places to search and the narrow box.
- **Keep "Model credentials" as it is.** It answers "whom do I pay" on one page. The question a member arrives with is "why does this agent not run", and most entries on that page can be used by one agent only.
- **Put the shared keys on each agent's page as well.** One key would then be edited in two places, and deleting it on one page would break the other without saying so.
- **One connection per provider, shared by its agents.** The CLIs keep their own logins; Agent Fleet cannot pass one on (0138 D3).
- **Make the diagram a flow of tokens.** The usage data allows it for a member's own usage, but it answers another question, and agents without measured tokens would look unused. It can become a report later.
- **Connect agents and providers by drawing lines.** Hard to do by keyboard and on a phone, and most lines cannot be drawn: they need a sign-in.

## Consequences

- Every new item in tenant settings and Admin needs an entry in the list, as personal ones already do under 0160.
- The section keys `agents`, `credentials`, `git`, `chat`, `tracker`, `ops` and `ssm`, stored in browsers and used by existing callers, have to keep leading somewhere useful.
- The user guide pages that name the dialogs or "Model credentials" change with steps 4 and 5.
- An agent's page is long for agents with many settings. In the prototype the longest pages were about 1,600 px, against about 2,800 px for today's page of all agents.
