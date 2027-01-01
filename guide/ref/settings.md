---
audience: "All readers"
source_of_truth: "the Console for personal and tenant settings; `deploy/compose/.env.example` for deployment variables"
---

# Settings

English | [日本語](settings.ja.md)

Find where to configure personal, tenant, and deployment settings, and when changes take effect.

| Scope | Set by | Location | Applies to or takes effect |
|---|---|---|---|
| Personal | Member | account menu → **Settings** | immediately, or from your next session |
| Tenant | Tenant administrator | account menu → **Tenant settings** | on the members of that tenant |
| Deployment | Deployment operator | environment, before start | on restart |

Tenant limits constrain personal settings. Deployment limits constrain tenant settings. If the effective value differs from the configured value, check the next broader scope.

## Personal settings

Open **Settings** from the account menu in the top bar. It fills the window, and "**Back to work**" returns to what you left: terminals and running answers go on behind it, and text you had not sent is still there. The bar at the top holds the scopes, and each scope has its own list of tabs.

| Scope | Group | Tabs |
|---|---|---|
| General | Personal | Display, Account, Keyboard, Read aloud, Notifications, Limit board, Sessions, Assistant, AI assistance, Image generation, Agent instructions, Skills, Agent memory, Memory snapshots, About |
| General | Workspace | Machine, Toolchains, Databases, Preview subdomains, Internal repos, Export / import, Danger zone |
| Agents | | Connection status |
| Agents | Agents in use, Other agents | one tab per agent |
| Agents | Shared keys and providers | one tab per provider your organisation allows |
| Connections | | Add a connection: the services that are not connected yet, in the same groups |
| Connections | Git | One page each: GitHub, Bitbucket, GitLab / Gitea / Forgejo, Subversion, Default commit identity |
| Connections | Chat and issues | One page each: Slack, Discord, Microsoft Teams (where the tenant offers it), Jira / Confluence |
| Connections | Operations and monitoring | One page each: PagerDuty, Grafana, Zabbix, Amazon CloudWatch, Agent Toolkit for AWS |
| Connections | Cloud | AWS profiles, SSM hosts, Google Cloud |
| Connections | Tools | MCP servers |
| Connections | Access from outside | MCP tokens, Connected apps (where the deployment supports MCP OAuth), Workspace SSH (where the deployment serves it) |
| Reports | | Agent usage, Subscription usage, Cloud cost, Running time, MCP call counts |

