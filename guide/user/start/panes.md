---
audience: "users who want to view multiple sessions or files side by side"
source_of_truth: "the Console's main area and the top bar's Appearance menu"
---

# Split the screen into panes

English | [日本語](panes.ja.md)

Split the main area into panes to view sessions, files, and the commit graph side by side. This helps monitor one task while progressing another.

## Open in a new pane

- **Ctrl+click** (or middle-click) a session, repository, or file to open it in a new pane without replacing the current pane.
- Right-click an assistant chat and select **"Open in a new pane"** to open it separately.
- **"Split right"** and **"Split down"** on the workspace action bar add an empty pane.

## Rearrange and close panes

| Action | How |
|---|---|
| Swap | Drag the handle at the top of a pane onto another pane. |
| Resize | Drag the border between panes. |
| Close | Click the pane's close button. Middle-click or Ctrl+click closes it without confirmation. |
| Close all | Click **"Close all"** on the workspace action bar to close all panes and return to Home. |

## Choose the layout

Switch layouts from **"Appearance"** on the top bar (the paint bucket icon) or from **"Main area layout"** in **⚙ Settings → Display**.

![The top bar's Appearance menu, open. Under Language is "Main area layout" with a switch between "Split panes" and "Tabbed grid"](../../assets/start-appearance-en-light.webp)

| Layout | Best for |
|---|---|
| Split panes | Viewing a few items side by side while resizing them individually. |
| Tabbed grid (default) | Keeping many items open; switches tabs inside each cell without adding more cells. |

- The selected layout is stored in this browser only. Each layout retains its own arrangement, so switching back and forth preserves both.
- In the tabbed grid, closing the active tab returns to the previously displayed tab.
- In the tabbed grid, right-clicking a session tab opens the same menu as that session entry in the left pane.

Pane limits by screen size:

| Screen | Limit |
|---|---|
| Desktop, split panes | 4 columns × 2 rows |
| Desktop, tabbed grid | 3 columns × 2 rows, 24 tabs total |
| Phone | 1 column, 2 panes |

## Move a pane to its own tab

Click the detach button at the top right of a pane to move it to a separate browser tab. It is removed from the original screen.

- The detached tab shows a thin title bar with **"Expand to full console"** to restore the full Console layout.
- Useful for keeping a single session visible on a secondary display.
- Panes that cannot be detached display "This pane cannot be moved to its own tab".

## Switch between chat and terminal

A session running in Terminal (CLI) switches between the conversation and terminal views using **"Chat"** and **"Terminal"** at the top of the pane. Managed sessions provide the chat view only ([Start a session](../sessions/start.md#choose-the-execution-method)).

## Related

- [Use the keyboard and the command palette](shortcuts.md): keys for moving between panes
- [Find your way around the screen](console-tour.md)
- [Icons, badges and menus](../../ref/console-ui.md): pane buttons and right-click menu items
