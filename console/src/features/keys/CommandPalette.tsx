import { parseSearchQuery } from "../../lib/searchQuery.ts";
// Command palette — a VS Code-style multi-mode quick-open. Opened by Ctrl/⌘+P (dispatcher).
// Joins the Esc + browser-back overlay stacks like every other dialog, so while it is open
// hasOpenOverlay() is true and the dispatcher stays inert (the input owns the keyboard).
//
// Modes (cycle with Tab / Shift+Tab, re-pressing Ctrl/⌘+P, or the mode tabs):
//   - sessions : the session list — FIRST tab and the mode the palette opens in, because
//               "go to a session" is what Ctrl+P is reached for most. Ordered by attention
//               (features/sessions/order.ts): waiting-for-input newest-first, then the rest
//               of the live ones, stopped at the foot. Archived sessions never appear — the list
//               comes from GET /api/sessions, which excludes them.
//   - command : every available command + the session list (fuzzy, all-locale search).
//               Sessions stay listed here too: after Tab the one search box still finds
//               anything by name.
//   - changed : working-tree changed files across all dirty repos → open each file's diff.
//   - file    : recursive filename search under ~/repos (server-side via /fs/search = ripgrep
//               --files, .gitignore-honouring) → open the file. Unlike command/changed (a
//               static list client-fuzzed), this queries the backend per keystroke.
//   - talk    : full-text search over what was said in this workspace's sessions, every kind,
//               running, stopped and archived (ADR 0110, GET /session-search). Server-filtered per
//               keystroke like `file`; a hit opens its session scrolled to that turn.
//   - memory  : Agent Fleet's own agent memory (ADR 0108): names and descriptions at once, text
//               after a pause (member-search). Offered only while the memory switch is on. A hit
//               opens Settings > Agent memory with that memory picked.
//   - sfiles  : the files the ACTIVE session's agent edited (docs/log/68), joined with the
//               working tree the same way the mirror's changed-files strip joins them.
//               A different axis from `changed`, which is per working copy and cannot
//               tell two sessions in the same worktree apart. Kept last: it is the most
//               specialised mode, and it is the one that isn't always offered.
//
// Search matches across ALL locales (cmdSearch) so typing English or Japanese finds a
// command regardless of the current UI language; display uses the current locale.
//
// Focus: opening from a composer/input must not strand focus. We remember the opener and,
// on a CANCEL (Esc / browser-back / backdrop), return focus to it. Running a command/opening
// a file does NOT restore — it may move focus deliberately (e.g. focus a pane).
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from "react";
import { Kbd, chordText } from "../../ui/Kbd.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { StateIcon } from "../../ui/WorkSpinner.tsx";
import { toast } from "../../ui/toast.ts";
import { paletteCommands } from "../../lib/keys/registry.ts";
import type { Command } from "../../lib/keys/registry.ts";
import { useEscLayer } from "../../lib/escLayer.ts";
import { useBackClose } from "../../lib/backClose.ts";
import { t, useLocale, type MsgKey } from "../../lib/i18n/index.ts";
import { coarsePointer } from "../../lib/device.ts";
import { api, fsSearch } from "../../core/api/client.ts";
import { relTime } from "../../lib/intl.ts";
import { openSessionSearchHit, searchSessions, type SessionSearchHit, type SessionSearchResult } from "./talkSearch.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { useKeysStore } from "./store.ts";
import { useEffectiveCommands, boundChord, APP_LEADER, APP_PALETTE } from "./bindings.ts";
import { eventChordString, reverseChord } from "../../lib/keys/chords.ts";
import { cmdLabel, cmdSearch } from "./labels.ts";
import { buildContext } from "./dispatcher.ts";
import { useSessionsStore } from "../sessions/store.ts";
import {
  openSessionChat,
  openSessionChatSplit,
  openSessionFromList,
  openSessionTerminal,
  openSessionTerminalSplit,
} from "../sessions/open.ts";
import { layoutFamilies } from "../sessions/family.ts";
import { sortSessionsByAttention, waitingAtFromNotifications } from "../sessions/order.ts";
import { observedWaitingAt } from "../sessions/waiting.ts";
import { useNotificationStore } from "../notifications/store.ts";
import { useReposStore } from "../repos/store.ts";
import type { Repo } from "../repos/store.ts";
import { revealRepoInRail } from "../repos/reveal.ts";
import { matchesSessionTermText, matchSessionRef, refQuery } from "../sessions/refSearch.ts";
import { useRefIndex } from "../sessions/useRefIndex.ts";
import { ensureWorkItems } from "../workitems/store.ts";
import { openFileDiff } from "../scm/open.ts";
import { agentOf } from "../../agents/registry.ts";
import { activePane } from "../../layout/ops.ts";
import { useSettings } from "../../lib/settings.ts";
import { openMemoryEntry } from "../memory/openEntry.ts";
import { useLeftRail } from "../../core/store/leftRail.ts";
import { emptyMemorySearch, keyOf, matchMemories } from "../settings/memory/memorySearch.ts";
import type { MemoryListed, MemorySearchResult } from "../settings/memory/memoryTypes.ts";
import { loadMemoryList, searchMemoryBodies, type MemoryList } from "./memoryPalette.ts";
import { useWorkspaceStore, wsRunning } from "../../core/store/workspace.ts";
import { stateClass, displayName, stateInfo } from "../../lib/sessionview.ts";
import { kindClasses, kindIcon, kindLabel } from "../../lib/sessionkind.ts";
import { useShownSchedules } from "../schedules/store.ts";
import { isUnattendedOnlyFolder, sessionFolder, workingCopyLabel, worktreeTag } from "../../lib/project.ts";
import type { Session } from "../../types/session.ts";
import {
  joinChanges,
  openRow,
  sortRows,
  useSessionFilesStore,
  type FsChange,
  type SessionFile,
} from "../mirror/sessionFiles.ts";
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";

