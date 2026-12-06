// Render tests for MarkdownView's inline-code path auto-linking (linkifyPathRefs): a path
// an agent wrote as `docs/a.md` becomes a link to that file — but only when the agent's
// resolver placed it, and only on a surface that can open one.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const toasts: unknown[] = [];
vi.mock("../../ui/ToastProvider.tsx", () => ({
  useToast: () => (m: unknown) => toasts.push(m),
}));

// The Workspace agent's resolver (POST fs/resolve): every request it is asked, and the
// answers this case wants to give. Keyed by ref, exactly like the real endpoint.
let resolved: Record<string, { path: string; type: string }> = {};
const asked: { cwd: string; refs: string[] }[] = [];
vi.mock("../../core/api/client.ts", () => ({
  // Read when the preview stores load (MarkdownView links loopback URLs to the workspace preview).
  getTenant: () => "",
  api: vi.fn(async () => ({})),
  apiJSON: vi.fn(async (_path: string, _method: string, body: { cwd: string; refs: string[] }) => {
    asked.push(body);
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
  const link = () => host.querySelector<HTMLAnchorElement>("a[href^='file:']");

  it("opens the file the resolver placed, at its line, and keeps the href", async () => {
    resolved["/home/dev/repos/x/docs/a.md"] = { path: "repos/x/docs/a.md", type: "file" };
    await render("[docs/a.md](file:///home/dev/repos/x/docs/a.md#L12) を見て");
    expect(asked).toEqual([{ cwd: "", refs: ["/home/dev/repos/x/docs/a.md"] }]);
    const a = link()!;
    expect(a.classList.contains("md-path-link")).toBe(true);
    expect(a.target).toBe(""); // never a _blank ext-link
    expect(a.getAttribute("href")).toBe("file:///home/dev/repos/x/docs/a.md#L12");
    await click(a);
    expect(opened).toEqual([{ path: "repos/x/docs/a.md", line: 12, openInNew: false }]);
    await click(a, { ctrlKey: true });
    expect(opened[1]).toEqual({ path: "repos/x/docs/a.md", line: 12, openInNew: true });
  });

  it("decodes Japanese file names", async () => {
    resolved["/home/dev/記事/下.md"] = { path: "記事/下.md", type: "file" };
    await render("[下](file:///home/dev/%E8%A8%98%E4%BA%8B/%E4%B8%8B.md)");
    await click(link()!);
    expect(opened.map((o) => o.path)).toEqual(["記事/下.md"]);
  });

  it("reveals a directory in the file rail", async () => {
    resolved["/home/dev/repos/x"] = { path: "repos/x", type: "dir" };
    await render("[x](file:///home/dev/repos/x/)");
    await click(link()!);
    expect(revealed).toEqual([{ path: "repos/x", focus: true }]);
  });

  it("turns a file the resolver cannot place into plain text, not a dead link", async () => {
    await render("見て: [gone.md](file:///home/dev/repos/x/gone.md) です");
    expect(link()).toBeNull();
    expect(host.textContent).toContain("見て: gone.md です");
  });

  it("never navigates before the answer: the click is swallowed", async () => {
    resolved["/home/dev/a.md"] = { path: "a.md", type: "file" };
    await act(async () => {
      root.render(<MarkdownView source="[a](file:///home/dev/a.md)" baseDir="repos/x" onOpenFile={() => {}} />);
    });
    const a = link()!;
    const ev = new MouseEvent("click", { bubbles: true, cancelable: true });
    a.dispatchEvent(ev);
    expect(ev.defaultPrevented).toBe(true);
  });

  it("stays inert on a surface that cannot open files: no href, no request", async () => {
    await render("[a](file:///home/dev/a.md)", { onOpenFile: undefined });
    expect(link()).toBeNull();
    expect(host.querySelector("a")?.hasAttribute("href")).toBe(false);
    expect(asked).toEqual([]);
  });

  it("does not let a file: URL through any other attribute", async () => {
    await render('<img src="file:///etc/passwd"> <a href="javascript:alert(1)">x</a>');
    expect(host.querySelector("img[src^='file:']")).toBeNull();
    expect(host.querySelector("a[href^='javascript']")).toBeNull();
  });
});
