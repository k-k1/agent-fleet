import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";

export default function (pi) {
  const snapshot = JSON.parse(
    readFileSync(join(process.env.PI_CODING_AGENT_DIR, "af-instructions.json"), "utf8"),
  );
  pi.registerCommand("af-instructions-ready", { handler: async () => {} });
  const digest = (text) => createHash("sha256").update(text).digest("hex");
  let originalSkill;
  pi.on("input", (event) => {
    originalSkill = event.source === "rpc" && event.text.startsWith("/skill:") ? event.text : undefined;
  });
  pi.on("before_agent_start", (event) => {
    const original = originalSkill;
    originalSkill = undefined;
    if (event.messageType === "user" && original !== undefined && original !== event.prompt) {
      // An expanded prompt is confirmed only when its matching user row is also durable.
      pi.appendEntry("af-skill-input", { original: digest(original), expanded: digest(event.prompt) });
    }
  });
  pi.on("context_with_system", (event) => {
    const [first, ...rest] = event.messages;
    if (first?.role !== "system") return;
    const memory = snapshot.memoryTool && pi.getActiveTools().includes(snapshot.memoryTool);
    const document = memory ? [snapshot.document, snapshot.memory].filter(Boolean).join("\n") : snapshot.document;
    if (!document) return;
    // Only extend the request. Native JSONL retains the CLI's prompt and tool history.
    return {
      messages: [{ ...first, sections: { ...first.sections, afManagedInstructions: document } }, ...rest],
    };
  });
}
