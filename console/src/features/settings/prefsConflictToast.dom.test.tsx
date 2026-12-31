import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const link = vi.hoisted(() => ({ fn: null as ((keys: string[]) => void) | null }));
vi.mock("../../lib/settings.ts", async (orig) => ({
  ...(await orig<typeof import("../../lib/settings.ts")>()),
  subscribePrefsConflict: (fn: (keys: string[]) => void) => {
    link.fn = fn;
    return () => void (link.fn = null);
  },
}));

import { t } from "../../lib/i18n/index.ts";
import { registerToastSink } from "../../ui/toast.ts";
import { wirePrefsConflictToast } from "./prefsConflictToast.ts";

const said: string[] = [];
let stop = () => {};
beforeEach(() => {
  said.length = 0;
  registerToastSink((m) => void said.push(String(m)));
  stop = wirePrefsConflictToast();
});
afterEach(() => {
  stop();
  registerToastSink(null);
});

describe("the notice of a change that was not saved", () => {
  it("names the setting, and the page for a key behind several", async () => {
    link.fn!(["wrap", "agentLaunchDefaults"]);
    await vi.waitFor(() => expect(said).toHaveLength(1));
    expect(said[0]).toContain(t("set.scope_agents"));
    expect(said[0]).not.toMatch(/agentLaunchDefaults|\{names\}|set\./);
  });

  it("counts what it does not name", async () => {
    link.fn!(["wrap", "minimap", "tabSize", "chatSize", "iconSet", "ttsUserDict"]);
    await vi.waitFor(() => expect(said).toHaveLength(1));
    expect(said[0]).toMatch(/\d/);
    expect(said[0]).not.toMatch(/\{n\}/);
  });

  it("stops with its wiring", () => {
    stop();
    expect(link.fn).toBeNull();
  });
});
