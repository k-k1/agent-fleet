---
audience: "users who operate sessions or shells from the browser terminal"
source_of_truth: "the Console's terminal and the \"Terminal\" group of the ⚙ Settings \"Display\" tab"
---

# Use the terminal

English | [日本語](terminal.ja.md)

Sessions running with the Terminal (CLI) execution method, along with shell and SSM sessions, are operated through the browser terminal. This page explains scrolling, copy and paste shortcuts, reading round-trip latency, and changing the terminal font and size.

Managed Codex and OpenCode sessions do not have a terminal and provide only the chat view ([Start a session](../sessions/start.md#choose-the-execution-method)). When you open a stopped session, click **Resume** to restart it.

## Scroll back

The mouse wheel and the scroll bar at the right edge move through earlier output, up to 5,000 lines. While a session is running, the output stays available when you close the pane and open the session again. A stopped session shows the most recent part of its recorded output, which can be shorter.

Full-screen programs such as vim, less, and most agent CLIs handle the wheel themselves.

After an upgrade, restart the Workspace on the new image to get this scrollback. With the older image, hold Shift (Option on macOS) while dragging to select text, then press Enter to copy it.

## Copy and paste

Drag to select text, then press **Enter to copy it**, as in Windows Terminal. Selecting alone does not copy. **Ctrl+C** also copies selected text, and **Ctrl+V pastes**. Pressing Ctrl+C with no text selected sends the standard interrupt signal to stop the running program.

| Action | Shortcut / method |
|---|---|
| Copy | Drag with the mouse to select, then press Enter or Ctrl+C. You can also use Ctrl+Shift+C (⌘+Shift+C on macOS, or ⌘C with a selection) or Ctrl+Insert. |
| Paste | Right-click outside a link or middle-click. On a phone or tablet, touch and hold the terminal and tap **Paste** (the browser may ask you to allow it). From the keyboard, use Ctrl+Shift+V (⌘+Shift+V or ⌘V on macOS) or Shift+Insert. |
| Stop the program | Press Ctrl+C with nothing selected. |

- Copying briefly displays **Copied**. If the browser blocks clipboard access, a notice is displayed.
- Copying clears the selection, so the next Enter or Ctrl+C goes to the program.
- While a program uses the mouse itself (vim with the mouse on, for example), hold Shift (Option on macOS) while you drag to select text.
- Click a terminal URL to open it in a new tab. Right-click or touch and hold any part of the URL, even across wrapped lines, to **Copy URL** or **Open in Browser**. For a supported Workspace URL such as `http://localhost:5173/`, **Open in Browser Pane** opens the app inside the Console when the pane is available.

### Paste confirmation

Pasting multi-line text into a shell can execute each line immediately. In shell and SSM sessions, when pasted text contains newlines or exceeds 1,000 characters, **Paste into the terminal?** prompts for confirmation first.

- The dialog shows the character and line counts and warns that multi-line input may execute immediately.
- Click **Paste** to proceed, or cancel to discard the paste.
- Short single-line pastes proceed without prompting.
- In agent sessions, pastes proceed without prompting while the agent CLI accepts pasted text as one block, which does not run it.

### Programmatic clipboard writes

Programs inside the terminal cannot write to your clipboard. Their attempts (the OSC 52 escape sequence) are ignored. To copy what a program shows, select the text and press Enter.

## See how far away the terminal is

A small round-trip time (RTT) in milliseconds appears above the terminal pane. It measures the round-trip time for a keystroke to reach the workspace and return on the same path, reflecting actual typing-to-display latency.

- The displayed number is the median of recent measurements. Hover over it to see the median, maximum, and sample count.
- Under 120 ms feels comparable to a local terminal; over 300 ms causes noticeable typing lag. The indicator color reflects the latency range.
- Overhead inside the workspace is under 1 ms, so this metric isolates network path latency. If RTT is low while the agent appears slow, the wait is due to agent processing rather than network delay.

## Change the font and size

Configure these settings under **⚙ Settings → Display → Terminal**.

![The Terminal group of the ⚙ Settings Display tab: the font choice, a 13px font size, and the on/off switch for "Ctrl+C / Ctrl+V copy and paste"](../../assets/files-terminal-en-light.webp)

| Setting | Description |
|---|---|
| Font | Sets the terminal typeface. |
| Font size | Accepts values from 9 to 28 px. Default is 13 px. |
| Ctrl+C / Ctrl+V copy and paste | Enabled by default. When disabled, both keys pass straight through to the running program. Enter with a selection, Ctrl+Shift+C, and Ctrl+Shift+V always work. |

- These settings are stored on the server and apply across browsers and devices when you sign in.
- The terminal background remains dark even when the light Console theme is selected.

## Related

- [Start a session](../sessions/start.md): sessions with and without a terminal
- [See and download files](browse.md#open-a-shell-from-a-folder): open a shell from a folder
- [Log in to EC2 with SSM](../integrations/aws-ssm.md): open an EC2 terminal
