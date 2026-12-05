---
audience: "anyone who sends work requests or messages to members of the same tenant"
source_of_truth: "The Console's \"Inbox\" in the bar at the top of the screen"
---

# Ask a teammate through the inbox

English | [日本語](inbox.ja.md)

Use the inbox to send work requests and messages to members of the same tenant. Any recipient who takes a request can launch a session from it directly in their own workspace.

Agents can neither read nor send inbox items; nothing reaches an agent until you import a recipe or launch a session. The inbox sits next to the bell icon in the top bar and uses its own badge separate from the notification center.

## Send a request or message

1. Open the inbox and select "**New**".
2. Choose "**Request**" or "**Message**" under "**Kind**".
3. Search for recipients under "**To**", select them from the results, and write the "**Message**".
4. Click "**Send**".

![The inbox's New tab: Request chosen as the kind, suggested recipients, the message, and "Attach a recipe" ticked with the prompt, agent, model, effort and repository fields, then an optional "Attach a session" field below the recipe, left empty in the example](../../assets/team-inbox-compose-en-light.webp)

- When delivered, a recipient sees a new-item toast notification if the inbox is closed and the unread badge count increases after initial load (unless "**Do not disturb**" is enabled).
- Delivery is atomic: either every recipient receives the item or none does. If any recipient does not accept items from you, sending fails and names those recipients.
- To have an agent draft a request, let it write a memo and paste that text into the message body.

### Attach a recipe

Tick "**Attach a recipe**" to bundle session launch parameters with your item:

| Field | Value |
|---|---|
| Prompt | Initial instruction passed to the session. |
| Agent, model, and effort (optional) | Recommended agent kind, model, and effort level. |
| Repository (optional) | `owner/repo` on `github.com` or `bitbucket.org` (credentials and query strings are stripped from pasted URLs). |

Recipients see the repository metadata separately from the prompt; nothing is fetched or cloned automatically.

### Attach a session

Use "**Attach a session (optional)**" to attach one of your own sessions or a session shared with you.

- When attaching your own session, you can share it read-only with all recipients. The entire conversation is shared, including subsequent updates.
- Sharing and sending occur atomically; neither succeeds without the other.
- Recipients without permission to view an attached session see an opaque placeholder. Unsharing later converts the card into the same placeholder.
- Withdrawing a request does not revoke the session share.

## Read received items

A toast notification appears when the unread badge count increases after initial load while the inbox is closed (no toast appears if the inbox is already open or on initial load after switching tenants or accounts; "**Do not disturb**" suppresses both the badge and toasts). The "**Received**" tab groups incoming items in the following order:

| Section | Contents |
|---|---|
| Requests waiting for someone | Unclaimed requests. |
| Handoffs from members | Offers sent via [Hand a session to a member](hand-over.md) until accepted or declined. |
| Requests you have taken | Requests assigned to you. |
| Everything else | Messages and completed or closed requests. |

![The inbox's Received tab: a request waiting for someone, a request you have taken (its session, the PR URL and final branch fields, Hand back and Mark done), and a message under everything else](../../assets/team-inbox-en-light.webp)

## Take and manage a request

Each recipient of a request can choose "**Take it**" or "**Decline**". A request has a single assignee—the first recipient to click "**Take it**". Once taken, other recipients also see who took it.

The assignee can perform the following actions:

| Action | Behavior |
|---|---|
| "**Hand back**" | Returns the request to "**Waiting for someone**". |
| "**Start a session**" | Select a working copy and launch the session in your own workspace on your account after reviewing the parameters (its usage cost is yours). |
| Record a PR | Enter "**PR URL**" and "**Final branch**", then click "**Record**". |
| "**Mark done**" | Closes the request. |

- Sessions launched from a request display an inbox indicator in the left pane ("Started from an inbox request (sender: …)").
- If the connection drops mid-launch and you cannot confirm whether a session was created, do not launch another immediately. Check your session list first; to retry, hand the request back and take it again.

### Request states

| State | Meaning |
|---|---|
| Waiting for someone | No assignee yet. |
| Taken | Claimed by an assignee. |
| Done | Marked done by the assignee. |
| Declined by everyone | All recipients declined, or no eligible member remains in the tenant. |
| Withdrawn | Withdrawn by the sender (already-started work does not stop). |

The sender can click "**Withdraw**" while a request is "**Waiting for someone**" or "**Taken**". Requests still open after 14 days display an "**Open for 14+ days**" badge.

## Import a recipe into memos

On any item with a recipe, click "**Take into my memos**" to copy the recipe into your personal memo queue.

- Only the assignee can import a request's recipe; any recipient can import a message's recipe.
- Clicking the button again keeps the same memo without creating duplicates.
- Imported memos are always delivered standalone and are never merged with other memos ([Collect memos and hand them over](../chat/memos.md)).

## Configure receiving preferences

Configure preferences in the "**Receiving**" tab:

| Setting | Behavior |
|---|---|
| "**Accept from**" | Choose "**Everyone in the tenant**" or "**Chosen members only**". |
| "**Do not disturb**" | Suppresses the badge and toast notifications only; items still arrive and are not marked declined. |
| "**Blocked**" | Lists users blocked via "**Block this sender**"; click "**Unblock**" to allow them again. |

Handoffs from members bypass these receiving preferences: they can be sent only by members with whom you share a session, and they still increment the inbox badge when "**Do not disturb**" is enabled.

## Limits and retention

| Rule | Limit / duration |
|---|---|
| Recipients per item | Up to 20 |
| Message body | Up to 16 KiB (applies to recipe prompts as well) |
| Items sent per user | Up to 30 per hour |
| Open items from one sender to one recipient | Up to 10 |
| Sessions attached per item | Up to 5 |
| Message retention | Deleted 90 days after sending |
| Request retention | Deleted 90 days after closing |

Message bodies are stored encrypted when the deployment configures a tenant key, though operators can decrypt them (if no key is configured, "**Receiving**" notes this). Administrators receive audit logs of sender, recipients, kind, lifecycle transitions (take, decline, hand back, done, withdraw, PR recorded, imported, launched), and block/unblock events; message text itself is not logged.

## Troubleshooting

### "Some recipients do not accept items from you"

One or more recipients restrict senders to chosen members only or have blocked you. Remove the named users from **To** and resend.

### "Some recipients already have too many pending items from you"

The named recipient already has 10 open items from you. Wait for them to clear or withdraw older requests before sending more.

### "You have no working copy" when starting a session

The request's repository has not been cloned into your workspace yet. [Clone a repository](../code/clone.md) first, then start the session.

## Related

- [Hand a session to a member](hand-over.md): hand off an active session to a teammate
- [Share a conversation](share.md): manage sharing on attached sessions
- [Collect memos and hand them over](../chat/memos.md): send imported recipes to a session
