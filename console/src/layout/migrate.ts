// Layout (de)serialization. The layout is stored under LKEY_NEW's per-user,
// per-tenant key; older keys are not read (see LKEY_NEW). normalizeStored still
// accepts the old console's flat pane shape (kind + nullable payload fields)
// alongside the current one (pane.session + discriminated content). All input is
// untrusted JSON — validated field by field; anything unusable degrades to a
// blank terminal pane (never a crash), an unusable layout to null.
import type { Cell, Layout, PaneContent, View } from "./types.ts";
import { blankPane } from "./types.ts";
import { equalRatios, MAX_COLS, MAX_TAB_COLS, MAX_TABS } from "./ops.ts";

/* eslint-disable @typescript-eslint/no-explicit-any */

const str = (v: unknown): string | null => (typeof v === "string" && v ? v : null);

/** Session names are slugs (the Agent's `session.ValidName`), and `gallerySession` only
 *  ever reaches a title — anything else is a stored value pretending to be a name. */
const SESSION_NAME_RE = /^[A-Za-z0-9_-]{1,40}$/;
// A memory consolidation proposal id: the Agent mints 20 hex digits (memconsol.ValidID).
const PROPOSAL_ID_RE = /^[0-9a-f]{20}$/;
// A memory name as the Agent accepts one (agentMemValidName: 1-64 of a-z 0-9 . _ -, not starting
// with "." or "-", no ".."), or "" for a new memory not saved yet; and a project id as the Agent
// accepts one (agentMemValidProjectID: 1-80 of a-z 0-9 . _ -, neither "." nor "..").
const MEMORY_NAME_RE = /^(?:[a-z0-9_][a-z0-9._-]{0,63})?$/;
const MEMORY_PROJECT_RE = /^[a-z0-9._-]{1,80}$/;
const validMemoryName = (n: string) => MEMORY_NAME_RE.test(n) && !n.includes("..");
const validMemoryProject = (p: string) => MEMORY_PROJECT_RE.test(p) && p !== "." && p !== "..";
// An image studio id (ADR 0100): the Agent mints a UUID and refuses anything else.
const STUDIO_ID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

// A doc pane's docUrl: one file name at the Console's own root (third-party-licenses.md), no path,
// no scheme, no "..". Anything else would let a stored layout make the Console fetch a URL of its choice.
const SAFE_DOC_URL = /^[A-Za-z0-9][A-Za-z0-9_-]*(?:\.[A-Za-z0-9_-]+)*$/;

/** Folded-away family parents (ADR 0096 / ADR 0078), stored as session names. Held to the
 *  name alphabet like every other stored id here, and capped: the fold list is written back
 *  on every press, so an unbounded one would grow the layout blob without limit. Dropping a
 *  bad entry rather than the whole list is right for this field — a lost fold re-opens a
 *  family, which is visible and harmless, while dropping the list silently un-folds them all. */
const MAX_COLLAPSED = 200;
function collapsedNames(v: unknown): string[] {
  if (!Array.isArray(v)) return [];
  const out: string[] = [];
  for (const x of v) {
    if (typeof x === "string" && SESSION_NAME_RE.test(x) && !out.includes(x)) out.push(x);
    if (out.length >= MAX_COLLAPSED) break;
  }
  return out;
}

/** The lane names a pane may hold folded: their shape only, so a lane added later is not dropped
 *  by this file. */
function laneNames(v: unknown): string[] {
  if (!Array.isArray(v)) return [];
  const names = v.filter((x): x is string => typeof x === "string" && /^[a-z_]{1,24}$/.test(x));
  return [...new Set(names)].slice(0, 12);
}

/** Upper bound on a stored gallery path. Deep enough for anything under the browse root
 *  (`.cache/agent-fleet/generated/<uuid>` is 45 characters), short enough that a corrupted
 *  entry cannot become a multi-kilobyte query string. */
const MAX_GALLERY_PATH = 512;

/** A browse-root-relative folder (or file) path, held to what the Agent's fs endpoints
 *  accept: relative, no parent escapes, no control characters. Repairing such a value
 *  ("strip the ..") would hand the view a DIFFERENT folder than the one that was stored,
 *  so an unusable path is rejected outright. */
function validGalleryPath(p: string): boolean {
  if (p.length > MAX_GALLERY_PATH) return false;
  if (p.startsWith("/") || p.startsWith("\\")) return false;
  if (/[\u0000-\u001f\u007f]/.test(p)) return false;
  return !p.split("/").includes("..");
}

