---
audience: "anyone who wants an assistant or agents to help with incident response and monitoring lookups"
source_of_truth: "the Console's Settings > \"Ops & monitoring\" and the MCP servers it starts inside the workspace"
---

# Connect monitoring tools

English | [日本語](ops-monitoring.ja.md)

Connect PagerDuty, Grafana, CloudWatch, and AWS so the "SRE Assistant" can inspect live incidents, metrics, and logs to help triage impact and form root-cause hypotheses. AWS is also available to agents in coding sessions.

The assistant operates read-only: it never acknowledges or resolves incidents or modifies AWS resources, providing recovery steps only.

| Tool | Required input | Where it can be used |
|---|---|---|
| PagerDuty | API key | Assistant |
| Grafana | URL and service account token | Assistant |
| Amazon CloudWatch | AWS profile selection only | Assistant |
| Agent Toolkit for AWS | AWS profile selection only | Assistant and agent sessions |

## Connect the tools

Open **⚙ Settings → "Ops & monitoring"**, complete the card for each tool you use, and select "**Connect**". The workspace must be running during setup.

![The "Ops & monitoring" tab of Settings. PagerDuty, Grafana and CloudWatch are connected; the Agent Toolkit for AWS card, not yet connected, has pickers for the profile, the region and the MCP endpoint, and a "Write tools" switch](../../assets/ops-settings-en-light.webp)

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
- Tokens expire after at most 30 days. When expired, issue a new token and paste it into the card again.

### CloudWatch

- Pick a profile registered in **⚙ Settings → "AWS profiles/SSM"** from the drop-down. No secret input is required.
- Region is optional; when blank, the profile's default region is used.
- If you manage `~/.aws` manually, select "**Manual entry (a profile in your own ~/.aws)**" and enter the profile name.

### AWS

Connects to AWS's official MCP server (Agent Toolkit for AWS) for AWS documentation search, skill retrieval, and AWS API lookups. Profile and region selection match CloudWatch, plus two additional settings:

| Setting | Behavior |
|---|---|
| MCP endpoint | Selects the region where the MCP server itself runs (`us-east-1` or `eu-central-1`). Enter the region containing your resources in the "Region" field. |
| "**Write tools**" | Off (read-only) by default. Enabling it allows AWS API calls (`call_aws`) and script execution (`run_script`), which **can create, modify, and delete real AWS resources**. |

- Only AWS connects to agent sessions in addition to the assistant (excluding shell and SSM sessions).
- To change settings after connecting, "**Disconnect**" and reconnect. "**Write tools**" resets to off.

## Ask the SRE Assistant

Start a chat from "**New chat**" under Assistants and select "SRE Assistant".

> List the PagerDuty incidents that are open now and summarise how they unfolded

> Look at this service's error rate for the last hour in Grafana

> Analyse the ERRORs in this log group in CloudWatch

- The assistant separates facts from hypotheses and responds in the order of impact → likely causes → next actions. It can also draft external updates and postmortems.
- It performs no writes (no incident ack/resolve, schedule changes, or AWS resource edits), offering only recovery steps.
- Because the SRE Assistant is a built-in assistant, it cannot be edited.

## When a change takes effect

| Target | Takes effect |
|---|---|
| Assistant | From your next chat message. |
| Sessions (AWS) | From the next session launched; running sessions are unaffected. |

Neither requires restarting the workspace.

## Use other monitoring tools

Tools without a dedicated card (such as Zabbix) can be registered as [MCP servers](mcp-servers.md).

1. In **⚙ Settings → "MCP servers (used by sessions)"**, add the tool's MCP server following the tool's documentation.
2. Under "**Advanced**" → Used by, choose "**Assistant**" for chat use or "**Sessions**" for agent sessions.
3. For assistant use, select the server under "**MCP servers (optional)**" in the edit form of an assistant you created.

- Tools cannot be added to built-in assistants (SRE Assistant, Fleet Operator, Agent Fleet Assistant); create a custom assistant instead.
- To use Grafana, PagerDuty, or CloudWatch inside a Terminal (CLI) session, register their MCP servers the same way.
- Servers added manually with `claude mcp add` do not appear in assistant options; register them in Settings.

## Use it more safely

- **Alert payloads and logs can contain untrusted external input.** Keep connections read-only during normal triage.
- When testing write operations, use a dedicated assistant or session and ask explicitly.
- Read-only keys for PagerDuty and Viewer tokens for Grafana are recommended. Agent Fleet also launches Grafana with write and admin tools disabled, and PagerDuty with write tools disabled.
- To simply read CloudWatch Logs without configuring a connection, have an agent run `aws logs tail` through [af-aws-exec](../../ref/cli/af-aws-exec.md) with a profile. The profile needs only permission to read logs.

## Troubleshooting

### CloudWatch or AWS tools fail with an SSO error

The selected profile's SSO login has not completed or has expired. Saving the connection still succeeds, but tool calls fail.

- Select "**Log in**" on that profile in **⚙ Settings → "AWS profiles/SSM"** ([Use AWS SSO](aws-sso.md#log-in)).
- Alternatively, open an SSM session for that profile once to log in.

### Amazon Managed Grafana suddenly stops working

The token's lifetime (at most 30 days) has expired. Issue a new token, disconnect the Grafana card, and paste the new token.

### The assistant does not use the tools

- Confirm that the tool card reads "**Connected**".
- For a custom assistant, confirm that the server is selected under "**MCP servers (optional)**" in its edit form.

## Related

- [Add an MCP server to your sessions](mcp-servers.md): connect tools without built-in cards
- [Use AWS SSO](aws-sso.md): profiles and logins used by CloudWatch and AWS
- [Connect Discord and Slack](chat-bridge.md): receive session notifications in chat
