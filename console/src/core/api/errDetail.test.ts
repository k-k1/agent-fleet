// The errDetail contract. A generic code such as `*_failed` only produces the i18n boilerplate,
// so dropping the cause the server returned (message) removes the only on-screen clue to a
// failure that reproduces on the user's machine alone — agent-memory import showed nothing but
// "import failed" and hid the reason.
import { beforeAll, describe, expect, it, vi } from "vitest";

// client.ts binds window.fetch and reads document.baseURI at import time, so stub first.
const values = new Map<string, string>();
vi.stubGlobal("localStorage", {
  getItem: (key: string) => values.get(key) ?? null,
  setItem: (key: string, value: string) => values.set(key, value),
  removeItem: (key: string) => values.delete(key),
});
vi.stubGlobal("sessionStorage", {
  getItem: () => null,
  setItem: () => {},
  removeItem: () => {},
});
vi.stubGlobal("document", { baseURI: "http://localhost/" });
vi.stubGlobal("window", { fetch: vi.fn(), addEventListener: () => {}, removeEventListener: () => {} });

let client: typeof import("./client.ts");

beforeAll(async () => {
  client = await import("./client.ts");
});

describe("errText for Go-built error codes", () => {
  it("words interaction_not_pending from the catalogue, not the server's English message", () => {
    const text = client.errText({ code: "interaction_not_pending", message: "interaction x is not pending" });
    expect(text).not.toContain("is not pending");
    expect(text).not.toBe("");
  });
});

describe("errText for a prompt left in the box", () => {
  it("uses the model-load line when the Agent's message carries that reason", () => {
    const plain = client.errText({ code: "prompt_left_in_box", message: "the CLI did not take the prompt" });
    const failed = client.errText({
      code: "prompt_left_in_box",
      message: "the CLI did not take the prompt / Copilot also cannot load its models, so check its sign-in",
    });
    expect(plain).toBe(client.errText({ code: "prompt_left_in_box" }));
    // Alone: after the plain line, "clear it there" would be read before "copy".
    expect(failed).toBe(client.errText({ code: "prompt_left_in_box_model_failed" }));
    expect(failed).not.toBe(plain);
  });

  it("does not add it under another code", () => {
    const text = client.errText({ code: "session_starting", message: "Copilot also cannot load its models" });
    expect(text).toBe(client.errText({ code: "session_starting" }));
  });
});

describe("errDetail", () => {
  it("appends the server's message even for a code that has a translation", () => {
    const head = client.errText({ code: "memory_import_failed" });
    const got = client.errDetail({
      code: "memory_import_failed",
      message: "apply claude/projects/-x: mkdir /var/lib/af/claude/projects/-x: no such file or directory",
    });
    expect(got.startsWith(head + ": ")).toBe(true);
    expect(got).toContain("no such file or directory");
  });

  it("returns the boilerplate alone when there is no message, with no separator", () => {
    const got = client.errDetail({ code: "memory_import_failed" });
    expect(got).toBe(client.errText({ code: "memory_import_failed" }));
    expect(got.endsWith(":")).toBe(false);
  });

  it("matches errText for an untranslated code, which already shows the message verbatim", () => {
    const e = { code: "no_such_code_zzz", message: "boom" };
    expect(client.errDetail(e)).toBe(client.errText(e));
  });

  it("passes a plain string through unchanged", () => {
    expect(client.errDetail("plain")).toBe("plain");
  });

  // The refusal of a start whose CLI did not install carries its own localized sentence; the
  // server's English message after it would say the same thing twice.
  it("shows the localized cli_install text alone", () => {
    const e = { code: "cli_install_no_space", message: "codex could not be installed when this workspace started because the home disk is full." };
    const got = client.errDetail(e);
    expect(got).toBe(client.errText(e));
    expect(got).not.toContain("codex could not");
    expect(got.length).toBeGreaterThan(20);
  });

  it("shows the localized unsupported-version text alone", () => {
    const e = { code: "agent_unsupported_version", message: "opencode 1.14.0 には対応していません。… / opencode 1.14.0 is not supported. …" };
    const got = client.errDetail(e);
    expect(got).toBe(client.errText(e));
    expect(got).not.toContain("1.14.0");
    expect(got.length).toBeGreaterThan(20);
  });

  it("shows the localized codex-releasing text alone", () => {
    const e = { code: "codex_releasing", message: "codex がまだこの会話を手放していません / codex has not let go of this conversation yet" };
    const got = client.errDetail(e);
    expect(got).toBe(client.errText(e));
    expect(got).not.toContain(" / ");
    expect(got.length).toBeGreaterThan(20);
  });

  it.each(["codex_stop_first", "driver_switching", "driver_unavailable", "driver_unsupported", "busy_switch"])(
    "shows the localized %s text alone",
    (code) => {
      const e = { code, message: "日本語のメッセージ / English message" };
      const got = client.errDetail(e);
      expect(got).toBe(client.errText(e));
      expect(got).not.toContain(" / ");
      expect(got.length).toBeGreaterThan(20);
    },
  );
});

describe("errDetail hint for copilot's model-not-available refusal", () => {
  const e = { code: "runtime_failed", message: 'Model "claude-haiku-5.5" is not available' };

  it("appends the plan hint after the server's message", () => {
    const got = client.errDetail(e);
    expect(got).toContain('Model "claude-haiku-5.5" is not available');
    expect(got).toContain("Auto");
  });

  it("leaves other runtime_failed messages alone", () => {
    const got = client.errDetail({ code: "runtime_failed", message: "spawn failed" });
    expect(got).not.toContain("Auto");
  });

  it.each(["engine_register_failed", "model_unavailable", "internal"])("does not add the hint under code %s", (code) => {
    const got = client.errDetail({ code, message: e.message });
    expect(got).not.toContain("Auto");
  });
});
