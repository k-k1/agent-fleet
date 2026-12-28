---
audience: "anyone having trouble with terminal keys, copy and paste, using a phone, or menus that do not appear"
source_of_truth: "the Console's Settings > Display and Keyboard, and how the terminal and menus behave"
---

# Fix the terminal, keys and phone layout

English | [日本語](terminal-phone.ja.md)

Diagnose and resolve issues when Ctrl+C or copy and paste in the terminal behave unexpectedly, app shortcuts do not trigger, mobile navigation is difficult, or menus fail to appear.

## Ctrl+C does nothing in the terminal, or you cannot copy and paste

In the terminal, pressing Ctrl+C with no selection interrupts the running program (`SIGINT`), whereas pressing Ctrl+C with text selected copies the selection (when the copy and paste setting below is on).

| Action | Method |
|---|---|
| Copy | Drag to select text, then press Enter or Ctrl+C (Ctrl+C needs the setting below to be on). Ctrl+Shift+C also works. Selecting alone does not copy. |
| Paste | Use right-click, middle-click, Ctrl+V, or Ctrl+Shift+V. On a phone or tablet, touch and hold the terminal and tap **Paste**. |

- Copying clears the selection, so the next Enter or Ctrl+C goes to the program.
- Ctrl+C and Ctrl+V act as copy and paste only when **"Ctrl+C / Ctrl+V copy and paste"** is enabled under **⚙ Settings → Display** (on by default). When disabled, both keys pass directly to the terminal program.
- Enter with a selection, Ctrl+Shift+C, and Ctrl+Shift+V always work regardless of this setting.

See [Use the terminal](../files/terminal.md#copy-and-paste) for details.

## App shortcuts such as the command palette do nothing

When focus is inside a terminal, a setting under **⚙ Settings → Keyboard** may be routing shortcuts to the terminal instead of the Console.

| Active setting | Behavior | Workaround |
|---|---|---|
| **"Prefer the terminal over the app while the terminal is focused"** | All Ctrl key combinations are sent to the terminal. | The leader key still works: open the command palette with Ctrl+K → ; (⌘K → ; on macOS). |
| **"Pass all keys to shell / SSM terminals (incl. Ctrl+K, Ctrl+P)"** | In `shell` and `ssm` terminals, leader and palette keys are also sent to the terminal. | Move focus to another pane before invoking app shortcuts. |

Press **?** to view the full keybinding reference ([Use the keyboard and the command palette](../start/shortcuts.md)).

## On a phone, the keyboard pops up by itself or it is hard to use

- Use the **control key row** below the terminal (`Esc`, `Tab`, arrows, `^C`, `⏎`) to send keys without opening the on-screen keyboard.
- **Swipe vertically with one finger** on the terminal to scroll through earlier output.
- Toggle the left pane using the **≡ (menu)** button at the top left.

See [Use it on a phone](../start/phone.md) for additional tips. Complex editing tasks are easier on a desktop browser.

## Only the terminal stays dark on the light theme

This is intended behavior. The terminal background remains dark regardless of the selected theme, while the file viewer and other panels follow the theme.

## A menu does not appear

| Situation | Cause |
|---|---|
| The workspace is stopped | Menu actions that execute inside the workspace are disabled or hidden. |
| An action is absent from the menu | Operations unsupported by that kind or invalid for its current state are omitted. |
| A right-click menu closes immediately | Menus close when clicking outside, pressing Escape, or losing window focus; focus returns to the item that opened the menu. |

You can also open a context menu by focusing an item and pressing the **Menu key** or **Shift+F10**. See [Icons, badges and menus](../../ref/console-ui.md#right-click-menus) for menu contents.

## Related

- [Use the terminal](../files/terminal.md)
- [Find your way around the screen](../start/console-tour.md)
- [Use the keyboard and the command palette](../start/shortcuts.md#change-the-keys)
