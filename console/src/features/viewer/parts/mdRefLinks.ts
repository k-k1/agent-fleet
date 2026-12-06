// Turns bare commit hashes, session slugs, assistant-conversation slugs, ticket references and
// file paths written as inline code into links that open the corresponding surface.
import { fileUrlRef, pathRefCandidate, type PathRef } from "../pathref.ts";
import { resolvePathRefs, type ResolvedPathRef } from "../pathResolve.ts";
import { FILE_URL_ATTR } from "../sanitize.ts";
import { api } from "../../../core/api/client.ts";
import { t } from "../../../lib/i18n/index.ts";
import { useSessionsStore } from "../../sessions/store.ts";
import { displayName } from "../../../lib/sessionview.ts";
import { mergeChatTitles, useChatStore } from "../../chat/store.ts";
import { openCommit } from "../../scm/open.ts";
import { wireContextMenu } from "./linkContextMenu.ts";
import type { OpenPathLinkMenu } from "../PathLinkMenu.tsx";
import { useReposStore } from "../../repos/store.ts";
import { useWorkItemStore } from "../../workitems/store.ts";
import { useJiraProjects } from "../../workitems/jiraProjects.ts";
import { useWorkItemModal } from "../../workitems/modal.ts";
import { dedupeWorkItems, sortWorkItems, type WorkItem } from "../../workitems/read.ts";
import {
  classifyWorkItemRef,
  cloneHosts,
  isQualifiedIssueToken,
  ISSUE_REF_SRC,
  JIRA_REF_SRC,
  originOf,
  resolveWorkItemRef,
  itemsForTicketUrl,
  workItemRefOfUrl,
  type WorkItemRef,
  type WorkItemRefContext,
} from "../../workitems/refs.ts";

// linkifyRefs turns bare git commit hashes, session slugs and assistant-conversation
// slugs into clickable links, mirroring renderEmoji's text-node walk (skips existing
// anchors so we never double-link). Matches are scanned in one combined pass so the
// token shapes can't overlap or fight over the same run of text.
//
// - commit hash: 7–40 hex chars. Only linkified when a `repo` is known (a hash is
//   unresolvable without one). Linked optimistically; the click handler verifies the sha
//   exists in the repo before opening the commit pane, and toasts otherwise — so a hex
//   token that isn't actually a commit does nothing but tell you so (it is not silently
//   suppressed at render time).
// - session slug: `s` + 6 lowercase base32 chars (Session.name — the shape minted by the
//   agent's randSlug, e.g. "sukbq4s"). Only linkified when a session with that exact name
//   currently exists (looked up live in the sessions store); a stale/unknown slug is left
//   as plain text (so a 7-char English s-word that isn't a live session never links).
// - conversation slug: `a` + 6 lowercase base32 chars (Conversation.Slug — the assistant
//   twin minted by randConvSlug, e.g. "azw7wys"). Existence-gated against the chat
//   store's conversation list, so an English a-word ("against", "already") never links.
//   Checked BEFORE the commit shape: an all-hex token like "abcdef2" is both a valid
//   sha prefix and a valid conv slug, and a live conversation is the stronger signal —
//   the commit branch keeps the token only when no such conversation exists.
// - ticket reference (`#956`, `owner/name#956`, `PROJ-123`, only with workItemRefs): opens the
//   work item detail modal. The gates (context repository, colour-shaped numbers, Jira projects
//   the cache knows) live in workitems/refs.ts.
// - ticket URL (`https://github.com/o/r/pull/N` and the like, only with workItemRefs): already an
//   anchor, so the text walk never sees it; the same modal is wired onto it (claimWorkItemUrl).
//
// Code context: a fenced block (<pre>) is literal source and is never touched. INLINE
// code (`sukbq4s` / `9219ab9` written in backticks — the common way these are mentioned)
// IS linkified for all shapes: a slug in backticks references that session/conversation,
// and a hash in backticks references that commit (commit still click-verified).
//
// A PATH WINS OVER THE TOKENS INSIDE IT. Inline code that is path-shaped
// (`~/.cache/agent-fleet/generated/40b1acd8-…/image-1788834344-1.png`) is left entirely
// alone here so linkifyPathRefs can link it as the one thing it actually is. Otherwise the
// hex runs a UUID and a numeric filename are made of get taken for shas first, and because
// that splits the <code> into elements, the path link can never happen afterwards: the
// reader is left with three dead "commit" fragments instead of one link to the file.
const COMMIT_RE = "[0-9a-f]{7,40}";
const SLUG_RE = "s[a-z2-7]{6}"; // randSlug: "s" + 6 base32-lower chars (a-z, 2-7)
const CONV_RE = "a[a-z2-7]{6}"; // randConvSlug: "a" + 6 base32-lower chars
// Combined; \b keeps us off sub-word matches. A session slug starts with "s" (non-hex)
// so it never collides; "a" IS hex, so a rare all-hex conv slug is disambiguated by the
// existence-gated classification order above, not by the regex.
const REF_RE = new RegExp(`\\b(?:${COMMIT_RE}|${SLUG_RE}|${CONV_RE})\\b`, "g");
// With ticket references on (#1659), they come first: at the same position `#1234567` is an issue
// number, never a 7-hex commit, and a ticket token that is not linked is skipped whole.
const REF_RE_WI = new RegExp(`${ISSUE_REF_SRC}|${JIRA_REF_SRC}|\\b(?:${COMMIT_RE}|${SLUG_RE}|${CONV_RE})\\b`, "g");
// Cheap "does this document mention a conv-slug-shaped token at all" probe, used to
// decide whether loading the conversation list is worth it (see ensureConvs call).
export const CONV_HINT_RE = new RegExp(`\\b${CONV_RE}\\b`);

