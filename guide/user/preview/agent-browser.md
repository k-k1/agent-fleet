---
audience: "anyone who takes over human-only steps, such as sign-in, in an agent's browser workflow"
source_of_truth: "the Console's pane that shows an agent's Chromium, and its \"Requested browser action\""
---

# Operate a browser the agent opened

English | [日本語](agent-browser.ja.md)

When an agent runs its own browser (Chromium) inside the workspace and reaches a step that requires human interaction—such as signing in, entering a one-time code, or checking a consent box—you can take over that page and complete the action.

## Overview

| User action | Agent action |
|---|---|
| — | Shares the page and renders an open link in its reply. |
| Click the link to open the page. | Hands browser control over to you. |
| Complete the requested action and click "**Action complete**". | Receives your completion report and resumes its task. |

This feature is distinct from the browser pane in [See a web app you started](browser-pane.md). The browser pane opens a web app you started yourself, whereas this view takes over a page the agent already has open.

## Take over the page

1. Click "**Open the browser and operate it (opens as a pane in this tab)**" in the agent's reply. Nothing opens until you click it.
2. The page opens in a pane inside the current tab. Initially it is "**View only**": screen updates appear, but clicks, scrolling, and keystrokes are not forwarded.
3. Once the agent transfers control, the state changes to "**User control**" and you can interact with the page.
4. Perform the steps described under "**Requested browser action**".
5. When finished, click "**Action complete**", or click "**Cancel action**" to abort. The agent is notified of your choice.

- If inputs have no effect, the pane is still in "**View only**" mode; the current state is also displayed at the top of the pane.
- What reaches the agent is only your completion signal, not proof that the target site succeeded. For the same reason, final submission, purchase, or consent actions should never be delegated to the agent.
- When the open pane limit is reached, a confirmation prompt asks before replacing the current pane.

## Close or reopen the view

- "**Close view**" closes the pane display only; the agent's browser and open page remain running.
- To reopen an attached browser, open "**Preview**" in the workspace bar and select "**Attached browsers (existing Chromium an agent connected)**".
- If the same Chromium instance has multiple tabs open, use "**Switch to another tab**" to move between them.

## Deployments without browser support

Deployments that run workspaces on Kubernetes (preview) or ECS Fargate do not support browser features, so agents cannot hand off browser pages. See [Browser pane — the usage contract](../../ref/browser-pane.md#where-there-is-no-browser-pane) for details.

## Related

- [See a web app you started](browser-pane.md): open a web app you started yourself
- [Browser pane — the usage contract](../../ref/browser-pane.md): scope and limitations of browser features
