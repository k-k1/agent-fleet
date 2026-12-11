---
audience: "users who want to drive the Console from the keyboard"
source_of_truth: "the Console's shortcut list (?) and ⚙ Settings → Keyboard"
---

# Use the keyboard and the command palette

English | [日本語](shortcuts.ja.md)

Switch sessions, navigate panes, and execute commands from the keyboard without using a mouse. The two primary entry points are the command palette (**Ctrl+P**) and the leader key (**Ctrl+K**).

## Keybindings overview

| Shortcut | Purpose |
|---|---|
| **Ctrl+P** (**⌘P** on macOS) and type a query | Search and open sessions, commands, files, and past conversations. |
| **Ctrl+K** (**⌘K** on macOS), followed by letter keys | Run pane, session, and workspace actions. |
| **Alt** + one key | Trigger frequent actions with a single keypress. |
| **?** | Open the keyboard shortcut list. |

These two keys never trigger the browser's print dialog (Ctrl+P) or search box (Ctrl+K), even where the Console does nothing with them, such as in dialogs or when focus is inside a terminal or a draw.io diagram. If you rebind the palette to another key, Ctrl+P resumes printing. On macOS only **⌘** is bound, so Ctrl+P and Ctrl+K retain their standard behavior in text fields.

## Find and open with the command palette

Press **Ctrl+P** (**⌘P** on macOS) to open the command palette. It opens on the **Sessions** list by default.

![The command palette. Along the top are Sessions, Commands, Changed files, Files, Conversations, Memory and Session changes; below, the sessions list with the one that has a question at the top](../../assets/start-palette-en-light.webp)

| Key | Behavior |
|---|---|
| ↑ ↓ / Enter | Select and open or run an item. |
| Ctrl+Enter (⌘Enter on macOS) | Open a session or file in a new pane. |
| PageUp / PageDown | Move the selection by one page. |
| Tab / Ctrl+P again | Switch to the next search scope. |
| Shift+Tab / Ctrl+Shift+P | Switch to the previous search scope. |
| Esc | Close the palette and return focus to the previous location. |

Available search scopes:

| Scope | Searches |
|---|---|
| Sessions | Workspace sessions, with sessions waiting for a reply listed first. |
| Commands | Console UI actions (such as splitting panes or opening settings). |
| Changed files, Files | Files inside repositories. |
| Conversations | Conversations across all running, stopped, and archived sessions. |
| Memory | Agent memory entries (shown only when memory is enabled). |
| Session changes | Files modified by the session in the active pane. |

- Session ordering is frozen when the palette opens so items do not shift while reading.
- Entering an issue or pull request number (such as `#1662` or `PROJ-123`) moves matching sessions to the top. Matches require the full number, so `#12` does not match `#1662`.
- Pressing Enter on a Conversations result opens that session scrolled to the matching turn. Tool outputs and agent thinking blocks are excluded from indexing. Plain conversation searches use the first 16 distinct terms. Queries with an exclusion or an escaped leading hyphen accept up to 64 distinct terms.
- Archived sessions cannot open directly; pressing Enter opens the archive filtered to that session for restoration. Click **Show all** to view the full archive.
- Each Conversations result shows the session ID and branch (or folder name if none) under the title to distinguish sessions with identical titles.

Separate search terms with spaces to require every term. For example, `release 日本語 -draft` finds results matching both terms and excludes matches for `draft`. Full-width spaces also separate terms. To search for a literal leading hyphen, type `\-draft`.

## Act with the leader key

Press **Ctrl+K** (**⌘K** on macOS), then press the sequence letters. Pausing briefly displays the available next keys, so sequences do not need to be memorized.

| First letter | Group | Examples |
|---|---|---|
| p | Panes / layout | `p r` split right, `p d` split down, `p w` close |
| s | Session | `s n` new session, `s l` sessions overview |
| w | Workspace | `w s` start / stop, `w b` toggle left pane, `w t` toggle theme |
| g | Open panel | `g h` Home, `g s` sessions overview, `g n` notification center |
| n | Notifications | `n m` toggle voice read-aloud |
| v | View | `v p` Markdown display mode, `v r` read-aloud view |

- **Backspace** steps back one level and **Esc** cancels.
- `;` also opens the command palette; use it when focus is inside a terminal that receives Ctrl+P.

## One-press actions with Alt

| Key | Action |
|---|---|
| Alt+N | New session (opens Start) |
| Alt+U | Jump to the next session needing attention (waiting for reply first, then unread notifications) |
| Alt+W / Alt+Shift+W | Close tab or pane / close all panes |
| Alt+1–8 | Focus pane 1–8 |
| Alt+[ / Alt+] | Move to previous / next pane |
| Alt+PageUp / Alt+PageDown | Move to previous / next tab |
| Alt+A | Add memo |
| Alt+G | Cycle working set |
| Alt+/ | Focus the left-pane filter |
| Alt+Q | Toggle voice read-aloud (stops playback if speaking) |
| Alt+, | Open Settings |
| Alt+= / Alt+- / Alt+0 | Increase / decrease / reset text size in the active pane |

Additional global shortcuts:

| Key | Action |
|---|---|
| Ctrl+B (⌘B on macOS) | Show or hide the left pane |
| F6 / Shift+F6 | Move focus between the left pane, main area, and bars |
| ? | Open the shortcut list |

> [!NOTE]
> In fullscreen mode, browser-reserved keys such as Ctrl+W pass through to the terminal. Esc is not captured, so the browser still uses it to exit fullscreen.

## Change the keys

Customize keybindings and input behavior in **⚙ Settings → Keyboard**.

| Setting | Behavior |
|---|---|
| Shortcut assignments | Rebind direct shortcuts such as Alt keys, the leader key, command palette key, and shortcut list key. Sub-keys following the leader key cannot be changed. |
| Terminal input priority | Passes Ctrl key combinations to the terminal while focused; only the leader key remains handled by the Console. |
| Pass all keys to shell / SSM terminals | Also forwards the leader and command palette keys in shell and SSM terminals. Off by default. |
| Send key | Choose "Send with Ctrl+Enter" (Enter inserts a newline) or "Send with Enter" (Shift+Enter inserts a newline). Default is "Send with Ctrl+Enter". Applies to both session and assistant chats. |
| Reply suggestions | Displays short reply candidates above the input box ([Reply to a session](../sessions/reply.md#use-reply-suggestions)). "Clear used-once" removes candidates sent only once; "Clear all learned" clears both learned and dismissed suggestions. |

## Troubleshooting

### Ctrl+Shift+P does not step backward in the palette

Some browsers reserve Ctrl+Shift+P for built-in actions (such as Firefox private windows). Use **Shift+Tab** instead.

### Conversations displays "Building the index"

Indexing conversations across all sessions can take one to two minutes. Partial results appear during indexing, though some matches may be missing until completion.

### Memory search returns no results

Agent memory resides inside the workspace and can only be searched while the workspace is running.

## Related

- [Find your way around the screen](console-tour.md)
- [Split the screen into panes](panes.md)
- [Use the terminal](../files/terminal.md): terminal copy/paste and font sizing
- [Read and correct agent memory](../memory/overview.md)