// Neighbours that say a hex run is a FIELD of something bigger — a path segment
// ("generated/40b1acd8"), a UUID group ("…-338c427f7048"), a numeric part of a filename
// ("image-1788834344-1.png") — rather than a sha someone is citing. \b alone can't tell:
// "/" and "-" are word boundaries, so every such group matched the commit shape and the
// most common false positive in this app (a generated-file path) came out as a row of
// commit links. A citation is written with a space, a bracket or a sentence around it, so
// requiring that costs nothing real; the one shape it drops is a hash RANGE ("a1b2c3d-…"),
// which was never a single commit anyway. Slugs keep the old rule — "temp/sukbq4s" is a
// branch named after a live session and linking it is the point.
const HEX_FIELD_NEIGHBOR = /[/\-]/;
const inPathLikeContext = (text: string, start: number, end: number) =>
  HEX_FIELD_NEIGHBOR.test(text[start - 1] ?? "") || HEX_FIELD_NEIGHBOR.test(text[end] ?? "");

// isPathCandidateCode reports whether an inline <code> is the kind of token linkifyPathRefs
// will try to resolve. Kept in one place so the two passes agree on what a path is: this
// pass skips exactly what that one claims.
export function isPathCandidateCode(code: HTMLElement, workDir?: string): boolean {
  if (code.closest("pre,a")) return false;
  if (code.childElementCount) return false;
  return pathRefCandidate(code.textContent, workDir) !== null;
}

