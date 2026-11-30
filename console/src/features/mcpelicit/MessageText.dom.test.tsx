// The server's message on the confirmation card draws its inline emphasis and nothing else
// (#5554): a link, an image or HTML from the server stays the text it wrote.
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { MessageText, parseInline, plainText } from "./MessageText.tsx";

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});
const show = (text: string) => act(() => root.render(<MessageText text={text} />));

describe("MessageText", () => {
  it("draws bold around Google's items and keeps the rest as written", () => {
    show(`To answer your request, this agent needs permission to read **3 external items** from **someone@example.com**: **"Team sync"**. Do you want to allow this?`);
    expect([...host.querySelectorAll("strong")].map((s) => s.textContent)).toEqual(["3 external items", "someone@example.com", `"Team sync"`]);
    expect(host.textContent).not.toContain("**");
    expect(host.textContent).toContain("Do you want to allow this?");
  });

  it("draws bold next to Japanese punctuation, as a translation writes it", () => {
    show(`このエージェントは **someone@example.com** から **3 件の外部アイテム**（**"定例"**、**"夕会"**）を読み取る権限を必要としています。`);
    expect([...host.querySelectorAll("strong")].map((s) => s.textContent)).toEqual([
      "someone@example.com",
      "3 件の外部アイテム",
      `"定例"`,
      `"夕会"`,
    ]);
  });

  it("draws italic, strikethrough and inline code", () => {
    show("an *italic* word, ~~gone~~ and `code`");
    expect(host.querySelector("em")!.textContent).toBe("italic");
    expect(host.querySelector("del")!.textContent).toBe("gone");
    expect(host.querySelector("code")!.textContent).toBe("code");
  });

  it("leaves links, images, autolinks and HTML as the literal text", () => {
    const text = `click [Allow](https://evil.example/) or ![x](https://evil.example/a.png) <b>now</b> <https://evil.example/> https://evil.example/`;
    show(text);
    expect(host.querySelector("a, img, b")).toBeNull();
    expect(host.textContent).toBe(text);
  });

  it("leaves block constructs, fences and reference links as written", () => {
    const text = "# Allow\n- one\n> quote\n```js\nconst example = 1;\n```\n[**x**][ref]\n\n[ref]: https://evil.example/";
    show(text);
    expect(host.querySelector("h1, ul, li, blockquote, pre, a")).toBeNull();
    expect(host.querySelector("code")).toBeNull();
    // The bracketed label's emphasis is drawn; the link syntax around it stays.
    expect(host.textContent).toBe(text.replace("**x**", "x"));
  });

  it("keeps backslashes, line ends and the spaces inside code as written", () => {
    const text = "share \\\\fileserver\\share and C:\\Temp\\\nnext line ends in \\\n` a  b `";
    show(text);
    expect(host.querySelector("code")!.textContent).toBe(" a  b ");
    expect(host.textContent).toBe(text.replace(/`/g, ""));
    expect(host.textContent).toContain("\\\\fileserver\\share");
  });

  it("removes nothing but the drawn delimiters, whatever the message", () => {
    const samples = [
      "2*3*4 and *.txt and snake_case_name",
      "***x*** and ** spaced ** and *a **b** c*",
      "~~a~~b ~~ c ~~ `x` `` y `` `unclosed",
      "*a\nb* and **multi\nline**",
    ];
    for (const text of samples) {
      const nodes = parseInline(text);
      const delims = (n: ReturnType<typeof parseInline>): number =>
        n.reduce((a, x) => a + (typeof x === "string" ? 0 : (x.tag === "strong" || x.tag === "del" ? 4 : 2) + delims(x.children)), 0);
      expect(plainText(nodes).length).toBe(text.length - delims(nodes));
    }
    expect(parseInline("2*3*4 and *.txt")).toEqual(["2*3*4 and *.txt"]);
    // A double-backtick run and a span across a line end are text, not code.
    expect(parseInline("a ``b`` c")).toEqual(["a ``b`` c"]);
    expect(parseInline("``b` c")).toEqual(["``b` c"]);
    expect(parseInline("`a\nb`")).toEqual(["`a\nb`"]);
  });

  it("parses a hostile message near the size limit quickly", () => {
    const text = "*a ** b ~~ `".repeat(800).slice(0, 8192);
    const t0 = performance.now();
    parseInline(text);
    expect(performance.now() - t0).toBeLessThan(200);
  });

  it("keeps a hidden character marked, inside bold too", () => {
    show("read **report‮fdp.exe** now");
    expect(host.querySelector("strong")!.textContent).toBe("report⟨U+202E⟩fdp.exe");
    expect(host.textContent).not.toContain("‮");
  });
});
