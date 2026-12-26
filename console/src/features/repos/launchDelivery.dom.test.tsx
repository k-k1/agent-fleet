// Runs in the dom project only because the module graph touches localStorage at import.
import { afterEach, describe, expect, it, vi } from "vitest";

const apiJSON = vi.fn(async (..._args: unknown[]) => ({ sent: "s1" }));
vi.mock("../../core/api/client.ts", async (orig) => ({ ...(await orig<object>()), apiJSON }));
const { deliverLaunchPrompt } = await import("./launchDelivery.ts");

const path = "/home/dev/.cache/agent-fleet/pasted/s1/paste-1.png";
const files = [{ file: new File(["x"], "a.png"), path }];
const deliver = async (kind: string, managed: boolean, prompt = "look") => {
  const result = await deliverLaunchPrompt("s1", kind, prompt, files, vi.fn(), undefined, managed);
  const [url, , body] = apiJSON.mock.calls.at(-1)!;
  return { result, url, body };
};

afterEach(() => apiJSON.mockClear());

describe("deliverLaunchPrompt", () => {
  it("hands a Managed session the files beside the text", async () => {
    const { result, url, body } = await deliver("pi", true);
    expect(url).toBe("api/sessions/s1/turn");
    expect(body).toEqual({ op: "start", prompt: "look", attachments: [path], first_instruction: true });
    // The mirror's echo still shows the files: the seed is the composed prompt.
    expect(result).toEqual({ ok: true, seed: `look Look at the following file(s): ${path}` });
  });

  it("writes the paths into the prompt for Terminal, and for a kind without imagePaste", async () => {
    for (const [kind, managed] of [["claude", false], ["codex", false], ["cursor", true]] as const) {
      const { url, body } = await deliver(kind, managed);
      expect(url).toBe("api/sessions/s1/input");
      expect(body).toMatchObject({ when_ready: true });
      expect((body as { prompt: string }).prompt).toContain(path);
    }
  });
});