export function linkifyRefs(
  root: HTMLElement,
  repo: string | null,
  onError: (message: string) => void,
  openSession: (name: string, openInNew: boolean) => void,
  openConversation: (id: string, openInNew: boolean) => void,
  // Absent → a session link keeps the browser's own context menu (see SessionLinkMenu.tsx).
  openSessionMenu?: (name: string, x: number, y: number) => void,
  // Ticket references → the work item detail modal (#1659). Off unless the surface asks: a
  // shared session's viewer has neither the sharer's connections nor their inbox cache.
  workItemRefs = false,
  // Home-relative $AF_WORK_DIR of the session this text belongs to (sessionWorkDir), "" when none.
  workDir = "",
) {
  const wiCtx = workItemRefs ? workItemRefContext(repo) : null;
  const re = wiCtx ? REF_RE_WI : REF_RE;
  // `owner/name#12` in inline code is path-shaped, but on a surface with ticket links it is offered
  // to this pass first. Linked, the <code> gains an element and linkifyPathRefs (which runs after)
  // passes it over; not linked, it is still a path candidate there.
  const ticketCode = (code: Element) => !!wiCtx && isQualifiedIssueToken((code.textContent ?? "").trim());
  // A guessed ticket link drawn earlier is judged again with what is known now (the clones may
  // have arrived and put the repository on both hosts, or on Bitbucket): one this pass would not
  // draw goes back to text, so the page reads as if it had been rendered now. Links drawn from a
  // cached row keep their host and stay.
  if (wiCtx) {
    root.querySelectorAll<HTMLAnchorElement>("a.md-workitem-link[data-guessed]").forEach((a) => {
      const text = a.textContent ?? "";
      if (!classifyWorkItemRef(text, wiCtx, !!a.parentElement?.closest("code"))) a.replaceWith(text);
    });
    // A full issue / pull request URL is already an anchor, which the text walk below skips.
    root.querySelectorAll<HTMLAnchorElement>("a.ext-link[href]").forEach((a) => {
      const ref = workItemRefOfUrl(a.getAttribute("href") ?? "", wiCtx.items);
      if (ref) claimWorkItemUrl(a, repo, ref);
    });
  }
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT, {
    acceptNode(n) {
      if (!n.nodeValue || !/[0-9a-z]/i.test(n.nodeValue)) return NodeFilter.FILTER_REJECT;
      // Never touch fenced blocks (literal source) or text already inside a link. Inline
      // code IS walked — a slug in backticks still linkifies (gated below to slug-only).
      if (n.parentElement?.closest("pre,a")) return NodeFilter.FILTER_REJECT;
      // …except when that inline code is a path: it belongs to linkifyPathRefs whole.
      const code = n.parentElement?.closest("code");
      // A loopback URL in code belongs to the preview linker (mdPreviewLinks.ts), linked or not.
      if (code && "pvUrl" in code.dataset) return NodeFilter.FILTER_REJECT;
      if (code && isPathCandidateCode(code, workDir) && !ticketCode(code)) return NodeFilter.FILTER_REJECT;
      return NodeFilter.FILTER_ACCEPT;
    },
  });
  const targets: Text[] = [];
  for (let n = walker.nextNode(); n; n = walker.nextNode()) targets.push(n as Text);

  for (const node of targets) {
    const text = node.nodeValue!;
    // A range `#573-#598` whose front end already became a link (or an earlier text node) leaves
    // `-#598` here; the look-behind needs the front end to accept the back one, so it is matched
    // with the neighbour's text in front and the matches inside that prefix are ignored.
    const prev = node.previousSibling;
    const prefix =
      wiCtx && text.startsWith("-") && prev && (prev.nodeType === Node.TEXT_NODE || (prev as Element).matches?.("a.md-workitem-link"))
        ? // One character before the neighbour too: it decides whether the neighbour is itself a
          // valid front end (`#1-#2-#3` has no third end).
          (prev.previousSibling?.textContent?.slice(-1) ?? "") + (prev.textContent ?? "")
        : "";
    const full = prefix + text;
    const off = prefix.length;
    re.lastIndex = off;
    const nextMatch = () => re.exec(full);
    let m = nextMatch();
    if (!m) continue;

    const out = document.createDocumentFragment();
    let last = 0;
    do {
      const token = m[0];
      let a: HTMLAnchorElement | null = null;
      // A ticket token has a "#" or starts upper-case, so none of the shapes below can match it.
      if (wiCtx && (token.includes("#") || /^[A-Z]/.test(token))) {
        // Inline code is literal text more often than a citation; classifyWorkItemRef asks more of it.
        const ref = classifyWorkItemRef(token, wiCtx, !!node.parentElement?.closest("code"));
        if (ref) a = makeWorkItemLink(token, repo, ref);
      }
      // conv-slug shape first (see the classification-order note above): link only if
      // a conversation with that slug exists right now.
      if (/^a[a-z2-7]{6}$/.test(token)) {
        const convs = useChatStore.getState().convs;
        if (convs?.some((c) => c.slug === token)) a = makeConversationLink(token, onError, openConversation);
      }
      if (!a && /^[0-9a-f]{7,40}$/.test(token)) {
        // A hex run wedged between "/" or "-" is a path segment / UUID group, not a sha.
        if (repo && !inPathLikeContext(full, m.index, m.index + token.length)) {
          a = makeCommitLink(token, repo, onError);
        }
      } else if (!a && /^s[a-z2-7]{6}$/.test(token)) {
        // session-slug shape: link only if that session exists right now
        const exists = useSessionsStore.getState().sessions.some((s) => s.name === token);
        if (exists) a = makeSessionLink(token, openSession, openSessionMenu);
      }
      if (a) {
        if (m.index - off > last) out.appendChild(document.createTextNode(text.slice(last, m.index - off)));
        out.appendChild(a);
        last = m.index - off + token.length;
      }
      m = nextMatch();
    } while (m);

    if (last === 0) continue; // nothing linkified in this node — leave it untouched
    if (last < text.length) out.appendChild(document.createTextNode(text.slice(last)));
    node.parentNode?.replaceChild(out, node);
  }
}