The scopes **Tenant** and **Deployment** appear for the administrators of a tenant and of the deployment. **Tenant** holds the [Tenant settings](#tenant-settings), and **Deployment** holds [Admin](#admin). **Reports** is also an item of the account menu.

- It remembers the tab you opened last and reopens there. Each scope also remembers its own.
- Going to another tab, tenant or member, or back to work, with input that is not saved asks first.
- The search field above the tabs finds a tab or a single setting by its label, tab name or a related word, including former names, in English or Japanese whatever the display language. Every word has to match; full and half width, upper and lower case, and hiragana and katakana count as the same. Arrow keys choose a result, Enter opens it and Esc clears the search. Tenant and deployment administrators also find the tabs and settings of Tenant settings and Admin there, as far as their role shows them.
- On a phone it opens as a list below the scopes, then the tab. Back returns to the list; back again closes it.
- Some tabs need the workspace running, because the setting itself lives inside the workspace. While it is stopped the tab says so and offers a "Start workspace" button.
- See [Where settings are saved](../user/settings/display.md#where-it-is-saved) for browser-local settings and settings that apply on another computer.

| Tab | Settings | Page |
|---|---|---|
| Display | language, region format, time zone, theme, density | [Change the display and your account](../user/settings/display.md) |
| Account | sign-in methods linked to your account | [Change the display and your account](../user/settings/display.md#add-a-sign-in-method) |
| Keyboard | shortcuts and rebinding | [Use the keyboard and the command palette](../user/start/shortcuts.md#change-the-keys) |
| Read aloud | speech engine and voice | [Use read-aloud](../user/settings/read-aloud.md) |
| Notifications | what you are told about, and how | [Get notified](../user/settings/notifications.md) |
| Limit board | who in this tenant may see where you stand on usage limits, and how much (hidden by default); what teammates publish to you | [Show each other where you stand on usage limits](../user/team/usage-limits.md) |
| Sessions | what applies to every session whatever its agent: when stopped sessions are archived, the budget for new sessions, messages between sessions, starting sessions from sessions and children per session, telling sessions about their PR's feedback, past-session search with the `search_sessions` tool (the command palette's Conversations mode works either way) | [Stop and resume a session](../user/sessions/stop-resume.md#leave-a-session-stopped), [Stop a session that spends too much with a budget](../user/sessions/budget.md), [Let sessions message each other](../user/fleet/messages.md), [Start child sessions from a session](../user/fleet/child-sessions.md) |
| Assistant | the assistant chat's agent and model | [Ask an assistant](../user/chat/assistant.md#choose-the-reply-language-and-the-models), [Hand work to the Fleet Operator](../user/fleet/operator.md#adjust-the-automatic-replies) |
| AI assistance | default agent/models for titles, branch names, reply/edit suggestions, plan updates and translation; per-feature on/off plus per-feature agent/model override | [Set up AI assistance](../user/chat/purpose-assistants.md#set-up-ai-assistance) |
| Image generation | image generation for sessions (the `generate_image` tool) and the image provider order | [Have a session make images](../user/images/from-session.md) |
| Agent instructions | text added to every agent you start in this workspace | [Write down how you work, once](../user/agents/instructions.md) |
| Skills | each agent's personal skills (Claude, Codex, Grok Build, OpenCode, Muse): the folders read, which copy wins, and each file's content; read-only | [Bring your Claude Code setup](../user/agents/bring-claude-setup.md#inspect-skills) |
| Agent memory | Agent Fleet's own shared memory, in four views: Memories (browse, search, create, edit, pin, forget, unforget, purge), Changes (the change list, with revert and forget), Import & export (a hub of cards: import from Claude Code, muse or a memory bundle, write back to Claude Code, project move) and Settings (the sessions' switch with the sync status, outside access) | [Read and correct agent memory](../user/memory/overview.md) |
| Memory snapshots | version management of each agent kind's own memory, in three views: History (with Restore this point; the Agent Fleet memory writes are hidden unless you ask), Targets (the roots, codex memories, automatic snapshots) and Export & import | [Restore memory from a snapshot](../user/memory/snapshots.md) |
| About | the deployment version and image, the Console's build, and a link that opens the third-party licence notices in a Markdown pane | [Where the licences are](../user/security/licenses.md) |
| Connection status | logins that have expired; a diagram of which agent can use which model provider; a table of the agents with whether each is ready, needs attention, is not connected or is off, what it can use now and what is left of its subscription; removing stored credentials your organisation's policy does not allow, and resetting your own switches | [Choose an agent](../user/agents/choose.md#connect) |
| Claude Code, Codex, OpenCode, Antigravity, GitHub Copilot, Pi, Cursor, Grok Build, Kiro, Muse Code, llama.cpp | one tab per agent your organisation allows, those in use first: on/off, install and update (Grok Build, Kiro, Muse Code), its own sign-in (for OpenCode also the billing choice and the keys only it uses, for llama.cpp your own server), the model providers it can use with who pays and whether each is ready, and its behaviour: default route, launch defaults (model, effort, start mode, tool permissions), models to exclude, thinking and streaming display, auto-resume, Remote Control, notifications, idle compaction, the 400K auto-compact window, RTK, Muse Code contributor mode | [Choose an agent](../user/agents/choose.md#choose-the-behavior), [Handle credentials safely](../user/security/credentials.md) |
| Anthropic API key, OpenAI API key, Gemini API key, Amazon Bedrock, This deployment's engine | one tab per key or connection that several agents can use, with who pays and a read-only list of the agents that can use it. A key is saved and removed here; the AWS profiles marked as a model route and the deployment's engine are only shown | [Choose an agent](../user/agents/choose.md#connect), [Handle credentials safely](../user/security/credentials.md) |
| GitHub, Bitbucket, GitLab / Gitea / Forgejo, Subversion, Default commit identity | the connection or the credentials, its commit identity, and the identity for repositories with no other | [Connect a Git service](../user/code/connect-git.md) |
| PagerDuty, Grafana, Zabbix, Amazon CloudWatch, Agent Toolkit for AWS | the connections of each monitoring tool | [Connect monitoring tools](../user/integrations/ops-monitoring.md) |
| Jira / Confluence | the Jira connection that feeds the Issue tracker view, and its site | [Connect an issue tracker](../user/integrations/issue-tracker.md) |
| Slack, Discord | the chat bridge, and what it posts | [Connect Discord and Slack](../user/integrations/chat-bridge.md) |
| Microsoft Teams | your sign-in to Microsoft; absent where the tenant has no app for it | [Use Microsoft Teams](../user/integrations/teams.md) |
| MCP servers | integration servers available to your agents, and catalog search and setup where enabled | [Add an MCP server to your sessions](../user/integrations/mcp-servers.md) |
| AWS profiles | the profiles that `af-aws-exec`, SSM hosts and the AWS connections sign in with | [Use AWS SSO](../user/integrations/aws-sso.md) |
| SSM hosts | EC2 instances to log in to through Session Manager | [Log in to EC2 with SSM](../user/integrations/aws-ssm.md) |
| Google Cloud | Google Cloud profiles that `af-gcloud-exec` runs commands with | [Use Google Cloud](../user/integrations/gcloud.md) |
| MCP tokens | tokens for driving your sessions from outside and, with the Agent memory setting, for using your Agent Fleet memory from an outside agent | [Drive your workspace from an external Claude](../user/outside/external-claude.md) |
| Connected apps | the apps that connected to your workspace by signing in, each with its recent calls and a revoke button | [Connect a remote MCP client by signing in](../user/outside/oauth-client.md) |
| Workspace SSH | the install command for `af-ssh-helper`, and the computers you signed in with it, each with a revoke button; whether SSH keeps your workspace awake, with renew and stop buttons, and the host key, with an approval when it changed; absent where the deployment does not serve Workspace SSH | [Connect to your workspace over SSH](../user/workspace/ssh.md), [Update, sign out and manage your SSH devices](../user/workspace/ssh-devices.md) |
| Agent usage | your token spend, by feature, agent and model | [Check prices and usage](../user/agents/usage.md#token-usage-breakdown) |
| Subscription usage | how much of each subscription window you had left over time, per agent | [See how your own limits moved over time](../user/team/usage-limits.md#see-how-your-own-limits-moved-over-time) |
| Cloud cost | your share of the deployment's cloud spend | [See running time and cloud cost](../user/workspace/cost.md#see-the-cloud-cost) |
| Running time | when your workspace was running (a 24-hour x date heatmap) | [See running time and cloud cost](../user/workspace/cost.md#see-the-running-time) |
| MCP call counts | how many tool calls your workspace sent to the MCP servers your tenant distributes, by day (counts, not money) | [Add an MCP server to your sessions](../user/integrations/mcp-servers.md#see-your-mcp-call-counts) |
| Machine | the instance your workspace runs on (kind, architecture, vCPU, memory, disk), its usage, and memory pressure (measured only) | [See your machine and its usage](../user/workspace/machine.md) |
| Toolchains | JDK and other per-workspace toolchains; agent CLI updates; start at sign-in (only where your tenant has it on); automatic image refresh | [Choose your toolchains](../user/workspace/toolchains.md), [Start your workspace when you sign in](../user/workspace/toolchains.md#start-your-workspace-when-you-sign-in), [Restart onto a new image automatically](../user/workspace/toolchains.md#restart-onto-a-new-image-automatically) |
| Databases | this workspace's PostgreSQL / MySQL for database-backed tests (install, start, stop, create, reset) | [Run database-backed tests](../user/workspace/databases.md#manage-them-from-the-console) |
| Preview subdomains | the URL that opens the app you are building (only where they are issued) | [Use preview subdomains](../user/preview/subdomains.md), [Try Google sign-in on a preview](../user/preview/dev-signin.md) |
| Internal repos | repositories hosted by the deployment itself | [Use the built-in Git](../user/code/internal-git.md) |
| Export / import | take your settings to another deployment | [Export and import your settings](../user/workspace/export-import.md) |
| Danger zone | destructive actions on your own workspace | [Recreate the workspace](../user/workspace/recreate.md) |

### When settings take effect

| Timing | Settings |
|---|---|
| Immediately | Display, keys, speech, notifications; adding and removing connections; the stopped-session archive period (on the next session-list refresh); start at sign-in and automatic image refresh on Toolchains |
| From the next session you start | Agent behaviour settings, agent instructions, session-to-session messaging, starting sessions from sessions, past-session search (turning it off also refuses running sessions' searches at once), Agent Fleet memory (likewise), image generation, MCP servers |
| From the next chat message | Assistant settings; operations and monitoring connections (when used from an assistant) |
| After stopping and starting the workspace | Toolchains (time zone, language versions); Machine (a size or class your admin changed) |

### Find a settings tab

| Goal | Tab |
|---|---|
| Text is too small / change the colours | Display |
| Sign in with another method too | Account |
| Send with Enter | Keyboard (send key) |
| Switch panes by tab | Display (main area layout) |
| Rebind a shortcut / pass keys to the terminal | Keyboard |
| Have replies read out loud | Read aloud |
| Silence Slack without disconnecting | Notifications (service notifications) |
| Make the assistant answer in English | Assistant (output language) |
| Let the operator run ahead, or stop it | Assistant (autopilot, auto-reply) |
| Stop AI from writing titles or reply suggestions | AI assistance (per-feature on/off) |
| Run only the assistance on a cheap model | AI assistance (priority, models) |
| I keep typing the same preamble | Agent instructions |
| Sign in to Claude / Codex | Agents → Claude Code / Codex |
| Stop a model that bills extra from being picked | Agents → the agent (models to exclude) |
| Keep stopped sessions in the list longer, or out of it sooner | Sessions (archive stopped sessions after) |
| Let sessions talk to each other | Sessions (session-to-session messaging) |
| Stop sessions from searching past conversations | Sessions (past-session search) |
| Let agents share what they learn across kinds | Agent memory (Settings) |
| Let a session see what the other sessions are doing | Nothing to set: every session can ([Let a session see the fleet](../user/fleet/fleet-visibility.md)) |
| Have a session leave you a note about what it noticed | Nothing to set: every session can ([Let a session see the fleet](../user/fleet/fleet-visibility.md)) |
| Clone a private repository | Connections → GitHub, or the service that hosts it |
| Get help investigating an incident | Connections → Operations and monitoring |
| Start work from a ticket or an issue | Connections → Jira / Confluence |
| Follow progress while away from the desk | Connections → Slack or Discord |
| Let the AI use an in-house tool | MCP servers |
| Drive it from the Claude on my laptop | Connections → MCP tokens |
| Connect to my workspace over SSH, or sign a lost computer out | Connections → Workspace SSH |
| Find out what the tokens went on | Agent usage |
| Find out what my workspace costs to run | Cloud cost |
| I want to know when my workspace was actually running | Running time |
| It memorised something wrong | Agent memory (Memories, Changes); Memory snapshots (History) |
| Change the Java / Node version | Toolchains |
| Run a test suite that needs a database | Databases |
| Show the app you are building to someone | Preview subdomains |
| Get into another server | SSM hosts |
| Run commands in my Google Cloud projects | Google Cloud |
| Keep code that cannot leave the building | Internal repos |
| Take my settings to another environment | Export / import |
| The environment is broken | Danger zone |

## Tenant settings

They are the scope **Tenant** of **Settings**; **Tenant settings** in the account menu opens it directly. The top bar always names the tenant whose settings are shown. If you administer more than one, choose another there.

| Tab | Settings |
|---|---|
| Members | the roster; per-member resources, sessions and operations |
| Engine access | per role (chat `llm`, image generation `image`) of the deployment's self-hosted engines: every member, or only the members you tick, within what the deployment administrator allows the tenant |
| Model access | what members can use and who restricts what (Overview); the tenant's restriction by type of credential and where prompts go, with individual changes and the self-hosted servers it approves (Restrictions); members' budgets for provided models (Provided models & budgets) ([Choose which models members may use](../admin/access/model-access.md)) |
| Sessions | everything running in the tenant right now |
| Limits & idle | the limits in force (read-only; a deployment administrator sets them), and, once Web Push is on, whether push notifications include the question text ("Include the question text in push notifications") |
| Limit board | whether the tenant's members can publish their usage-limit state at all (on by default; each member is still hidden until they opt in) |
| Sign-in methods | your own IdP or GitHub organisation as a way in (needs approval) |
| Sign-in rules | join mode and domains in force (read-only) |
| Allowed networks | where members may connect from; the same screen carries the **MCP OAuth** panel, which decides whether outside apps may connect to the tenant through OAuth ([Distribute an MCP server to everyone](../admin/mcp-distribute.md#stop-outside-apps-from-connecting-with-oauth)); where the deployment serves Workspace SSH it also carries the **Workspace SSH** panel, the tenant switch that lets members connect to their own workspace over SSH (off by default; [Allow Workspace SSH for a tenant](../admin/access/workspace-ssh.md)) |
| Integration OAuth apps | your tenant's own OAuth apps for GitHub / Bitbucket |
| MCP distribution | integration servers handed to every member, the MCP catalog's add policy, and the featured list ([Distribute an MCP server to everyone](../admin/mcp-distribute.md)) |
| MCP call counts | tool calls each member sent to the distributed servers, by day and server, with closure and coverage ([Read the MCP call counts](../admin/mcp-distribute.md#read-the-mcp-call-counts)) |
| Branch naming rules | the tenant's default for naming new branches and choosing their base, per repository pattern (a JSON list); members' workspaces pick it up within five minutes. Advice only: a name that does not follow it gets a warning, never a refusal |
| Watch sources | whether members may mark their own MCP servers as watch sources. Block (default) refuses the setting and stops every source in the tenant ([Allow MCP servers as watch sources](../admin/watch-sources.md)) |
| Assistant sources | whether the Assistant may read MCP servers members saved as its sources. Block is the default ([Allow MCP servers as sources of the Assistant](../admin/assistant-sources.md)) |
| Memo auto-run | whether members may give a memo category auto-run settings. Block (default) refuses new settings; settings that already exist stay and can still be read and removed. Turn it on only after every Control Plane of the deployment runs the version that has this tab, and the Console is updated. Workspaces need the updated Agent, so members restart them before runs start by themselves ([Allow memo auto-run](../admin/defaults/memo-auto-run.md)) |
| External memory access | whether members may use their Agent Fleet memory from an agent outside Agent Fleet through `/mcp` or the memory-only `/mcp/memory`. Allow (default) lets members opt in; Block withholds the memory tools from the whole tenant ([Allow memory use from outside](../admin/memory-outside.md)) |
| Member defaults | the agent the first-run card names in its "Connect an agent" step (Claude, Codex, opencode, Cursor, Grok Build, Copilot, Kiro, Muse, or none). Members read it whenever the Console loads. It names, never restricts: connecting any other agent completes the step ([Set member defaults](../admin/defaults/members.md)) |
| Audit | who changed what, when |
| Running time | per-member workspace uptime, exportable, plus an hour-by-hour heatmap of the whole tenant |
| Cloud cost | the tenant's cloud spend, per member, only where the deployment runs on AWS ([Read running time and cloud cost](../admin/usage.md#read-cloud-cost)) |
| Inference engine models | opens the model catalogue to add models to the self-hosted engines (only where the deployment administrator granted the tenant model ingest; enabling a model stays with the deployment administrator) |

## Admin

The scope **Deployment** of **Settings**, for deployment administrators only ([Roles](roles.md)). The shield-icon **Admin** item of the account menu opens it directly. Its list of tabs contains **Tenants**, **Deployment**, and **Across tenants**.

- **Slots** is available on `ecs-ec2`.
- **Inference engines** and **API tokens** are available where the Control Plane serves the engine panel.
- **Cloud cost** is available on AWS deployments.

| Section | Configures | Details |
|---|---|---|
| Tenants | creating tenants; each tenant's limits and idle auto-stop, its use of the self-hosted engines and its model-ingest grant, its members | [Install Agent Fleet](../operate/install.md#7-add-members) |
| Sign-in method register | approving the sign-in methods tenants define for themselves | [Approve a tenant's own sign-in](../operate/signin/tenant-idp.md) |
| Egress | outbound traffic from workspaces: observe (log-only) or enforce, the allowlist, members' proposals | [Control outbound traffic](../operate/secure/egress.md) |
| MCP sign-in hosts | which client hosts the MCP OAuth server trusts (deployment-wide) | [Operate MCP sign-in](../operate/secure/mcp.md#decide-which-client-hosts-to-trust) |
| Read aloud | the speech engine's mode, and the shared pronunciation dictionary | [Run the read-aloud engine](../operate/engines/read-aloud.md) |
| Appearance | the deployment's colour and label, to tell one deployment from the next | [Tell deployments apart](../operate/run/deployment-label.md) |
| Dev sign-in | the development OIDC IdP switch, for apps on preview subdomains | [Use development sign-in](../operate/secure/dev-signin.md#turn-the-development-oidc-idp-on-or-off) |
| New releases | the switch for the notice that a newer release is out (deployment administrators only; off means no lookup) | [Know when a new release is out](../operate/run/upgrade.md#new-release-notifications) |
| Model access | who decides what (the operator setting, read-only); the restriction for all tenants; the tenants, each opened on its own page to change the restriction on it and its provided-model grant; the provided-model source | [Choose which models members may use](../admin/access/model-access.md#deployment-controls) |
| Inference engines | the self-hosted engines: mode, GPU class, model catalogue, state and history | [Run inference engines on your own GPUs](../operate/engines/gpu.md) |
| API tokens | the Hugging Face and Civitai tokens, and the Civitai Red switch, for taking models in | [Take models into the inference engines](../operate/engines/models.md#register-the-tokens) |
| Slots | the `ecs-ec2` slot pool: replacing slots, force-stopping a wedged one | [Replace and stop slots](../operate/aws-ecs/slot-maintenance.md) |
| Sessions, Running time, Cloud cost, Audit, MCP | the tenant views, across every tenant | [admin/](../admin/README.md) |

## Deployment variables

Set environment variables before starting the Control Plane. This section lists the main configuration variables. See the annotated `deploy/compose/.env.example` for most variables.

| Variable | Behavior |
|---|---|
| `AF_RUNTIME` | Sets the [deployment target](deploy-targets.md). Unknown values are rejected at startup. |
| `AUTH` | Selects the sign-in method. Use `oauth` for Control Plane sign-in, `proxy` for an upstream gateway, or `dev` for single-user access without sign-in. There is no default. Without a value, the Control Plane refuses to start. The native runtime uses `dev`. Docker and cloud runtimes also require `AF_ALLOW_INSECURE_DEV_AUTH=1` for `dev` and reject it when `PUBLIC_BASE_URL` uses HTTPS. |
| `DATA_DIR` | Sets the directory that stores all persistent state. Back up this directory. |
| `AF_MASTER_KEY` | Provides the root key for encryption at rest. Losing this key makes stored credentials unrecoverable. |
| `AF_KEY_CUSTODIAN` | Selects how encryption keys at rest are managed. The default `local` mode derives the key from `AF_MASTER_KEY`. The `kms` mode uses AWS KMS and requires `AF_KMS_KEY_ID`. Unknown or incomplete settings are rejected at startup. See [Put the keys at rest on AWS KMS](../operate/keys/kms.md). |
| `AF_WORKSPACE_DEK` | Configures [data encryption keys per home directory](#per-home-encryption-keys). |
| `SUPER_ADMIN_EMAILS` | Specifies the email addresses of deployment administrators. |
| `PUBLIC_BASE_URL` | Sets the public URL. OAuth callback URLs are derived from it. |
| `WS_MEMORY` | Sets the default workspace memory limit. |
| `AF_PREVIEW_DOMAIN` | Sets the parent domain of preview subdomains (`<workspace>-<port>.<domain>`). This domain requires a wildcard DNS name and certificate. When unset, only the Console's preview path is available. Set `AF_COOKIE_SECRET` and `PUBLIC_BASE_URL` as well. Without either value, preview sign-in cannot be verified or has no Console return URL, and the Control Plane logs a startup warning. |
| `AF_PREVIEW_GATEWAY_COOKIES` | Names the sign-in cookies of an authentication gateway in front of the Control Plane, so that a preview subdomain does not pass them to the app. Comma-separated; a trailing `*` matches the start of a name. The default cookie names of oauth2-proxy, AWS ALB, Cloudflare Access, Google IAP, mod_auth_openidc and Authelia are always held back. Set this if your gateway uses another name and its cookie covers the preview domain. The Console's preview path passes no cookies to the app. |
| `AF_DEV_IDP` | `0` locks the development sign-in (an OIDC provider on the Console's origin that a member's app on a preview subdomain can sign in with in place of Google) off, whatever the deployment administrator's switch says. Unset leaves it to that switch, which is on by default. It is only served where `AF_PREVIEW_DOMAIN` and `PUBLIC_BASE_URL` are set. |
| `AF_MCP_ENABLED` | `true` serves the `/mcp` endpoint and the memory-only `/mcp/memory` with personal access tokens. Other values, including `1`, leave the endpoints disabled. A separate [memory access setting](../admin/memory-outside.md) applies within each tenant. |
| `AF_MCP_OAUTH` | `1` also makes the Control Plane an OAuth authorization server for `/mcp`, so hosted clients connect by signing the member in. Needs `AF_MCP_ENABLED=true` and an `https` `PUBLIC_BASE_URL`; with any of the three missing the OAuth paths answer 404. Each tenant can still switch it off for itself ([Distribute an MCP server to everyone](../admin/mcp-distribute.md#stop-outside-apps-from-connecting-with-oauth)); [Operate MCP sign-in](../operate/secure/mcp.md#sign-remote-mcp-clients-in-with-oauth) has the rest. |
| `AF_GITHUB_WEBHOOK_SECRET` | The webhook secret of this deployment's GitHub App. Set, the Control Plane accepts the App's deliveries at `/webhooks/github` (set the App's webhook URL to `<PUBLIC_BASE_URL>/webhooks/github`) and uses them only to tell running workspaces to check a public repository's pull request sooner; unset, that endpoint does not exist and watches rely on polling alone. Deliveries about private repositories are ignored on this path. Nothing of a delivery is passed on. |
| `AF_WEB_PUSH`, `AF_WEB_PUSH_VAPID_PRIVATE_KEY`, `AF_WEB_PUSH_SUBJECT`, `AF_WEB_PUSH_ENDPOINT_HOSTS`, `AF_NOTIFICATION_DRAIN_INTERVAL` | Web Push to members' phones and computers. Only `true` turns it on, and then the VAPID private key and a `mailto:` or `https:` contact are required; with either missing or malformed the Control Plane logs a warning and runs without it. Off by default ([Switch on Web Push](../operate/run/web-push.md)). |
| `AF_SSH`, `AF_SSH_HELPER_MIN`, `AF_SSH_HELPER_LATEST`, `AF_SSH_HELPER_INSTALL_URL` | Workspace SSH. `AF_SSH=1` serves the sign-in, devices and relay, and needs an `https` `PUBLIC_BASE_URL`; each tenant must also opt in. `AF_SSH_HELPER_MIN` (normally unset) refuses older helpers and `AF_SSH_HELPER_LATEST` only announces the newest one; `AF_SSH_HELPER_INSTALL_URL` (normally unset) is the mirror address the Console's install command uses, and has no template line ([Turn on Workspace SSH](../operate/secure/workspace-ssh.md), [Workspace SSH reference](workspace-ssh.md#environment-variables)). |
| `AF_MCP_OAUTH_TRUSTED_HOSTS` | The client hosts or `https://host/path` URL prefixes MCP OAuth trusts, comma-separated (a bare host means any path); the default is `https://claude.ai/api/mcp/auth_callback`, `claude.com` and `chatgpt.com`, and `none` leaves loopback clients only. A list saved under **Admin → Deployment → MCP sign-in hosts** wins over this variable ([Operate MCP sign-in](../operate/secure/mcp.md#decide-which-client-hosts-to-trust)). |
| `AF_MCP_CATALOG`, `AF_MCP_CATALOG_REGISTRY_URL` | The MCP catalog members search and add servers from, with mcporigin's verdicts as badges. On by default, also on a deployment upgraded from a version that had it off: unset or empty, `1`, `true`, `on` and `yes` turn it on, `0`, `false`, `off` and `no` turn it off (spaces around the value and letter case do not matter), and any other value leaves it off with a startup warning, so a typo never opens it. `AF_MCP_CATALOG_REGISTRY_URL` reads another registry in place of the official one; mcporigin judges only the official one, so its servers show as Not judged ([Configure MCP connections and OAuth](../operate/secure/mcp.md#the-mcp-catalog)). |
| `AF_MCP_CATALOG_FEATURED` | The featured list's own switch (tenant administrators apply mcporigin's shortlist above the catalog search). On by default, read like `AF_MCP_CATALOG`: unset or empty, `1`, `true`, `on` and `yes` turn it on, `0`, `false`, `off` and `no` turn it off, and any other value leaves it off with a startup warning. Off, the Control Plane does not fetch the shortlist, does not read ahead the Registry versions it lists and applies nothing automatically; members see no featured list, and **Check for a newer list now** is refused. The rest of the catalog keeps working. `AF_MCP_CATALOG` off wins over it. On ECS, `update.sh --mcp-catalog-featured off` ([Configure MCP connections and OAuth](../operate/secure/mcp.md#the-mcp-catalog)). |
| `AF_MCP_CATALOG_VERIFY` | Verifies the signed mcporigin shortlist manifest by default. Set `off` to accept shortlist publications without signature verification. Any other value requires verification. This switch applies only to the shortlist. |
| `AF_DATA_DURABLE_REQUIRED` | Controls the [durability check for the Control Plane data directory](#durable-storage-for-internal-git). |
| `AF_EFS_BACKUP` | Not set by hand: on `ecs` / `ecs-ec2`, `update.sh` and `standup.sh` fill it from the ingress stack's `EfsBackup` parameter (`present`, `off` or `missing`), and `missing` raises the Admin screen's "no daily EFS backup" banner ([Upgrade](../operate/run/upgrade.md#efs-backup-warning)). |
| `AF_SESSION_IDLE_TIMEOUT`, `AF_WS_IDLE_TIMEOUT`, `AF_BACKGROUND_HOLD_MAX`, `AF_WORKSPACE_START_DEADLINE` | Configure when idle sessions and workspaces stop. See [Limits and defaults](limits.md#deployment-defaults-and-limits) and [Use idle stop and force-stop](../operate/run/idle-stop.md#set-the-idle-auto-stop-times). |
| `AF_MEMO_QUEUE_REPO_SETTINGS` | Whether members can compare a memo category's auto-run settings with the repository's `.agent-fleet/autorun.yaml`, approve the difference and export their settings as YAML ([Keep auto-run settings in the repository](../user/chat/memo-auto-run-repo-file.md)). On by default; `0`, `false`, `no` or `off` turns it off: the Console hides the card and the routes answer 404, and the settings already approved stay as they are. Anything else keeps the default. |
| `AF_MEMO_QUEUE_REPO_RECHECK` | Sets the [recheck interval for repository auto-run settings files](#auto-run-settings-file-rechecks). |

### Per-home encryption keys

`AF_WORKSPACE_DEK` defaults to `derived`. Set it to `random` to use a dedicated AWS KMS-encrypted key for each member's home directory. The `random` mode requires `AF_KEY_CUSTODIAN=kms`.

After migration, the credential store cannot be opened with a key derived from `AF_MASTER_KEY`. Disabling the KMS key prevents the Control Plane from unwrapping the dedicated key. Copies already handed to the workspace and its runtime can still open the store.

> [!WARNING]
> Disabling `random` does not reverse migration. See [Give each home its own key](../operate/keys/home-keys.md).

### Durable storage for internal Git

`AF_DATA_DURABLE_REQUIRED=1` enables a durability check for the Control Plane data directory (`WS_DATA`). ECS stacks set it when provisioning a durable data filesystem. The check is disabled when the variable is unset.

The internal Git provider is disabled if the directory is under `/tmp`, on `tmpfs`, or on the container root filesystem (`overlay`). Repository creation and operations under `/git/` (clone, push, and LFS) return HTTP 503 with `git_data_not_durable`. The Internal repos tab shows the error.

The Control Plane logs a warning and starts normally. Console and sessions remain available. On every runtime, the Control Plane logs any listed internal repository whose bare repository is missing from disk at startup. It leaves repository data intact.

### Auto-run settings file rechecks

Set `AF_MEMO_QUEUE_REPO_RECHECK` to a Go duration such as `6h`. An unset value, `0`, or an invalid duration disables the recheck. This setting requires `AF_MEMO_QUEUE_REPO_SETTINGS` to be enabled.

For categories with "Run by itself" enabled, the Control Plane fetches the settings file once per member and repository in the member's workspace. It skips a fetch or recheck in the following cases.

- The workspace is stopped. The recheck leaves it stopped.
- The category was checked less than half an interval ago with its current name and settings.
- The tenant blocks memo auto-run.
- A read for the member is still running when the next interval begins. The next pass proceeds without waiting for it.

Members are checked concurrently, with at most six active reads overall and at most two per Git host. The host comes from the remote in the last response for that repository. Repositories without a response since the Control Plane started share a separate limit of two. Reads waiting for host capacity do not count toward the six active reads.

> [!NOTE]
> Rechecks leave the saved settings unchanged. The Console can mark a category when the file differs or contains errors. A failed read keeps the previous record, so the absence of a mark does not confirm a match.

### On AWS ECS

The ECS stacks take no free-form environment: a Control Plane variable reaches the task only
through a `30-ingress.yaml` parameter. Every parameter below defaults to empty (or `off`), and an
empty one adds no environment entry, so the Control Plane keeps its own default.

| Variables | Stack parameters |
|---|---|
| `AF_SESSION_IDLE_TIMEOUT`, `AF_INTERACTION_IDLE_TIMEOUT`, `AF_WS_IDLE_TIMEOUT`, `AF_PRESENCE_IDLE_TIMEOUT`, `AF_BACKGROUND_HOLD_MAX`, `AF_WORKSPACE_START_DEADLINE`, `AF_USAGE_SAMPLE_INTERVAL` | `SessionIdleTimeout`, `InteractionIdleTimeout`, `WsIdleTimeout`, `PresenceIdleTimeout`, `BackgroundHoldMax`, `WorkspaceStartDeadline`, `UsageSampleInterval` (Go durations; `0` turns the timer off) |
| `AF_GITHUB_LOGIN_CLIENT_ID`, `AF_GITHUB_LABEL_JA`, `AF_GITHUB_LABEL_EN`, `AF_GITHUB_MEMBERSHIP_TTL`, `AF_GITHUB_MEMBERSHIP_GRACE` | `GithubLoginClientId`, `GithubLabelJa`, `GithubLabelEn`, `GithubMembershipTtl`, `GithubMembershipGrace` |
| `AF_LLM_URL`, `AF_COMFY_URL`, `AF_REMOTE_ENGINE_URL`, `AF_REMOTE_ENGINE_KEYS` | `LlmUrl`, `ComfyUrl`, `RemoteEngineUrl`, `RemoteEngineKeys` |
| `AF_GITHUB_LOGIN_CLIENT_SECRET`, `AF_COMFY_API_KEY`, `AF_REMOTE_ENGINE_TOKEN` | the switches `GithubLoginSecret`, `ComfyApiKey`, `RemoteEngineToken` (`on`): the value is read from the SSM SecureString `<SsmPrefix>/github-login-client-secret`, `/comfy-api-key`, `/remote-engine-token`, which must exist first |
| `AF_WEB_PUSH`, `AF_WEB_PUSH_VAPID_PRIVATE_KEY`, `AF_WEB_PUSH_SUBJECT`, `AF_WEB_PUSH_ENDPOINT_HOSTS`, `AF_NOTIFICATION_DRAIN_INTERVAL` | `WebPush` (`on` sets `AF_WEB_PUSH=true` and reads the key from the SSM SecureString `<SsmPrefix>/web-push-vapid-key`), `WebPushSubject`, `WebPushEndpointHosts`, `NotificationDrainInterval`; the last three are read only with `WebPush=on` |

A variable with no parameter keeps the Control Plane's default on ECS: `AF_MEMO_QUEUE_REPO_SETTINGS` stays on and `AF_MEMO_QUEUE_REPO_RECHECK` stays off.

`WS_ENV` has no parameter on ECS on purpose: it carries free-form `KEY=VAL` pairs, secrets
included, in plain environment. The parameters are set with a targeted `aws cloudformation deploy` of `30-ingress.yaml`
(`update.sh` overrides only `ImageTag` and the facts it reads from the other stacks:
`EfsBackup`, `WorkspaceSubnets`, `EgressProxyAddr`, `EgressTokenSecretArn` and `EgressArchiveBucket`); see
[`deploy/aws/ecs/cfn/PARAMETERS.md`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#control-plane-timers-github-sign-in-extras-and-lan--borrowed-engines).
A LAN engine is reachable from ECS only when the VPC has a route to it (VPN, peering).