/** Old flat pane → new content union. Unknown/incomplete kinds → blank terminal. */
function contentFromFlat(p: any): PaneContent {
  switch (p?.kind) {
    case "terminal":
      return { kind: "terminal", chat: p.chat === true };
    case "file": {
      const filePath = str(p.filePath);
      const targetLine = typeof p.targetLine === "number" && p.targetLine > 0 ? Math.floor(p.targetLine) : undefined;
      const targetColumn = typeof p.targetColumn === "number" && p.targetColumn > 0 ? Math.floor(p.targetColumn) : undefined;
      const mode = p.mode === "view" || p.mode === "edit" ? p.mode : undefined;
      return filePath
        ? { kind: "file", filePath, ...(targetLine ? { targetLine } : {}), ...(targetColumn ? { targetColumn } : {}), ...(mode ? { mode } : {}) }
        : { kind: "terminal", chat: false };
    }
    case "read": {
      const filePath = str(p.filePath);
      return filePath ? { kind: "read", filePath } : { kind: "terminal", chat: false };
    }
    case "scm": {
      const scmRepo = str(p.scmRepo);
      const scmPath = str(p.scmPath);
      return scmRepo ? { kind: "scm", scmRepo, ...(scmPath ? { scmPath } : {}) } : { kind: "terminal", chat: false };
    }
    case "changes": {
      const scmRepo = str(p.scmRepo);
      return scmRepo ? { kind: "changes", scmRepo } : { kind: "terminal", chat: false };
    }
    case "commit": {
      const scmRepo = str(p.scmRepo);
      const scmPath = str(p.scmPath);
      const commitSha = str(p.commitSha);
      return scmRepo && commitSha
        ? { kind: "commit", scmRepo, ...(scmPath ? { scmPath } : {}), commitSha }
        : { kind: "terminal", chat: false };
    }
    case "wtdiff": {
      const scmRepo = str(p.scmRepo);
      const filePath = str(p.filePath);
      return scmRepo && filePath
        ? { kind: "wtdiff", scmRepo, filePath, diffStaged: p.diffStaged === true }
        : { kind: "terminal", chat: false };
    }
    case "doc": {
      const docTitle = str(p.docTitle);
      const docSession = str(p.docSession);
      // A stored descriptor is untrusted: only a plain relative path may become a fetch.
      const docUrl = str(p.docUrl);
      return docTitle
        ? {
            kind: "doc",
            docTitle,
            docContent: str(p.docContent) || "",
            ...(docSession ? { docSession } : {}),
            ...(docUrl && SAFE_DOC_URL.test(docUrl) ? { docUrl } : {}),
          }
        : { kind: "terminal", chat: false };
    }
    case "diff": {
      const docTitle = str(p.docTitle);
      // diffEdits is untrusted JSON too: a stored value that is not an array, or whose elements
      // are broken, makes DiffView throw (.map / e.old access). Normalize it down to the
      // {old,new} strings.
      const diffEdits = Array.isArray(p.diffEdits)
        ? p.diffEdits.map((e: any) => ({
            ...(typeof e?.old === "string" ? { old: e.old } : {}),
            ...(typeof e?.new === "string" ? { new: e.new } : {}),
          }))
        : [];
      return docTitle
        ? { kind: "diff", docTitle, diffTool: str(p.diffTool) || "", diffEdits }
        : { kind: "terminal", chat: false };
    }
    case "chat": {
      const conversationId = str(p.conversationId);
      const draftAssistantId = str(p.draftAssistantId);
      return conversationId || draftAssistantId
        ? { kind: "chat", conversationId, draftAssistantId }
        : { kind: "terminal", chat: false };
    }
    case "browser": {
      const port = p.port;
      const path = p.path;
      const validPort = typeof port === "number" && Number.isInteger(port) && port >= 1 && port <= 65535 && port !== 7700;
      const validPath = typeof path === "string" && path.startsWith("/") && !path.startsWith("//") && !path.startsWith("/\\") && !/[\u0000-\u001f\u007f]/.test(path);
      return validPort && validPath
        ? { kind: "browser", port, path }
        : { kind: "terminal", chat: false };
    }
    case "browserAttach": {
      // Opaque ids are deliberately the attachment's only persistent field.
      // Keep the alphabet narrow so a corrupted layout can never become an API
      // path injection when the pane resolves its status after reload.
      const attachmentId = str(p.attachmentId);
      return attachmentId && /^[A-Za-z0-9_-]{1,256}$/.test(attachmentId)
        ? { kind: "browserAttach", attachmentId }
        : { kind: "terminal", chat: false };
    }
    case "sharedSession": {
      const sharedSessionId = str(p.sharedSessionId);
      return sharedSessionId && /^[A-Za-z0-9_-]{1,256}$/.test(sharedSessionId)
        ? { kind: "sharedSession", sharedSessionId }
        : { kind: "terminal", chat: false };
    }
    case "sessions": {
      const collapsed = collapsedNames(p.collapsed);
      const foldedLanes = laneNames(p.foldedLanes);
      const laneProject = str(p.laneProject);
      return {
        kind: "sessions",
        showStopped: p.showStopped === true,
        ...(collapsed.length ? { collapsed } : {}),
        ...(p.byLane === true ? { byLane: true } : {}),
        ...(foldedLanes.length ? { foldedLanes } : {}),
        ...(p.allTodo === true ? { allTodo: true } : {}),
        // Wide enough for any host name and repository path; it only bounds a corrupted entry.
        ...(laneProject && laneProject.length <= 4096 ? { laneProject } : {}),
      };
    }
    case "home":
      return { kind: "home" };
    case "assistant":
      return { kind: "assistant" };
    case "memory": {
      const v = p.memoryView;
      // The proposal id reaches an API query, so it is held to the Agent's id shape (20 hex digits).
      const proposalId = str(p.proposalId);
      if (v === "proposals" && proposalId && PROPOSAL_ID_RE.test(proposalId)) return { kind: "memory", memoryView: v, proposalId };
      return v === "memories" || v === "changes" || v === "proposals" ? { kind: "memory", memoryView: v } : { kind: "memory" };
    }
    // The scope, project and name reach API queries: held to the Agent's shapes, or dropped to a
    // blank terminal rather than a pane that would ask the Agent about something malformed.
    case "memoryEntry": {
      const scope = p.scope === "user" || p.scope === "project" ? p.scope : null;
      const project = typeof p.project === "string" ? p.project : "";
      const name = typeof p.name === "string" ? p.name : null;
      const ok =
        scope !== null &&
        name !== null &&
        validMemoryName(name) &&
        (scope === "user" ? project === "" : validMemoryProject(project));
      if (!ok) return { kind: "terminal", chat: false };
      const projectName = str(p.projectName);
      return {
        kind: "memoryEntry",
        scope,
        project,
        name,
        ...(projectName && projectName.length <= 200 ? { projectName } : {}),
        ...(p.gone === true && name ? { gone: true } : {}),
      };
    }
    case "project": {
      const projectId = str(p.projectId);
      return projectId && /^prj_[0-9a-f]{1,64}$/.test(projectId)
        ? { kind: "project", projectId, ...(p.showList === true ? { showList: true } : {}) }
        : { kind: "terminal", chat: false };
    }
    case "fleetgraph": {
      const collapsed = collapsedNames(p.collapsed);
      return { kind: "fleetgraph", showArchived: p.showArchived !== false, ...(collapsed.length ? { collapsed } : {}) };
    }
    case "engineAdd": {
      // The engine key reaches API paths, so it is validated like the other opaque ids here:
      // a corrupted layout must not become a path the pane then asks the CP about.
      const engineKey = str(p.engineKey);
      return engineKey && /^[A-Za-z0-9_-]{1,64}$/.test(engineKey)
        ? {
            kind: "engineAdd",
            engineKey,
            lora: p.lora === true,
            ...(p.view === "registered" ? { view: "registered" as const } : {}),
          }
        : { kind: "terminal", chat: false };
    }
    // The studio id reaches API paths, so it is held to the Agent's own id shape (a UUID,
    // ADR 0100). A layout from before the ADR has none, and a bad one is dropped to null rather
    // than to a blank terminal: that pane makes itself a new studio on mount.
    case "imagegen": {
      const studioId = str(p.studioId);
      return { kind: "imagegen", studioId: studioId && STUDIO_ID_RE.test(studioId) ? studioId : null };
    }
    case "gallery": {
      // A stored value is untrusted input and this one is a PATH that the view hands
      // straight to api/fs/tree, so it gets the `browser` kind's stance: reject rather
      // than repair. Rejecting degrades to a blank terminal — forgetting the case
      // entirely does the same thing to a perfectly good gallery on every reload.
      //
      // The empty string is a VALID path here and `str` would drop it: it is the browse
      // root, which the gallery's "Up" reaches from a top-level folder. A missing key is
      // still a rejection — hence the typeof rather than a truthiness test.
      const galleryPath = typeof p.galleryPath === "string" ? p.galleryPath : null;
      const galleryFocus = str(p.galleryFocus);
      const gallerySession = str(p.gallerySession);
      const sort = p.sort === "new" || p.sort === "name" ? p.sort : undefined;
      const tile = p.tile === "s" || p.tile === "m" || p.tile === "l" ? p.tile : undefined;
      return galleryPath !== null && validGalleryPath(galleryPath)
        ? {
            kind: "gallery",
            galleryPath,
            ...(sort ? { sort } : {}),
            ...(tile ? { tile } : {}),
            ...(p.flat === true ? { flat: true } : {}),
            ...(galleryFocus && validGalleryPath(galleryFocus) ? { galleryFocus } : {}),
            ...(gallerySession && SESSION_NAME_RE.test(gallerySession) ? { gallerySession } : {}),
          }
        : { kind: "terminal", chat: false };
    }
    default:
      return { kind: "terminal", chat: false };
  }
}

