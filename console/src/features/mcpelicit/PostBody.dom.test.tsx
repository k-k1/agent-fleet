import { afterEach, beforeEach, expect, it } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { PostBody } from "./PostBody.tsx";

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});
const show = (html: string) => act(async () => root.render(<PostBody html={html} />));

it("draws the tags the Agent writes, and no live link", async () => {
  await show(
    '<h1>a</h1><p>one<br><strong>two</strong> \u202Ex</p><ol start="3"><li>c</li></ol><table><tr><th>h</th></tr><tr><td>d</td></tr></table>' +
      '<p><a href="https://a.example/b">here</a> <a href="https://a.example/c">https://a.example/c</a></p>',
  );
  expect(host.querySelector("h1")?.textContent).toBe("a");
  expect(host.querySelector("p br")).not.toBeNull();
  expect(host.querySelector("ol")?.start).toBe(3);
  expect(host.querySelectorAll("tr").length).toBe(2);
  expect(host.querySelector("a")).toBeNull();
  expect(host.textContent).toContain("⟨U+202E⟩x");
  expect(host.textContent).toContain("here (https://a.example/b) https://a.example/c");
  expect(host.textContent).not.toContain("https://a.example/c (");
});

it("shows the source of anything else", async () => {
  for (const html of ['<p>x<img src="https://a.example/x"></p>', '<p><at id="0">x</at></p>', "<style>p{display:none}</style><p>x</p>", "<!-- x --><p>y</p>"]) {
    await show(html);
    expect(host.querySelector("img, at, style, p")).toBeNull();
    expect(host.textContent).toBe(html);
  }
});