// The context a ticket reference is read in: the working copy the text is about (Session.repo →
// its origin), the inbox cache, and the clones' origins.
function workItemRefContext(repo: string | null): WorkItemRefContext {
  const repos = useReposStore.getState().repos;
  return {
    origin: repo ? originOf(repos.find((r) => r.name === repo)) : null,
    items: cachedWorkItems(),
    known: cloneHosts(repos),
    jiraProjects: new Set(useJiraProjects.getState().keys),
  };
}

// One row per ticket, the same one the rail keeps, so the panel's launch default (the row's
// query hint) is the one a rail click would give.
const cachedWorkItems = (): WorkItem[] =>
  dedupeWorkItems(sortWorkItems(useWorkItemStore.getState().payload?.items || []));

// makeWorkItemLink builds a non-navigating anchor for a ticket reference. A ticket linked from a
// cached row is fixed at render; a guessed one is guessed again when clicked.
function makeWorkItemLink(text: string, repo: string | null, drawn: WorkItemRef): HTMLAnchorElement {
  const a = document.createElement("a");
  a.className = "md-ref-link md-workitem-link";
  if (drawn.guessed) a.dataset.guessed = "1";
  a.textContent = text;
  a.setAttribute("role", "link");
  a.tabIndex = 0;
  // A guessed link is guessed again: its row may have reached the cache. One that would not be
  // drawn now is already text again — the linkifier re-runs whenever the cache or the clones
  // change — so falling back to the drawn guess is only for the instant in between.
  // A ref drawn from a cached row is never re-classified: with the same owner/name cached on
  // both hosts, losing the drawn host's row would hand the link to the other host's ticket. A row
  // that left the cache opens as the reference-only stand-in on the host it had.
  wireWorkItemLink(a, repo, (ctx) => (drawn.guessed ? (classifyWorkItemRef(text, ctx) ?? drawn) : drawn));
  return a;
}

// claimWorkItemUrl turns an external link whose URL is one ticket's page (workItemRefOfUrl) into
// a ticket link. The href stays, so "copy link address" still copies what the author wrote; only
// the click is taken over. It runs after wireLinks, which already made it an ext-link.
function claimWorkItemUrl(a: HTMLAnchorElement, repo: string | null, drawn: WorkItemRef) {
  const href = a.href;
  a.classList.remove("ext-link");
  a.classList.add("md-ref-link", "md-workitem-link");
  // Marks it as claimed for the next run, and keeps it out of the `data-guessed` re-check, which
  // judges the link TEXT and would turn a URL back into plain text.
  a.dataset.workItemUrl = "1";
  a.removeAttribute("target");
  // The URL names its ticket outright, so a re-read only asks whether the row is cached now.
  wireWorkItemLink(a, repo, (ctx) => workItemRefOfUrl(href, ctx.items) ?? drawn, href);
}

// wireWorkItemLink gives a ticket anchor its click behaviour. A plain click / Enter opens the work
// item detail modal; Ctrl/Cmd-click and a middle click go straight to the tracker, the way the rail
// row's external link does. The row and the launch hint are read at click and hover time: the
// cache and the repository list may have changed since the link was drawn. `url` is the page the
// author linked, which beats a stand-in's constructed URL (`/issues/N` for what is a pull request).
function wireWorkItemLink(a: HTMLAnchorElement, repo: string | null, refNow: (ctx: WorkItemRefContext) => WorkItemRef, url = "") {
  const current = () => {
    const ctx = workItemRefContext(repo);
    const ref = refNow(ctx);
    // Launch from the working copy this text is about only when the ticket belongs to it — same
    // path AND same host; read now, since the repository list may have arrived after the text.
    // Case-blind: both hosts are, and a URL or a cached key need not spell owner/name as the clone does.
    const repoHint =
      repo && ctx.origin && ref.provider === ctx.origin.provider && ref.key.toLowerCase().startsWith(`${ctx.origin.path}#`.toLowerCase())
        ? repo
        : "";
    // A URL also names its Jira site: a row of the same key on another site is another ticket.
    const resolved = resolveWorkItemRef(ref, url ? itemsForTicketUrl(url, ctx.items) : ctx.items);
    if (url && resolved.reference) resolved.item = { ...resolved.item, url };
    return { ...resolved, repoHint };
  };
  wireTooltip(a, () => {
    const { item, reference } = current();
    const hint = t("view.open_work_item", { key: item.key });
    return reference || !item.title ? hint : `${item.title}\n${hint}`;
  });
  const open = (external: boolean) => {
    const { item, reference, repoHint } = current();
    const page = url || item.url;
    if (external && page) {
      window.open(page, "_blank", "noopener,noreferrer");
      return;
    }
    useWorkItemModal.getState().openDetail(item, { reference, repoHint });
  };
  a.addEventListener("click", (e) => {
    e.preventDefault();
    open(e.ctrlKey || e.metaKey);
  });
  a.addEventListener("auxclick", (e) => {
    if (e.button !== 1) return; // middle click → the tracker
    e.preventDefault();
    open(true);
  });
  a.addEventListener("keydown", (e) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      open(e.ctrlKey || e.metaKey);
    }
  });
}

