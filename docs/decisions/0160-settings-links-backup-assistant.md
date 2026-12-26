# 0160. Settings get one list: links to an item, an automatic backup, and changes the Assistant proposes

English | [日本語](0160-settings-links-backup-assistant.ja.md)

- Status: **proposed** (2026-12-26). Nothing is built
- Tracking: #7117
- Related: [0159](0159-assistant-renewal.md) (the Assistant and its approvals) / [0060](0060-settings-export-import.md) (the export file) /
  [0113](0113-member-origin-mark.md) (telling a member's write from a session's)

## Context

The owner asked for three things: the Assistant may change Agent Fleet's own settings once the member agrees, an explanation can link to the exact item in Settings, and all settings are kept in a local file as a backup.

What exists:

- **Opening Settings at an item works inside the Console**, for a few items. `openSettings(section, { target })` opens a section, scrolls to the element that carries `data-settings-target` and flashes it. Only agent and credential cards, the limit history and
  a tenant's OAuth apps carry one, and no URL leads there.
- **An export exists (0060)**: one JSON file without secrets, holding preferences, AWS and Google Cloud profiles and the agent instructions. It is made by hand, and an import only adds.
- **Settings are held in several places**: preferences in the Agent (`ui-prefs.json`), some of them only in the browser; workspace settings, push notifications and cloud profiles in the Control Plane; MCP definitions in the Agent's encrypted store, next to their secrets.
- **Preferences are saved as a whole**, and the last writer wins. A save from an old copy can undo another change.

## Decision

1. **One list describes every setting**: a stable id, its section and item in the Console, its label, who holds it, its class (decision 2), and when a change takes effect. It extends the descriptors in `console/src/lib/settings/prefs.ts` and adds the settings held elsewhere.
   A test fails when a preference has no entry. Links, backup and the Assistant all read this list.
2. **Three classes say what the Assistant may do.** A setting without a class counts as the third.

   | Class | Examples | The Assistant |
   |---|---|---|
   | Ordinary | Display, reading aloud, notifications, suggestions, default model, days until a stopped session is archived | Proposes; several can be approved together |
   | Careful: permissions, cost, unattended work | Skipping permission prompts, number of child sessions, spending cap, messages between sessions, memory consolidation | Proposes one at a time, with a fixed text on what it causes |
   | Member only | Sign-ins, connections and tokens, MCP servers, agent instructions and skills, SSH, making a preview public, sending conversations to a vendor for training, Danger zone, the Assistant's own approvals, sources and pause | Links to it, nothing else |

   The third class holds what would weaken the approval itself, send data out or destroy it. The Assistant reads other people's text (0159 decision 8), and one careless press there could not be taken back. Tenant and deployment settings are not in the list.
3. **The Assistant proposes, and the member's press makes the change.** Its tool takes ids and new values, checks them against the list and stores a proposal. It cannot write a setting.
   - The card shows the label, the value now, the new value, when it takes effect and a link to the item. These come from the list and the current state, not from the model; the Assistant's reason is marked as its own words.
   - On the press, the Console makes the change as if the member had used the control in Settings, through the same signed routes. There is no second way to write settings. It first reads the current value again: when it is no longer the one shown, nothing is written and the card shows the new state.
   - Settings are approved in the Console only, not in Discord or Slack, because only a press in the Console carries the member's mark. In a linked chat the proposal is a link to the card. This is narrower than 0159 decision 8.
   - A setting kept in the browser changes in the browser where the member presses, and the card says so.
   - A scheduled turn may leave a proposal, under the rules of 0159. No setting changes without a press.
4. **Each change can be undone.** The Agent keeps the last 100 changes made this way, with both values and the time. Undo is a change like any other: it shows both values and checks the current one.
5. **A setting has an address.** `?settings=<id>` on the Console's own URL opens the dialog at the item, scrolls to it and flashes it, with the mechanism that exists.
   - In text the Assistant writes, a reference to an id becomes a link whose label comes from the list, so its text cannot claim to be another setting. An unknown id stays plain text. In a linked chat it is the full URL.
   - **A link only opens.** It carries no value and presses nothing.
   - When the item is not shown to this member (not offered by the tenant, workspace stopped), the section opens and says why.
   - Notifications and the guide can use the same links.
6. **Settings are backed up in the workspace automatically.** The file has the format of 0060, so the existing import reads it.
   - The Console puts it together, as it does for the export, after a settings change and when it opens and finds a difference. The Agent stores it, in `~/.config/agent-fleet/settings-backup/`, which Recreate and Clean home keep. While the workspace is stopped, the backup waits for the next time.
   - One file per day with a change, the last 30 of them, and one before each import, each restore and each change the Assistant proposed (the last 20).
   - It covers preferences except those kept in the browser, workspace settings, notifications, cloud profiles and the agent instructions. The export gains the same sections.
   - **No secrets**, as in 0060 decision 2. What was left out is named in the file, so that a restore can say what to sign in to again.
   - It is a copy, not where settings are read from. Editing the file changes nothing.
   - It lies on the same storage as the workspace, so it helps against a wrong change, not against losing the workspace. For that the tab offers a download, and says so.
7. **A restore shows each difference and changes only what the member picks.** 0060 rejects this for a transfer between environments. Here both sides are the same member's settings and decision 1 supplies the labels.
   - Every session can write to that folder, so a backup is untrusted input: it is checked like an import, careful settings are marked and not ticked, and the agent instructions are shown in full before they are replaced.
   - Cloud profiles are only added, as today. The Assistant can link to the restore, not start it.

### What this does not protect

A session runs as the uid that owns `ui-prefs.json` and can edit it without asking (`docs/build/07-security.md` §7.5.1). The classes limit the Assistant, not a session with a shell. The mark shows that the member pressed, not that they read the card.

## Open questions

1. **Is the split in decision 2 right?** Above all: may the Assistant propose skipping permission prompts at all? The proposal says yes, one at a time.
2. **MCP definitions in the backup.** They are the most work to type again, but addresses and arguments can hold a key. The proposal leaves them out at first and lists only the names.

## Order of work

1. The list, its test, and the links (decisions 1, 2 and 5). Useful without the Assistant.
2. Backup and restore (decisions 6 and 7).
3. Changes the Assistant proposes, and undo (decisions 3 and 4), after its conversation exists (0159, step 3).

## Alternatives set aside

- **A tool that writes settings directly after an approval in the Agent.** It adds a second writer beside the Console, with the lost updates of whole-file saves.
- **YAML.** Easier to read, but it needs a second format and parser next to the JSON the import already reads.
- **Making the file the source of truth**, edited by hand or kept in git. Every session could then change every setting by editing it, and some settings live in the Control Plane.
- **Opening every setting to the Assistant, with approval.** One press on a misleading proposal could turn off the approvals that follow.

## Consequences

- Every new setting needs an entry and a class.
- Items need a `data-settings-target`, which most do not have today.
- A setting that changes without the Console is backed up only when the Console is next open.
