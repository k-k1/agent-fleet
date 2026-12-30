import { useEffect, useRef } from "react";
import hljs from "highlight.js/lib/common";
import { dirName, slug } from "../../lib/filemeta.ts";
// marked: the app's own instance, not the package singleton (see ./markdown.ts).
import { marked, repairFullwidthTables, splitYamlFrontMatter } from "./markdown.ts";
import { mermaidNamesResource, sanitizeMarkdownHtml, stripInternalMedia } from "./sanitize.ts";
import { useSettings } from "../../lib/settings.ts";
import { useToast } from "../../ui/ToastProvider.tsx";
import { openSessionChat, openSessionChatSplit } from "../sessions/open.ts";
import { useSessionLinkMenu } from "../sessions/SessionLinkMenu.tsx";
import { usePathLinkMenu } from "./PathLinkMenu.tsx";
import { useChatStore, ensureConvs } from "../chat/store.ts";
import { openChat, openChatSplit } from "../chat/open.ts";
import { useFilesStore } from "../files/store.ts";
import { ensureWorkItems, useWorkItemStore } from "../workitems/store.ts";
import { ensureJiraProjects, useJiraProjects } from "../workitems/jiraProjects.ts";
import { useReposStore } from "../repos/store.ts";
import { cloneHosts, cloneHostsInputs, originOf, JIRA_HINT_RE, WORK_ITEM_HINT_RE, workItemRefInputs } from "../workitems/refs.ts";
import { SOURCE_LINE_ATTR, insertedLineMap, tagSourceLines } from "./parts/mdSourceLines.ts";
import { markRepairedTables, renderFrontMatter } from "./parts/mdFrontMatter.ts";
import { renderEmoji } from "./parts/mdEmoji.ts";
import { CONV_HINT_RE, linkifyFileUrls, linkifyPathRefs, linkifyRefs } from "./parts/mdRefLinks.ts";
import { setupStickyHeadings } from "./parts/mdStickyHeadings.ts";
import { addCopyButton, addQuoteCopyButton } from "./parts/mdCopyButtons.ts";
import { resolveImageSrc, wireImages, wireLinks } from "./parts/mdLinks.ts";
import { wireExternalImages } from "./parts/mdExternalImages.ts";
import {
  ensurePreviewInfo,
  hasPreviewLinks,
  linkifyPreviewCode,
  livePortsKey,
  markPortLiveness,
  syncCodePreviewLinks,
} from "./parts/mdPreviewLinks.ts";
import type { PreviewLinkWiring } from "./parts/mdPreviewLinks.ts";
import { wireSettingsLinks } from "./parts/mdSettingsLinks.ts";
import { usePortLinkMenu } from "../preview/portLinkContext.ts";
import { useSessionWorkDir } from "./workDirContext.ts";
import { useSessionsStore } from "../sessions/store.ts";

// MarkdownView renders Markdown to sanitized HTML, highlights fenced code blocks,
// turns ```mermaid blocks into rendered diagrams (lazy-loaded), and wires links:
// external URLs open in a new tab, in-page #anchors scroll, and repo-relative
// links open that file in the viewer via onOpenFile.
let mermaidSeq = 0;

