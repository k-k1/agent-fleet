---
audience: "users who operate sessions or shells from the browser terminal"
source_of_truth: "the Console's terminal and the \"Terminal\" group of the ⚙ Settings \"Display\" tab"
---

# Use the terminal

English | [日本語](terminal.ja.md)

Sessions running with the Terminal (CLI) execution method, along with shell and SSM sessions, are operated through the browser terminal. This page explains copy and paste shortcuts, reading round-trip latency, and changing the terminal font and size.

Managed Codex and OpenCode sessions do not have a terminal and provide only the chat view ([Start a session](../sessions/start.md#choose-the-execution-method)). When you open a stopped session, click **Resume** to restart it.

## Copy and paste

When the terminal has focus, **Ctrl+C copies** selected text and **Ctrl+V pastes**. Pressing Ctrl+C with no text selected sends the standard interrupt signal to stop the running program.

| Action | Shortcut / method |
|---|---|
| Copy | Drag with the mouse to select; releasing the mouse button copies the selection. From the keyboard, use Ctrl+Shift+C (⌘+Shift+C on macOS, or ⌘C with a selection) or Ctrl+Insert. |
| Paste | Right-click outside a link or middle-click. From the keyboard, use Ctrl+Shift+V (⌘+Shift+V or ⌘V on macOS) or Shift+Insert. |
| Stop the program | Press Ctrl+C with nothing selected. |

- Copying from the keyboard briefly displays **Copied**. If the browser blocks clipboard access, a notice is displayed.
- Copying with Ctrl+C clears the selection, so pressing Ctrl+C a second time sends an interrupt.
- Click a terminal URL to open it in a new tab. Right-click or touch and hold any part of the URL, even across wrapped lines, to **Copy URL** or **Open in Browser**. For a supported Workspace URL such as `http://localhost:5173/`, **Open in Browser Pane** opens the app inside the Console when the pane is available.

### Paste confirmation

Pasting multi-line text into an interactive prompt such as a shell executes each line immediately. When pasted text contains newlines or exceeds 1,000 characters, **Paste into the terminal?** prompts for confirmation first.

- The dialog shows the character and line counts and warns that multi-line input may execute immediately.
- Click **Paste** to proceed, or cancel to discard the paste.
- Short single-line pastes and pastes into programs that accept pastes safely (agent CLIs, vim, and most shell input lines) proceed without prompting.

### Programmatic clipboard writes

When a program inside the terminal (such as tmux copy mode) attempts to write to the clipboard, **Allow the terminal to copy?** asks for confirmation. Click **Allow** or **Allow for 1 minute** only immediately after performing a copy action yourself.

## See how far away the terminal is

A small round-trip time (RTT) in milliseconds appears above the terminal pane. It measures the round-trip time for a keystroke to reach the workspace and return on the same path, reflecting actual typing-to-display latency.

- The displayed number is the median of recent measurements. Hover over it to see the median, maximum, and sample count.
- Under 120 ms feels comparable to a local terminal; over 300 ms causes noticeable typing lag. The indicator color reflects the latency range.
- Overhead inside the workspace is under 1 ms, so this metric isolates network path latency. If RTT is low while the agent appears slow, the wait is due to agent processing rather than network delay.

## Change the font and size

Configure these settings under **⚙ Settings → Display → Terminal**.

![The Terminal group of the ⚙ Settings Display tab: the font choice, a 13px font size, and the on/off switches for "Ctrl+C / Ctrl+V copy and paste" and "Copy without asking after a mouse drag"](../../assets/files-terminal-en-light.webp)

| Setting | Description |
|---|---|
| Font | Sets the terminal typeface. |
| Font size | Accepts values from 9 to 28 px. Default is 13 px. |
| Ctrl+C / Ctrl+V copy and paste | Enabled by default. When disabled, both keys pass straight through to the running program. Ctrl+Shift+C and Ctrl+Shift+V always work. |
| Copy without asking after a mouse drag | Disabled by default. When enabled, clipboard writes from a program immediately following a mouse drag are accepted without confirmation. |

- These settings are stored on the server and apply across browsers and devices when you sign in.
- The terminal background remains dark even when the light Console theme is selected.

## Related

- [Start a session](../sessions/start.md): sessions with and without a terminal
- [See and download files](browse.md#open-a-shell-from-a-folder): open a shell from a folder
- [Log in to EC2 with SSM](../integrations/aws-ssm.md): open an EC2 terminal