// makeCommitLink builds a non-navigating anchor for a bare sha. On click it verifies the
// commit resolves in `repo` (GET show → 404 when absent) before opening the commit pane;
// a missing / unresolvable sha just toasts, so the link never opens an empty pane.
function makeCommitLink(sha: string, repo: string, onError: (message: string) => void): HTMLAnchorElement {
  const a = document.createElement("a");
  a.className = "md-ref-link md-commit-link";
  a.textContent = sha.length > 12 ? sha.slice(0, 10) : sha; // display a short sha
  a.setAttribute("role", "link");
  a.tabIndex = 0;
  a.title = t("view.open_commit", { sha: sha.slice(0, 10) });
  const open = async () => {
    let d: { hash?: string; error?: unknown } | null = null;
    try {
      d = await api(`api/repos/${encodeURIComponent(repo)}/show?sha=${encodeURIComponent(sha)}`);
    } catch {
      d = null;
    }
    if (!d || !d.hash) {
      onError(t("view.commit_not_found", { sha: sha.slice(0, 10) }));
      return;
    }
    openCommit(repo, sha);
  };
  a.addEventListener("click", (e) => {
    e.preventDefault();
    void open();
  });
  a.addEventListener("keydown", (e) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      void open();
    }
  });
  return a;
}

// makeConversationLink builds a non-navigating anchor that opens an assistant
// conversation's chat pane. The slug is re-resolved against the chat store at click
// time (not captured at render) so a conversation deleted in between toasts instead
// of opening a dead pane. Modifier keys follow the session-link convention.
function makeConversationLink(
  slugText: string,
  onError: (message: string) => void,
  openConversation: (id: string, openInNew: boolean) => void,
): HTMLAnchorElement {
  const a = document.createElement("a");
  a.className = "md-ref-link md-conv-link";
  a.textContent = slugText;
  a.setAttribute("role", "link");
  a.tabIndex = 0;
  wireTooltip(a, () => convLinkTooltip(slugText));
  const open = (openInNew: boolean) => {
    const conv = useChatStore.getState().convs?.find((c) => c.slug === slugText);
    if (!conv) {
      onError(t("view.conversation_not_found", { slug: slugText }));
      return;
    }
    openConversation(conv.id, openInNew);
  };
  a.addEventListener("click", (e) => {
    e.preventDefault();
    open(e.ctrlKey || e.metaKey);
  });
  a.addEventListener("auxclick", (e) => {
    if (e.button !== 1) return; // middle click → new pane
    e.preventDefault();
    open(true);
  });
  a.addEventListener("keydown", (e) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      open(e.ctrlKey || e.metaKey);
    }
  });
  return a;
}

// A slug alone says nothing about WHICH session or conversation it is, and that is the
// question a reader has before deciding to click — so the tooltip carries the current
// display name above the open hint. When the target vanished after the document rendered
// (or has no name to show), the bare hint stands rather than a name that is no longer true.
function sessionLinkTooltip(name: string): string {
  const hint = t("view.open_session", { name });
  const s = useSessionsStore.getState().sessions.find((x) => x.name === name);
  return s ? `${displayName(s)}\n${hint}` : hint;
}

function convLinkTooltip(slugText: string): string {
  const hint = t("view.open_conversation", { slug: slugText });
  const { convs, titles } = useChatStore.getState();
  const conv = convs?.find((c) => c.slug === slugText);
  if (!conv) return hint;
  // Through mergeChatTitles, not conv.title: the rail's list is only polled every 15s, so
  // a thread the backend just auto-titled — and any rename made in an open pane — is in
  // the per-view titles map first (and in a pop-out, where no rail mounts, only there).
  const title = mergeChatTitles(convs, titles).get(conv.id);
  return title ? `${title}\n${hint}` : hint;
}

