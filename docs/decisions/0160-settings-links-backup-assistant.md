# 0160. Settings get one list: links to an item, an automatic backup, and changes the Assistant proposes

English | [日本語](0160-settings-links-backup-assistant.ja.md)

- Status: **proposed** (2026-12-26). Nothing is built
- Tracking: #7117
- Related: [0159](0159-assistant-renewal.md) (the Assistant and its approvals) / [0060](0060-settings-export-import.md) (the export file) /
  [0113](0113-member-origin-mark.md) (telling a member's write from a session's)

## Context

The owner asked for three things: the Assistant may change Agent Fleet's own settings once the member agrees, an explanation can link to the exact item in Settings, and all settings are kept in a local file as a backup.

What exists:

- **Opening Settings at an item works inside the Console**, for a few items. `openSettings(section, { target })` opens a section, scrolls to the element that carries `data-settings-target` and flashes it. Few elements carry one, no URL leads there, and a folded part is not opened.
- **An export exists (0060)**: one JSON file, made by hand, with preferences, AWS and Google Cloud profiles and the agent instructions. An import adds profiles, and overwrites preferences and instructions.
- **Settings are held in several places.** The Agent holds the preferences (`ui-prefs.json`), the agent instructions, the CLIs' own settings and the member's MCP servers. The Control Plane holds workspace settings, push notifications and cloud profiles. The browser holds the theme and similar.
- **Preferences are saved as a whole, and nothing detects a conflict.** A tab with an old copy undoes what another tab saved (`lib/settings/sync.ts` says so for keys it cannot merge). Workspace settings are read, changed and written without a condition too.
- **Not every write is signed.** The Console's save of preferences is; the CLIs' settings and the agent instructions are not (`control-plane/relays_settings.go`). A signature shows that a request came from the member's Console, not that the member saw a certain difference.

## Decision

1. **One list describes every item in Settings**: a stable id, its section and place, its label, who holds it, its class (decision 2), its allowed values, and when a change takes effect.
   - An item is what the member operates, not a storage key. One key holds an agent's default model and its permission prompts; they are two items. Changing the model also resets the effort, and that is part of the item's change.
   - The list lives with the Console's code. The part the Agent needs is generated from it and checked in, with a test on both sides. A test fails when a control in Settings has no entry.
2. **Three classes say what the Assistant may do.** An item without a class counts as the third.

   | Class | Examples | The Assistant |
   |---|---|---|
   | Ordinary | Display, reading aloud, language, keyboard | Proposes; several can be approved together |
   | Careful: cost, or something that happens later | Default model, suggestions that call a model, number of child sessions, spending cap, days until a stopped session is archived, notifications | Proposes one at a time, with a fixed text on what it causes |
   | Member only | Skipping permission prompts, letting sessions start or message others, whatever needs the member's mark today (memory consolidation, sending conversations to a vendor for training), sign-ins, connections and tokens, MCP servers, agent instructions and skills, SSH, sharing a preview, Danger zone, the Assistant's own approvals, sources and pause | Links to it, nothing else |

   The third class holds what loosens a permission, sends data out or destroys it. The Assistant reads other people's text (0159 decision 8), and one careless press there could not be taken back. Tenant and deployment settings are not in the list.
3. **A setting is changed by a conditional write.** The request names items, each with the value the member saw and the new one. The side that holds them checks class, allowed values and every current value, and writes, all under one lock. If one value differs, nothing is written.
   - The Console's own controls move to this write first. They then send only what changed, so tabs no longer undo each other. A save of the whole file, from a tab opened before the update, is refused and asks for a reload.
   - It starts with the preferences the Agent holds, through a signed route. Items in the browser are changed by the Console itself. Items held elsewhere can only be linked to, until their holder offers the same write.
4. **The Assistant proposes, and the member's press makes the change.** Its tool takes ids and new values, checks them against the list and stores a proposal. It cannot write a setting.
   - The card shows the label, the value now, the new value, everything that changes with it, when it takes effect and a link. These come from the list and the current state; the Assistant's reason is marked as its own words.
   - On the press, the Console sends **the change it is showing**, not the number of a stored proposal. A proposal that another session altered afterwards therefore changes nothing. The change is refused when a value moved, and a second press finds it already made.
   - Settings are approved in the Console only, not in Discord or Slack, which get a link to the card. This is narrower than 0159 decision 8.
   - A scheduled turn may leave a proposal, under the rules of 0159. No setting changes without a press.
