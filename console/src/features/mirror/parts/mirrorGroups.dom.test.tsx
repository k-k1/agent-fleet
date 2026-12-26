// Runs in the dom project only because the module graph touches localStorage at import.
import { describe, expect, it } from "vitest";
import { splitPastedImages } from "../../../lib/pastedImages.ts";
import { queueEntries } from "../stopQueue.ts";
import { STUDIO_SIGNAL_PREFIX, STUDIO_SIGNAL_SUFFIX } from "../transcript/model.ts";
import { groupWithQueue } from "./mirrorGroups.ts";
import { newMessageID } from "../pendingEcho.ts";

const path = (n: number) => `/home/dev/.cache/agent-fleet/pasted/k/paste-${n}.png`;
const echoText = (n: number) => `look Open the following file(s) with the Read tool: ${path(n)}`;
// What claude's queue holds for the same send: the Agent typed the path in backticks.
const typedText = (n: number) => `look Open the following file(s) with the Read tool: \`${path(n)}\``;

describe("groupWithQueue pairs an echo with its queue entry", () => {
  it("matches a queue entry whose attachment paths claude received in backticks", () => {
    const g = groupWithQueue([], [{ id: 1, text: echoText(1), sinceIdx: 0 }], queueEntries(null, [typedText(1)]));
    expect(g).toHaveLength(1);
    expect(g[0].folded).toBe(1);
    expect(g[0].queued).toBe(true);
    expect(splitPastedImages(g[0].text)).toEqual({ text: "look", images: ["paste-1.png"], files: [] });
  });

  it("matches a queue entry that carries the image studio signal line", () => {
    const signal = `${STUDIO_SIGNAL_PREFIX}x ${STUDIO_SIGNAL_SUFFIX}`;
    // No attachment: with one, the instruction cut in splitPastedImages would drop the line anyway.
    const g = groupWithQueue([], [{ id: 1, text: "draw a cat", sinceIdx: 0 }], queueEntries(null, ["draw a cat\n" + signal]));
    expect(g).toHaveLength(1);
    expect(g[0].folded).toBe(1);
  });

  it("does not pair prompts with the same words but different attachments", () => {
    const g = groupWithQueue([], [{ id: 1, text: echoText(1), sinceIdx: 0 }], queueEntries(null, [typedText(2)]));
    const images = g.flatMap((b) => splitPastedImages(b.text).images);
    expect(images.sort()).toEqual(["paste-1.png", "paste-2.png"]);
  });

  it("does not pair prompts whose words differ after an instruction wording they quote", () => {
    const att = (lang: string) =>
      `Translate "Look at the following file(s):" into ${lang}. Open the following file(s) with the Read tool: ${path(1)}`;
    const quoted = (lang: string) => att(lang).replace(path(1), `\`${path(1)}\``);
    const g = groupWithQueue([], [{ id: 1, text: att("French"), sinceIdx: 0 }], queueEntries(null, [quoted("Japanese"), quoted("French")]));
    const texts = g.map((b) => b.text);
    expect(texts.some((t) => t.includes("Japanese"))).toBe(true);
    // The French echo took the French entry: one French text, not the echo plus a leftover row.
    expect(texts.join("\n").split("French").length - 1).toBe(1);
  });

  it("keeps a path the member backticked in their own words apart from the bare one", () => {
    const script = "/home/dev/.cache/agent-fleet/pasted/k/paste-2-check.sh";
    const bare = `Run this shell command:\necho ${script}`;
    const quoted = `Run this shell command:\necho \`${script}\``;
    const g = groupWithQueue([], [{ id: 1, text: bare, sinceIdx: 0 }], queueEntries(null, [quoted, bare]));
    const all = g.map((b) => b.text).join("\n");
    expect(all).toContain(quoted);
    expect(all.split(script).length - 1).toBe(2);
  });

  // claude queues the prompt without the invisible characters it strips (and the Agent types it
  // without the bidi controls claude would hold for), while the echo keeps what was sent.
  it("matches a claude queue entry without the invisible characters, attachment line included", () => {
    const sent = "look\u200e\u200b Open the following file(s) with the Read tool: " + path(1);
    const echo = { id: 1, text: sent, sinceIdx: 0, cleansInvisible: true };
    const g = groupWithQueue([], [echo], queueEntries(null, [typedText(1)]));
    expect(g).toHaveLength(1);
    expect(g[0].queued).toBe(true);
    expect(splitPastedImages(g[0].text).images).toEqual(["paste-1.png"]);
  });

  it("keeps invisible-only differences apart for an echo of another kind", () => {
    const g = groupWithQueue([], [{ id: 1, text: "a\u2028b", sinceIdx: 0 }], queueEntries(null, ["ab"]));
    // Unpaired, the queue entry gets its own row: its text shows next to the echo's.
    expect(g.map((b) => b.text).join("\n")).toContain("ab");
  });

  it("lets a later echo keep its exact entry from an earlier echo's lenient match", () => {
    const first = { id: 1, text: "x\u200by", sinceIdx: 0, cleansInvisible: true };
    const second = { id: 2, text: "xy", sinceIdx: 0, cleansInvisible: true };
    const g = groupWithQueue([], [first, second], queueEntries(null, ["xy"]));
    // "xy" pairs with the second echo, which is drawn at its queue place, ahead of the unpaired
    // first one; the first taking it would draw "x\u200by" first.
    expect(g.map((b) => b.text).join("\n")).toBe("xy\n\nx\u200by");
  });

  it("pairs a claude echo with the exact entry before one that differs only in invisible characters", () => {
    const echo = { id: 1, text: "x\u200by", sinceIdx: 0, cleansInvisible: true };
    const g = groupWithQueue([], [echo], queueEntries(null, ["xy", "x\u200by"]));
    // The echo takes its exact copy (second in the queue), so "xy" keeps its own row ahead of
    // it; taking "xy" instead would leave the exact copy as a second "x\u200by".
    expect(g.map((b) => b.text).join("\n")).toBe("xy\n\nx\u200by");
  });
});

