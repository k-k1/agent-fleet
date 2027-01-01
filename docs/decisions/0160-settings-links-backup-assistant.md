# 0160. Settings get one list: links to an item, an automatic backup, and changes the Assistant proposes

English | [日本語](0160-settings-links-backup-assistant.ja.md)

- Status: **accepted** (2026-12-26). Decided with the owner. Step 1 is built (the list, its tests and `?settings=<id>`, in `console/src/features/settings/items`), and no setting is saved by being shown; steps 2 to 4 are not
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

1. **One list describes every item in Settings**: a stable id, its section and place, its label, who holds it, its class (decision 2), its allowed values, whether it may be written to a file, and when a change takes effect.
   - An item is what the member operates, not a storage key. One key holds an agent's default model and its permission prompts; they are two items. Changing the model also resets the effort, and that is part of the item's change.
   - The list lives with the Console's code. The part the Agent needs is generated from it and checked in, with a test on both sides. A test fails when a control in Settings has no entry.
2. **Three classes say what the Assistant may do.** An item without a class counts as the third.

   | Class | Examples | The Assistant |
   |---|---|---|
   | Ordinary | Fonts, icons, line numbers, speech speed, keyboard | Proposes; several can be approved together |
   | Careful: cost, or something that happens later | Default model, suggestions that call a model, number of child sessions, spending cap, days until a stopped session is archived, notifications | Proposes one at a time, with a fixed text on what it causes |
   | Member only | Skipping permission prompts, letting sessions start or message others, whatever needs the member's mark today (memory consolidation, sending conversations to a vendor for training), which service reads aloud and what it reads, sign-ins, connections and tokens, MCP servers, agent instructions and skills, SSH, sharing a preview, Danger zone, the Assistant's own approvals, sources, session extracts, unasked messages (daily and during the day) and pause | Links to it, nothing else |

   The third class holds what loosens a permission, sends data out or destroys it, also indirectly: the display language is in it, because it can select the speech service, and with it whether text goes to AWS. The Assistant reads other people's text (0159 decision 8), and one careless press there could not be taken back. Tenant and deployment settings are not in the list.
3. **A setting is changed by a conditional write.** The request names items, each with the value the member saw and the new one. The side that holds them checks class, allowed values and every current value, and writes, all under one lock. If one value differs, nothing is written.
   - The Console's own controls move to this write first. They then send only what changed, so tabs no longer undo each other. A save of the whole file, from a tab opened before the update, is refused and asks for a reload.
   - **Editing, approving a proposal and restoring from a file are three signed routes** over the same write. The route, not a field in the request, says which rules hold: only editing may change a member-only item freely, and only the other two are refused when their copy fails (decision 7).
   - It starts with the preferences the Agent holds, and only those can be proposed. Items held elsewhere, the browser's theme and layout included, are linked to until their holder offers the same write.
4. **The Assistant proposes, and the member's press makes the change.** In a conversation its tool takes ids and new values, checks them against the list and stores a proposal. It cannot write a setting.
   - The card shows the label, the value now, the new value, everything that changes with it, when it takes effect and a link. These come from the list and the current state; the Assistant's reason is marked as its own words.
   - On the press, the Console sends **the change it is showing**, not the number of a stored proposal. A proposal that another session altered afterwards therefore changes nothing. The press also names the version of the preferences the card was drawn from. When they were saved since, even back to the same values, nothing is written and the card is drawn again for a new press. So an old card cannot repeat its change.
   - Settings are approved in the Console only, not in Discord or Slack, which get a link to the card. This is narrower than 0159 decision 8.
   - A scheduled turn has no such tool and returns a proposal as data (0159 decision 8). Every proposal lapses after a day. A save in between does not end it; the card is drawn again, as above. No setting changes without a press.
5. **A change can be undone.** The Agent keeps the last 100 changes made this way. Each entry holds everything the change altered, before and after. Undo proposes the reverse of all of it, a model together with its effort, on the same kind of card with the same class and checks. It is offered only while that change is the last one to every item in it, even if a later one led back to the same value. It restores the values, not what the setting did meanwhile: a session archived in between stays archived. The history is a convenience, not evidence, because a session can edit it.
6. **An item has an address.** `?settings=<id>` on the Console's own URL opens the dialog there, unfolds what hides the item, scrolls to it and flashes it.
   - In text the Assistant writes, a reference to an id becomes a link whose label comes from the list. An unknown id stays plain text. In a linked chat it is the full URL.
   - **A link only opens.** It carries no value. Today unfolding the llama.cpp settings saves a default model by itself (`useAutoConcreteModel`); such saves on display have to go first.
   - When the item is not offered to this member or cannot be read now, the section opens and says why.
   - A link to a proposal also names the workspace, and another member or workspace gets no card.
