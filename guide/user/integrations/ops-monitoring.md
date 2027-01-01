---
audience: "anyone who wants an assistant or agents to help with incident response and monitoring lookups"
source_of_truth: "the Console's Settings > Connections > \"Operations and monitoring\" and the MCP servers it starts inside the workspace"
---

# Connect monitoring tools

English | [日本語](ops-monitoring.ja.md)

Connect PagerDuty, Grafana, CloudWatch, Zabbix, and AWS so the "SRE Assistant" can inspect live incidents, metrics, and logs to help triage impact and form root-cause hypotheses. Zabbix and AWS are also available to agents in coding sessions.

The assistant operates read-only: it never acknowledges or resolves incidents or problems, or modifies AWS resources, providing recovery steps only.

| Tool | Required input | Where it can be used |
|---|---|---|
| PagerDuty | API key | Assistant |
| Grafana | URL and service account token | Assistant |
| Amazon CloudWatch | AWS profile selection only | Assistant |
| Zabbix (5.0 / 5.2) | URL, user, and password | Assistant and agent sessions |
| Agent Toolkit for AWS | AWS profile selection only | Assistant and agent sessions |

## Connect the tools

Each tool has its own page. Open **⚙ Settings → Connections**, choose the tool, fill in its page, and select "**Connect**". A tool you have not connected is under "**Add a connection**", in the group "**Operations and monitoring**"; once connected it is in the list on the left with its state. The workspace must be running during setup.

![The Grafana page of Settings, which holds two connections labelled prod and stg, with "Add another" below them. In the list on the left PagerDuty reads "Connected", Grafana "2 added" and Amazon CloudWatch "1 added"](../../assets/ops-settings-en-light.webp)

### PagerDuty

- Paste an **API key**. A read-only key is recommended (created under Integrations > API Access Keys with "Read-only" selected in PagerDuty).
- Enable "**EU region**" only if you log in to PagerDuty at `app.eu.pagerduty.com`.

### Grafana

- Enter the **Grafana URL** and a **service account token**. A token with the Viewer role is recommended.
- Self-hosted Grafana, Grafana Cloud, and Amazon Managed Grafana are all supported.

**For Amazon Managed Grafana**

- Enter the workspace endpoint as the URL (`g-xxxx.grafana-workspace.<region>.amazonaws.com`).
- Create the token in Grafana's administration UI (Administration → Service accounts; requires admin privileges). With IAM permissions, you can also run `aws grafana create-workspace-service-account-token` through `af-aws-exec` with a profile.
- No IAM or SigV4 setup is required.
- Tokens expire after at most 30 days. When expired, issue a new token and paste it into the page again.

### CloudWatch

- Pick a profile registered in **⚙ Settings → "AWS profiles"** from the drop-down. No secret input is required.
- Region is optional; when blank, the profile's default region is used.
- If you manage `~/.aws` manually, select "**Manual entry (a profile in your own ~/.aws)**" and enter the profile name.

### Zabbix

Connects to a Zabbix 5.0 or 5.2 server through a read-only MCP server built into Agent Fleet. Zabbix 5.0 has no API tokens, so the connection stores a Zabbix user and its password.

- Ask your Zabbix administrator for a **dedicated read-only user**: user type "Zabbix User", with read permission on the host groups you want to see. The assistant and the agents see exactly what that user can see.
- Enter the **URL** you open the Zabbix frontend at (for example `https://zabbix.example.com/zabbix`). Only `https://` is accepted, because the password is sent to it. A page address copied from the browser works too: the page, `?…` and `#…` are dropped and the base is stored, ending in `/`. A last path segment ending in `.php` is read as a page; if the frontend lives in a directory with such a name, end the URL with `/`.
- The MCP server uses the saved password to log in and logs out when the chat or session ends. The page never displays the password. The workspace encrypts saved credentials when the deployment has an `AF_MASTER_KEY` ([Manage deployment keys](../../operate/secure/deployment-keys.md)).
- Zabbix queries use the API's read methods (`<object>.get`). Agent Fleet blocks changes such as acknowledging or closing problems or scheduling maintenance, regardless of the Zabbix user's rights.
- Tools: `zabbix_problems` (open problems), `zabbix_hosts`, `zabbix_items` (latest values), `zabbix_history`, and `zabbix_get` for any other read method.
- Zabbix 5.4 and later are refused with a message for now.
- The workspace must be able to reach the Zabbix server. If your Zabbix only accepts known addresses, ask for the workspace's outbound address to be allowed.
- If you use one Zabbix connection alongside an MCP server you registered as `zabbix`, rename your server to keep both available. The built-in connection uses `zabbix` as its server name.