// wireTooltip sets the anchor's tooltip and re-computes it on the way into a hover / focus.
// The anchor is built once, when the document renders, but sessions and conversations are
// renamed (and stopped, and deleted) while that document stays on screen — reading at hover
// time is what makes the tooltip show the name the target has NOW.
function wireTooltip(a: HTMLAnchorElement, compute: () => string) {
  a.title = compute();
  const refresh = () => {
    a.title = compute();
  };
  a.addEventListener("mouseenter", refresh);
  a.addEventListener("focus", refresh);
}

// makeSessionLink builds a non-navigating anchor that opens a session's chat mirror.
// Modifier keys follow the same convention as file links (wireLinks): a plain click / Enter
// is the default open, while Ctrl/Cmd-click and a middle click force a new pane (openInNew).
// With openMenu, a right click, a long press and the Menu key open the session's context menu.
export function makeSessionLink(
  name: string,
  openSession: (name: string, openInNew: boolean) => void,
  openMenu?: (name: string, x: number, y: number) => void,
): HTMLAnchorElement {
  const a = document.createElement("a");
  a.className = "md-ref-link md-session-link";
  a.textContent = name;
  a.setAttribute("role", "link");
  a.tabIndex = 0;
  wireTooltip(a, () => sessionLinkTooltip(name));
  const menu = openMenu ? wireContextMenu(a, (x, y) => openMenu(name, x, y)) : null;
  if (menu) a.classList.add("md-has-menu");
  a.addEventListener("click", (e) => {
    e.preventDefault();
    if (menu?.clickSwallowed()) return; // the lift of the long press that opened the menu
    openSession(name, e.ctrlKey || e.metaKey);
  });
  a.addEventListener("auxclick", (e) => {
    if (e.button !== 1) return; // middle click → new pane
    e.preventDefault();
    openSession(name, true);
  });
  a.addEventListener("keydown", (e) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      openSession(name, e.ctrlKey || e.metaKey);
    }
  });
  return a;
}

// linkifyPathRefs turns the file paths an agent writes as INLINE CODE — `docs/log/65.md`,
// `console/src/lib/filemeta.ts:73`, `_act-parts/` — into links that open that file in a
// pane (a directory reveals in the Files rail). Otherwise those are dead text: the
// coordinate you most want to follow is the one thing you have to retype.
//
// Existence-gated, like a session slug and unlike a commit hash: a path is linked only
// when it is really there. That is what keeps it quiet — a generic `package.json` in
// prose, a `--flag` shaped like a name, a file from another machine's log all stay plain
// text instead of becoming links that answer a click with "not found".
//
// WHICH file a written path names is not decided here. The Console can only guess (it has
// a cwd string and a regex for "repos/<name>"), while the agent knows the working copy's
// real root, what lives outside home, and what is denylisted — so it resolves cwd-first,
// repository-root-second, and answers every path in the message in one request
// (pathResolve.ts → workspace/agent/fs_resolve.go). That fallback matters: an agent
// launched in a subfolder routinely writes paths from the repository root.
//
// Cost is bounded on three sides: pathRefCandidate rejects anything not path-shaped before
// a request exists, the answers and the in-flight requests are memoized per (cwd, ref)
// across turns, and a single document asks about at most MAX_REFS_PER_DOC paths — a reply
// citing a hundred of them links the first few and leaves the rest as text.
//
// Fenced blocks (<pre>) are left alone, as everywhere else in this file: a code sample is
// literal source, and its lines are usually commands rather than citations.
const MAX_REFS_PER_DOC = 32;

