// Layout v3 separates geometry from runtime content. A Cell is the stable DOM,
// badge and drop-target identity; a View is a tab and the terminal/browser/editor
// runtime identity. Selecting a tab must never change the containing Cell id.
//
// Two deliberate axes (do not conflate):
//   - PaneContent.kind = which VIEW the pane renders (terminal/file/scm/…)
//   - a session's kind = which agent runs in it (claude/codex/…, types/session)
//
// ── ID contracts (hard invariants, enforced by ops + tests) ──
// Cell.id: geometry, React key, activation, ordinal badge and DnD target.
// View.id: tab, xterm/WebSocket, browser controller and dirty-editor identity.
// Moving or selecting a View preserves both identities. Empty Cells contain no
// synthetic terminal View and therefore allocate no runtime resource.
//
// `session` lives on View, outside PaneContent: it is part of the persistent
// terminal runtime identity and remains bound while that View moves between Cells.

/** What a pane renders. terminal renders the pane's own `session` (chat = the
 * read-mostly Markdown mirror instead of the raw PTY). */
export type PaneContent =
  | { kind: "terminal"; chat: boolean }
  /** `mode` is the opener's request for the starting display mode ("open in editor"
   * from a file menu); absent = the view picks its own (docs/log/44 §1.8). */
  | { kind: "file"; filePath: string; targetLine?: number; targetColumn?: number; mode?: "view" | "edit" }
  | { kind: "read"; filePath: string } // read-aloud view (docs/log/24): speaks the body in order, vertical reading
  | { kind: "scm"; scmRepo: string; scmPath?: string }
  | { kind: "changes"; scmRepo: string }
  | { kind: "commit"; scmRepo: string; scmPath?: string; commitSha: string }
  | { kind: "wtdiff"; scmRepo: string; filePath: string; diffStaged: boolean }
  /** In-memory Markdown (a plan). `docSession` records WHICH session the document
   *  was opened from — the plan review surface hangs off it (selection → comment),
   *  and it is deliberately part of the CONTENT, not `pane.session`: that field means
   *  "the session bound to this pane's xterm" and drives terminal attach / rail
   *  badges, which a document must not join.
   *
   *  `docUrl` names a same-origin static file to fetch instead of carrying its text: the layout is
   *  persisted to session/localStorage on every change, and a 100 kB licence file inside it would
   *  be written twice per change and compete with every other key for the quota. */
  | { kind: "doc"; docTitle: string; docContent: string; docSession?: string; docUrl?: string }
  | { kind: "diff"; docTitle: string; diffTool: string; diffEdits: unknown }
  | { kind: "chat"; conversationId: string | null; draftAssistantId: string | null }
  /** browserId is deliberately absent: Agent Page ids are runtime-only. */
  | { kind: "browser"; port: number; path: string }
  /**
   * External-owner Chromium view. The short-lived attachment id is the only
   * value persisted in layout state; CDP port/target/URL/credentials stay on
   * the Agent side and are resolved again through the authenticated API.
   */
  | { kind: "browserAttach"; attachmentId: string }
  | { kind: "sharedSession"; sharedSessionId: string }
  /** The sessions overview: every running session as a card (ADR 0078). `showStopped`
   *  is the pane's own toggle — part of the content so it survives a reload and a tab
   *  switch, which unmount the view. `collapsed` is the same thing for the family folds:
   *  the NAMES of the parents whose descendants are folded away. Optional so a layout
   *  written before the fold existed stays valid. `byLane` groups the work-item board's lanes
   *  (ADR 0143 decision 8) instead of repositories; absent means by repository. The lane view's
   *  own choices: `foldedLanes` are the lanes collapsed to their heading, `allTodo` shows To do
   *  past its cap, and `laneProject` is the one project drawn (absent = all). */
  | {
      kind: "sessions";
      showStopped: boolean;
      collapsed?: string[];
      byLane?: boolean;
      foldedLanes?: string[];
      allTodo?: boolean;
      laneProject?: string;
    }
  /** Taking a model in for an inference engine (ADR 0072 follow-up). A PANE and not a dialog:
   *  the download it starts runs for minutes, and the question this screen exists to answer is
   *  "can somebody use the model now" — which is one enable press AFTER that download. A modal
   *  is dismissed and the thread is lost; a pane can be left open, looked away from, popped out,
   *  and end where the work ends. `engineKey` is the role (`image` / `llm`); `lora` decides
   *  which catalogue the row joins, the way the tab did. */
  | {
      kind: "engineAdd";
      engineKey: string;
      lora: boolean;
      /** Additive so layouts written by the former wizard remain valid. */
      view?: "search" | "registered";
    }
  /**
   * A folder's images as a grid of cards (ADR 0080). `galleryPath` is the first field
   * in this union that names a DIRECTORY, which is the whole reason it is a kind of its
   * own rather than a mode of `file` — see the ADR's decision 1.
   *
   * `sort` and `tile` (the card size, S/M/L) live here rather than in React state for the
   * same reason `showStopped` does: a tab switch unmounts the view. `galleryFocus` is the image to enlarge on open (a
   * file name, or a browse-root-relative path — the view matches either). `gallerySession`
   * is the session's NAME (a slug), stored for the title alone: the generated-images folder
   * is a UUID, so the tab needs the session the pictures came from to read as anything. The
   * user-facing title is resolved from that name per render — storing the display text
   * instead would freeze a stale title into the layout (and the stored-layout validator,
   * which holds this field to the name's character set, would drop it entirely).
   */
  | {
      kind: "gallery";
      galleryPath: string;
      sort?: "new" | "name";
      tile?: "s" | "m" | "l";
      /** Every picture under the folder in one grid, several levels down (`api/fs/images`).
       *  Absent is one level. Dropped on a walk to another folder (GalleryView `navigate`). */
      flat?: boolean;
      galleryFocus?: string;
      gallerySession?: string;
    }
  /**
   * The image-generation studio (ADR 0081, ADR 0100 decision 10): a form, a queue and its
   * results, and — once an agent is attached — the studio it edits with the member. `studioId`
   * is the Agent's studio (a UUID). null survives only in layouts saved before every pane had a
   * studio (decision 10, revised): such a pane moves the browser's localStorage draft
   * (`af.imagegen-draft.<ws>`) into a new studio on mount and replaces its own target. The draft
   * itself never lives here: the layout store is not a place for a 2 kB prompt.
   * `sameTarget` is the studio id, so a second open of one studio focuses the pane that has it.
   */
  | { kind: "imagegen"; studioId: string | null }
  /**
   * The fleet session graph (ADR 0096): every session as a lane, time on the horizontal
   * axis. `showArchived` is the pane's own toggle, same reasoning as `sessions.showStopped`
   * above — React state would snap back to the default on every tab switch, which unmounts
   * the view (memo `sessions-overview-pane`). `collapsed` holds the lane ids (session names)
   * whose descendants are folded away, for the same reason and with the same lifetime.
   */
  | { kind: "fleetgraph"; showArchived: boolean; collapsed?: string[] }
  // Home (#2028): what waits for the member and where they left off. No state of its own.
  | { kind: "home" }
  // The Assistant's main conversation (ADR 0159). One per workspace; the Agent keeps it.
  | { kind: "assistant" }
  // A project (ADR 0158 decision 12): its coordinator's conversation and its sessions. `showList`:
  // in a narrow pane, which has room for one of the two, the sessions are showing.
  | { kind: "project"; projectId: string; showList?: boolean }
  // The Memory view (#3720): the memory viewer, the change list and the consolidator's proposals at
  // pane size. `memoryView` is which of the three is showing; it lives here, not in React state,
  // because switching tabs unmounts the view. One per workspace (sameTarget is the kind alone).
  // `proposalId` (proposals only): the one proposal the left pane's Memory view opened, shown alone
  // at full width (ADR 0141 decision 5); absent, the tab is the list beside its detail.
  | { kind: "memory"; memoryView?: "memories" | "changes" | "proposals"; proposalId?: string }
  // One memory, read and edited like a file (ADR 0141 decision 4). `name` "" is a new memory not
  // saved yet; `gone` is a forgotten one, read-only. `projectName` is the project's display name
  // as the opener knew it: the Agent's read of one memory does not carry it.
  | { kind: "memoryEntry"; scope: "user" | "project"; project: string; projectName?: string; name: string; gone?: boolean };

