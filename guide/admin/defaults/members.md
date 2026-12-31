---
audience: "a tenant administrator who wants new members pointed at the team's agent"
source_of_truth: "the Console's tenant settings, Operations › Member defaults"
---

# Set member defaults

English | [日本語](members.ja.md)

Set a default agent to recommend on a new member's first screen. It does not restrict other agents. Connecting another agent also completes the step.

A new member's first screen is Home, with a welcome card at the top. The card's second step is "**Connect an agent**".
When a default is selected, the step reads, for example, "Your team's default is Claude (any other agent works too)".

## Choose the default agent

1. Open "**Tenant settings → Operations → Member defaults**".
2. Under "**Default agent**", choose one of Claude, Codex, Cursor, Grok Build, Copilot, Kiro, opencode and Muse, or "**None**".
3. Press "**Save**".

![The "Agent to point new members at" screen: under the explanation, the "Default agent" selector, the launch defaults, the team repositories, the operations settings and the "Save" button](../../assets/admin-member-defaults-en-light.webp)

- "**None**" brings back the ordinary wording that lists the choices.
- Agents that need no account of the member's own are not offered: the shell, SSM and the deployment's inference engines. Who may use the inference engines is set under [Choose who may use the inference engines and which models](../resources/engines.md#choose-the-members-who-may-use-them).
- Each save is recorded in the audit log as `tenant.member_defaults`, with the agent chosen.

## Set launch defaults, team repositories and operations settings

Under the agent, the same screen has three more groups. Press "**Save**" once after changing any of them.

| Group | Member-side behavior |
|---|---|
| "**Launch defaults**" (model, execution method, permission prompts, budget) | The start-work dialog opens with these values filled in, on the agent chosen above. |
| "**Team repositories**" (one `owner/name` per line, up to 20) | "**Start**" lists these repositories first, marked "Team". One a member has not cloned yet is offered as a clone shortcut when exactly one of GitHub and Bitbucket is connected for that member. |
| "**Operations settings**" (Grafana URL, AWS SSO start URL, AWS account ID, AWS role name) | Stored for the operations views to read. Nothing in the Console uses them yet. |

- Launch defaults only fill in the dialog. They never change a member's Settings or the agent's own settings, and a member's own choices win: their saved default, the last choice in that repository, and the values they set under Settings › Agents.
- Operations settings are links and identifiers only. A URL must be `https` with no user name, query or fragment, so a token cannot be saved there. Secrets stay with each member.
- A group you leave empty is simply not applied. Saving clears the groups you emptied.
- The audit entry `tenant.member_defaults` lists every value saved.

## When members see it

- Members read the default each time the Console loads, even while their workspace is stopped.
- A member who already has the page open sees it after a reload.
- The welcome card shows only until a member creates a first session or starts a first chat, so it matters for members who have not started yet.

Which agents a member may use is decided by the member's own accounts and by the deployment, not on this screen.

## Related

- [Start your first session](../../user/start/quickstart.md)
- [Set the branch naming rules](branch-rules.md)
