// The server's message on the confirmation card draws its inline emphasis and nothing else
// (#5554): a link, an image or HTML from the server stays the text it wrote.
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { MessageText } from "./MessageText.tsx";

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

  it("leaves block constructs as written", () => {
    const text = "# Allow\n- one\n> quote";
    show(text);
    expect(host.querySelector("h1, ul, li, blockquote")).toBeNull();
    expect(host.textContent).toBe(text);
  });

  it("keeps a hidden character marked, inside bold too", () => {
    show("read **report‮fdp.exe** now");
    expect(host.querySelector("strong")!.textContent).toBe("report⟨U+202E⟩fdp.exe");
    expect(host.textContent).not.toContain("‮");
  });
});
