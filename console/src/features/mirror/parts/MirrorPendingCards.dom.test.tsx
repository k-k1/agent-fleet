// Which route a pending question card takes, by kind and id. Pinned: an opencode question
// without an id (registry questionByIdOnly) sends no key at all — no menu keys and no Cancel,
// which on a Terminal card is an Escape — while one with an id answers and cancels through
// /respond, and a codex question without an id still drives its menu and cancels with Escape.
import { afterEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { MirrorPendingCards } from "./MirrorPendingCards.tsx";
import { ToastProvider } from "../../../ui/ToastProvider.tsx";
import { ConfirmProvider } from "../../../ui/ConfirmProvider.tsx";
import { t } from "../../../lib/i18n/index.ts";
import { setSetting } from "../../../lib/settings.ts";
import type { Question } from "../transcript/types.ts";

type Props = Parameters<typeof MirrorPendingCards>[0];

let root: Root | null = null;
let host: HTMLDivElement | null = null;

const noop = () => {};
// Every plan action is unused by a question card; a Proxy stands in for the whole set.
const plan = new Proxy({}, { get: () => noop }) as Props["plan"];

function render(
  kind: string,
  pending: Question[],
  opts: {
    pendingText?: string;
    questionInline?: boolean;
    busy?: boolean;
    turnBusy?: boolean;
    pendingPerm?: string;
    onOpenTerminal?: () => void;
    termState?: string;
    alive?: boolean;
    pendingPlan?: string;
    pendingApproval?: unknown;
    carried?: unknown;
    plan?: Props["plan"];
  } = {},
) {
  const actions = {
    sendKeys: vi.fn(() => Promise.resolve(true)),
    sendSeq: vi.fn(() => Promise.resolve(true)),
    sendInterrupt: vi.fn(() => Promise.resolve()),
    cancelQuestion: vi.fn(() => Promise.resolve()),
    sendApproval: vi.fn(),
    sendRespond: vi.fn(() => Promise.resolve(true)),
  };
  const st = {
    busy: opts.busy ?? false,
    turnBusy: opts.turnBusy ?? false,
    queuedCount: 0,
    pending,
    pendingText: opts.pendingText ?? "",
    liveMode: null,
    liveText: "",
    pendingPlan: opts.pendingPlan ?? null,
    pendingPerm: opts.pendingPerm ?? null,
    pendingApproval: opts.pendingApproval ?? null,
    termState: opts.termState ?? "",
    alive: opts.alive ?? true,
    carried: opts.carried ?? null,
    setCarried: noop,
    markRejected: noop,
    sending: false,
  };
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() =>
    root!.render(
      <ToastProvider><ConfirmProvider><MirrorPendingCards
        session={"s-" + kind}
        sessionMeta={{ name: "s-" + kind, kind } as Props["sessionMeta"]}
        managed={false}
        agentName={kind}
        toast={{} as Props["toast"]}
        translate={undefined as unknown as Props["translate"]}
        st={st as unknown as Props["st"]}
        actions={actions as unknown as Props["actions"]}
        plan={opts.plan ?? plan}
        questionInline={opts.questionInline}
        onOpenTerminal={opts.onOpenTerminal ?? noop}
      /></ConfirmProvider></ToastProvider>,
    ),
  );
  return actions;
}

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  localStorage.clear();
});

const Q = (id?: string): Question[] => [{ id, question: "どっち？", options: [{ label: "A" }, { label: "B" }] } as Question];
const opts = () => Array.from(document.querySelectorAll<HTMLButtonElement>(".mq-opt"));
const cancel = () => document.querySelector<HTMLButtonElement>(".mq-cancel");
const submit = () => document.querySelector<HTMLButtonElement>(".mq-submit");
const click = async (el: Element | null) => {
  await act(async () => (el as HTMLElement).click());
};