// `sessions` = the session list; `sfiles` = the active session's changed files. Their UI
// labels are easy to confuse as well ("sessions" / "this session's changes"), so the mode
// ids are kept deliberately unalike.
type Mode = "sessions" | "command" | "changed" | "file" | "talk" | "memory" | "sfiles";
const MODES: Mode[] = ["sessions", "command", "changed", "file", "talk", "memory", "sfiles"];
const MODE_LABEL: Record<Mode, MsgKey> = {
  sessions: "keys.palette.mode_sessions",
  command: "keys.palette.mode_command",
  changed: "keys.palette.mode_changed",
  sfiles: "keys.palette.mode_session",
  file: "keys.palette.mode_file",
  talk: "keys.palette.mode_talk",
  memory: "keys.palette.mode_memory",
};
// Modes whose list the backend already filtered by the query: the client-side fuzzy filter
// would only drop hits the server matched for reasons the row text does not show.
const SERVER_FILTERED: ReadonlySet<Mode> = new Set<Mode>(["file", "talk", "memory"]);
// How often talk mode asks again while the Agent reports a first indexing pass in progress.
const TALK_REPOLL_MS = 3000;
// Memory mode: pause after the last keystroke before the body search is asked (the Memories view's own is 300).
const MEMORY_SEARCH_MS = 250;
// File search is rooted at ~/repos: the working-copy scope, so results are code files (the
// backend excludes caches/packages), shown repo-relative like the changed-files mode.
const FILE_ROOT = "repos";

interface Item {
  id: string;
  title: string;
  sub: string;
  /** All-locale text the fuzzy filter matches against (kept apart from the display title). */
  search: string;
  /** The effective shortcut as a chord sequence, rendered as keycaps on the right. A
   * direct accelerator is one chord (["alt+1"]); a leader command is the leader plus each
   * step (["mod+k","p","r"]). Empty when the command has no key (or a session/file row). */
  keys: string[];
  /** Activate the row. `split` (Ctrl/⌘+Enter) opens file/diff rows in a NEW pane; the
   * plain Enter opens in the active pane. Command rows ignore split. */
  run: (split: boolean) => void;
  /** Set on a row of the sessions mode: the row renders as a session (kind icon, working
   * copy, state chip) instead of the plain title + sub pill. */
  session?: Session;
  /** Set on a row of the talk mode: the row renders the hit (kind icon, session, when, and the
   * matching text) instead of the plain title + sub pill. */
  hit?: SessionSearchHit;
  /** Set on a row of the memory mode: the row renders the memory (scope, pin, matching text). */
  memory?: { m: MemoryListed; snippet?: string };
  /** Sessions mode: how deep the row sits under its family's root (0 = a root). Drawn as
   * indentation only while the query is empty; a filtered list is flat. */
  depth?: number;
  /** Sessions mode: display name of the row's parent, when that parent is in the list. */
  parentName?: string;
  /** The session a row stands for, in either mode — matched against a ticket-shaped query. */
  refOf?: Session;
  /** Set by the filter: the reference that found this row ("PR #1662", "PROJ-123"). */
  refHit?: string;
}

// One working-tree change from api/repos/{repo}/changes.
interface Change {
  path: string;
  untracked?: boolean;
  index?: string;
  worktree?: string;
}

// The shortcut a palette row advertises: the command's direct accelerator if it has one
// (already reflecting the user's rebind — applyOverrides rewrote `keys`), otherwise the
// leader chord followed by its sequence keys. Mirrors the cheat-sheet's rendering so the
// two never disagree. `leader` is the live-bound leader ("" only if the user cleared it) —
// an unbound leader makes every leader sequence unreachable, so advertise no shortcut
// rather than an unusable one.
function shortcutChords(c: Command, leader: string): string[] {
  if (c.keys && c.keys.length) return [c.keys[0]];
  if (c.seq) return leader ? [leader, ...c.seq.split(" ")] : [];
  return [];
}

// Subsequence match: every character of the query appears in order in the text.
function fuzzy(query: string, text: string): boolean {
  if (!query) return true;
  const q = query.toLowerCase();
  const t = text.toLowerCase();
  let i = 0;
  for (let j = 0; j < t.length && i < q.length; j++) if (t[j] === q[i]) i++;
  return i === q.length;
}

// Load changed files across every dirty working copy. Refreshes the repo list first so the
// dirty flags (hence which repos we hit for changes) are current, then fetches each dirty
// repo's changes in parallel. A file's row opens its working diff (same target as ChangesView).
async function loadChangedItems(): Promise<Item[]> {
  await useReposStore.getState().refresh();
  const repos = useReposStore.getState().repos.filter((r) => r.dirty);
  const lists = await Promise.all(
    repos.map(async (r) => {
      try {
        const d = await api(`api/repos/${encodeURIComponent(r.name)}/changes`);
        const changes: Change[] = d.changes || [];
        return changes.map((c): Item => {
          const staged = !c.untracked && c.index !== " ";
          return {
            id: "chg:" + r.name + ":" + c.path,
            title: c.path,
            sub: r.name,
            search: c.path + " " + r.name,
            keys: [],
            run: (split) =>
              split
                ? useLayoutStore
                    .getState()
                    .openTargetInNew({ content: { kind: "wtdiff", scmRepo: r.name, filePath: c.path, diffStaged: staged } })
                : openFileDiff(r.name, c.path, staged),
          };
        });
      } catch {
        return [] as Item[];
      }
    }),
  );
  return lists.flat();
}

// Load the ACTIVE session's edited files (docs/log/68). The list itself normally rides the
// mirror's transcript poll, so it is read from the store first; a session whose mirror was
// never open is fetched once here, with the smallest window the API accepts — the `files`
// aggregate is whole-transcript regardless of how many turns come back with it.
async function loadSessionItems(session: string): Promise<Item[]> {
  let files = useSessionFilesStore.getState().bySession[session];
  const [fetched, changesRes, committedRes] = await Promise.all([
    files
      ? Promise.resolve(null)
      : api(`api/sessions/${encodeURIComponent(session)}/messages?since=0&tail=1&limit=50`).catch(() => null),
    api("api/fs/changes").catch(() => null),
    api(`api/sessions/${encodeURIComponent(session)}/committed`).catch(() => null),
  ]);
  if (!files) {
    files = Array.isArray(fetched?.files) ? (fetched.files as SessionFile[]) : [];
    useSessionFilesStore.getState().set(session, files);
  }
  const changes: FsChange[] = Array.isArray(changesRes?.changes) ? changesRes.changes : [];
  const committed: string[] = Array.isArray(committedRes?.committed) ? committedRes.committed : [];
  return sortRows(joinChanges(files, changes, committed), "recent").map((row) => ({
    id: "sf:" + row.path,
    title: row.rel || row.path,
    // Named by no edit call: it may be somebody else's edit, and the row has to say so.
    sub: [row.repo, row.compared && t("mirror.files.compared_short")].filter(Boolean).join(" · "),
    search: row.path + " " + (row.repo || ""),
    keys: [],
    run: (split: boolean) => openRow(row, split),
  }));
}