### AWS

Connects to AWS's official MCP server (Agent Toolkit for AWS) for AWS documentation search, skill retrieval, and AWS API lookups. Profile and region selection match CloudWatch, plus two additional settings:

| Setting | Behavior |
|---|---|
| MCP endpoint | Selects the region where the MCP server itself runs (`us-east-1` or `eu-central-1`). Enter the region containing your resources in the "Region" field. |
| "**Write tools**" | Off (read-only) by default. Enabling it allows AWS API calls (`call_aws`) and script execution (`run_script`), which **can create, modify, and delete real AWS resources**. |

- Only Zabbix and AWS connect to agent sessions in addition to the assistant (excluding shell and SSM sessions). With several connections, every session gets all of them.
- To change settings after connecting, "**Disconnect**" and reconnect. "**Write tools**" resets to off.

### Connect several instances or accounts

Grafana, CloudWatch, Zabbix, and AWS can each hold several connections, for example one Grafana per environment or org, or one AWS account for production and one for staging.

1. On the page of a connected tool, select "**Add another**".
2. Enter a **label** for the new connection (for example `stg`). If the existing connection has no label yet, the form asks for one for it too (for example `prod`).
3. Fill in the rest as for the first connection and select "**Add**".

- Each connection becomes an MCP server of its own, normally named after the tool and the label: `grafana-prod`, `grafana-stg`. Mention the environment or the label in your question so the model picks the right server. An assistant of yours that picked one connection's own row gets no connection of that tool once that connection is removed, rather than another one.
- With a single connection, the server keeps its plain name (`grafana`, `cloudwatch`, `zabbix`, `aws`), so an existing connection keeps working unchanged.
- A label is up to 24 lowercase letters, digits, and hyphens. To change one, disconnect that connection and add it again; an assistant of yours that picked that connection alone has to pick it again.
- Each connection has its own "**Disconnect**". Disconnecting one leaves the others running.
- A read-only and a write-enabled AWS connection to the same account can coexist; give them different labels (for example `prod` and `prod-write`).
- Every connection starts one more MCP server, and each adds its full set of tools to the assistant. A CloudWatch server uses about 230 MB of memory and a Grafana server about 50 MB, so connect only the ones you use. A Zabbix server runs inside `workspace-agent` and starts no runtime of its own.

## Ask the SRE Assistant

Start a chat from "**New chat**" under Assistants and select "SRE Assistant".

> List the PagerDuty incidents that are open now and summarise how they unfolded

> Look at this service's error rate for the last hour in Grafana

> Analyse the ERRORs in this log group in CloudWatch

- The assistant separates facts from hypotheses and responds in the order of impact → likely causes → next actions. It can also draft external updates and postmortems.
- It performs no writes (no incident ack/resolve, schedule changes, or AWS resource edits), offering only recovery steps.
- Because the SRE Assistant is a built-in assistant, it cannot be edited. It gets every connection of every tool.

To give an assistant you created only some connections, open its edit form and pick them under "**MCP servers (optional)**". A tool with several connections lists each of them, plus "**Every connection**", which also takes in connections you add later. While a tool has a single connection, its one row means every connection too: an assistant that picks it also gets the connections you add later. To keep an assistant on one connection, add the second connection first and pick that connection's own row.

