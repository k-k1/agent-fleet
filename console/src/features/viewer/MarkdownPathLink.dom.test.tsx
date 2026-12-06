// Render tests for MarkdownView's inline-code path auto-linking (linkifyPathRefs): a path
// an agent wrote as `docs/a.md` becomes a link to that file — but only when the agent's
// resolver placed it, and only on a surface that can open one.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const toasts: unknown[] = [];
// One function for every render: toast is an effect dependency, so a fresh one each time would
// re-run the render effect on its own and hide a missing dependency elsewhere.
const toast = (m: unknown) => toasts.push(m);
vi.mock("../../ui/ToastProvider.tsx", () => ({
  useToast: () => toast,
}));

// The Workspace agent's resolver (POST fs/resolve): every request it is asked, and the
// answers this case wants to give. Keyed by ref, exactly like the real endpoint.
let resolved: Record<string, { path: string; type: string }> = {};
const asked: { cwd: string; refs: string[] }[] = [];
let hold: Promise<void> | null = null;
vi.mock("../../core/api/client.ts", () => ({
  // Read when the preview stores load (MarkdownView links loopback URLs to the workspace preview).
  getTenant: () => "",
  api: vi.fn(async () => ({})),
  apiJSON: vi.fn(async (_path: string, _method: string, body: { cwd: string; refs: string[] }) => {
    asked.push(body);
    if (hold) await hold; // a case that wants the answer to arrive late
    if (body.refs.length > 64) body = { ...body, refs: body.refs.slice(0, 64) }; // the Agent's own cap
    const out: Record<string, { path: string; type: string }> = {};
    for (const ref of body.refs) if (resolved[ref]) out[ref] = resolved[ref];
    return { resolved: out };
  }),
  downloadURL: (p: string) => "/dl/" + p,
}));

// Revealing a directory lands in the Files rail; the store call is enough to observe.
const revealed: { path: string; focus?: boolean }[] = [];
vi.mock("../files/store.ts", () => ({
  useFilesStore: {
    getState: () => ({
      revealInFiles: (path: string, opts?: { focus?: boolean }) => revealed.push({ path, focus: opts?.focus }),
    }),
  },
}));

const { MarkdownView } = await import("./MarkdownView.tsx");
const { clearPathRefCache } = await import("./pathResolve.ts");
const { SessionWorkDirProvider, mirrorWorkDir } = await import("./workDirContext.ts");

let host: HTMLDivElement;
let root: Root;
const opened: { path: string; line?: number; openInNew?: boolean }[] = [];

const render = async (source: string, props: Record<string, unknown> = {}, workDir = "") => {
  await act(async () => {
    root.render(
      <SessionWorkDirProvider value={workDir}>
      <MarkdownView
        source={source}
        baseDir="repos/x/sub"
        onOpenFile={(path: string, line?: number, _c?: number, openInNew?: boolean) =>
          opened.push({ path, line, openInNew })
        }
        {...props}
      />
      </SessionWorkDirProvider>,
    );
  });
  // Resolution is async: let the request settle and the links land.
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};
const pathLinks = () => [...host.querySelectorAll<HTMLAnchorElement>("a.md-path-link")];
const click = async (a: HTMLAnchorElement, init: MouseEventInit = {}) => {
  await act(async () => {
    a.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, ...init }));
    await Promise.resolve();
    await Promise.resolve();
  });
};