describe("MirrorPendingCards question routes", () => {
  it("prints the prose before the question, unless the question's own part was hidden inline", () => {
    render("codex", Q(), { pendingText: "ZZ-LEAD-PROSE" });
    expect(document.body.textContent).toContain("ZZ-LEAD-PROSE");
    act(() => root?.unmount());
    host?.remove();
    render("codex", Q(), { pendingText: "ZZ-LEAD-PROSE", questionInline: true });
    expect(document.body.textContent).not.toContain("ZZ-LEAD-PROSE");
    expect(opts()).toHaveLength(2);
  });

  it("opencode without an id: read-only, no Cancel, no keys", async () => {
    const a = render("opencode", Q());
    expect(opts().every((b) => b.disabled)).toBe(true);
    expect(submit()).toBeNull();
    expect(cancel()).toBeNull();
    expect(document.querySelector(".mq-terminal-hint")).not.toBeNull();
    await click(opts()[1]);
    expect(a.sendKeys).not.toHaveBeenCalled();
    expect(a.sendSeq).not.toHaveBeenCalled();
    expect(a.sendInterrupt).not.toHaveBeenCalled();
  });

  it("opencode with an id: answers and cancels through /respond", async () => {
    const a = render("opencode", Q("frm_1"));
    await click(opts()[1]);
    await click(submit());
    expect(a.sendRespond).toHaveBeenCalledWith("frm_1", [{ options: [1] }]);
    await click(cancel());
    expect(a.cancelQuestion).toHaveBeenCalledWith("frm_1");
    expect(a.sendKeys).not.toHaveBeenCalled();
    expect(a.sendSeq).not.toHaveBeenCalled();
    expect(a.sendInterrupt).not.toHaveBeenCalled();
  });

  it("codex without an id: drives its menu, Cancel is the Escape", async () => {
    const a = render("codex", Q());
    await click(opts()[1]);
    await click(submit());
    expect(a.sendSeq).toHaveBeenCalledWith([{ k: "Down" }, { k: "Enter" }]);
    await click(cancel());
    expect(a.sendInterrupt).toHaveBeenCalledTimes(1);
  });
});

// Background work alone is not a turn: the typing row's stop is an Esc, which never ends a
// background shell, so it must not be offered for one (#3279).
describe("MirrorPendingCards typing row", () => {
  it("shows for a running turn", () => {
    render("claude", null as unknown as Question[], { busy: true, turnBusy: true });
    expect(document.querySelector(".mirror-typing")).not.toBeNull();
  });

  it("shows the session's cat, and the dots when the cat is off", () => {
    vi.stubGlobal("ImageData", class {});
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({ putImageData() {}, clearRect() {} } as never);
    vi.spyOn(HTMLCanvasElement.prototype, "toDataURL").mockReturnValue("data:image/png;base64,AA");
    try {
      render("claude", null as unknown as Question[], { busy: true, turnBusy: true });
      const row = document.querySelector(".mirror-typing")!;
      expect(row.querySelector(".nyan-track")).not.toBeNull();
      expect(row.querySelector(".typing-dots")).toBeNull();
      act(() => setSetting("nyanSpinner", false));
      expect(row.querySelector(".nyan-track")).toBeNull();
      expect(row.querySelectorAll(".typing-dots i")).toHaveLength(3);
      expect(row.querySelector(".codicon-loading")).toBeNull();
    } finally {
      // Before the setting goes back on: a cat mounted then would outlive the stubs below.
      act(() => root?.unmount());
      act(() => setSetting("nyanSpinner", true));
      vi.unstubAllGlobals();
      vi.restoreAllMocks();
    }
  });

  it("stays hidden while only background work runs", () => {
    render("claude", null as unknown as Question[], { busy: true, turnBusy: false });
    expect(document.querySelector(".mirror-typing")).toBeNull();
  });
});