export interface MarkdownViewProps {
  source?: string;
  basePath?: string;
  baseDir?: string; // cwd for an agent reply; relative file citations resolve from here
  // SCM repo id (Session.repo) this markdown is "about" — supplied by the mirror from the
  // session it renders. Only when present do bare commit hashes get linkified (a hash is
  // meaningless without a repo to resolve it in); session / conversation slugs linkify
  // regardless.
  repo?: string | null;
  breaks?: boolean; // treat a single newline as <br> (chat prompts keep their line breaks)
  // Lightweight mode for a live-accumulating source (a streaming chat reply): the effect
  // re-runs on every delta, so only parse + sanitize + highlight run — mermaid (would
  // render half-written diagrams over and over), link/image wiring and per-block copy
  // buttons are skipped; the finished message re-renders through the full path anyway.
  // A blinking caret marks the tail of the last block.
  streaming?: boolean;
  /** openInNew is true for Ctrl/Cmd-click or a middle click. */
  onOpenFile?: (path: string, line?: number, column?: number, openInNew?: boolean) => void;
  onOpenDir?: (path: string) => void; // a relative link to a directory → reveal in FILES
  // A plain click on a link to an image file opens this (the surface's lightbox) instead of
  // onOpenFile. Omitted → images take the File-pane route like any other file.
  onOpenImage?: (url: string, path: string) => void;
  // Click on an auto-linked session slug. openInNew is true for Ctrl/Cmd / middle click.
  // Omitted → the default: plain click reuses the active pane (openSessionChat), a modified
  // click opens a new pane. A surface whose own pane must not be replaced (the assistant
  // chat) passes this to force a new pane on every click.
  onOpenSession?: (name: string, openInNew?: boolean) => void;
  // Click on an auto-linked assistant-conversation slug ("a…"). Same contract as
  // onOpenSession: omitted → openChat / openChatSplit defaults; the assistant chat
  // passes this to force a new pane so its own conversation isn't swapped out.
  onOpenConversation?: (id: string, openInNew?: boolean) => void;
  // markRoot tags this rendered block as an anchoring root for transcript marks
  // (docs/log/69): the highlight layer counts occurrences inside ONE such element, never
  // across the page. Absent → this block cannot carry a mark.
  markRoot?: string;
  // markKind is the transcript part kind behind markRoot ("" = the turn's own text). The
  // highlight layer sends it back when a mark is created; the Agent re-checks it, because
  // only kinds whose text crosses the shared DTO verbatim may carry one (docs/log/69 §69.4).
  markKind?: string;
  // Link ticket references (`#956` against `repo`'s origin, `owner/name#956`, a Jira key the
  // inbox knows) to the work item detail modal (#1659). Opt-in: on by the mirror and the
  // assistant chat, never on a shared session (the viewer has not the sharer's inbox).
  workItemRefs?: boolean;
  // Open a loopback URL (`http://localhost:5173/…`) in the workspace's preview of that port
  // instead of the reader's own machine. Opt-in: on for the owner's surfaces (mirror, chat,
  // document viewers), never on a shared session, where the viewer has no access to the owner's
  // workspace. Deliberately not tied to onOpenFile: plan blocks pass none and are owner surfaces.
  previewLinks?: boolean;
  // Let `[…](?settings=<id>)` open Settings at that item (parts/mdSettingsLinks.ts). On for what an
  // assistant answers in the chat.
  settingsLinks?: boolean;
  // Tag each rendered block with the source line it came from (parts/mdSourceLines.ts), for
  // the File pane's split view to sync its scrolling by. Costs a second lex of the document.
  sourceLines?: boolean;
}