export type PaneKind = PaneContent["kind"];

/** A view is the unit that owns a runtime identity. In the classic layout it
 * is also the visual pane; in the tabbed layout several views live in one
 * visual pane. Keep this identity separate from geometry so moving a tab never
 * recreates its xterm or browser controller. */
export type ViewId = string;
export type CellId = string;
export type ColumnId = string;

export interface View {
  id: ViewId;
  session: string | null;
  content: PaneContent;
  wrap: boolean | null;
  /** Monotonic-ish wall clock used only for the tab-layout LRU replacement. */
  lastUsedAt?: number;
}

/** Compatibility name used by content-oriented consumers. A Pane is now a
 * runtime View, never a geometry cell. */
export type Pane = View;
export type PaneView = View;

export interface Cell {
  id: CellId;
  selectedViewId: ViewId | null;
  /** Array order is the tab order. Empty means a real empty cell: no synthetic
   * disconnected-terminal runtime is allocated merely to represent geometry. */
  views: View[];
}

/** A column: 1 or 2 stacked panes plus the split ratio between them. */
export interface Column {
  id: ColumnId;
  rowRatio: number; // top pane's height fraction when the column is split
  cells: Cell[]; // [cell] or [cell, cell]
}

/** The full layout: columns + their width fractions + the active pane id. */
export interface Layout {
  version: 3;
  /** `split` is the established 4 x 2 one-view-per-pane layout. `tabs` keeps
   * the same grid mechanics but caps it at 3 x 2 and lets each cell own tabs. */
  mode?: "split" | "tabs";
  cols: Column[]; // 1–4 columns
  colRatios: number[]; // column width fractions, sums to 1, len == cols.length
  activeCellId: CellId;
}

/** What an open-operation targets: the view to show, plus (for terminals) the
 * session to bind. session undefined = keep the pane's current session (a bare
 * "switch back to the terminal view"); a string = bind that session. */
export interface OpenTarget {
  content: PaneContent;
  session?: string | null;
}

export const BLANK_TERMINAL: PaneContent = { kind: "terminal", chat: false };

export const blankPane = (id: string): Pane => ({
  id,
  session: null,
  content: { ...BLANK_TERMINAL },
  wrap: null,
});

export const paneView = (pane: Pane): PaneView => ({ ...pane });

export const emptyCell = (id: CellId): Cell => ({ id, selectedViewId: null, views: [] });