// One /fs/search hit (a home-relative path like "repos/<repo>/<...>") → a palette row. Split
// off the repo segment for the badge, show the in-repo path as the title, open it as a file.
function fileItem(homeRel: string): Item {
  const rel = homeRel.startsWith(FILE_ROOT + "/") ? homeRel.slice(FILE_ROOT.length + 1) : homeRel;
  const slash = rel.indexOf("/");
  const repo = slash > 0 ? rel.slice(0, slash) : "";
  const inRepo = slash > 0 ? rel.slice(slash + 1) : rel;
  return {
    id: "file:" + homeRel,
    title: inRepo,
    sub: repo || rel,
    search: rel,
    keys: [],
    run: (split) => {
      const st = useLayoutStore.getState();
      const content = { kind: "file", filePath: homeRel } as const;
      if (split) st.openTargetInNew({ content });
      else st.openTarget({ content });
    },
  };
}

// One past-session search hit → a palette row. Enter opens the session at that turn; an archived
// one opens the archive shelf, since it has to be restored before it can be shown.
function talkItem(h: SessionSearchHit, running: boolean): Item {
  return {
    id: `talk:${h.session}:${h.idx}`,
    title: h.display || h.session,
    sub: kindLabel(h.kind),
    search: h.snippet,
    keys: [],
    hit: h,
    run: (split) => {
      const outcome = openSessionSearchHit(h, split, running);
      if (outcome === "archived") toast(t("keys.palette.talk_archived"), { kind: "info" });
      else if (outcome === "missing") toast(t("srow.cant_resume"), { kind: "warn" });
    },
  };
}

// The talk row's body: which session said it, who and when, then the matching text itself —
// the snippet is what tells two hits from the same session apart.
function TalkRowBody({ h }: { h: SessionSearchHit }) {
  return (
    <>
      <span className={"sess-kic " + kindClasses(h.kind, "sess-kic")} title={kindLabel(h.kind)}>
        <Icon name={kindIcon(h.kind)} />
      </span>
      <span className="cp-talk-main">
        <span className="cp-talk-head">
          <span className="cp-title">{h.display || h.session}</span>
          {h.archived && <span className="cp-sub">{t("keys.palette.talk_archived_badge")}</span>}
          <span className="cp-talk-meta">
            {t(h.role === "user" ? "keys.palette.talk_role_user" : "keys.palette.talk_role_agent")}
            {h.ts ? " · " + relTime(h.ts) : ""}
          </span>
        </span>
        <TalkWhere h={h} />
        <span className="cp-talk-snippet">{h.snippet}</span>
      </span>
    </>
  );
}

// Which session a hit is, beyond its title: the slug, and the branch it recorded (else its space,
// else the working copy's folder). Two sessions often share a title, and only this tells them apart.
function TalkWhere({ h }: { h: SessionSearchHit }) {
  const folder = h.dir ? h.dir.split("/").filter(Boolean).pop() : "";
  const place = h.branch || h.space || folder;
  return (
    <span className="cp-talk-where" title={[h.session, h.branch, h.dir].filter(Boolean).join("\n")}>
      <span className="cp-talk-slug">{h.session}</span>
      {place && (
        <span className="cp-talk-place">
          <Icon name={h.branch ? "git-branch" : "folder"} /> {place}
        </span>
      )}
    </span>
  );
}

// One memory → a palette row. Enter opens the memory in its own pane and shows the left pane's
// Memory view, where its row is marked (ADR 0141 decision 8).
function memoryItem(m: MemoryListed, snippet?: string): Item {
  const where = m.scope === "user" ? t("keys.palette.memory_user") : (m.project?.display ?? "");
  return {
    id: `memory:${m.scope}:${m.project?.id ?? ""}:${m.name}`,
    title: m.name,
    sub: where,
    search: m.name,
    keys: [],
    memory: { m, snippet },
    run: () => {
      openMemoryEntry(m);
      useLeftRail.getState().showView("memory");
    },
  };
}

// The memory row's body: name, where it applies and its type, then the line that matched in its
// text if that is what found it, else its description.
function MemoryRowBody({ it }: { it: Item }) {
  const { m, snippet } = it.memory!;
  return (
    <span className="cp-talk-main">
      <span className="cp-talk-head">
        {m.pinned && <Icon name="pinned" title={t("mem.md_f_pinned")} />}
        <span className="cp-title">{m.name}</span>
        <span className="cp-sub">{it.sub}</span>
        {m.type && <span className="cp-talk-meta">{m.type}</span>}
      </span>
      <span className="cp-talk-snippet">{snippet || m.description}</span>
    </span>
  );
}

// Names sorted by attention, frozen for as long as the palette is open. "Last became
// waiting-for-input" is the newer of the notification ledger (server-side, surviving
// reloads and other devices) and the transition observed on this device; the reasoning is
// at the top of features/sessions/{order,waiting}.ts.
function freezeOrder(list: Session[]): string[] {
  const fromNotifications = waitingAtFromNotifications(useNotificationStore.getState().items);
  const waitingAt = (name: string) => Math.max(fromNotifications[name] || 0, observedWaitingAt(name));
  return sortSessionsByAttention(list, waitingAt).map((s) => s.name);
}

// One session → a palette row. The row carries the same handles the rail row does (kind
// icon, display name, working copy, state chip): a list you jump FROM has to be
// recognisable as the list you look AT, or the two disagree about which session is which.
function sessionItem(s: Session, repos: Repo[], running: boolean, depth: number, parentName?: string): Item {
  const folder = sessionFolder(s);
  const repo = repos.find((r) => r.name === folder);
  const { project, branch } = workingCopyLabel(folder, repo);
  const wt = worktreeTag(folder, repo);
  const st = stateInfo(s);
  const name = displayName(s);
  return {
    id: "session:" + s.name,
    title: name,
    sub: "",
    // Findable by name, id, location, kind or state. The raw state tokens (question,
    // working, ...) are mixed in too, so an English query hits regardless of UI language.
    // The parent's name too, so typing the parent's title lists its children as well.
    search: [name, s.name, project, wt, branch, kindLabel(s.kind), st.text, s.state || "", parentName || ""].join(" "),
    keys: [],
    session: s,
    depth,
    parentName,
    refOf: s,
    // Enter opens in the active pane, Ctrl/⌘+Enter in a new one. The rules for how the
    // destination changes with running/stopped/missing-folder are shared with the left
    // rail's rows (openSessionFromList).
    run: (split) => {
      if (openSessionFromList(s, split, running)) return;
      // The folder is gone and the kind keeps no transcript (shell/ssm). The row is kept —
      // being findable by search is worth something — but a press that does nothing looks
      // like a silent failure, so say why.
      toast(t("srow.cant_resume"), { kind: "warn" });
    },
  };
}