5. **A change can be undone.** The Agent keeps the last 100 changes made this way. Undo proposes the earlier value on the same kind of card, with the item's own class and checks. It restores the value, not what the setting did meanwhile: a session archived in between stays archived. The history is a convenience, not evidence, because a session can edit it.
6. **An item has an address.** `?settings=<id>` on the Console's own URL opens the dialog there, unfolds what hides the item, scrolls to it and flashes it.
   - In text the Assistant writes, a reference to an id becomes a link whose label comes from the list. An unknown id stays plain text. In a linked chat it is the full URL.
   - **A link only opens.** It carries no value. Today unfolding the llama.cpp settings saves a default model by itself (`useAutoConcreteModel`); such saves on display have to go first.
   - When the item is not offered to this member or cannot be read now, the section opens and says why.
   - A link to a proposal also names the workspace, and another member or workspace gets no card.
7. **The Agent backs up the settings it holds, by itself**: preferences and the agent instructions, in `~/.config/agent-fleet/settings-backup/`, which Recreate and Clean home keep. No browser has to be open.
   - Before the first change of a day it copies the state so far; the last 30 such copies stay. Before each import, restore and change the Assistant proposed it makes another; the last 20 of those stay, counted apart. Later changes never overwrite a copy.
   - When that second copy fails, the import, restore or proposed change is refused. When the daily one fails, the change goes through and Settings shows it. A file that cannot be read is an error, never an empty state to copy.
   - **No connections, tokens or keys.** Only fields the list names are written. Learned replies and prompt history are left out, because they hold text the member once sent. Free text is scanned as in 0117, and a field with a finding is left out. A scan does not find everything, so the tab says that the file is private.
   - Each file names what it leaves out, by fixed names.
   - It is a copy. Editing it changes nothing.
8. **The download covers the rest.** What the Control Plane holds is in its database and does not go away with the workspace, but neither has it earlier versions. The export by hand gains workspace settings and notification choices (never a browser's push address), and is offered as the copy to keep elsewhere,
   because the automatic one lies on the workspace's own storage. A part that could not be read is named and not written as empty. The format becomes version 2 of 0060; version 1 can still be read.
9. **Restore and import share one screen that shows each difference**, and change only what is ticked, by the write of decision 3 where it exists. Today's import ticks everything and checks little more than the type of a value.
   - Every session can write to the backup folder, so a file, its date and its name are untrusted. Values are checked against the list. Careful items are not ticked.
   - Member-only items are listed apart and each needs its own confirmation; the agent instructions are shown in full, with where they apply. Making a preview public, skipping permission prompts, and the Assistant's approvals, sources and pause are never restored from a file.
   - What cannot be brought back is listed: a profile of the same name with other contents, deletions, items of another browser. The Assistant can link to this screen, not use it.

### What this does not protect

A session runs as the uid that owns `ui-prefs.json` and the backups, and can edit or delete them without asking (`docs/build/07-security.md` §7.5.1). The classes limit the Assistant, not a session with a shell. A press shows that the member pressed, not that they read the card.

## Open questions

1. **Skipping permission prompts**: the draft lets the Assistant only link to it. The alternative is the second class.
2. **MCP servers in the backup.** They are the most work to type again, but addresses and arguments can hold a key. The draft lists only their names.

## Order of work

1. The list, its tests, and the links (decisions 1, 2 and 6). Useful without the Assistant.
2. The conditional write, for the Console's own controls (decision 3).
3. Backup, download and restore (decisions 7 to 9).
4. Changes the Assistant proposes, and undo (decisions 4 and 5), after its conversation exists (0159, step 3).

## Alternatives set aside

- **Reading again before today's whole-file save.** Another tab can save between the two, and an ordinary save afterwards can still undo the change.
- **Approving a stored proposal by its number.** Every session can edit the stored proposal after the member has seen it.
- **A backup the Console puts together.** It would cover every holder, but a slow tab or a failed read could replace a good copy, and nothing is saved while no browser is open.
- **YAML.** Easier to read, but it needs a second format and parser next to the JSON the import already reads.
- **Making the file the source of truth**, edited by hand or kept in git. Every session could then change every setting by editing it, and some settings live in the Control Plane.
- **Opening every setting to the Assistant, with approval.** One press on a misleading proposal could turn off the approvals that follow.

## Consequences

- Every new item needs an entry and a class, and a place that a link can find.
- Step 2 changes how every preference is saved, before anything new is visible. It also removes the lost updates between tabs.
- A mistaken change to a setting the Control Plane holds is repaired from a download, if there is one.
