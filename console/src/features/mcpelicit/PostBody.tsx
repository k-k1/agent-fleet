import { Fragment, createElement, type ReactNode } from "react";
import { visible } from "./format.ts";

// The tags the Agent writes a post with (teamsx/markdown.go), and the attributes it gives them.
const TAGS = new Set(
  "p br h1 h2 h3 ul ol li pre blockquote hr table tr th td strong em s code a tbody".split(" "),
);
const VOID = new Set(["br", "hr"]);

// A post nested deeper than the Agent allows is not one it wrote.
const MAX_DEPTH = 60;

class Unknown extends Error {}

function draw(node: Node, key: number, depth: number): ReactNode {
  if (node.nodeType === Node.TEXT_NODE) return visible(node.nodeValue ?? "");
  const tag = node.nodeName.toLowerCase();
  if (!(node instanceof Element) || !TAGS.has(tag) || depth > MAX_DEPTH) throw new Unknown();
  if (VOID.has(tag)) return createElement(tag, { key });
  const inside = [...node.childNodes].map((c, i) => draw(c, i, depth + 1));
  if (tag === "ol") return createElement(tag, { key, start: Number(node.getAttribute("start") ?? 1) }, inside);
  if (tag !== "a") return createElement(tag, { key }, inside);
  // Not a link here: the card is for reading what is sent. The address shows when the words hide it.
  const to = node.getAttribute("href") ?? "";
  return (
    <Fragment key={key}>
      <span className="teams-post-link">{inside}</span>
      {node.textContent === to ? null : <span className="teams-post-href"> ({visible(to)})</span>}
    </Fragment>
  );
}

/** PostBody draws the HTML of a post as Teams will show it, from known tags only and with hidden
 *  characters marked. HTML with anything else in it is shown as its source. */
export function PostBody({ html }: { html: string }) {
  let body: ReactNode;
  try {
    // A template's content is a document of its own: nothing in it runs or loads.
    const t = document.createElement("template");
    t.innerHTML = html;
    body = [...t.content.childNodes].map((n, i) => draw(n, i, 0));
  } catch (e) {
    if (!(e instanceof Unknown)) throw e;
    return <pre className="mcp-elicit-args">{visible(html)}</pre>;
  }
  return <div className="mcp-elicit-args teams-post-body">{body}</div>;
}