export async function linkifyPathRefs(
  el: HTMLElement,
  cwd: string,
  alive: () => boolean,
  onOpenFile: (path: string, line?: number, column?: number, openInNew?: boolean) => void,
  onOpenDir: (path: string) => void,
  onError: (message: string) => void,
  openMenu?: OpenPathLinkMenu,
  workDir = "",
) {
  const candidates: { code: HTMLElement; ref: PathRef }[] = [];
  el.querySelectorAll<HTMLElement>("code").forEach((code) => {
    if (candidates.length >= MAX_REFS_PER_DOC) return;
    if (code.dataset.pathLink) return; // already processed (the effect can link twice)
    if (!isPathCandidateCode(code, workDir)) return; // fenced source, inside a link, or not path-shaped
    const ref = pathRefCandidate(code.textContent, workDir);
    if (ref) candidates.push({ code, ref });
  });
  if (!candidates.length) return;

  const resolved = await resolvePathRefs(
    cwd,
    candidates.map((c) => c.ref.ref),
  );
  if (!alive()) return; // the effect re-ran or the view unmounted while we were asking

  for (const { code, ref } of candidates) {
    const hit = resolved.get(ref.ref);
    if (!hit) continue; // no such file — leave the text exactly as the agent wrote it
    // A directory opens by revealing it in the Files rail, and that tree is rooted at
    // home — so a directory OUTSIDE it (the scratch base, the staged docs mount, both of
    // which the resolver can legitimately place) has nowhere to be revealed. Leave it as
    // text rather than offer a link that scrolls to nothing. Files there open fine.
    if (hit.type === "dir" && hit.path.startsWith("/")) continue;
    // Asked again after the await: the ticket linkifier may have run meanwhile (the inbox or the
    // repository list arrived) and put a link of its own in this <code>. Wrapping that one would
    // nest two anchors, and a click would open both.
    if (!code.isConnected || code.dataset.pathLink || !isPathCandidateCode(code, workDir)) continue;
    code.dataset.pathLink = "1";
    const a = makePathLink(cwd, ref, hit, onOpenFile, onOpenDir, onError, openMenu);
    while (code.firstChild) a.appendChild(code.firstChild);
    code.appendChild(a);
  }
}

// makePathLink builds the non-navigating anchor a linked path gets. The click re-resolves
// (bypassing the memo) rather than trusting what was true when the message rendered, so a
// file deleted or moved in between says so instead of opening an empty pane. Modifier keys
// follow the file-link convention (wireLinks): Ctrl/Cmd or middle click forces a new pane.
function makePathLink(
  cwd: string,
  ref: PathRef,
  hit: ResolvedPathRef,
  onOpenFile: (path: string, line?: number, column?: number, openInNew?: boolean) => void,
  onOpenDir: (path: string) => void,
  onError: (message: string) => void,
  openMenu?: OpenPathLinkMenu,
): HTMLAnchorElement {
  const a = document.createElement("a");
  wirePathAnchor(a, cwd, ref, hit, onOpenFile, onOpenDir, onError, openMenu);
  return a;
}

// wirePathAnchor gives an anchor the path-link look and behaviour. Shared by the anchor built
// for an inline-code path and the one a file:// Markdown link already is.
function wirePathAnchor(
  a: HTMLAnchorElement,
  cwd: string,
  ref: PathRef,
  hit: ResolvedPathRef,
  onOpenFile: (path: string, line?: number, column?: number, openInNew?: boolean) => void,
  onOpenDir: (path: string) => void,
  onError: (message: string) => void,
  openMenu?: OpenPathLinkMenu,
) {
  a.classList.add("md-ref-link", "md-path-link");
  a.setAttribute("role", "link");
  a.tabIndex = 0;
  a.title =
    hit.type === "dir"
      ? t("view.reveal_in_files", { path: hit.path })
      : ref.line
        ? t("view.open_in_pane_at_line", { path: hit.path, line: ref.line })
        : t("view.open_in_pane", { path: hit.path });
  const open = async (openInNew: boolean) => {
    const fresh = (await resolvePathRefs(cwd, [ref.ref], { fresh: true })).get(ref.ref);
    // The pane may have switched to another body while the answer was in flight; a link that is
    // gone must not open a file for the old text.
    if (!a.isConnected) return;
    if (!fresh) {
      onError(t("view.file_not_found", { path: hit.path }));
      return;
    }
    if (fresh.type !== "dir") onOpenFile(fresh.path, ref.line, ref.column, openInNew);
    // Moved out from under home since it was linked (or re-resolved to a directory that
    // never was under it): the rail cannot show it, so say so instead of doing nothing.
    else if (fresh.path.startsWith("/")) onError(t("view.cannot_open_from_here", { path: fresh.path }));
    else onOpenDir(fresh.path);
  };
  // Right click / long press / Menu key. Re-resolved like a click, so a file that is gone says
  // so instead of opening a menu that acts on nothing.
  const menu = openMenu
    ? wireContextMenu(a, (x, y) => {
        if (!a.isConnected) return; // the document was replaced since this link was built
        void (async () => {
          const fresh = (await resolvePathRefs(cwd, [ref.ref], { fresh: true })).get(ref.ref);
          if (!a.isConnected) return; // replaced while the answer was in flight
          if (!fresh) return onError(t("view.file_not_found", { path: hit.path }));
          openMenu(
            {
              path: fresh.path,
              type: fresh.type,
              openFile: (inNew) => onOpenFile(fresh.path, ref.line, ref.column, inNew),
            },
            x,
            y,
          );
        })();
      })
    : null;
  a.addEventListener("click", (e) => {
    e.preventDefault();
    if (menu?.clickSwallowed()) return; // the lift of the long press that opened the menu
    void open(e.ctrlKey || e.metaKey);
  });
  a.addEventListener("auxclick", (e) => {
    if (e.button !== 1) return; // middle click → new pane
    e.preventDefault();
    void open(true);
  });
  a.addEventListener("keydown", (e) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      void open(e.ctrlKey || e.metaKey);
    }
  });
}