## When a change takes effect

| Target | Takes effect |
|---|---|
| Assistant | From your next chat message. |
| Sessions (Zabbix, AWS) | From the next session launched; running sessions are unaffected. |

Neither requires restarting the workspace.

## Use other monitoring tools

Tools without a page of their own (such as Zabbix 5.4 or later) can be registered as [MCP servers](mcp-servers.md).

1. In **⚙ Settings → "MCP servers"**, add the tool's MCP server following the tool's documentation.
2. Under "**Advanced**" → Used by, choose "**Assistant**" for chat use or "**Sessions**" for agent sessions.
3. For assistant use, select the server under "**MCP servers (optional)**" in the edit form of an assistant you created.

- Tools cannot be added to built-in assistants (SRE Assistant, Fleet Operator, Agent Fleet Assistant); create a custom assistant instead.
- To use Grafana, PagerDuty, or CloudWatch inside a Terminal (CLI) session, register their MCP servers the same way.
- Servers added manually with `claude mcp add` do not appear in assistant options; register them in Settings.

## Use it more safely

- **Alert payloads and logs can contain untrusted external input.** Keep connections read-only during normal triage.
- When testing write operations, use a dedicated assistant or session and ask explicitly.
- Read-only keys for PagerDuty, Viewer tokens for Grafana, and a read-only user for Zabbix are recommended. Agent Fleet also launches Grafana with write and admin tools disabled, and PagerDuty with write tools disabled.
- To simply read CloudWatch Logs without configuring a connection, have an agent run `aws logs tail` through [af-aws-exec](../../ref/cli/af-aws-exec.md) with a profile. The profile needs only permission to read logs.

## Troubleshooting

### CloudWatch or AWS tools fail with an SSO error

The selected profile's SSO login has not completed or has expired. Saving the connection still succeeds, but tool calls fail.

- Select "**Log in**" on that profile in **⚙ Settings → "AWS profiles"** ([Use AWS SSO](aws-sso.md#log-in)).
- Alternatively, open an SSM session for that profile once to log in.
- Or run `aws sso login` in a terminal against the connection's own config file, `AWS_CONFIG_FILE=~/.aws/af-ops/conn/<tool>-<id>.config aws sso login --profile <profile>`. Point at a connection's "SSO" mark on its page to see the file; it stays the same for as long as the connection exists. Do not use `~/.aws/af-ops/cloudwatch.config` or `aws.config` directly under `af-ops`: they follow whichever connection is listed first, and can be left naming a removed one if the folder cannot be written.

### Zabbix tools fail

The tool's message says why:

- `login as … failed`: the user or password is wrong, or the user is blocked. Disconnect that connection and add it again with the right password.
- `version … is not supported`: the server is not Zabbix 5.0 or 5.2.
- `answered with a redirect`: the frontend sends the API to another address (for example from a load balancer to its canonical host). Redirects are not followed, because the password would go with them; enter the address it redirects to.
- `did not answer JSON-RPC`: the URL is not the Zabbix frontend's. Enter the address you open Zabbix at in a browser, including its path (often `/zabbix`).
- A timeout or a connection error: the workspace cannot reach the server; see the reachability note under [Zabbix](#zabbix).

### Amazon Managed Grafana suddenly stops working

The token's lifetime (at most 30 days) has expired. Issue a new token, disconnect the Grafana card, and paste the new token.

### The assistant does not use the tools

- Confirm that the tool card reads "**Connected**".
- For a custom assistant, confirm that the server is selected under "**MCP servers (optional)**" in its edit form.
- With several connections, name the environment or the label in your question (for example "in the stg Grafana"). The model picks the server by its name, so a question that names neither may be answered from another connection.

## Related

- [Add an MCP server to your sessions](mcp-servers.md): connect tools without built-in cards
- [Use AWS SSO](aws-sso.md): profiles and logins used by CloudWatch and AWS
- [Connect Discord and Slack](chat-bridge.md): receive session notifications in chat
