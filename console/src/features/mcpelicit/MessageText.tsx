import { Lexer, type Token } from "marked";
import type { ReactNode } from "react";
import { marked } from "../viewer/markdown.ts";
import { visible } from "./format.ts";

// The server's message on a confirmation card, with its inline emphasis drawn (#5554). Google
// writes "read **3 external items** from **someone@example.com**", and the asterisks shown raw
// bury the part that matters.
//
// The card is where a person approves what the server asks, so the server's text must never
// look like the Console's own text or controls: only bold, italic, strikethrough and inline code
// are drawn. A link, an image, raw HTML and every block construct (headings, lists, quotes) stay
// the literal text the server wrote. Nothing is set as HTML; every piece is a React text node,
// with hidden characters marked as everywhere else on the card. The Viewer's tokenizer is used
// so that emphasis next to Japanese punctuation reads the same as in the Viewer (a translated
// message keeps the markers).

function draw(tokens: Token[] | undefined, key: string): ReactNode[] {
  return (tokens ?? []).map((t, i) => {
    const k = `${key}.${i}`;
    switch (t.type) {
      case "strong":
        return <strong key={k}>{draw(t.tokens, k)}</strong>;
      case "em":
        return <em key={k}>{draw(t.tokens, k)}</em>;
      case "del":
        return <del key={k}>{draw(t.tokens, k)}</del>;
      case "codespan":
        return <code key={k}>{visible(t.text)}</code>;
      case "br":
        return "\n";
      case "escape":
        return visible(t.text);
      case "text":
        // A text token can carry inner tokens of its own.
        return t.tokens?.length ? draw(t.tokens, k) : visible(t.text);
      default:
        // Everything not drawn above (links, images, HTML) is the text the server wrote.
        return visible(t.raw);
    }
  });
}

/** MessageText is a server's message with its inline emphasis drawn and everything else as
 *  written. A message the tokenizer cannot read shows as plain text. */
export function MessageText({ text }: { text: string }) {
  let tokens: Token[];
  try {
    tokens = Lexer.lexInline(text, marked.defaults);
  } catch {
    return <>{visible(text)}</>;
  }
  return <>{draw(tokens, "m")}</>;
}
