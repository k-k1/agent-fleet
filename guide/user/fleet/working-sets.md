---
audience: "anyone juggling several pieces of work at once"
source_of_truth: "The Console's working-set bar at the top of the Sessions, Assistants, Schedules and Files views, and the row menus"
---

# Narrow the view with working sets

English | [日本語](working-sets.ja.md)

Group repositories, conversations, sessions, and schedules by piece of work to filter the left pane and the sessions overview. Grouping changes only what is displayed.

## Create a working set

1. Open the working-set bar at the top of the **Sessions**, **Assistants**, **Schedules**, or **Files** view. Initially, the bar displays **All**.
2. Select **Manage groups…**.
3. Enter a name in **New group name** and select **Create**.

The new set is empty and becomes active immediately. Use the same screen to rename a set or select **Delete group**. Deleting a set preserves its repositories, conversations, and sessions.

![The working-set bar with All, Checkout rework, Infra upkeep, and Manage groups…](../../assets/fleet-wset-en-light.webp)

## Assign items to a working set

Right-click the item or open its ⋯ menu and select a group under **Working sets**. Select the same group again to remove the item.

| Item | Items included automatically |
|---|---|
| Base repository | Its Git worktrees, the sessions running in them, and schedules that run in that repository |
| Conversation | Schedules registered from that conversation |
| Session outside a repository, such as a shell | None |
| Schedule | None |

- Automatically included items appear checked. To remove them, remove the repository or conversation that included them.
- Repositories cloned and conversations started while a set is active are added to that set.

## Switch working sets

- Select a set from the bar at the top of the left pane. Select **All** to clear the filter.
- Use the leader keys `w w` or Alt+G to cycle through the sets.
- The bar remains visible when scrolling. Check the selected set if a session is missing.

## Visibility and persistence

- Working sets are private to the member who created them and are available across that member's devices.
- Each browser remembers its selected set, so different devices can show different sets.
- The [sessions overview](overview.md) uses the same filter as the left pane.

## Related

- [View sessions as cards](overview.md)
- [Launch a session from a repository](../code/launch-from-repo.md)
