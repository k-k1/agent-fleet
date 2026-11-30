// The server's message on the confirmation card draws its bold and code and nothing else
// (#5554): every other character reaches the screen as the server wrote it.
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { MessageText, parseInline, rebuild, type InlineNode } from "./MessageText.tsx";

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
  });

  it("draws Japanese bold without spaces, next to any punctuation", () => {
    show(`このエージェントは **someone@example.com** から**3 件の外部アイテム**（**"定例"**、**"夕会"**）を読み取ります。あ**「強調」**です`);
    expect([...host.querySelectorAll("strong")].map((s) => s.textContent)).toEqual([
      "someone@example.com",
      "3 件の外部アイテム",
      `"定例"`,
      `"夕会"`,
      "「強調」",
    ]);
  });

  it("draws code, and bold around code", () => {
    show("open **the `reports` folder** and ` a  b `");
    expect(host.querySelector("strong > code")!.textContent).toBe("reports");
    expect(host.querySelectorAll("code")[1].textContent).toBe(" a  b ");
    expect(host.textContent).toBe("open the reports folder and  a  b ");
  });

  it("draws no italic, strikethrough, link, image or HTML", () => {
    const text = "an *italic* word, ~~gone~~, <b>now</b>, Include *.pdf,*.docx";
    show(text);
    expect(host.querySelector("em, del, b, a, img")).toBeNull();
    expect(host.textContent).toBe(text);
  });

  it("shows a line with a URL or link syntax whole", () => {
    for (const text of [
      "Read https://example.org/report~~draft~~final and **this**",
      "Open app+://example.org/report-**draft**?view=files",
      "[**Q1 [draft] summary**](https://example.org/report)",
      "see [**Title**][ref] and `x`",
      "<mailto:**a**@example.com> **b**",
      "[ref]: notes/**b**",
      "`[report](notes.md)` **x**",
    ]) {
      show(text);
      expect(host.querySelector("strong, code, a")).toBeNull();
      expect(host.textContent).toBe(text);
    }
    // Only that line: the next one still draws.
    show("see https://example.org/**a**\n**b**");
    expect([...host.querySelectorAll("strong")].map((s) => s.textContent)).toEqual(["b"]);
  });

  it("takes ```x``` on one line as text, not a fence", () => {
    show("```example```\n**Review the next step.**");
    expect(host.querySelector("strong")!.textContent).toBe("Review the next step.");
    expect(host.textContent).toBe("```example```\nReview the next step.");
  });

  it("shows fences and block syntax as written", () => {
    const text = "# Allow\n- one\n> quote\n```js\nconst **example** = `1`;\n```\n~~~\n**x**\n~~~";
    show(text);
    expect(host.querySelector("h1, ul, li, blockquote, pre, strong, code")).toBeNull();
    expect(host.textContent).toBe(text);
  });

  it("keeps globs, paths, powers and intraword asterisks as written", () => {
    for (const text of ["Find files in src/**/test/**", "match C:\\**\\*.log", "2**10 and 3**4", "foo**bar**baz", "***x***", "** spaced **", "対象は 報告**.pdf,集計**.xlsx です。", "**.pdf and **.xlsx"]) {
      show(text);
      expect(host.querySelector("strong")).toBeNull();
      expect(host.textContent).toBe(text);
    }
  });

  it("keeps backslashes and line ends as written", () => {
    const text = "share \\\\fileserver\\share and C:\\Temp\\\nnext line ends in \\";
    show(text);
    expect(host.textContent).toBe(text);
  });

  it("never draws a run across a line end, whichever line end", () => {
    for (const nl of ["\n", "\r\n", "\r"]) {
      for (const d of ["**", "`"]) {
        const text = `${d}reports${nl}from November${d}`;
        expect(parseInline(text)).toEqual([text]);
      }
    }
  });

  it("gives back the message exactly when the delimiters are put back", () => {
    const samples = [
      "**a `b` c** and **d**\r\n`e`\rf",
      "```\n**x**\n```\n**y**",
      "a ``b`` c ``b` c",
      "*a* ~~b~~ **c**",
    ];
    const tags = (ns: InlineNode[]): string[] => ns.flatMap((x) => (typeof x === "string" ? [] : [x.tag, ...tags(x.children)]));
    for (const text of samples) expect(rebuild(parseInline(text))).toBe(text);
    expect(tags(parseInline(samples[0]))).toEqual(["strong", "code", "strong", "code"]);
    expect(tags(parseInline(samples[1]))).toEqual(["strong"]);
    expect(parseInline(samples[2])).toEqual([samples[2]]);
    expect(tags(parseInline(samples[3]))).toEqual(["strong"]);
  });

  it("parses a hostile message near the size limit quickly", () => {
    const t0 = performance.now();
    parseInline("*a ** b ~~ `".repeat(800).slice(0, 8192));
    parseInline("`x` ".repeat(2048));
    parseInline("[".repeat(8192));
    parseInline("**a ".repeat(2048));
    parseInline("a".repeat(8189) + "://");
    parseInline("a".repeat(8192));
    parseInline("abc ".repeat(2048));
    expect(performance.now() - t0).toBeLessThan(200);
  });

  it("keeps a hidden character marked, inside bold too", () => {
    show("read **report\u202efdp.exe** now");
    expect(host.querySelector("strong")!.textContent).toBe("report⟨U+202E⟩fdp.exe");
  });
});