describe("attachments beside the text (Managed)", () => {
  const item = (id: string, n: number, text = "look") => ({ id, text, attachments: [path(n)], state: "queued" as const });
  const shown = (g: ReturnType<typeof groupWithQueue>) => g.map((b) => splitPastedImages(b.text));

  it("draws them on a waiting input that has no text", () => {
    const echo = { id: 1, text: "", sinceIdx: 0, attachmentPaths: [path(1)] };
    for (const g of [
      groupWithQueue([], [echo], []),
      groupWithQueue([], [{ ...echo, resend: { prompt: "" } }], []),
      groupWithQueue([], [], queueEntries([item("q", 1, "")], [])),
    ]) {
      expect(shown(g)).toEqual([{ text: "", images: ["paste-1.png"], files: [] }]);
    }
  });

  it("tells two waiting inputs with the same text apart by their id", () => {
    const [a, b] = [newMessageID(), newMessageID()];
    const echo = { id: 1, text: "look", sinceIdx: 0, attachmentPaths: [path(2)], messageID: b };
    const g = groupWithQueue([], [echo], queueEntries([item(a, 1), item(b, 2)], []));
    expect(g.map((x) => [x.queueId, splitPastedImages(x.text).images])).toEqual([
      [a, ["paste-1.png"]],
      [b, ["paste-2.png"]],
    ]);
  });

  it("pairs the launch echo, which holds the composed prompt, with its entry", () => {
    const echo = { id: 1, text: echoText(1), sinceIdx: -1, launch: true };
    const g = groupWithQueue([], [echo], queueEntries([item("af_1", 1)], []));
    expect(g).toHaveLength(1);
    expect(g[0].queued).toBe(true);
  });
});
