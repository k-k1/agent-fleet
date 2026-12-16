---
audience: "someone opening the Console for the first time"
source_of_truth: "the \"Welcome to Agent Fleet\" card on the Console's Home"
---

# Start your first session

English | [日本語](quickstart.ja.md)

This guide covers the steps from signing in to the Console to receiving the first agent reply in a chat or session. Following the onboarding card on Home takes a few minutes.

## 1. Sign in

1. Open the Console URL provided by your administrator in a browser.
2. Sign in with your organization account using the sign-in button (such as Google or Microsoft).

If multiple sign-in buttons appear, use the one specified by your administrator. Only authorized accounts can access the Console.

> [!NOTE]
> If you belong to multiple tenants (groups such as departments), **"Tenant"** appears in the account menu at the top right. Select the tenant you want to work in there. Workspaces are separate per tenant.

## 2. Complete the welcome card steps

After signing in, Home displays the **Welcome to Agent Fleet** card. Completed items are checked off automatically.

![The "Welcome to Agent Fleet" card. "Start workspace" is checked, and the next item, "Connect an agent", has a Connect button. Below, under "Where do you want to start?", are two tiles: "Ask AI a question or for a translation" and "Develop in a repository"](../../assets/start-welcome-en-light.webp)

1. Press **"Start"** on **Start workspace**. After "Starting…", the item is checked off.
2. Press **"Connect"** on **Connect an agent** and log in to the agent you want to use ([Choose an agent](../agents/choose.md)).

- Other operations, including connecting an agent, remain unavailable until the workspace is running.
- If your administrator configured a team default agent, this step displays it (for example, "Your team's default is Claude"). Connecting any other agent also completes the step.

## 3. Choose how to start

Select one of the two options under **Where do you want to start?** Both options remain available later.

| Option | Next step |
|---|---|
| Ask AI a question or for a translation | **"Start chatting"** opens an assistant chat. Neither Git nor a terminal is required. |
| Develop in a repository | **"Go to dev setup"** opens the two setup steps below. |

The **Develop in a repository** path includes the following steps:

| Step | Action |
|---|---|
| Connect a git provider (optional) | Connect GitHub, Bitbucket, GitLab, Gitea or Forgejo if you need to clone or push private repositories ([Connect a Git service](../code/connect-git.md)). |
| Clone a repository and start a session | Clone a repository and launch a session together from **"Start"** ([Start a session](../sessions/start.md)). |

To clone a repository beforehand, or if you do not have a repository yet, see [Clone a repository](../code/clone.md).

## 4. Receive the first reply

Send a message in the chat or session, and the agent writes a reply.

- When a session pauses for a question, permission request, or plan approval, its entry shows an indicator and an action card appears. See [Reply to a session](../sessions/reply.md) for how to respond.
- After you start your first session or chat, the welcome card leaves Home. From then on, Home lists sessions waiting for input and recent work ([Find your way around the screen](console-tour.md#home)).

## Dismiss the welcome card

Press **"Later"** at the bottom right of the card to close it.

- Dismissing the card is saved per tenant membership, so it stays hidden when you sign in from another browser or device. It appears again in other tenants you belong to.
- You can reopen the checklist at any time from **"Getting-started guide"** in the account menu.

Each onboarding step corresponds to a permanent location in the Console:

| Card item | Location in the Console |
|---|---|
| Start workspace | Power button on the workspace action bar |
| Connect an agent | ⚙ Settings → Model credentials |
| Start chatting | the **+** icon (**"New chat"**) in the **"Assistants"** view (on the activity bar) |
| Connect a git provider | ⚙ Settings → Git hosting |
| Clone a repository and start a session | **"Start"** on the workspace action bar |

## Troubleshooting

### "Start chatting" cannot be pressed

If "Available once you finish the two steps above" is displayed, either the workspace has not started or no agent is connected yet. Wait until both steps are checked off, then press the button.

### Unknown sign-in method or URL

Sign-in methods and URLs are configured per tenant; ask your administrator for the correct details. If you are not a member of any tenant, the Console displays "You don't belong to any tenant yet. Ask an administrator to add you."

For other issues, see [Troubleshooting](../README.md#troubleshooting).

## Related

- [Terms and the big picture](concepts.md)
- [Find your way around the screen](console-tour.md)
- [Stop the workspace at the end of the day](end-of-day.md)