describe("MirrorPendingCards permission card", () => {
  it("opens the terminal without sending a decision", async () => {
    const onOpenTerminal = vi.fn();
    const actions = render("claude", null as unknown as Question[], {
      pendingPerm: "Bash · ls",
      onOpenTerminal,
    });
    const buttons = Array.from(document.querySelectorAll<HTMLButtonElement>(".mt-perm button"));
    expect(buttons).toHaveLength(1);
    expect(buttons[0].textContent?.trim()).toBe(t("mirror.open_terminal"));
    await click(buttons[0]);
    expect(onOpenTerminal).toHaveBeenCalledOnce();
    expect(actions.sendKeys).not.toHaveBeenCalled();
    expect(actions.sendSeq).not.toHaveBeenCalled();
    expect(actions.sendRespond).not.toHaveBeenCalled();
    expect(actions.sendApproval).not.toHaveBeenCalled();
  });
});

// A screen of the CLI's own replaces the composer (terminalScreen.ts): a key sent from a card
// would answer that screen, so every control is off until it is gone.
describe("MirrorPendingCards while a terminal screen is up", () => {
  const all = (sel: string) => Array.from(document.querySelectorAll<HTMLElement>(sel));

  for (const termState of ["resume", "update", "connector_sign_in", "agy_setup"]) {
    it(`${termState}: the question card and the stop button send nothing`, async () => {
      const a = render("codex", Q(), { termState });
      const controls = [...opts(), submit()!, cancel()!];
      expect(controls.every((el) => el.matches(":disabled"))).toBe(true);
      for (const el of controls) await click(el as HTMLButtonElement);
      expect(a.sendSeq).not.toHaveBeenCalled();
      expect(a.sendKeys).not.toHaveBeenCalled();
      expect(a.sendInterrupt).not.toHaveBeenCalled();
    });
  }

  it("holds the stop button of a running turn", async () => {
    const a = render("claude", null as unknown as Question[], { termState: "connector_sign_in", turnBusy: true });
    const stop = document.querySelector<HTMLButtonElement>(".mirror-stop")!;
    expect(stop.matches(":disabled")).toBe(true);
    await click(stop);
    expect(a.sendInterrupt).not.toHaveBeenCalled();
  });

  it("holds the plan card", async () => {
    const decidePlan = vi.fn();
    const held = new Proxy({ decidePlan, planSendBlocked: "", rereview: null, reviewAuto: null, rereviewing: false }, {
      get: (o, k) => (k in o ? o[k as keyof typeof o] : noop),
    }) as unknown as Props["plan"];
    render("claude", null as unknown as Question[], { termState: "resume", pendingPlan: "# Plan", plan: held });
    const approve = document.querySelector<HTMLButtonElement>(".mt-plan-approve")!;
    expect(approve.matches(":disabled")).toBe(true);
    await click(approve);
    expect(decidePlan).not.toHaveBeenCalled();
  });

  it("holds the carried card", () => {
    render("claude", null as unknown as Question[], {
      termState: "resume",
      carried: { kind: "question", questions: Q() },
    });
    const controls = all(".mt-question button, .mt-question textarea");
    expect(controls.length).toBeGreaterThan(2);
    expect(controls.every((el) => el.matches(":disabled"))).toBe(true);
  });

  it("holds the approval card", async () => {
    const a = render("codex", null as unknown as Question[], {
      termState: "update",
      pendingApproval: { id: "ap1", request: { command: "ls" } },
    });
    const buttons = all(".mt-perm button");
    expect(buttons).toHaveLength(2);
    for (const el of buttons) await click(el as HTMLButtonElement);
    expect(a.sendApproval).not.toHaveBeenCalled();
  });

  it("leaves the permission card's way to the terminal open", async () => {
    const onOpenTerminal = vi.fn();
    render("claude", null as unknown as Question[], { termState: "resume", pendingPerm: "Bash", onOpenTerminal });
    await click(document.querySelector<HTMLButtonElement>(".mt-perm button"));
    expect(onOpenTerminal).toHaveBeenCalledOnce();
  });

  for (const [name, o] of [
    ["compacting", { termState: "compacting" }],
    ["a session that is not alive", { termState: "resume", alive: false }],
  ] as const) {
    it(`${name}: the card stays live`, async () => {
      const a = render("codex", Q(), o);
      await click(opts()[1]);
      await click(submit());
      expect(a.sendSeq).toHaveBeenCalledOnce();
    });
  }
});