// The session row's body. Reads the repos store itself (like WorkingCopyLabel) so the
// working-copy half stays correct when the repo list lands after the palette opened.
function SessionRowBody({ s, refHit, parentName }: { s: Session; refHit?: string; parentName?: string }) {
  const folder = sessionFolder(s);
  const repo = useReposStore((st) => st.repos.find((r) => r.name === folder));
  const { project, branch } = workingCopyLabel(folder, repo);
  const wt = worktreeTag(folder, repo);
  const st = stateInfo(s);
  return (
    <>
      {/* The rail's own kind square (sessions.css .sess-kic) — reused rather than
          restyled, so a new agent kind gets its colour here for free. */}
      <span className={"sess-kic " + kindClasses(s.kind, "sess-kic")} title={kindLabel(s.kind)}>
        <Icon name={kindIcon(s.kind)} />
      </span>
      <span className="cp-title">{displayName(s)}</span>
      {/* Shown on a row that is not indented under its parent (a filtered list, or a
          session born while open), so the child stays recognisable out of context. */}
      {parentName && (
        <span className="cp-sess-parent" title={t("keys.palette.child_of", { parent: parentName })}>
          ↳ {parentName}
        </span>
      )}
      <span className="cp-sess-where">
        <span className="cp-sess-repo">{project || folder}</span>
        {/* Which worktree of that project — the rail gives a worktree row the same
            git-branch icon, so the second half reads as a line of work and not as part
            of the project's name. A base clone has none and shows just the project. */}
        {wt && (
          <span className="cp-sess-wt" title={branch || wt}>
            <Icon name="git-branch" />
            {wt}
          </span>
        )}
      </span>
      {refHit && <span className="cp-ref">{refHit}</span>}
      <span className={stateClass("session-state", st.cls)} title={st.text}>
        <StateIcon state={st} seed={s.name} />
        {st.text}
      </span>
    </>
  );
}