7. **The Agent backs up the settings it holds, by itself**: preferences and the agent instructions, in `~/.config/agent-fleet/settings-backup/`, which Recreate and Clean home keep. No browser has to be open. The CLIs' own settings, MCP servers and what the Control Plane or a browser holds are not in it, and neither are projects (0158) and the Assistant's sources (0159).
   - It copies the state just before the first change after an hour without one, ordinary editing in Settings included, so each sitting at the settings leaves the state it started from. The last 50 such copies stay. Before a restore, an import and a change the Assistant proposed it makes another when they change what the Agent holds;
     the last 20 of those stay, counted apart. A copy is never overwritten. Learned data that is saved while the member works does not count as a change.
   - When the second kind of copy fails, the restore, import or proposed change is refused. When the first kind fails, the change goes through and Settings shows it. A file that cannot be read is an error, never an empty state to copy.
   - **No connections, tokens or keys.** Only items the list allows in a file are written. Learned replies and prompt history are left out, because they hold text the member once sent. Free text is scanned as in 0117, and a field with a finding is left out.
     A scan does not find everything, so the tab says that the file is private.
   - Each file names the kinds of things it leaves out, by fixed names. It is a copy: editing it changes nothing.
8. **The download by hand covers more, and is the copy to keep elsewhere**, because the automatic one lies on the workspace's own storage. It holds what today's export holds, plus workspace settings and notification choices (never a browser's push address). Projects and the Assistant's sources are not in it at first. The Control Plane keeps no earlier versions, so a download
   is the only record of how its settings were.
   - Learned replies and prompt history become a part of their own, not ticked. The instructions and other free text are scanned as above, and the tab asks the member to read them before giving the file to others. 0060 decision 2 stays: no secrets.
   - A part that could not be read is named and not written as empty. The format becomes version 2 of 0060; version 1 can still be read.
9. **Restore and import share one screen that shows each difference**, and change only what is ticked. Today's import ticks everything and checks little more than the type of a value.
   - **They write only where decision 3 holds**: the preferences, and the agent instructions once their text, switch and targets are saved together under the same condition. Cloud profiles are added, as today, and work while the workspace is stopped. Workspace settings and notification choices are shown next to
     the present ones with a link to each item, and the member changes them there. So no preview is opened or shared from a file.
   - Every session can write to the backup folder, so a file, its date and its name are untrusted. Values are checked against the list. Careful items are not ticked.
   - Member-only items are listed apart and each needs its own confirmation; the instructions are shown in full, with where they apply. Skipping permission prompts, and the Assistant's approvals, sources, session extracts, unasked messages and pause, are never restored from a file.
   - What cannot be brought back is listed: a profile of the same name with other contents, deletions, items of another browser. The Assistant can link to this screen, not use it.

### What this does not protect

A session runs as the uid that owns `ui-prefs.json` and the backups, and can edit or delete them without asking (`docs/build/07-security.md` §7.5.1). The classes limit the Assistant, not a session with a shell. A press shows that the member pressed, not that they read the card.

## Settled by the owner

On 2026-12-26 the owner took the recommended answer to the two questions this record had left open.

1. **The Assistant only links to skipping permission prompts** (decision 2). Set aside: proposing it one at a time, like the careful class.
2. **MCP servers are not in the backup**, and the file says so (decision 7). They are the most work to type again, but addresses and arguments can hold a key. Set aside: listing the names the member gave them.

## Order of work

1. The list, its tests, and the links (decisions 1, 2 and 6). Useful without the Assistant.
2. The conditional write, for the Console's own controls (decision 3).
3. Saving the agent instructions, their switch and their targets together under the condition of decision 3. Then backup, download and restore (decisions 7 to 9).
4. Changes the Assistant proposes, and undo (decisions 4 and 5), after its conversation exists (0159, step 3).

## Alternatives set aside

- **Reading again before today's whole-file save.** Another tab can save between the two, and an ordinary save afterwards can still undo the change.
- **Approving a stored proposal by its number.** Every session can edit the stored proposal after the member has seen it.
- **A backup the Console puts together.** It would cover every holder, but a slow tab or a failed read could replace a good copy, and nothing is saved while no browser is open.
- **YAML.** Easier to read, but it needs a second format and parser next to the JSON the import already reads.
- **Making the file the source of truth**, edited by hand or kept in git. Every session could then change every setting by editing it, and some settings live in the Control Plane.
- **Opening every setting to the Assistant, with approval.** One press on a misleading proposal could turn off the approvals that follow.

## Consequences

- These records get a note when the part that changes them is built: 0060 (version 2, the screen with differences, the change on the server's side; no secrets stays) and 0113 (the new signed routes).
- Every new item needs an entry and a class, and a place that a link can find.
- Step 2 changes how every preference is saved, before anything new is visible. It also removes the lost updates between tabs.
- A mistaken change to a setting the Control Plane holds is repaired by hand, with a download as the record, if there is one.

## Note, 2026-12-30 (ADR 0162)

[0162](0162-settings-screen.md) decision 2 adds tenant and deployment settings to the list of decision 1, which decision 2 here had left out. They are in the third class and serve links and search only. The dialog that decision 6 opens becomes a full-screen screen; the address stays the same.

## Note, 2026-12-31 (order 2, #7498)

Two parts of decision 3 are narrower for the member's own editing. They stay as decided for approving a proposal and for restoring from a file.

- **Editing names places in the preferences, not items, and its values are not checked against the list.** Some preferences are no item (learned replies, the time zone of the browser). The Console comes with the Control Plane and can be newer than the Agent of a running workspace; an Agent that refused a value only the Console knows would leave that setting unsaved until the workspace restarts.
  So the part of the list the Agent needs is generated with the first route that checks it.
- **The Control Plane signs every edit; the Agent asks for the mark only when the edit switches on what is the member's to decide**, as it did for the save of the whole file. An Agent refuses marks for the first half minute of its life (0113), and no setting could be saved in that time.

## Note, 2027-01-01 (order 3, first half, #7620)

The agent instructions (text, switch, targets) are saved by one conditional edit, `POST /user-notes/edit`.

- **The Agent asks for the mark on every edit of the instructions.** They are in the third class of decision 2, and they are saved by a press, so the half minute in which a new Agent refuses marks costs one more press and keeps the typed text. The save of the whole fields, which nothing signed, is refused and asks for a reload.
- **Two files, one commit.** The new state is first written whole to `user-notes.pending.json`; that rename is the save. The two files are brought up to it afterwards, or at the next save or start.
- **An unfinished save never undoes a later write.** The journal records what each file held before; a file holding neither that nor the new content was written since, and the journal is set aside (`user-notes.not-applied-<time>.json`) and named on the screen. The files and the journal are synced to disk in order.
- **Unreadable is not empty.** A file or journal that cannot be read or parsed refuses every save, is left as it is, and stops the delivery of the member's text. The read answers `unreadable`, and the backup then leaves the instructions out and says why.
- **Downgrading is unsupported** as everywhere else; an Agent from before this change does not read the journal, so a save it had not finished shows there as the older state.
- A value that already equals the new one is not a conflict, so that an edit whose answer was lost can be sent again.
- What the check does not cover: a session that writes the files between the check and the commit, which takes no lock.

## Note, 2027-01-02 (order 3, automatic copies, #7645)

Decision 7 is built as `internal/settingsbackup`.

- **The part of the list the Agent uses** is `items.json`, made from `items/agentBackup.ts`: a preference is in it when every item that writes it is held in the preferences and may be in a file. Preferences that no item names are in no copy.
- **The hour** runs from the last change of something a copy holds, kept as the time of a marker file.
- **Today's import** writes through the saves of the member's own editing, so it asks for its copy first (`POST /settings-backup`) and stops without one. That route takes the member's mark: it changes no setting, but each call can push an older copy out. The restore of the next part calls the same function inside its own write.

## Note, 2027-01-02 (order 3, the restore route, #7646)

The write under decisions 8 and 9 is `POST /settings-restore`; the screen and download version 2 follow.

- **One request**, signed: conditional changes of preferences, a conditional edit of the instructions, and the ids of the member-only items the member confirmed.
- **The rules are the Agent's**, from `restore` in `items.json`: a path names one item's place (one agent's default model, not the row it is in), with its class and the values it takes. Permission prompts and the Assistant's approvals are marked never; its sources, session extracts, unasked messages and pause are no preferences, so no rule reaches them. A change that removes a setting is refused.
- **Only what the copy keeps is replaced.** Learned data, preferences no item names and hidden models have no rule, and a value the secret scan leaves out of the copy stays as it is. A default model comes with its effort; a route with a connection id, and instructions holding Agent Fleet’s block markers, are refused. Model and effort names are checked for their form, as which exist is known at a launch; Claude’s effort is also held to what its model takes.
- **One turn**: the rules, every current value, the copy, then the instructions and the preferences, under the lock all saves share. A refusal writes neither. The disk failing between the two writes leaves the instructions restored and the preferences not; the copy holds both as they were.

## Note, 2027-01-02 (order 3, download version 2 and the restore screen, #7646)

- **One screen** opens a file and one of the Agent's copies. Ordinary differences are ticked; careful and member-only ones are not, and ticking a member-only one is its confirmation.
- **Learned data** is a part of its own, not ticked, and is added through the member's own save, as an import did before: it is in no automatic copy, and adding replaces nothing that accumulates.
- **The scan** of a download is the Agent's (`POST /settings-scan`). With no scan to ask (the workspace is stopped), every part that holds typed text is left out and named, cloud profiles included; a flagged cloud row is left out whole. Adding cloud profiles from a file still works while it is stopped.
- Workspace settings and notification choices are written by item id and only shown beside the present ones.
