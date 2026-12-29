---
audience: "a tenant administrator removing a member who leaves or moves"
source_of_truth: "the Console's tenant settings, Operations › Members, the member detail's \"Operations\""
---

# Remove a member

English | [日本語](remove.ja.md)

When someone leaves or moves, a tenant administrator can complete every step.
First, use "**Remove member**" to stop their access. Their card stays in the roster so you can continue deleting their home directory and backups.
Once the remaining steps are complete, you can permanently delete the member from the roster.

## Overview

Removing a member denies access from the next request, closes existing connections, and stops the workspace. Home cleanup preserves logins and connections; backups require separate deletion.

Destroying the workspace also deletes the home directory and connections. Permanently deleting the member preserves audit logs and cost records.

## The steps

Go through "**Operations**" in the member detail in this order. The buttons for steps 3 and 4 sit in the "Cannot be undone" box.

![The member detail's "Operations": the "Force-stop the workspace", "Rotate git token", "Clean home" and "Remove member" buttons](../../assets/admin-member-ops-en-light.webp)

1. Press "**Remove member**". They lose access from the next request, and the roster shows them as removed.
2. If the card still says Running or Starting, press "**Force-stop the workspace**".
3. Press "**Clean home**". "**This cannot be undone**".
4. If "**Delete backups**" is offered, press it. "**This cannot be undone**".

Removing a member also stops a running workspace. Step 2 is there for when it did not stop.

### 1. Remove the member

- Signed sign-in cookies cannot be revoked individually, so removing the member is what stops subsequent access.
- The workspace, home and stored credentials are kept. If it was a mistake, add the same email address again ([Add a member](add.md#you-want-a-removed-member-back)).
- Their schedules pause, and resume when they are added back.
- Tick "Also destroy their workspace and home (irreversible)" in the confirmation and the workspace and home are destroyed together with the removal.

### 3. Clean the home

Everything in the home is erased except logins and connections.

| Kept | Erased |
|---|---|
| Connections, git credentials, SSH keys, and the logins of the agents, AWS and Google Cloud (with the Kiro and opencode conversations, which share a file with the login) | `~/repos` (uncommitted changes too), caches, everything else in the home |

- Logins and connections go only when the workspace is destroyed.
- On an EC2 slot pool (`ecs-ec2`) the logins of Kiro and opencode are kept without their conversations. A login made in AWS, Google Cloud, agy, Grok, Kiro or opencode Console since the workspace last started is erased too, and one signed out of since then comes back.
- Some deployments do not offer "**Clean home**". There, the home is erased by "**Destroy workspace**", offered once the member is removed. Anything it could not delete is listed.

### 4. Delete the backups

- Offered only where the deployment backs homes up and this person has backups.
- Cleaning the home does not delete them. Every backup still holds the home as it was when it was taken.
- Do it after cleaning the home. While the home exists, the tenant's backup schedule keeps taking new copies of it.

### Asynchronous cleanup

| Deployment | Behaviour |
|---|---|
| Fargate (`ecs`) | Clean home and destroy run as a task that takes a few minutes. |
| EC2 slot pool (`ecs-ec2`) | Destroy runs the same task to erase what is left on EFS. |

- The operation returns immediately, and the outcome is written to the audit log when it finishes.
- If the Control Plane restarts meanwhile, the outcome is not written. For instructions to verify the outcome, see [Deployment targets](../../ref/deploy-targets.md).

## Delete the member from the roster

A removed member stays on the roster marked "removed", so that administrators can complete steps 2 to 4 later.

1. In the removed member's "**Operations**", press "**Destroy workspace**". The home and whatever was created for this person's workspace are deleted. "**This cannot be undone**".
2. Once it is destroyed, "**Delete this member**" appears in the same place; press it.

"**Delete this member**" does not appear while the workspace is still there, because the home and its cloud resources would be left with nothing pointing at them.

| Deleted | Kept |
|---|---|
| Quotas, access tokens, SSM settings, schedules, memos, notifications, session shares | Audit log, cloud cost, running time |

- There is no undo. Inviting the same person again starts a brand new member.
- The audit log and cost stay so that offboarding cannot erase its own record and past months' cost does not change afterwards.

## Troubleshooting

### The card still says Running after removing

The workspace has not fully stopped. Press "**Force-stop the workspace**" in the member detail.

### An old Git token may be exposed

A removed member's token can be replaced too. Do it before inviting them back ([Replace a member's Git token](git-token.md)).

## Related

- [Check on your members](roster.md)
- [Add a member](add.md)
- [See how resources are used](../resources/overview.md)