export function MarkdownView({
  source,
  basePath = "",
  baseDir = "",
  repo = null,
  breaks = false,
  streaming = false,
  onOpenFile,
  onOpenDir,
  onOpenImage,
  onOpenSession,
  onOpenConversation,
  markRoot,
  markKind,
  workItemRefs = false,
  previewLinks = false,
  settingsLinks = false,
  sourceLines = false,
}: MarkdownViewProps) {
  const ref = useRef<HTMLDivElement>(null);
  const toast = useToast();
  const settings = useSettings();
  // Follow the app theme so mermaid diagrams re-render in matching colors.
  const theme = settings.theme === "light" ? "light" : "dark";
  // Initial line-wrap state for each fenced code block's own wrap toggle.
  const codeWrapDefault = settings.markdownCodeWrap;
  // Callers pass inline arrow callbacks (new identity every render), and panes
  // re-render on hover/focus — keep the latest callbacks in refs so the render
  // effect doesn't depend on them. Otherwise every pane hover re-parsed the whole
  // document and re-rendered mermaid async, making the preview width flap.
  const onOpenFileRef = useRef(onOpenFile);
  const onOpenDirRef = useRef(onOpenDir);
  const onOpenImageRef = useRef(onOpenImage);
  const onOpenSessionRef = useRef(onOpenSession);
  const onOpenConversationRef = useRef(onOpenConversation);
  onOpenFileRef.current = onOpenFile;
  onOpenDirRef.current = onOpenDir;
  onOpenImageRef.current = onOpenImage;
  onOpenSessionRef.current = onOpenSession;
  onOpenConversationRef.current = onOpenConversation;
  // Session links get a context menu only under a SessionLinkMenuHost (the mirror, the
  // assistant chat); elsewhere they keep the browser's own menu.
  const openSessionMenu = useSessionLinkMenu();
  const openSessionMenuRef = useRef(openSessionMenu);
  openSessionMenuRef.current = openSessionMenu;
  const hasSessionMenu = openSessionMenu !== null;
  // File / folder links likewise (PathLinkMenuHost); wired only with an onOpenFile as well.
  const openPathMenu = usePathLinkMenu();
  const openPathMenuRef = useRef(openPathMenu);
  openPathMenuRef.current = openPathMenu;
  const workDir = useSessionWorkDir();
  // The shared view passes no onOpenFile: no menu and no suppressed native menu there.
  const canOpenFile = !!onOpenFile;
  const hasPathMenu = openPathMenu !== null && canOpenFile;
  // Port links likewise (PortLinkMenuHost), independent of onOpenFile.
  const openPortMenu = usePortLinkMenu();
  const openPortMenuRef = useRef(openPortMenu);
  openPortMenuRef.current = openPortMenu;
  const hasPortMenu = previewLinks && openPortMenu !== null;
  // Which ports are listened on decides the dimming of a preview link. A string, so only a real
  // change re-renders; applied to the links already in the DOM, never by re-parsing.
  const portsKey = useSessionsStore((s) => (previewLinks ? livePortsKey(s.sessions, s.loaded) : ""));
  const portsKeyRef = useRef(portsKey);
  portsKeyRef.current = portsKey;

  // What a ticket link's classification depends on besides the text (#1659). The repository list
  // and the inbox can both land after the message rendered (a deep link, a push adding a Jira
  // project); a change re-runs the linkifier alone, never the parse. "" when the surface is off.
  const wiOrigin = useReposStore((s) => {
    const o = workItemRefs && repo ? originOf(s.repos.find((r) => r.name === repo)) : null;
    return o ? `${o.provider}:${o.path}` : "";
  });
  // The clones' hosts decide whether an uncached `owner/name#N` is guessed onto GitHub.
  const wiClones = useReposStore((s) => (workItemRefs ? cloneHostsInputs(cloneHosts(s.repos)) : ""));
  const wiCache = useWorkItemStore((s) => (workItemRefs ? workItemRefInputs(null, s.payload?.items || []) : ""));
  // The Jira project keys arrive on their own request (jiraProjects.ts); one landing re-runs the linkifier.
  const wiJira = useJiraProjects((s) => (workItemRefs ? s.keys.join(",") : ""));
  const wiInputs = `${wiOrigin}#${wiClones}#${wiCache}#${wiJira}`;
  const previewWiringRef = useRef<PreviewLinkWiring | undefined>(undefined);
  const relink = useRef<{ run: () => void; inputs: string } | null>(null);

  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    let alive = true;
    relink.current = null;

    const frontMatter = splitYamlFrontMatter(source ?? "");
    const body = frontMatter?.body ?? source ?? "";
    // Tables typed with a fullwidth ｜ parse as one run-on paragraph; repair them so the
    // document is at least readable here, and mark what was repaired below.
    const repair = repairFullwidthTables(body);
    const rawHtml = marked.parse(repair?.body ?? body, { gfm: true, breaks }) as string;
    el.innerHTML = sanitizeMarkdownHtml(rawHtml, { repoRelative: !streaming });
    if (sourceLines && !streaming) {
      const head = (source ?? "").slice(0, (source ?? "").length - body.length);
      tagSourceLines(el, repair?.body ?? body, {
        breaks,
        lineOffset: head.split("\n").length - 1,
        mapLine: insertedLineMap(repair?.inserted ?? []),
      });
    }
    if (frontMatter) renderFrontMatter(el, frontMatter.attributes, frontMatter.lenient);

    // Also while streaming: as written, the address would load the Console anew.
    if (settingsLinks) wireSettingsLinks(el);
    renderEmoji(el); // :shortcode: → emoji (skips code / pre)
    // Also while streaming: a deferred image would otherwise stay blank. Outside streaming a
    // restored src takes the repo-path rule of wireImages; while streaming nothing rewrites it.
    wireExternalImages(el, streaming
        ? undefined
        : (src) => {
            const next = resolveImageSrc(src, basePath);
            return next === undefined ? src : next; // null stays null: dropped
          },
    );

    if (streaming) {
      el.querySelectorAll<HTMLElement>("pre > code").forEach((code) => {
        if (code.classList.contains("language-mermaid")) return; // leave as plain source
        try {
          hljs.highlightElement(code);
        } catch {}
      });
      const caret = document.createElement("span");
      caret.className = "md-stream-caret";
      caret.textContent = "▍";
      (el.lastElementChild ?? el).appendChild(caret);
      return;
    }

    if (repair) markRepairedTables(el, repair);

    // Give headings slug ids so in-page #anchors can resolve.
    el.querySelectorAll("h1,h2,h3,h4,h5,h6").forEach((h) => {
      if (!h.id) h.id = slug(h.textContent || "");
    });

    const previewWiring = previewLinks
      ? {
          onError: (message: string) => toast(message, { kind: "error" }),
          openMenu: hasPortMenu ? (port: number, path: string, x: number, y: number) => openPortMenuRef.current?.(port, path, x, y) : undefined,
        }
      : undefined;
    wireLinks(
      el,
      basePath,
      baseDir,
      (p, line, column, openInNew) => onOpenFileRef.current?.(p, line, column, openInNew),
      (p) => onOpenDirRef.current?.(p),
      (message) => toast(message, { kind: "error" }),
      hasPathMenu ? (target, x, y) => openPathMenuRef.current?.(target, x, y) : undefined,
      previewWiring,
      // Read per click: absent on a surface without a lightbox, so its image links keep the File-pane route.
      () => onOpenImageRef.current,
    );
    // Before the linkifiers: they skip anchors, so a loopback URL in backticks is claimed here.
    previewWiringRef.current = previewWiring;
    if (previewWiring) {
      linkifyPreviewCode(el, previewWiring, portsKeyRef.current);
      if (hasPreviewLinks(el)) {
        ensurePreviewInfo();
        markPortLiveness(el, portsKeyRef.current);
      }
    }
    wireImages(el, basePath);

    // Auto-link bare git commit hashes (→ commit pane), session slugs (→ that
    // session's mirror) and assistant-conversation slugs (→ that chat pane) mentioned
    // in prose. Runs AFTER wireLinks so the anchors it creates (no href) aren't
    // reclassified as file links; skips code / pre / existing anchors like renderEmoji
    // does. Slugs only link when the session / conversation actually exists; a hash
    // links optimistically and is verified against the repo on click.
    const runLinkify = () =>
      linkifyRefs(
        el,
        repo,
        (message) => toast(message, { kind: "error" }),
        (name, openInNew) => {
          const cb = onOpenSessionRef.current;
          if (cb) cb(name, openInNew);
          else if (openInNew) openSessionChatSplit(name);
          else openSessionChat(name);
        },
        (id, openInNew) => {
          const cb = onOpenConversationRef.current;
          if (cb) cb(id, openInNew);
          else if (openInNew) openChatSplit(id);
          else openChat(id);
        },
        hasSessionMenu ? (name, x, y) => openSessionMenuRef.current?.(name, x, y) : undefined,
        workItemRefs,
        workDir,
      );
    runLinkify();
    relink.current = { run: runLinkify, inputs: wiInputs };
    // A conv slug can only be existence-checked once the conversation list is in the
    // store. When this document mentions one before any surface has loaded the list
    // (e.g. a mirror opened straight from a deep link, left rail not mounted yet),
    // fetch it once and re-run the linkifier — idempotent: existing anchors are skipped.
    if (useChatStore.getState().convs === null && CONV_HINT_RE.test(source ?? "")) {
      void ensureConvs().then(() => {
        if (alive) runLinkify();
      });
    }
    // The same for ticket references: a Jira key (and a Bitbucket number) links only against the
    // inbox cache, which a surface without the rail may not have loaded yet.
    if (workItemRefs && !useWorkItemStore.getState().loaded && WORK_ITEM_HINT_RE.test(source ?? "")) {
      void ensureWorkItems().then(() => {
        if (alive) runLinkify();
      });
    }
    // A Jira key of a project with no saved query: the project list comes on its own request, and
    // landing changes wiInputs, which re-runs the linkifier.
    if (workItemRefs && JIRA_HINT_RE.test(source ?? "")) void ensureJiraProjects();

    // Link the file paths written as inline code (`docs/log/65-drawio-viewer.md`) to the file
    // they name — but only on a surface that can actually open one. onOpenFile absent means
    // the shared view (docs/log/59): a recipient has no such file, so nothing is linked there
    // rather than shown a link that opens nothing. The paths resolve against the reply's
    // own working directory (the mirror passes the turn's cwd), or — in a document viewer,
    // which has no cwd — against the folder the document itself sits in.
    if (onOpenFileRef.current) {
      void linkifyPathRefs(
        el,
        baseDir || dirName(basePath),
        () => alive,
        (p, line, column, openInNew) => onOpenFileRef.current?.(p, line, column, openInNew),
        // No onOpenDir on this surface (the mirror passes only onOpenFile) → fall back to
        // revealing the directory in the Files rail, which is what the Doc viewer's own
        // onOpenDir does. focus: the reader clicked to GO there, so the rail takes the
        // keyboard too. Safe as a default precisely because this whole pass is gated on
        // onOpenFile above: it can never fire on somebody else's shared session.
        (p) =>
          onOpenDirRef.current
            ? onOpenDirRef.current(p)
            : useFilesStore.getState().revealInFiles(p, { focus: true }),
        (message) => toast(message, { kind: "error" }),
        hasPathMenu ? (target, x, y) => openPathMenuRef.current?.(target, x, y) : undefined,
        workDir,
      );
      // [name](file:///abs/path) links (agy): same surfaces, same resolver, same fallbacks.
      void linkifyFileUrls(
        el,
        () => alive,
        (p, line, column, openInNew) => onOpenFileRef.current?.(p, line, column, openInNew),
        (p) =>
          onOpenDirRef.current
            ? onOpenDirRef.current(p)
            : useFilesStore.getState().revealInFiles(p, { focus: true }),
        (message) => toast(message, { kind: "error" }),
        hasPathMenu ? (target, x, y) => openPathMenuRef.current?.(target, x, y) : undefined,
      );
    }

    // VS Code-style sticky headings: when this markdown is inside a scroll container
    // (.md-scroll — the Doc / File viewers, not chat bubbles), pin the heading path of
    // the current scroll position at the top. Purely imperative since the body is
    // rendered as innerHTML. Cleaned up when the effect re-runs / unmounts.
    let stickyCleanup = () => {};
    const scroller = el.closest<HTMLElement>(".md-scroll");
    if (scroller) stickyCleanup = setupStickyHeadings(el, scroller);

    // Syntax-highlight every fenced code block except mermaid (handled below), and
    // give each one copy and line-wrap controls at its bottom-right.
    el.querySelectorAll<HTMLElement>("pre > code").forEach((code) => {
      if (code.classList.contains("language-mermaid")) return;
      try {
        hljs.highlightElement(code);
      } catch {}
      addCopyButton(code, codeWrapDefault);
    });
    el.querySelectorAll<HTMLElement>("blockquote").forEach(addQuoteCopyButton);

    // Render mermaid diagrams, replacing their <pre> with the produced SVG.
    const blocks = [...el.querySelectorAll<HTMLElement>("pre > code.language-mermaid")];
    if (blocks.length) {
      import("mermaid").then(({ default: mermaid }) => {
        if (!alive) return;
        mermaid.initialize({
          startOnLoad: false,
          theme: theme === "light" ? "default" : "dark",
          securityLevel: "strict",
        });
        blocks.forEach(async (code) => {
          const src = code.textContent || "";
          if (mermaidNamesResource(src)) return; // stays as source, nothing is fetched
          const id = "mmd-" + ++mermaidSeq;
          try {
            const { svg } = await mermaid.render(id, src);
            if (!alive || !code.parentElement) return;
            const wrap = document.createElement("div");
            wrap.className = "mermaid-diagram";
            wrap.innerHTML = svg;
            stripInternalMedia(wrap);
            const line = code.parentElement.getAttribute(SOURCE_LINE_ATTR);
            if (line) wrap.setAttribute(SOURCE_LINE_ATTR, line);
            code.parentElement.replaceWith(wrap);
          } catch {
            // leave the source block in place on a render error
          }
        });
      });
    }

    return () => {
      alive = false;
      stickyCleanup();
    };
    // wiInputs is read for the relink bookkeeping only: a change to it is the effect below.
  }, [source, basePath, baseDir, repo, breaks, streaming, theme, codeWrapDefault, toast, hasSessionMenu, hasPathMenu, canOpenFile, workDir, workItemRefs, previewLinks, settingsLinks, hasPortMenu, sourceLines]);

  // Idempotent: existing anchors are skipped, and the links already there re-classify on click.
  useEffect(() => {
    const r = relink.current;
    if (!r || r.inputs === wiInputs) return;
    r.inputs = wiInputs;
    r.run();
  }, [wiInputs]);

  // Reactive without a re-parse: only the links already rendered are redone (inline code wrapped
  // or unwrapped by its port, the rest dimmed).
  useEffect(() => {
    const el = ref.current;
    const w = previewWiringRef.current;
    if (!el || !w || !previewLinks || streaming) return;
    syncCodePreviewLinks(el, portsKey, w);
    if (hasPreviewLinks(el)) {
      ensurePreviewInfo();
      markPortLiveness(el, portsKey);
    }
  }, [portsKey, previewLinks, streaming]);

  return (
    <div
      className="markdown"
      ref={ref}
      data-mark-root={markRoot || undefined}
      data-mark-kind={markRoot ? markKind || "" : undefined}
    />
  );
}
