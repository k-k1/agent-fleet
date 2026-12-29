---
audience: "anyone who wants sessions to use Agent Fleet memory, or to stop them"
source_of_truth: "the Settings view of the Console's Settings > Agent memory"
---

# Set how memory is used

English | [日本語](settings.ja.md)

Agent memory is **off by default**. Turn on one switch and every kind of session reads and writes the same memory.
What the switch does to the agent's own memory is summed up in [Choose which memory your agents use](which-memory.md).

## Settings behavior

After you enable **Let sessions use Agent Fleet memory**, newly launched sessions can read and write memory with the af `memory_*` tools. Disabling the setting blocks reads and writes for running sessions as well. Saved memories are retained.

External access, automatic tidy-up, and automatic lint marks each have a separate setting and run only when enabled.

## Configure memory settings

Open **⚙ Settings → Agent memory → Settings**. This view works even while the workspace is stopped; the switches are saved for the next start.

![The Settings view of Settings > Agent memory. A status line at the top, then the switches Let sessions use Agent Fleet memory, Use Agent Fleet memory from outside Agent Fleet, Memory tidy-up (suggestions) and Automatic lint marks](../../assets/memory-settings-en-light.webp)

| Setting | Purpose | Default |
|---|---|---|
| Let sessions use Agent Fleet memory | Whether sessions get the memory tools | Off |
| Use Agent Fleet memory from outside Agent Fleet | Whether agents on other machines and connected apps may use it (**Off**, **Read only**, **Read and write**) | Off |
| Memory tidy-up (suggestions) | Whether a model drafts fixes ([Use memory tidy-up](tidy-up.md)) | Off |
| Automatic lint marks | Whether stale memories are marked automatically ([Find stale memories](lint.md#configure-automatic-lint-marks)) | Off |

- The line at the top shows whether memory is on, how many memories in how many scopes, and when it last changed. When the sync with Claude Code needs you, "**Syncing with Claude Code needs your attention.**" and **Review in Settings** appear.
- "Use Agent Fleet memory from outside Agent Fleet" is independent of the switch above. **How to connect** opens how to connect.

## Session behavior

- On takes effect **from the next session started**. Off refuses running sessions' reads and writes at once.
- Each agent's instruction file gets a short fixed note that the memory tools exist and when to call them. It never holds memories. Turning the switch off removes that part only, without touching your own text.
- Cursor has no place for an instruction file, so the same guidance is in the tool descriptions.
- Local-model (lcpp) sessions start with an index of the memory they can read (their repository's or the shared Spaces scope, and the user-wide one) in their system prompt.
- The Memories and Changes tabs work even with the switch off.

## Synchronize Claude Code memory

Claude Code keeps a memory of its own (`MEMORY.md` and the like). Flipping the switch carries its contents across by itself.

| Action | Confirmation dialog | Behavior |
|---|---|---|
| Turn on | **Turn on Agent Fleet memory?** → **Turn on and import** | Imports, in the background, the memory of every Claude project that matches a repository or a space. Claude sessions started from then on run with Claude Code's own auto-memory switched off. |
| Turn off | **Turn off Agent Fleet memory?** → **Turn off and write back** | Takes a snapshot of Claude's memory first, then writes back to Claude Code without overwriting anything. Claude Code's own memory stays off until that has finished. |

- The dialog shows how many memories are imported or written back, and how many files are skipped because they look like secrets. While the workspace is stopped, the dialog omits the counts. Processing starts when the workspace starts.
- The automatic import never overwrites a memory you edited here with a Claude file: it only lists it as a conflict. A memory you made agents forget is not brought back either.
- Claude sessions started before the switch keep using their own memory. When the last of them ends, what they saved is imported once more.
- Under the switch, the page shows the progress, the last result and the files that need you (conflicts, secrets). One notification tells you when files were left.
- The work carries on across a restart of the workspace.

### Codex and Muse Code

| Agent | While on | When switched back off |
|---|---|---|
| Codex | Switches codex's own `features.memories` off. Nothing is imported or written back. | Puts back the earlier value (never turns it on by itself). |
| Muse Code | Starts Muse Code with its own memory switched off. This wins over the setting in your own environment. Turning the switch on also imports Muse's existing notes, as below. | Disabling Agent Fleet memory leaves the Muse setting unchanged. Nothing is written back into Muse's stores. |

For both, only sessions **started** after the flip are affected. A running session keeps what it started with.

#### What is imported from Muse Code

Turning the switch on runs the same import as [Import from muse](import-export.md#import-from-muse), in the same background run as Claude's and with the same rules: secrets are skipped, a memory you made agents forget is not brought back, and a note whose Agent Fleet version differs is never overwritten.

| Muse store | On turning the switch on |
|---|---|
| Project notes (`.agents/memory` in a working copy) | Imported into the memory of that working copy's repository or of your spaces. They sit inside the repository and may be committed to git. |
| Personal project notes | Imported into the memory of the matching repository or of your spaces. |
| Personal notes | **Not imported.** They would be visible to every session, so the page lists them as "needs your confirmation". Import them yourself with **Import from muse** and the user-wide option. |

- The dialog also counts the Muse notes it leaves alone and the personal notes that are waiting. Under the switch, a Muse note whose Agent Fleet version differs is listed as "Agent Fleet has its own version, left as is".
- Enabling the setting again does not duplicate imports. Unreadable Muse folders are counted and skipped without blocking the setting.
- Muse sessions already running keep using their own memory, and what they save is not imported again by itself. Use **Import from muse** for that.

## Troubleshooting

### The write-back keeps failing

"**The write-back keeps failing**" appears under the switch, with the reason. Until it succeeds Claude Code's own memory stays off, and Agent Fleet retries with growing pauses.

- **Retry now** tries again at once.
- **Switch Claude Code's own memory back on anyway** gives Claude Code its memory back without waiting for the write-back. What Agent Fleet holds does not appear on the Claude side until a write-back succeeds.

### Memory is on, but sessions do not use it

On takes effect from the next session started. Start a new session.

## Related

- [Read and correct agent memory](overview.md): read and correct memories in the Memory view
- [Use memory tidy-up](tidy-up.md): the Memory tidy-up (suggestions) switch
- [Find stale memories](lint.md): the Automatic lint marks switch
