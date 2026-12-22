export default function (pi) {
  pi.registerCommand("af-approval-ready", { handler: async () => {} });
  pi.on("tool_call", async (event, ctx) => {
    const approved = ctx.hasUI && await ctx.ui.confirm(
      "AF tool approval", JSON.stringify({ tool: event.toolName, input: event.input }),
      { signal: ctx.signal },
    );
    if (!approved || ctx.signal?.aborted) {
      return { block: true, reason: "Tool permission denied" };
    }
  });
}