// Anchors linkifyFileUrls has already wired. A WeakSet, not an attribute: Markdown can write any
// attribute it likes, and none of them may mark a link as done.
const fileUrlDone = new WeakSet<Element>();

// linkifyFileUrls turns `[name](file:///abs/path)` links (how agy cites a file) into links. The
// sanitizer kept no href on them — the URL sits in FILE_URL_ATTR, so the reader's browser has
// nothing to follow — and the path is asked of the resolver like an inline-code path. A file
// that exists becomes a path link (File view / Files rail / context menu); one that does not
// (another machine's, denylisted, outside the browse root, past MAX_REFS_PER_DOC) is unwrapped
// to its text rather than left as a link that answers a click with nothing.
export async function linkifyFileUrls(
  el: HTMLElement,
  alive: () => boolean,
  onOpenFile: (path: string, line?: number, column?: number, openInNew?: boolean) => void,
  onOpenDir: (path: string) => void,
  onError: (message: string) => void,
  openMenu?: OpenPathLinkMenu,
) {
  const anchors: { a: HTMLAnchorElement; ref: PathRef | null; whole?: string }[] = [];
  // The limit counts citations (whole name + short reading), and only an adopted citation adds
  // its candidates — those two paths — to the request, so a request stays within
  // 2 × MAX_REFS_PER_DOC paths, under the Agent's own cap of 64.
  const quotes = new Set<string>();
  const refs = new Set<string>();
  el.querySelectorAll<HTMLAnchorElement>(`a[${FILE_URL_ATTR}]`).forEach((a) => {
    if (fileUrlDone.has(a)) return;
    const parsed = fileUrlRef(a.getAttribute(FILE_URL_ATTR));
    const { whole, ...ref } = parsed ?? { ref: "" };
    // The pair, not the whole name alone: `report:12:3` and `report%3A12:3` share a whole name but
    // carry different short readings, and each reading is a path of its own in the request.
    const key = `${whole ?? ""}\u0000${ref.ref}`;
    if (!parsed || (!quotes.has(key) && quotes.size >= MAX_REFS_PER_DOC)) {
      anchors.push({ a, ref: null });
      return;
    }
    quotes.add(key);
    refs.add(ref.ref);
    if (whole) refs.add(whole);
    anchors.push({ a, ref, whole });
  });
  if (!anchors.length) return;
  // Absolute paths: no cwd is needed to place them.
  const resolved = refs.size ? await resolvePathRefs("", [...refs]) : new Map<string, ResolvedPathRef>();
  if (!alive()) return;
  for (const item of anchors) {
    const { a } = item;
    if (!a.isConnected || fileUrlDone.has(a)) continue;
    // A name that really ends in ":12" wins over the file-and-line reading.
    const wholeHit = item.whole ? resolved.get(item.whole) : undefined;
    const ref = wholeHit && item.whole ? { ref: item.whole } : item.ref;
    const hit = wholeHit ?? (ref && resolved.get(ref.ref));
    // Same limit as inline-code paths: a directory outside home has nowhere to be revealed.
    if (!ref || !hit || (hit.type === "dir" && hit.path.startsWith("/"))) {
      a.replaceWith(...Array.from(a.childNodes));
      continue;
    }
    fileUrlDone.add(a);
    wirePathAnchor(a, "", ref, hit, onOpenFile, onOpenDir, onError, openMenu);
  }
}
