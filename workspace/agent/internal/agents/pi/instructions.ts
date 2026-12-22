import { readFileSync } from "node:fs";
import { join } from "node:path";

export default function (pi) {
  const snapshot = JSON.parse(
    readFileSync(join(process.env.PI_CODING_AGENT_DIR, "af-instructions.json"), "utf8"),
  );
  pi.registerCommand("af-instructions-ready", { handler: async () => {} });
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