beforeEach(() => {
  toasts.length = 0;
  opened.length = 0;
  revealed.length = 0;
  asked.length = 0;
  resolved = {};
  hold = null;
  clearPathRefCache();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

describe("MarkdownView path auto-linking", () => {
  it("links a path the agent resolved and leaves an unresolved one as text", async () => {
    resolved["docs/a.md"] = { path: "repos/x/docs/a.md", type: "file" };
    await render("出力: `docs/a.md`（`docs/nope.md` は無い）");
    const links = pathLinks();
    expect(links.map((a) => a.textContent)).toEqual(["docs/a.md"]);
    // The anchor lives inside the <code> so the chip styling is kept.
    expect(links[0].closest("code")).not.toBeNull();
    // The path shown is the one the agent resolved — note it is NOT under the cwd the
    // Console sent: the repository-root fallback is the agent's, and the Console just
    // uses what came back.
    expect(links[0].title).toContain("repos/x/docs/a.md");
  });

  it("sends the turn's cwd and asks about every candidate at once", async () => {
    resolved["docs/a.md"] = { path: "repos/x/docs/a.md", type: "file" };
    await render("`docs/a.md` と `b.md` と `docs/nope.md`");
    expect(asked).toEqual([{ cwd: "repos/x/sub", refs: ["docs/a.md", "b.md", "docs/nope.md"] }]);
  });

  it("opens the file on click, at its line, and in a new pane for Ctrl-click", async () => {
    resolved["docs/a.md"] = { path: "repos/x/docs/a.md", type: "file" };
    await render("`docs/a.md:12` を見て");
    const a = pathLinks()[0];
    expect(a?.textContent).toBe("docs/a.md:12");
    await click(a);
    expect(opened).toEqual([{ path: "repos/x/docs/a.md", line: 12, openInNew: false }]);
    await click(a, { ctrlKey: true });
    expect(opened[1]).toEqual({ path: "repos/x/docs/a.md", line: 12, openInNew: true });
  });

  it("reveals a directory (written with a trailing slash) in the file rail", async () => {
    resolved["_act-parts"] = { path: "repos/x/_act-parts", type: "dir" };
    await render("下読みは `_act-parts/` に置いた");
    const a = pathLinks()[0];
    expect(a?.textContent).toBe("_act-parts/");
    await click(a);
    // focus: the reader clicked to go there, so the rail takes the keyboard as well —
    // the row is expanded, selected AND ready for ↑↓ (ProjectFiles.dom.test.tsx).
    expect(revealed).toEqual([{ path: "repos/x/_act-parts", focus: true }]);
    expect(opened).toEqual([]);
  });

  it("leaves a directory outside home as text — the rail is rooted at home", async () => {
    // The resolver legitimately places these (the staged docs mount, the scratch base),
    // and a FILE there opens fine; a directory has nowhere to be revealed.
    resolved["docs/user"] = { path: "/usr/local/share/agent-fleet/docs/user", type: "dir" };
    resolved["docs/user/a.md"] = { path: "/usr/local/share/agent-fleet/docs/user/a.md", type: "file" };
    await render("`docs/user` の中の `docs/user/a.md`");
    expect(pathLinks().map((a) => a.textContent)).toEqual(["docs/user/a.md"]);
  });

  it("re-resolves on click, so a file that vanished says so instead of opening a pane", async () => {
    resolved["docs/a.md"] = { path: "repos/x/docs/a.md", type: "file" };
    await render("`docs/a.md`");
    const a = pathLinks()[0];
    resolved = {}; // deleted between the reply and the click
    await click(a);
    expect(opened).toEqual([]);
    expect(toasts).toHaveLength(1);
  });

  it("does not link — or even ask — on a surface that cannot open a file (the shared view)", async () => {
    resolved["docs/a.md"] = { path: "repos/x/docs/a.md", type: "file" };
    await render("`docs/a.md`", { onOpenFile: undefined });
    expect(pathLinks()).toHaveLength(0);
    expect(asked).toEqual([]);
  });

  it("never touches a fenced code block, and asks nothing when no token is path-shaped", async () => {
    resolved["docs/a.md"] = { path: "repos/x/docs/a.md", type: "file" };
    await render("```\ndocs/a.md\n```\n\n`npm run build` と `develop`");
    expect(pathLinks()).toHaveLength(0);
    expect(asked).toEqual([]);
  });

  it("asks once for a path already resolved for the same cwd (turns share the memo)", async () => {
    resolved["docs/a.md"] = { path: "repos/x/docs/a.md", type: "file" };
    await render("`docs/a.md`");
    await render("`docs/a.md` — 別ターンの本文");
    expect(asked).toHaveLength(1);
    expect(pathLinks()).toHaveLength(1);
  });
});

// A path made of hex — a generated-image directory (UUID) plus a numeric filename — used
// to be eaten by the commit-hash linkifier: it ran first, split the <code> into three
// "commit" fragments (which is also why linkifyPathRefs then skipped it: no longer a bare
// token), and the file itself was left unopenable. The path is the thing being cited.
describe("a path outranks the hashes inside it", () => {
  const IMG = "~/.cache/agent-fleet/generated/40b1acd8-bf44-5343-aa9d-338c427f7048/image-1788834344-1.png";
  const commitLinks = () => [...host.querySelectorAll<HTMLAnchorElement>("a.md-commit-link")];

  it("links the whole generated-image path and no hash inside it", async () => {
    resolved[IMG] = { path: ".cache/agent-fleet/generated/40b1acd8/image-1788834344-1.png", type: "file" };
    await render(`1. \`${IMG}\` — 循環回路模様の海`, { repo: "r1" });
    expect(pathLinks().map((a) => a.textContent)).toEqual([IMG]);
    expect(commitLinks()).toHaveLength(0);
  });

  it("keeps the path plain — not a row of commit links — when it does not resolve", async () => {
    await render(`\`${IMG}\``, { repo: "r1" });
    expect(pathLinks()).toHaveLength(0);
    expect(commitLinks()).toHaveLength(0);
  });

  it("does not read a UUID written in prose as a commit either", async () => {
    await render("生成先は 40b1acd8-bf44-5343-aa9d-338c427f7048 です", { repo: "r1" });
    expect(commitLinks()).toHaveLength(0);
  });

  it("still links a sha cited on its own", async () => {
    await render("修正は 9219ab9 で入れた", { repo: "r1" });
    expect(commitLinks().map((a) => a.textContent)).toEqual(["9219ab9"]);
  });
});

describe("$AF_WORK_DIR in inline code", () => {
  const WD = "~/.af-work/sukbq4s";

  it("links the file and the folder through the session's throwaway directory", async () => {
    resolved[`${WD}/shots/x.png`] = { path: ".af-work/sukbq4s/shots/x.png", type: "file" };
    resolved[WD] = { path: ".af-work/sukbq4s", type: "dir" };
    await render("`$AF_WORK_DIR/shots/x.png` と `$AF_WORK_DIR`", {}, WD);
    expect(pathLinks().map((a) => a.textContent)).toEqual(["$AF_WORK_DIR/shots/x.png", "$AF_WORK_DIR"]);
    expect(asked[0].refs).toEqual([`${WD}/shots/x.png`, WD]);
    await click(pathLinks()[0]);
    expect(opened).toEqual([{ path: ".af-work/sukbq4s/shots/x.png", line: undefined, openInNew: false }]);
    await click(pathLinks()[1]);
    expect(revealed).toEqual([{ path: ".af-work/sukbq4s", focus: true }]);
  });

  it("links in a Managed session's reply as it does in a Terminal one", async () => {
    resolved[`${WD}/shots/x.png`] = { path: ".af-work/sukbq4s/shots/x.png", type: "file" };
    await render("`$AF_WORK_DIR/shots/x.png`", {}, mirrorWorkDir("sukbq4s", { driver: "managed", kind: "codex" }));
    expect(pathLinks().map((a) => a.textContent)).toEqual(["$AF_WORK_DIR/shots/x.png"]);
    expect(asked[0].refs).toEqual([`${WD}/shots/x.png`]);
  });

  it("links in a Managed opencode reply too", async () => {
    resolved[`${WD}/shots/x.png`] = { path: ".af-work/sukbq4s/shots/x.png", type: "file" };
    await render("`$AF_WORK_DIR/shots/x.png`", {}, mirrorWorkDir("sukbq4s", { driver: "managed", kind: "opencode" }));
    expect(pathLinks().map((a) => a.textContent)).toEqual(["$AF_WORK_DIR/shots/x.png"]);
    expect(asked[0].refs).toEqual([`${WD}/shots/x.png`]);
  });

  it("is not split into commit links when it names a hex-looking file", async () => {
    resolved[`${WD}/40b1acd8-bf44.png`] = { path: ".af-work/sukbq4s/40b1acd8-bf44.png", type: "file" };
    await render("`$AF_WORK_DIR/40b1acd8-bf44.png`", { repo: "r1" }, WD);
    expect(pathLinks()).toHaveLength(1);
    expect(host.querySelectorAll("a.md-commit-link")).toHaveLength(0);
  });

  it("stays plain code without a session (shared view, document viewer) and asks nothing", async () => {
    resolved[`${WD}/shots/x.png`] = { path: ".af-work/sukbq4s/shots/x.png", type: "file" };
    await render("`$AF_WORK_DIR/shots/x.png`");
    expect(pathLinks()).toHaveLength(0);
    expect(asked).toEqual([]);
    await render("`$AF_WORK_DIR/shots/x.png`", { onOpenFile: undefined }, WD);
    expect(pathLinks()).toHaveLength(0);
  });

  it("stays plain when the session has no such file", async () => {
    await render("`$AF_WORK_DIR/nope.png`", {}, WD);
    expect(pathLinks()).toHaveLength(0);
  });
});

describe("MarkdownView file:// links", () => {
  // No element may carry a file: URL in an attribute a browser acts on.
  const followable = () => host.querySelectorAll("[href^='file:' i], [src^='file:' i], [xlink\\:href^='file:' i], [srcset*='file:' i]");

  it("opens the file the resolver placed, at its line; no href is left to follow", async () => {
    resolved["/home/dev/repos/x/docs/a.md"] = { path: "repos/x/docs/a.md", type: "file" };
    await render("[docs/a.md](file:///home/dev/repos/x/docs/a.md#L12) を見て");
    expect(asked).toEqual([{ cwd: "", refs: ["/home/dev/repos/x/docs/a.md"] }]);
    const a = pathLinks()[0];
    expect(a.textContent).toBe("docs/a.md");
    expect(a.hasAttribute("href")).toBe(false);
    expect(followable()).toHaveLength(0);
    await click(a);
    expect(opened).toEqual([{ path: "repos/x/docs/a.md", line: 12, openInNew: false }]);
    await click(a, { ctrlKey: true });
    expect(opened[1]).toEqual({ path: "repos/x/docs/a.md", line: 12, openInNew: true });
  });

  it("decodes Japanese names and keeps an escaped colon in the name", async () => {
    resolved["/home/dev/記事/下.md"] = { path: "記事/下.md", type: "file" };
    resolved["/home/dev/report:12"] = { path: "report:12", type: "file" };
    await render("[下](file:///home/dev/%E8%A8%98%E4%BA%8B/%E4%B8%8B.md) [r](file:///home/dev/report%3A12)");
    const [a, b] = pathLinks();
    await click(a);
    await click(b);
    expect(opened).toEqual([
      { path: "記事/下.md", line: undefined, openInNew: false },
      { path: "report:12", line: undefined, openInNew: false },
    ]);
  });

  it("reveals a directory in the file rail", async () => {
    resolved["/home/dev/repos/x"] = { path: "repos/x", type: "dir" };
    await render("[x](file:///home/dev/repos/x/)");
    await click(pathLinks()[0]);
    expect(revealed).toEqual([{ path: "repos/x", focus: true }]);
  });

  it("turns a file the resolver cannot place into plain text", async () => {
    await render("見て: [gone.md](file:///home/dev/repos/x/gone.md) です");
    expect(host.querySelector("a")).toBeNull();
    expect(host.textContent).toContain("見て: gone.md です");
  });

  it("classifies a padded / upper-case scheme like any other, and plants no href", async () => {
    resolved["/home/dev/a.md"] = { path: "a.md", type: "file" };
    await render('<a href="  FILE:///home/dev/a.md">pad</a> <a href="file:///home/dev/a.md" data-af-file-url="file:///etc/shadow">forged</a>');
    expect(followable()).toHaveLength(0);
    expect(asked.flatMap((x) => x.refs)).toEqual(["/home/dev/a.md"]);
    expect(pathLinks()).toHaveLength(2);
  });

  it("leaves no followable file: URL in other tags or attributes", async () => {
    await render(
      '<img src="file:///etc/passwd"><picture><source srcset="file:///a.png"><a href="file:///b.md">p</a></picture>' +
        '<svg><a href="file:///c.md"><text>s</text></a><a xlink:href="file:///d.md"><text>t</text></a></svg>' +
        '<a href="javascript:alert(1)">j</a>',
    );
    expect(followable()).toHaveLength(0);
    expect(host.querySelector("a[href^='javascript']")).toBeNull();
  });

  it("is inert without an opener and while streaming: no href, no request", async () => {
    await render("[a](file:///home/dev/a.md)", { onOpenFile: undefined });
    expect(host.querySelector("a")?.hasAttribute("href")).toBe(false);
    expect(asked).toEqual([]);
    await render("[a](file:///home/dev/a.md)", { streaming: true });
    expect(followable()).toHaveLength(0);
  });

  it("unwraps what is past the per-document limit instead of leaving a dead link", async () => {
    const src = Array.from({ length: 40 }, (_, n) => `[f${n}](file:///home/dev/f${n}.md)`).join(" ");
    for (let n = 0; n < 40; n++) resolved[`/home/dev/f${n}.md`] = { path: `f${n}.md`, type: "file" };
    await render(src);
    expect(pathLinks()).toHaveLength(32);
    expect(host.querySelector("a:not(.md-path-link)")).toBeNull();
    expect(host.textContent).toContain("f39");
  });

  it("starts linking when an opener appears for the same body", async () => {
    resolved["/home/dev/a.md"] = { path: "a.md", type: "file" };
    await render("[a](file:///home/dev/a.md)", { onOpenFile: undefined });
    expect(pathLinks()).toHaveLength(0);
    await render("[a](file:///home/dev/a.md)");
    expect(pathLinks()).toHaveLength(1);
  });

  it("opens nothing when the body was replaced while the click was being re-resolved", async () => {
    resolved["/home/dev/a.md"] = { path: "a.md", type: "file" };
    await render("[a](file:///home/dev/a.md)");
    const a = pathLinks()[0];
    await act(async () => {
      a.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      a.remove(); // the pane switched to another body before the answer came back
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(opened).toEqual([]);
  });

  it("keeps a real link whatever the attribute order of a planted data-af-file-url", async () => {
    resolved["/home/dev/a.md"] = { path: "a.md", type: "file" };
    await render(
      '<a data-af-file-url="file:///x" href="file:///home/dev/a.md">before</a> <a href="file:///home/dev/a.md" data-af-file-url="file:///x">after</a>',
    );
    expect(pathLinks().map((a) => a.textContent)).toEqual(["before", "after"]);
    expect(asked.flatMap((x) => x.refs)).toEqual(["/home/dev/a.md"]);
  });

  it("refuses a file: candidate hidden behind an allowed first srcset entry", async () => {
    await render('<img srcset="https://example.com/a.png 1x, file:///etc/passwd 2x">');
    expect(host.innerHTML.toLowerCase()).not.toContain("file:");
  });

  it("asks for the exact name first when an unescaped ':12' may be part of it", async () => {
    resolved["/home/dev/report:12"] = { path: "report:12", type: "file" };
    resolved["/home/dev/report"] = { path: "report", type: "file" };
    await render("[a](file:///home/dev/report:12)");
    expect(asked[0].refs.sort()).toEqual(["/home/dev/report", "/home/dev/report:12"]);
    await click(pathLinks()[0]);
    expect(opened).toEqual([{ path: "report:12", line: undefined, openInNew: false }]);
  });

  it("falls back to the file and line when no file has the ':12' name", async () => {
    resolved["/home/dev/report"] = { path: "report", type: "file" };
    await render("[a](file:///home/dev/report:12)");
    await click(pathLinks()[0]);
    expect(opened).toEqual([{ path: "report", line: 12, openInNew: false }]);
  });

  it("adds and removes the opener for the same body without rendering anew", async () => {
    resolved["/home/dev/a.md"] = { path: "a.md", type: "file" };
    await render("[a](file:///home/dev/a.md)");
    expect(pathLinks()).toHaveLength(1);
    await render("[a](file:///home/dev/a.md)", { onOpenFile: undefined });
    expect(pathLinks()).toHaveLength(0);
    expect(host.querySelector("a")?.hasAttribute("href")).toBe(false);
  });

  it("does not wire a link when the body changed before the first answer arrived", async () => {
    resolved["/home/dev/a.md"] = { path: "a.md", type: "file" };
    let release!: () => void;
    hold = new Promise<void>((r) => (release = r));
    await render("[a](file:///home/dev/a.md)");
    await render("plain text");
    hold = null;
    await act(async () => {
      release();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(pathLinks()).toHaveLength(0);
    expect(host.textContent?.trim()).toBe("plain text");
  });

  it("stays within the Agent's 64-path cap with 70 cited lines of one file", async () => {
    resolved["/home/dev/report"] = { path: "report", type: "file" };
    resolved["/home/dev/report:5"] = { path: "report:5", type: "file" };
    const lines = Array.from({ length: 70 }, (_, n) => `[l${n + 1}](file:///home/dev/report:${n + 1})`).join(" ");
    await render(lines);
    expect(asked[0].refs.length).toBeLessThanOrEqual(64);
    // 32 citations are adopted, the rest unwrapped; the exact name of an adopted one was asked
    // about, so it wins over report at line 5.
    expect(pathLinks()).toHaveLength(32);
    await click(pathLinks().find((a) => a.textContent === "l5")!);
    expect(opened).toEqual([{ path: "report:5", line: undefined, openInNew: false }]);
  });

  it("counts citations, not candidates, against the per-document limit", async () => {
    const src = Array.from({ length: 40 }, (_, n) => `[f${n}](file:///home/dev/f${n}.md:3)`).join(" ");
    for (let n = 0; n < 40; n++) resolved[`/home/dev/f${n}.md`] = { path: `f${n}.md`, type: "file" };
    await render(src);
    expect(pathLinks()).toHaveLength(32);
    expect(asked[0].refs.length).toBeLessThanOrEqual(64);
  });

  it("bounds the request when citations share a whole name but not a short reading", async () => {
    // `f:12:3` reads as f at 12:3, `f%3A12:3` as the file "f:12" at line 3; both are the file "f:12:3".
    const src = Array.from({ length: 32 }, (_, n) =>
      `[a${n}](file:///home/dev/f${n}:12:3) [b${n}](file:///home/dev/f${n}%3A12:3)`).join(" ");
    for (let n = 0; n < 32; n++) resolved[`/home/dev/f${n}:12:3`] = { path: `f${n}:12:3`, type: "file" };
    await render(src);
    expect(asked[0].refs.length).toBeLessThanOrEqual(64);
    expect(pathLinks()).toHaveLength(32);
  });

  it("reads srcset like the HTML parser: no nested parens, ASCII whitespace only", async () => {
    const { srcsetHasFileUrl } = await import("./sanitize.ts");
    // A broken descriptor ends at its first ")", so the next candidate is still seen.
    expect(srcsetHasFileUrl("a.png 1x(( ), file:///etc/passwd 2x")).toBe(true);
    expect(srcsetHasFileUrl("a.png (1x), file:///etc/passwd")).toBe(true);
    // NBSP is not a separator: this is one relative URL, not a file: candidate.
    expect(srcsetHasFileUrl("a.png,\u00a0file:///x")).toBe(false);
    expect(srcsetHasFileUrl("\u00a0file:///x 1x")).toBe(false);
    expect(srcsetHasFileUrl("https://h.test/r?v=a,file:b 2x")).toBe(false);
  });

  it("keeps a srcset URL that contains a comma, refuses a real file: candidate", async () => {
    const { sanitizeMarkdownHtml } = await import("./sanitize.ts");
    // One candidate whose URL holds ",file:blue": not a file: URL, so it stays (deferred to click-to-load).
    expect(sanitizeMarkdownHtml('<img srcset="https://img.example.test/r?v=default,file:blue 2x">')).toContain("img.example.test");
    // A later candidate, in a plain, upper-case and control-character-prefixed spelling.
    for (const bad of ["file:///etc/passwd", "FILE:///etc/passwd", "\u0001file:///etc/passwd"]) {
      const out = sanitizeMarkdownHtml(`<img srcset="https://img.example.test/a.png 1x,  ${bad} 2x">`);
      expect(out).not.toContain("passwd");
      expect(out).not.toContain("img.example.test");
    }
  });
});
