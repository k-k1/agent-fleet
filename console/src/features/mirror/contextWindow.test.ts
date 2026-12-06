import { describe, it, expect } from "vitest";
import { agentWindow, contextWindow } from "./ContextBar.tsx";

// Regression test paired with contextWindowGuess() on the Go side
// (workspace/agent/session_usage.go). Reading claude-opus-5 as 200k came from enumerating the
// 1M models; the rule is now inverted (1M by default, only the 200k models enumerated), so this
// also pins that an unknown future model falls to 1M and a missing entry cannot bring the bug
// back. When adding a model, change both sides.
describe("contextWindow", () => {
  it("Claude defaults to 1M, including unknown future models", () => {
    for (const m of [
      "claude-opus-5",
      "claude-sonnet-5",
      "claude-opus-4-8",
      "claude-opus-4-7",
      "claude-opus-4-6",
      "claude-sonnet-4-6",
      "claude-fable-5",
      "claude-mythos-5",
      "anthropic/claude-sonnet-5", // provider-prefixed, as opencode reports it
      "claude-opus-9", // unknown future model
      "claude-haiku-5-5", // the haiku line is 1M from 5.5 on
      "claude-haiku-5.5", // dotted spelling (copilot)
      "anthropic/claude-haiku-5-5",
      "us.anthropic.claude-haiku-5-5", // Bedrock
      "claude-haiku-5-5@default", // Vertex
      "claude-haiku-6", // future haiku
    ]) {
      expect(contextWindow(m, 0), m).toBe(1000000);
    }
  });

  it("200k exceptions (generation 4-5 is not mistaken for 5)", () => {
    for (const m of [
      "claude-opus-4-5",
      "claude-sonnet-4-5-20250929",
      "claude-opus-4-1",
      "claude-opus-4-20250514", // id with a date suffix
      "claude-3-5-sonnet-20241022",
      "claude-3-7-sonnet",
      "claude-haiku-4-5-20251001",
      "claude-haiku-4-5",
      "claude-haiku-4.5",
      "claude-haiku-4",
      "anthropic/claude-haiku-4-5",
      "us.anthropic.claude-haiku-4-5-20251001-v1:0",
      "claude-haiku-4-5@20251001",
      "claude-3-haiku-20240307",
      "claude-3-5-haiku-20241022",
      "claude-haiku-3-5",
      "haiku", // bare alias: no generation to read, so the cautious 200k
    ]) {
      expect(contextWindow(m, 0), m).toBe(200000);
    }
  });

  it("GPT-5.x is 272k", () => {
    expect(contextWindow("gpt-5.1-codex", 0)).toBe(272000);
  });

  it("an unrecognised non-Claude model is 200k, raised to 1M once observed usage exceeds it", () => {
    expect(contextWindow("some-unknown-model", 0)).toBe(200000);
    expect(contextWindow("some-unknown-model", 250000)).toBe(1000000);
  });
});

// The mirror parses its reading from the transcript, which carries no window for claude; the
// Agent's reading of the same session holds the CLI's auto-compact point.
describe("agentWindow", () => {
  const log = { read: 150000, create: 40000, fresh: 10000, model: "claude-opus-5-5" };
  it("borrows the Agent's window for a transcript reading without one", () => {
    expect(agentWindow(log, { model: "claude-opus-5-5", window: 400000 })).toBe(400000);
    expect(agentWindow(log, { model: "claude-opus-5-5", window: 400000, compactAt: 400000 })).toBe(400000);
  });
  it("drops back to the point after a compaction the Agent has not read yet", () => {
    // The sessions list last saw 450K against 1M; the transcript already has the 200K turn.
    expect(agentWindow(log, { model: "claude-opus-5-5", window: 1000000, compactAt: 400000 })).toBe(400000);
  });
  it("steps through the point and a smaller model window, then the guess", () => {
    // CLAUDE_CODE_DISABLE_1M_CONTEXT with a 100K compaction point.
    const agent = { model: "claude-opus-5-5", window: 200000, compactAt: 100000, modelWindow: 200000 };
    const at = (used: number) => agentWindow({ read: used, create: 0, fresh: 0, model: "claude-opus-5-5" }, agent);
    expect(at(80000)).toBe(100000);
    expect(at(150000)).toBe(200000);
    expect(at(250000)).toBeUndefined();
  });
  it("grows past the point like the Agent does", () => {
    expect(agentWindow({ ...log, read: 420000 }, { model: "claude-opus-5-5", window: 400000, compactAt: 400000 })).toBeUndefined();
  });
  it("keeps a window the transcript recorded", () => {
    expect(agentWindow({ ...log, window: 258000 }, { window: 400000 })).toBe(258000);
  });
  it("drops a window the newer fill has passed", () => {
    expect(agentWindow({ ...log, read: 420000 }, { model: "claude-opus-5-5", window: 400000 })).toBeUndefined();
  });
  it("ignores another model's window and an absent one", () => {
    expect(agentWindow(log, { model: "claude-sonnet-5", window: 400000 })).toBeUndefined();
    expect(agentWindow(log, undefined)).toBeUndefined();
    expect(agentWindow(log, { model: "claude-opus-5-5" })).toBeUndefined();
  });
});
