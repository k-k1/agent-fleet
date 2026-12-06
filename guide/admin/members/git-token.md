---
audience: "a tenant administrator whose member's internal Git token may have leaked"
source_of_truth: "the Console's tenant settings, Operations › Members, the member detail's \"Rotate git token\""
---

# Replace a member's Git token

English | [日本語](git-token.ja.md)

When the token a member uses for the tenant's internal Git may have leaked, you can replace it with a new one.
The old token is invalidated immediately for all holders.

Members fetch from and push to the internal Git (the "Internal repos" tab) with a token their workspace holds.
Use this when the token may have been exposed outside the workspace: pasted into a log, copied to another machine.

## Overview

Rotation immediately invalidates the old token and delivers the new token to a running workspace. If delivery fails, ask the member to restart the workspace.

## Rotate the token

1. Open that member's card under "**Tenant settings → Operations → Members**".
2. Press "**Rotate git token**" under "**Operations**" (the screen is shown in [Remove a member](remove.md#the-steps)).
3. Press "**Rotate**" in the confirmation.

Nothing but the token changes. The rotation is recorded in the audit log.

## Rotation results

| Message | Action |
|---|---|
| New git token issued and handed to the running workspace. | Nothing. The member carries on working. |
| New git token issued. The workspace gets it at its next start. | Nothing. A stopped workspace gets it at its next start. |
| New git token issued. The workspace is starting and gets it when the start finishes. | Nothing. |
| New git token issued, but the running workspace did not take it. … | Restart the workspace. Until then, clones in it can neither fetch nor push. |
| New git token issued. Internal git is not enabled on this deployment. | Nothing. |

## Removed members' tokens

A removed member's token can be replaced as well. If their old token may be exposed, replace it before inviting them back:
being invited again restores the same membership, and with it the same token.

## Rotate all members' tokens

Tenant administrators can rotate tokens for one member at a time. To change every member's token at once, the deployment administrator changes the deployment's master key.

## Related

- [Use the built-in Git](../../user/code/internal-git.md)
- [Remove a member](remove.md)