/** New-format content — re-validated on load (still untrusted JSON). Exported
 * as the shared validator for other untrusted PaneContent inputs (the pop-out
 * handoff payload, layout/popout.ts). */
export function validateStoredContent(c: unknown): PaneContent {
  const o = c as any;
  return contentFromFlat(o ? { ...o, chat: o.chat } : null);
}
const contentFromStored = validateStoredContent;

function viewFrom(raw: any): View | null {
  const id = str(raw?.id);
  if (!id) return null;
  const isNew = raw.content && typeof raw.content === "object";
  const content = isNew ? contentFromStored(raw.content) : contentFromFlat(raw);
  return {
    id,
    // Both formats keep the pane's bound session OUTSIDE the view identity: the
    // old wide struct carried `session` at the top level too (even for file/scm
    // panes — the hidden terminal stayed warm), so this reads the same field.
    session: str(raw.session),
    content,
    wrap: typeof raw.wrap === "boolean" ? raw.wrap : null,
    ...(typeof raw.lastUsedAt === "number" && raw.lastUsedAt > 0 ? { lastUsedAt: raw.lastUsedAt } : {}),
  };
}

function legacyCellFrom(raw: any, cellId: string): Cell | null {
  const selected = viewFrom(raw);
  if (!selected) return null;
  const views: View[] = [selected];
  const seen = new Set([selected.id]);
  for (const tab of Array.isArray(raw.tabs) ? raw.tabs : []) {
    const view = viewFrom(tab);
    if (view && !seen.has(view.id)) { seen.add(view.id); views.push(view); }
  }
  const byId = new Map(views.map((view) => [view.id, view] as const));
  const ordered: View[] = [];
  for (const id of Array.isArray(raw.tabOrder) ? raw.tabOrder : []) {
    const view = typeof id === "string" ? byId.get(id) : undefined;
    if (view) { ordered.push(view); byId.delete(id); }
  }
  for (const view of views) if (byId.has(view.id)) ordered.push(view);
  const syntheticBlank = selected.content.kind === "terminal" && !selected.session && ordered.length === 1;
  return syntheticBlank
    ? { id: cellId, selectedViewId: null, views: [] }
    : { id: cellId, selectedViewId: selected.id, views: ordered };
}