export function CommandPalette() {
  const open = useKeysStore((s) => s.paletteOpen);
  const sessions = useSessionsStore((s) => s.sessions);
  const shownSchedules = useShownSchedules();
  const repos = useReposStore((s) => s.repos);
  const refs = useRefIndex();
  // Subscribed (not a getState peek): which session is active decides whether the session
  // mode exists at all, and the palette must not open with a stale answer.
  const layout = useLayoutStore((s) => s.layout);
  const commands = useEffectiveCommands();
  const locale = useLocale(); // re-render + recompute items when the UI language changes
  // Some stopped sessions (shell/ssm, which keep no transcript) cannot be opened at all
  // unless the workspace is running, and a row's run has to know that.
  const running = wsRunning(useWorkspaceStore((s) => s.state));
  const [q, setQ] = useState("");
  const terms = useMemo(() => parseSearchQuery(q), [q]);
  const queryActive = terms.length > 0;
  const [sel, setSel] = useState(0);
  const [mode, setMode] = useState<Mode>("sessions");
  const [changed, setChanged] = useState<Item[] | null>(null); // null = loading
  const [sessionFiles, setSessionFiles] = useState<Item[] | null>(null); // null = loading
  const [fileAnswer, setFileAnswer] = useState<{ query: string; items: Item[]; needsUpdate?: boolean } | null>(null);
  const [talkAnswer, setTalkAnswer] = useState<{ query: string; result: SessionSearchResult } | null>(null);
  const [talkErr, setTalkErr] = useState<string | null>(null); // the search could not run, and why
  const [talkRetry, setTalkRetry] = useState(0); // bumped by the retry button to run it again
  const memoryOn = useSettings().agentMemory; // the opt-in switch (ADR 0108): off = no memory mode
  const [memList, setMemList] = useState<MemoryList | null>(null); // null = loading (memory mode)
  const [memAnswer, setMemAnswer] = useState<{ query: string; result: MemorySearchResult } | null>(null);
  const [memBusy, setMemBusy] = useState(false); // a body search is in flight
  const [memListErr, setMemListErr] = useState<string | null>(null); // the list could not be read, and why
  const [memSearchErr, setMemSearchErr] = useState<string | null>(null); // the body search could not run, and why
  const memErr = memListErr ?? memSearchErr;
  const [memRetry, setMemRetry] = useState(0); // bumped by the retry button / Enter to run both again
  // The session list's order is frozen (as an array of names) the moment the palette opens.
  // List polling keeps running while it is open, and one session entering the question
  // state reorders everything; since the selection is an index, the row under the cursor
  // would be swapped out and Enter would open a different session. Badges still update
  // live — only the order is pinned.
  const [order, setOrder] = useState<string[]>([]);
  // The session-files mode needs a session to be about. With none in the active pane the
  // mode is not offered at all rather than offered empty — an empty mode reads as "this
  // session changed nothing", which is a different claim from "there is no session here".
  const activeSessionName = activePane(layout)?.session ?? null;
  const activeKind = sessions.find((x) => x.name === activeSessionName)?.kind;
  const modes = MODES.filter(
    (m) =>
      (m !== "sfiles" || (!!activeSessionName && !!activeKind && agentOf(activeKind).caps.transcript)) &&
      (m !== "memory" || memoryOn),
  );

  const inputRef = useRef<HTMLInputElement>(null);
  const openerRef = useRef<HTMLElement | null>(null);
  const selRef = useRef<HTMLDivElement | null>(null);
  const modeTabRef = useRef<HTMLButtonElement | null>(null);
  const listRef = useRef<HTMLDivElement | null>(null);

  const close = () => useKeysStore.getState().closePalette();
  // Cancel = close without running anything → hand focus back to whoever opened us.
  const cancel = () => {
    close();
    const o = openerRef.current;
    openerRef.current = null;
    if (o && document.contains(o) && !coarsePointer()) o.focus?.();
  };
  useEscLayer(open ? cancel : undefined, open);
  useBackClose(open ? cancel : undefined, open);

  useEffect(() => {
    if (!open) return;
    // Capture the opener BEFORE we steal focus to the search input (the rAF below).
    openerRef.current = (document.activeElement as HTMLElement) ?? null;
    setQ("");
    setSel(0);
    // The first render after a reopen still carries the previous opening's sel/order, and
    // selTrack recorded that row; forget it, or the new list "restores" the old highlight.
    selTrack.current.id = null;
    // Open in command mode only when the workspace has no sessions at all: greeting the
    // user with an empty session list just costs them one press of Tab.
    const live = useSessionsStore.getState().sessions;
    setMode(live.length ? "sessions" : "command");
    setOrder(freezeOrder(live)); // freeze the order here (see `order` above)
    void useReposStore.getState().refresh(); // repos+worktrees are searchable in command mode
    void ensureWorkItems(); // issue keys come from the work-item ledger (#1665)
    const id = requestAnimationFrame(() => inputRef.current?.focus());
    return () => cancelAnimationFrame(id);
  }, [open]);

  // Right after startup the list may not have arrived yet (polling is every 4s). Just that
  // once, build the order when it does, or the session list stays in name order and ignores
  // attention entirely. After that the freeze holds and the order never moves while open.
  useEffect(() => {
    if (!open || order.length || !sessions.length) return;
    setOrder(freezeOrder(sessions));
  }, [open, order.length, sessions]);

  // Fetch changed files whenever the changed mode is (re)entered while open. Re-shows the
  // loading state each time so a stale list never flashes before the fresh fetch lands.
  useEffect(() => {
    if (!open || mode !== "changed") return;
    let cancelled = false;
    setChanged(null);
    void loadChangedItems().then((items) => {
      if (!cancelled) setChanged(items);
    });
    return () => {
      cancelled = true;
    };
  }, [open, mode]);

  // Same shape as the changed-files fetch: re-entering the mode always reloads, so a stale
  // list from a previous session can never flash before the fresh one lands.
  useEffect(() => {
    if (!open || mode !== "sfiles" || !activeSessionName) return;
    let cancelled = false;
    setSessionFiles(null);
    void loadSessionItems(activeSessionName).then((items) => {
      if (!cancelled) setSessionFiles(items);
    });
    return () => {
      cancelled = true;
    };
  }, [open, mode, activeSessionName]);

  // File mode searches the backend per keystroke (debounced). An empty query yields nothing
  // (there's no whole-tree listing to fuzz locally — the point of /fs/search is to not).
  useEffect(() => {
    if (!open || mode !== "file") return;
    const query = q.trim();
    if (!queryActive) return;
    let alive = true;
    setFileAnswer(null);
    const timer = setTimeout(() => {
      fsSearch(FILE_ROOT, query)
        .then((r) => alive && setFileAnswer({ query, items: r.results.map(fileItem), needsUpdate: r.needsUpdate }))
        .catch(() => alive && setFileAnswer({ query, items: [] }));
    }, 160);
    return () => {
      alive = false;
      clearTimeout(timer);
    };
  }, [open, mode, q, queryActive]);

  // Talk mode asks the Agent's index per keystroke, debounced a little longer than file search:
  // each query is a full-text search, and IME composition produces bursts of intermediate text.
  // While the Agent says it is still indexing, the same query is asked again every few seconds,
  // or a search made during the first pass would show its partial answer until the palette is
  // retyped. A failure is kept apart from an empty answer: "no match" is a claim about the
  // conversations, and a search that never ran cannot make it.
  useEffect(() => {
    if (!open || mode !== "talk") return;
    setTalkErr(null);
    const query = q.trim();
    if (!queryActive) return;
    const ctl = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    const ask = () => {
      searchSessions(query, ctl.signal)
        .then((r) => {
          if (ctl.signal.aborted) return;
          setTalkAnswer({ query, result: r });
          if (r.indexing) timer = setTimeout(ask, TALK_REPOLL_MS);
        })
        .catch((e: unknown) => {
          if (ctl.signal.aborted) return;
          setTalkAnswer({ query, result: { hits: [], indexing: false, indexed: 0, total: 0 } });
          setTalkErr(e instanceof Error ? e.message : String(e));
        });
    };
    setTalkAnswer(null);
    timer = setTimeout(ask, 250);
    return () => {
      ctl.abort();
      clearTimeout(timer);
    };
  }, [open, mode, q, queryActive, talkRetry]);
  const fileResult = fileAnswer?.query === q.trim() ? fileAnswer : null;
  const fileHits = fileResult?.items ?? null;
  const talk = talkAnswer?.query === q.trim() ? talkAnswer.result : null;
  const talkItems = useMemo<Item[]>(
    () => (talk ? talk.hits.map((h) => talkItem(h, running)) : []),
    [talk, running],
  );

  // Switched off while the palette is on the memory mode: its tab is gone, so leave the mode.
  useEffect(() => {
    if (open && mode === "memory" && !memoryOn) setMode("sessions");
  }, [open, mode, memoryOn]);

  // Memory mode reads the list once per entry (the fields a query is matched against at once), and
  // asks the body search per keystroke, debounced like talk. Both live in the workspace's Agent, so
  // a stopped workspace asks nothing and the mode says why. A failure is kept apart from an empty
  // answer: "no match" is a claim about the memories, and a search that never ran cannot make it.
  const memoryLive = open && mode === "memory" && memoryOn && running;
  useEffect(() => {
    if (!memoryLive) return;
    const ctl = new AbortController();
    setMemList(null);
    setMemListErr(null);
    loadMemoryList(ctl.signal)
      .then((l) => !ctl.signal.aborted && setMemList(l))
      .catch((e: unknown) => {
        if (ctl.signal.aborted) return;
        setMemList({ entries: [], withheld: 0 });
        setMemListErr(e instanceof Error ? e.message : String(e));
      });
    return () => ctl.abort();
  }, [memoryLive, memRetry]);
  useEffect(() => {
    setMemAnswer(null); // an older query's lines must not sit under a newer one
    setMemSearchErr(null);
    const query = q.trim();
    if (!memoryLive || !queryActive) {
      setMemBusy(false);
      return;
    }
    const ctl = new AbortController();
    setMemBusy(true);
    const timer = setTimeout(() => {
      searchMemoryBodies(query, ctl.signal)
        .then((result) => !ctl.signal.aborted && setMemAnswer({ query, result }))
        .catch((e: unknown) => {
          if (!ctl.signal.aborted) setMemSearchErr(e instanceof Error ? e.message : String(e));
        })
        .finally(() => !ctl.signal.aborted && setMemBusy(false));
    }, MEMORY_SEARCH_MS);
    return () => {
      ctl.abort();
      clearTimeout(timer);
    };
  }, [memoryLive, q, queryActive, memRetry]);
  const memoryResult = memAnswer?.query === q.trim() ? memAnswer.result : emptyMemorySearch;
  const memoryItems = useMemo<Item[]>(() => {
    // A list read while the workspace ran outlives it: rows hidden behind the stopped message must
    // not stay runnable, or Enter would open one.
    if (!running || !memList || !terms.length) return [];
    const snippets = new Map(memoryResult.hits.map((h) => [keyOf(h), h.snippets?.[0]]));
    return matchMemories(memList.entries, memoryResult, terms).map((m) => memoryItem(m, snippets.get(keyOf(m))));
  }, [memList, memoryResult, terms, running, locale]);

  // The session list, ordered by the `order` frozen when the palette opened.
  //  - A session missing from `order` (born while open) goes to the foot. Slotting it into
  //    the middle would cause exactly the row-swapping-under-the-cursor the freeze prevents.
  //  - A session in `order` that has left the list (stopped then archived/deleted) simply
  //    falls away.
  //  - `grouped` is the empty-query list (family blocks); `flat` is the frozen order itself,
  //    which any query filters, so a search keeps the attention order.
  const sessionLists = useMemo<{ flat: Item[]; grouped: Item[] }>(() => {
    if (!open) return { flat: [], grouped: [] };
    void locale; // dep: state badges and kind names are built in the current language
    const rank = new Map(order.map((n, i) => [n, i]));
    const tail = order.length;
    const sorted = [...sessions].sort(
      (a, b) => (rank.get(a.name) ?? tail) - (rank.get(b.name) ?? tail) || a.name.localeCompare(b.name),
    );
    // Families ride on the frozen order: a block sits where its earliest member does. A
    // session born while open is not in `order`, so it stays a root at the foot rather than
    // slotting into a block and shifting the rows below it.
    const rows = layoutFamilies(sorted, (s) => !order.length || rank.has(s.name));
    const byName = new Map(sessions.map((s) => [s.name, s]));
    const item = (s: Session, depth: number) => {
      const p = s.originSession && s.originSession !== s.name ? byName.get(s.originSession) : undefined;
      return sessionItem(s, repos, running, depth, p ? displayName(p) : undefined);
    };
    return { flat: sorted.map((s) => item(s, 0)), grouped: rows.map((r) => item(r.session, r.depth)) };
  }, [open, sessions, repos, order, running, locale]);

  const commandItems = useMemo<Item[]>(() => {
    if (!open) return [];
    void locale; // dep: recompute labels/search when the language changes
    const ctx = buildContext();
    const leader = boundChord(APP_LEADER); // "" = user unbound the leader (no fallback — the chord truly doesn't fire)
    const cmds: Item[] = paletteCommands(commands, ctx).map((c) => ({
      id: c.id,
      title: cmdLabel(c.title),
      sub: t("keys.item.command"),
      search: cmdSearch(c.title),
      keys: shortcutChords(c, leader),
      run: () => c.run(ctx), // commands ignore split
    }));
    const sess: Item[] = sessions.map((s) => {
      const title = s.title || s.name;
      const chat = agentOf(s.kind).caps.chat;
      return {
        id: "session:" + s.name,
        title,
        sub: t("keys.item.session"),
        search: title + " " + s.name,
        keys: [],
        refOf: s,
        // Enter → open in the active pane; Ctrl/⌘+Enter → open in a new (split) pane.
        run: (split) =>
          (chat
            ? split ? openSessionChatSplit : openSessionChat
            : split ? openSessionTerminalSplit : openSessionTerminal)(s.name),
      };
    });
    // Repos + worktrees: Enter → reveal + focus the working copy in the rail;
    // Ctrl/⌘+Enter → open its Source Control in a NEW pane (the split convention every
    // other row follows). A worktree row is tagged so a search for "wt"/"worktree"
    // surfaces it.
    const repoItems: Item[] = repos.map((r) => ({
      id: "repo:" + r.name,
      title: r.name,
      sub:
        t(r.worktree ? "keys.item.worktree" : "keys.item.repo") +
        (r.branch ? " · " + r.branch : ""),
      search: r.name + " " + (r.branch || "") + " " + (r.worktree ? "worktree wt" : "repo"),
      keys: [],
      // Open Source Control for a copy hidden in an unattended group, where there is no row to reveal.
      run: (split) =>
        split || isUnattendedOnlyFolder(sessions, r, repos, shownSchedules)
          ? useLayoutStore.getState().openTargetInNew({ content: { kind: "scm", scmRepo: r.name } })
          : revealRepoInRail(r.name),
    }));
    return [...cmds, ...sess, ...repoItems];
  }, [open, sessions, repos, commands, locale, shownSchedules]);

  // command/changed are static lists filtered client-side; file is already server-filtered by q.
  // File "loading" only counts with a live query — an empty query shows the type-to-search hint,
  // never a spurious spinner from the initial null state.
  const loading =
    (mode === "changed" && changed === null) ||
    (mode === "sfiles" && sessionFiles === null) ||
    (mode === "file" && fileHits === null && queryActive) ||
    (mode === "talk" && talk === null && queryActive) ||
    (mode === "memory" && running && queryActive && !memErr && (memList === null || (memBusy && memoryItems.length === 0)));
  const items =
    mode === "sessions"
      ? queryActive
        ? sessionLists.flat
        : sessionLists.grouped
      : mode === "command"
        ? commandItems
        : mode === "changed"
          ? (changed ?? [])
          : mode === "sfiles"
            ? (sessionFiles ?? [])
            : mode === "talk"
              ? talkItems
              : mode === "memory"
                ? memoryItems
                : (fileHits ?? []);
  // A ticket-shaped query (#1665) finds the sessions tied to that reference first, whole-token
  // only; the fuzzy pass still runs for the rest, so `1662` keeps finding `feature/1662-…`.
  const filtered = useMemo(() => {
    if (SERVER_FILTERED.has(mode)) return items;
    const refTerms = terms.map((term) => ({ ...term, ref: refQuery(term.text) }));
    const hits: Item[] = [];
    const rest: Item[] = [];
    for (const it of items) {
      const text = (it.search + " " + it.sub).toLowerCase();
      let refHit: string | undefined;
      const matched = refTerms.every((term) => {
        const hit = it.refOf ? matchSessionRef(it.refOf, refs, term.ref) : null;
        if (!term.excluded && hit) refHit ??= hit;
        const textMatch = term.excluded || term.literal
          ? matchesSessionTermText(text, term, it.refOf ? term.ref : null)
          : fuzzy(term.text, text);
        return !!(hit || textMatch) !== term.excluded;
      });
      if (matched && refHit) hits.push({ ...it, refHit });
      else if (matched) rest.push(it);
    }
    return [...hits, ...rest];
  }, [items, terms, mode, refs]);

  // `sel` is an index, and the list can re-sort under it without the user typing: a ledger
  // or PR update turns a row into a reference hit and moves it to the top. Follow the
  // highlighted row by id then, or Enter opens a different session. A new query or mode
  // still starts again at the top.
  const selTrack = useRef<{ id: string | null; q: string; mode: Mode; list: Item[] }>({ id: null, q, mode, list: filtered });
  useLayoutEffect(() => {
    const t = selTrack.current;
    if (t.list !== filtered && t.id && t.q === q && t.mode === mode) {
      const i = filtered.findIndex((it) => it.id === t.id);
      t.list = filtered;
      if (i >= 0 && i !== sel) {
        setSel(i);
        return;
      }
      // The row is gone and the list shrank below the index: pull it back to the last row, or
      // Enter acts on nothing until an arrow key. An empty list ends at 0, never -1.
      const last = Math.max(0, filtered.length - 1);
      if (i < 0 && sel > last) {
        setSel(last);
        return;
      }
    }
    selTrack.current = { id: filtered[sel]?.id ?? null, q, mode, list: filtered };
  }, [filtered, sel, q, mode]);

  // Keep the highlighted row visible: arrow-key navigation moves `sel` but the list is a
  // fixed-height scroller, so a selection past the fold would otherwise vanish. `nearest`
  // scrolls only when the row is out of view (no jump while it's already visible).
  useEffect(() => {
    selRef.current?.scrollIntoView({ block: "nearest" });
  }, [sel, mode, filtered.length]);
  // The same for the mode tabs: on a narrow screen their row scrolls sideways, and switching with
  // Tab keeps focus in the input, so nothing else brings the selected tab into view — it can sit
  // past the edge with the list below already showing its results.
  useEffect(() => {
    modeTabRef.current?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }, [open, mode]);

  const switchMode = (m: Mode) => {
    setMode(m);
    setSel(0);
    inputRef.current?.focus();
  };
  const cycleMode = (dir: number) => {
    const i = modes.indexOf(mode);
    switchMode(modes[(i + dir + modes.length) % modes.length]);
  };

  // The hint names the chord that is bound right now: a rebind or macOS changes the text, and
  // "Shift: back" is advertised only when the bound chord has a Shift twin to go backwards with.
  const modeHint = () => {
    const bound = boundChord(APP_PALETTE);
    if (!bound) return t("keys.palette.mode_hint_tab");
    const chord = chordText(bound);
    return t(reverseChord(bound) ? "keys.palette.mode_hint" : "keys.palette.mode_hint_nobackward", { chord });
  };

  if (!open) return null;

  // split (Ctrl/⌘+Enter or Ctrl/⌘+click) opens a file/diff row in a new pane; plain opens
  // in the active pane. The opened viewer takes focus via Pane's own scroller auto-focus.
  const run = (it?: Item, split = false) => {
    if (!it) return;
    openerRef.current = null; // running/opening owns focus; don't restore to the opener
    close();
    it.run(split);
  };

  return (
    <div className="cp-overlay" onMouseDown={cancel}>
      <div
        className="cp-panel"
        role="dialog"
        aria-modal="true"
        aria-label={t("keys.app.palette")}
        onMouseDown={(e) => e.stopPropagation()}
      >
        <input
          ref={inputRef}
          className="cp-input"
          value={q}
          placeholder={t(
            mode === "sessions"
              ? "keys.palette.placeholder_sessions"
              : mode === "changed"
                ? "keys.palette.placeholder_changed"
                : mode === "sfiles"
                  ? "keys.palette.placeholder_session"
                  : mode === "file"
                    ? "keys.palette.placeholder_file"
                    : mode === "talk"
                      ? "keys.palette.placeholder_talk"
                      : mode === "memory"
                        ? "keys.palette.placeholder_memory"
                        : "keys.palette.placeholder",
          )}
          aria-label={t("keys.palette.aria")}
          title={t("common.search_terms")}
          {...NO_AUTOFILL}
          spellCheck={false}
          onChange={(e) => {
            setQ(e.target.value);
            setSel(0);
          }}
          onKeyDown={(e) => {
            if (e.nativeEvent.isComposing || e.keyCode === 229) return;
            // Mode cycling: Tab / Shift+Tab, or re-pressing the palette chord (Ctrl/⌘+P by
            // default — boundChord so a rebind keeps working; preventDefault also stops the
            // browser's print dialog on Ctrl+P). The chord plus Shift goes backwards; a bound
            // chord that already has Shift has no reverse twin (reverseChord → "").
            const palChord = boundChord(APP_PALETTE);
            const revChord = reverseChord(palChord);
            if (e.key === "Tab") {
              e.preventDefault();
              cycleMode(e.shiftKey ? -1 : 1);
            } else if (revChord && eventChordString(e.nativeEvent) === revChord) {
              e.preventDefault();
              cycleMode(-1);
            } else if (palChord && eventChordString(e.nativeEvent) === palChord) {
              e.preventDefault();
              cycleMode(1);
            } else if (e.key === "ArrowDown") {
              e.preventDefault();
              setSel((s) => Math.min(s + 1, Math.max(0, filtered.length - 1)));
            } else if (e.key === "ArrowUp") {
              e.preventDefault();
              setSel((s) => Math.max(s - 1, 0));
            } else if (
              (e.key === "PageDown" || e.key === "PageUp") &&
              !e.ctrlKey &&
              !e.metaKey &&
              !e.altKey
            ) {
              // Plain keys only: a modified Page key belongs to the browser / OS.
              // Focus stays in the input, so the browser never scrolls the list itself: move
              // the selection by the number of rows that fit, and the keep-visible effect
              // scrolls. Row height comes from the selected row (rows are uniform enough).
              e.preventDefault();
              const rowH = selRef.current?.offsetHeight ?? 0;
              const page = rowH > 0 ? Math.max(1, Math.floor((listRef.current?.clientHeight ?? 0) / rowH)) : 1;
              setSel((s) =>
                e.key === "PageDown" ? Math.min(s + page, Math.max(0, filtered.length - 1)) : Math.max(s - page, 0),
              );
            } else if (e.key === "Enter") {
              e.preventDefault();
              // A failed conversation search has no row to run; Enter retries it instead, so the
              // keyboard reaches the retry without leaving the input (Tab cycles modes here).
              if (mode === "talk" && talkErr) setTalkRetry((n) => n + 1);
              else if (mode === "memory" && memErr) setMemRetry((n) => n + 1);
              else run(filtered[sel], e.ctrlKey || e.metaKey); // Ctrl/⌘+Enter → new pane
            }
          }}
        />
        <div className="cp-modes" role="tablist">
          {modes.map((m) => (
            <button
              key={m}
              ref={m === mode ? modeTabRef : null}
              type="button"
              role="tab"
              aria-selected={m === mode}
              className={"cp-mode" + (m === mode ? " cp-mode--on" : "")}
              onMouseDown={(e) => {
                e.preventDefault(); // keep focus in the search input
                switchMode(m);
              }}
            >
              {t(MODE_LABEL[m])}
            </button>
          ))}
        </div>
        <div className="cp-mode-hint">{modeHint()}</div>
        <div className="cp-list" ref={listRef}>
          {mode === "file" && !queryActive ? (
            <div className="cp-empty">{t("keys.palette.file_hint")}</div>
          ) : mode === "file" && fileResult?.needsUpdate ? (
            <div className="cp-empty" role="status">{t("common.search_update_agent")}</div>
          ) : mode === "talk" && !queryActive ? (
            <div className="cp-empty">{t("keys.palette.talk_hint")}</div>
          ) : mode === "memory" && !running ? (
            <div className="cp-empty">{t("keys.palette.memory_ws_stopped")}</div>
          ) : mode === "memory" && !queryActive ? (
            <div className="cp-empty">{t("keys.palette.memory_hint")}</div>
          ) : (mode === "talk" && talkErr) || (mode === "memory" && memErr) ? (
            <div className="cp-empty cp-talk-err" role="alert">
              {t("keys.palette.talk_failed", { reason: (mode === "talk" ? talkErr : memErr) ?? "" })}{" "}
              <button
                type="button"
                className="cp-talk-retry"
                onMouseDown={(e) => e.preventDefault()} // keep focus in the search input
                onClick={() => (mode === "talk" ? setTalkRetry : setMemRetry)((n) => n + 1)}
              >
                {t("keys.palette.talk_retry")}
              </button>
            </div>
          ) : loading ? (
            <div className="cp-empty">
              {t(
                mode === "file" || mode === "talk" || mode === "memory"
                  ? "keys.palette.file_searching"
                  : "keys.palette.changed_loading",
              )}
            </div>
          ) : filtered.length === 0 ? (
            <div className="cp-empty">
              {mode === "changed"
                ? t("keys.palette.changed_empty")
                : mode === "sfiles"
                  ? t("keys.palette.session_empty")
                  : mode === "talk"
                    ? t("keys.palette.talk_empty")
                    : mode === "memory"
                      ? t("keys.palette.memory_empty")
                      : mode === "sessions" && !queryActive
                        ? t("keys.palette.sessions_empty")
                        : t("keys.palette.empty")}
            </div>
          ) : (
            filtered.map((it, i) => {
              // Indent only the unfiltered list; any query flattens it (and shows the marker).
              const nested = !queryActive && (it.depth ?? 0) > 0;
              return (
              <div
                key={it.id}
                style={nested ? ({ "--cp-depth": Math.min(it.depth ?? 0, 3) } as CSSProperties) : undefined}
                ref={i === sel ? selRef : null}
                className={
                  "cp-item" +
                  (i === sel ? " cp-item--sel" : "") +
                  (it.session ? " cp-sess" : "") +
                  (it.session && !it.session.alive ? " cp-stopped" : "") +
                  (nested ? " cp-nested" : "") +
                  (it.hit || it.memory ? " cp-talk" : "")
                }
                onMouseMove={() => setSel(i)}
                onMouseDown={(e) => {
                  e.preventDefault();
                  run(it, e.ctrlKey || e.metaKey); // Ctrl/⌘+click → new pane
                }}
              >
                {it.session ? (
                  <SessionRowBody s={it.session} refHit={it.refHit} parentName={nested ? undefined : it.parentName} />
                ) : it.hit ? (
                  <TalkRowBody h={it.hit} />
                ) : it.memory ? (
                  <MemoryRowBody it={it} />
                ) : (
                  <>
                    <span className="cp-title">{it.title}</span>
                    <span className="cp-sub">{it.refHit ? it.sub + " · " + it.refHit : it.sub}</span>
                  </>
                )}
                {it.keys.length > 0 && (
                  <span className="cp-kbd">
                    {it.keys.map((ch, k) => (
                      <Kbd key={k} chord={ch} />
                    ))}
                  </span>
                )}
              </div>
              );
            })
          )}
        </div>
        {mode === "talk" && talk && (talk.indexing || talk.indexed < talk.total) && (
          // Said out loud rather than left as a short list: the first search after an upgrade
          // answers while the Agent is still reading every transcript for the first time.
          <div className="cp-talk-indexing" role="status">
            {t("keys.palette.talk_indexing", { indexed: talk.indexed, total: talk.total })}
          </div>
        )}
        {mode === "memory" && running && queryActive && memoryResult.metadataTruncated && (
          <div className="cp-talk-indexing" role="status">{t("mem.br_search_truncated")}</div>
        )}
        {mode === "memory" && memList && memList.withheld > 0 && (
          // Said once, as a count: a memory that failed the secret scan is never named here.
          <div className="cp-talk-indexing" role="status">
            {t("mem.br_withheld", { n: memList.withheld })}
          </div>
        )}
        {mode !== "command" && (
          <div className="cp-foot">
            <span>
              <Kbd chord="enter" /> {t(mode === "memory" ? "keys.palette.memory_open" : "keys.palette.open_here")}
            </span>
            {mode !== "memory" && (
              <span>
                <Kbd chord="mod+enter" /> {t("keys.palette.open_split")}
              </span>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
