// The transcript's Re-authenticate button must open Settings > Agents on the card of the agent
// that ran the session, not on the top of the list.
import { describe, it, expect, afterEach } from "vitest";
import { act } from "react";
import { createRoot } from "react-dom/client";
import { useTranscriptCaps } from "./useTranscriptCaps.ts";
import { useSettingsUI } from "../../settings/store.ts";
import { settingsDefaults } from "../../../lib/settings.ts";
import type { TranscriptCaps } from "../transcript/capabilities.ts";

const stub = () => new Proxy({ wiring: undefined, current: new Set() }, { get: (t, k) => (k in t ? (t as never)[k] : () => {}) });
// Values the memo depends on, the same across renders (stub() makes a new function on every read).
const STABLE_ACTIONS = { resendBlocked: undefined };
const STABLE_PLAN = { planSendBlocked: "" };

type ProbeProps = { kind: string; out: { caps?: TranscriptCaps }; meta?: object; pendingPlan?: string | null; stable?: boolean };

function Probe({ kind, out, meta = {}, pendingPlan = null, stable }: ProbeProps) {
  out.caps = useTranscriptCaps({
    session: "s1",
    sessionMeta: { kind, ...meta } as never,
    settings: settingsDefaults(),
    managed: true,
    readOnly: false,
    agentName: "x",
    st: { setLightbox() {}, rejectedPlansRef: { current: new Set() }, rejectedGen: 0, pendingPlan } as never,
    actions: (stable ? STABLE_ACTIONS : stub()) as never,
    plan: (stable ? STABLE_PLAN : stub()) as never,
    openForkAt: () => {},
    canForkAt: false,
    tts: { wiring: undefined } as never,
    marks: undefined as never,
    translate: undefined as never,
    maxSpend: 0,
  });
  return null;
}

afterEach(() => useSettingsUI.getState().closeSettings());

describe("useTranscriptCaps onReauth", () => {
  it.each(["claude", "codex", "opencode"])("targets the sign-in on the page of %s", (kind) => {
    const out: { caps?: TranscriptCaps } = {};
    const root = createRoot(document.createElement("div"));
    act(() => root.render(<Probe kind={kind} out={out} />));
    out.caps!.onReauth!();
    const s = useSettingsUI.getState();
    expect(s.settingsOpen).toBe(true);
    expect(s.settingsSection).toBe(kind);
    expect(s.settingsTarget).toBe(kind);
    act(() => root.unmount());
  });
});

// #5219: ticket links resolve against the session's working copy, so a space named like a
// repository resolves none, whatever its row's `repo` still says.
describe("useTranscriptCaps repo", () => {
  const capsFor = (meta: object) => {
    const out: { caps?: TranscriptCaps } = {};
    const root = createRoot(document.createElement("div"));
    act(() => root.render(<Probe kind="claude" out={out} meta={meta} />));
    act(() => root.unmount());
    return out.caps!;
  };
  it("is the working copy the stored place names, and none for a space or home", () => {
    expect(capsFor({ repo: "notes", place: { kind: "repo", id: "notes" } }).repo).toBe("notes");
    expect(capsFor({ repo: "notes", place: { kind: "space", id: "notes" } }).repo).toBeNull();
    expect(capsFor({ repo: "dev", place: { kind: "home" } }).repo).toBeNull();
    expect(capsFor({ repo: "notes" }).repo).toBe("notes");
  });
});

// #6871: a history card's comment button reads planSendRejects while its turn renders, and a turn
// renders again only when caps changes.
describe("useTranscriptCaps planSendRejects", () => {
  it("is a new capability object when the pending plan changes", () => {
    const out: { caps?: TranscriptCaps } = {};
    const root = createRoot(document.createElement("div"));
    act(() => root.render(<Probe kind="claude" out={out} stable />));
    const none = out.caps!;
    expect(none.planSendRejects!("# Plan")).toBe(false);
    act(() => root.render(<Probe kind="claude" out={out} stable pendingPlan="# Plan" />));
    expect(out.caps).not.toBe(none);
    expect(out.caps!.planSendRejects!("# Plan\n")).toBe(true);
    expect(out.caps!.planSendRejects!("# Other")).toBe(false);
    act(() => root.unmount());
  });
});