/** normalizeStored turns parsed JSON (old flat OR new format) into a valid
 * Layout, or null when unusable (caller falls back to a fresh layout). */
export function normalizeStored(raw: unknown): Layout | null {
  const l = raw as any;
  const mode = l?.mode === "tabs" ? "tabs" : "split";
  if (!l || !Array.isArray(l.cols) || l.cols.length === 0 || l.cols.length > (mode === "tabs" ? MAX_TAB_COLS : MAX_COLS)) return null;
  const cols = [];
  const seen = new Set<string>();
  const projects = new Set<string>(); // one pane each (sameTarget): two would show one conversation twice
  for (let ci = 0; ci < l.cols.length; ci++) {
    const c = l.cols[ci];
    const id = str(c?.id);
    const rawCells = Array.isArray(c.cells) ? c.cells : c.panes;
    if (!id || seen.has(id) || !Array.isArray(rawCells)) return null;
    seen.add(id);
    const cells: Cell[] = [];
    for (let ri = 0; ri < rawCells.slice(0, 2).length; ri++) {
      const rc = rawCells[ri];
      let cell: Cell | null;
      if (Array.isArray(rc?.views)) {
        const cellId = str(rc.id);
        if (!cellId) return null;
        const views: View[] = rc.views.map(viewFrom).filter((v: View | null): v is View => !!v);
        const selectedId = str(rc.selectedViewId);
        cell = { id: cellId, views, selectedViewId: selectedId && views.some((v) => v.id === selectedId) ? selectedId : views[0]?.id || null };
      } else {
        cell = legacyCellFrom(rc, `g${ci * 2 + ri}`);
      }
      if (!cell || seen.has(cell.id) || cell.views.some((view) => seen.has(view.id))) return null;
      seen.add(cell.id);
      cell.views.forEach((view) => seen.add(view.id));
      cell.views = cell.views.filter(({ content: c }) => {
        if (c.kind !== "project") return true;
        const first = !projects.has(c.projectId);
        projects.add(c.projectId);
        return first;
      });
      if (mode === "split" && cell.views.length > 1) cell.views = cell.views.slice(0, 1);
      if (!cell.views.some((v) => v.id === cell!.selectedViewId)) cell.selectedViewId = cell.views[0]?.id || null;
      cells.push(cell);
    }
    if (cells.length === 0) continue;
    const rowRatio = typeof c.rowRatio === "number" && c.rowRatio > 0 && c.rowRatio < 1 ? c.rowRatio : 0.5;
    cols.push({ id, rowRatio, cells });
  }
  if (cols.length === 0) return null;
  let colRatios: number[] = Array.isArray(l.colRatios) ? l.colRatios : [];
  if (
    colRatios.length !== cols.length ||
    colRatios.some((r) => typeof r !== "number" || !(r > 0))
  ) {
    colRatios = equalRatios(cols.length);
  } else {
    // A stored value whose total drifted from 1 (an old clamp missing a case, say) is normalized
    // back to a total of 1 on restore; the check above already guarantees every element > 0.
    const sum = colRatios.reduce((n, r) => n + r, 0);
    colRatios = colRatios.map((r) => r / sum);
  }
  const requestedActive = str(l.activeCellId) || str(l.activeId);
  let activeCellId = cols[0].cells[0].id;
  for (const col of cols) for (const cell of col.cells) {
    if (cell.id === requestedActive || cell.views.some((v) => v.id === requestedActive)) activeCellId = cell.id;
  }
  if (mode === "tabs") {
    const count = cols.reduce((n, c) => n + c.cells.reduce((m, cell) => m + cell.views.length, 0), 0);
    if (count > MAX_TABS) return null;
  }
  return { version: 3, mode, cols, colRatios, activeCellId };
}

/** Storage key: the pane layout is persisted per (user, tenant) so a different
 * account logging in from the same browser can't restore the prior user's session
 * panes (the stale right-pane-session bug). Empty `user` (dev/no-auth) degrades to
 * a per-tenant key. No migration from the old unscoped `af.layout2.<slug>` /
 * `af.layout.<slug>` keys: switching to the user-scoped scheme intentionally
 * resets the layout once rather than attributing a shared layout to whoever logs
 * in first. */
export const LKEY_NEW = (user: string, slug: string, mode: "split" | "tabs" = "split"): string =>
  "af.layout2." + (user || "") + "." + (slug || "") + (mode === "tabs" ? ".tabs" : "");

/** loadStoredLayout reads the persisted layout for a (user, tenant). Returns null
 * when nothing usable is stored.
 *
 * Per-tab first: the tab's own arrangement lives in sessionStorage, which survives
 * a reload but is unique per browser tab and auto-dropped when the tab closes — so
 * several tabs of the same account keep independent pane layouts (open one session
 * per tab and work in parallel). Only when this tab has no copy of its own do we
 * fall back to the shared localStorage entry, which every tab also updates: that
 * seeds a brand-new tab (and an upgrading single-tab user) from the most recently
 * active layout instead of a blank one. Both stores use the same (user, tenant) key. */
export function loadStoredLayout(user: string, slug: string, mode: "split" | "tabs" = "split"): Layout | null {
  const key = LKEY_NEW(user, slug, mode);
  for (const store of [safeSession(), localStorageOr(null)]) {
    if (!store) continue;
    try {
      const s = store.getItem(key);
      if (s) {
        const l = normalizeStored(JSON.parse(s));
        if (l && (l.mode || "split") === mode) return l;
      }
    } catch {
      /* corrupted entry — fall through to the next store / a fresh layout */
    }
  }
  return null;
}

/** sessionStorage guarded for environments (SSR/tests/locked-down browsers) where
 * accessing it throws. Returns null when unavailable. */
function safeSession(): Storage | null {
  try {
    return typeof sessionStorage !== "undefined" ? sessionStorage : null;
  } catch {
    return null;
  }
}
function localStorageOr(fallback: Storage | null): Storage | null {
  try {
    return typeof localStorage !== "undefined" ? localStorage : fallback;
  } catch {
    return fallback;
  }
}

// blankPane is re-exported for tests that build expectations around fallbacks.
export { blankPane };
