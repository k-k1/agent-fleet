// A key or usage change only reaches `opencode serve` through a new process, and taking that
// restart automatically cuts short whatever session is mid-turn. The card therefore says the
// change is not applied yet and offers the restart — so what has to hold is that the notice
// appears only when something really is pending, and that pressing it asks the Agent.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const apiJSON = vi.fn();
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
}));
const toast = vi.fn();
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));

const { OpencodeCard } = await import("./OpencodeCard.tsx");
const { t } = await import("../../../lib/i18n/index.ts");
const { setSettings, settingsDefaults } = await import("../../../lib/settings.ts");

// An unrestricted policy: every route opencode can run on is allowed.
const ALL_ROUTES = new Set([
  "anthropic-api", "openai-api", "openrouter-api", "gemini-api", "sakana-api", "custom-api",
  "opencode-account", "opencode-go", "opencode-zen", "af-engine-llm",
]);

let root: Root | null = null;
let host: HTMLDivElement | null = null;

// Both catalogues name the daemon in the button, so matching on it keeps the test off the
// locale the suite happens to run in.
const restartButton = () =>
  [...(host?.querySelectorAll("button") ?? [])].find((b) => (b.textContent || "").includes("opencode serve"));

async function mount(st: Record<string, unknown>, reload = () => {}) {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <OpencodeCard running st={st} reload={reload} allowed={ALL_ROUTES} />,
    );
  });
}

beforeEach(() => {
  api.mockImplementation(() => Promise.resolve({}));
  apiJSON.mockImplementation(() => Promise.resolve({}));
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  api.mockReset();
  apiJSON.mockReset();
  toast.mockReset();
});

describe("OpencodeCard restart notice", () => {
  it("stays quiet while the daemon is running what is stored", async () => {
    await mount({ connected: true, envs: ["OPENCODE_API_KEY"] });
    expect(restartButton()).toBeUndefined();
  });

  it("offers the restart when a change is waiting, and asks the Agent for it", async () => {
    const reload = vi.fn();
    await mount(
      {
        connected: true,
        envs: ["OPENCODE_API_KEY"],
        restart_required: { reasons: ["opencode provider key stored: OPENCODE_API_KEY"], since: "2026-09-17T22:00:00+09:00" },
      },
      reload,
    );

    const button = restartButton();
    expect(button).toBeTruthy();

    await act(async () => {
      button!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });

    expect(apiJSON).toHaveBeenCalledWith("api/connections/opencode/serve/restart", "POST", {});
    expect(reload).toHaveBeenCalled();
  });

  it("says so when the Agent could not replace the daemon", async () => {
    apiJSON.mockImplementationOnce(() =>
      Promise.resolve({ error: { code: "serve_not_owned", message: "not ours to signal" } }),
    );
    const reload = vi.fn();
    await mount(
      { connected: true, restart_required: { reasons: ["opencode usage changed: go → off"], since: "2026-09-17T22:00:00+09:00" } },
      reload,
    );

    await act(async () => {
      restartButton()!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });

    expect(toast).toHaveBeenCalled();
    // A failed restart applied nothing, so the notice must not be cleared by a reload that
    // would make it look applied.
    expect(reload).not.toHaveBeenCalled();
  });
});

// connected says only that the serve may start; launch_ready === false is the live serve
// reporting no model on the route's launch menu, which the card must not show as connected.
describe("OpencodeCard with no model to launch", () => {
  const pill = () => host?.querySelector(".p-status");
  const pillOn = () => !!pill()?.classList.contains("p-status--on");
  const serveButtons = () =>
    [...(host?.querySelectorAll("button") ?? [])].filter((b) => (b.textContent || "").includes("opencode serve"));
  const hint = () => (host?.textContent || "").includes("opencode serve");
  const rerender = async (st: Record<string, unknown>, reload = () => {}) => {
    await act(async () => {
      root!.render(<OpencodeCard running st={st} reload={reload} allowed={ALL_ROUTES} />);
    });
  };
  const click = async (b: HTMLButtonElement) => {
    await act(async () => {
      b.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
  };

  beforeEach(() => setSettings({ opencodeCatalog: "free" }));
  afterEach(() => {
    setSettings(settingsDefaults());
    vi.useRealTimers();
  });

  it("reads connected while the serve has a model, or nobody knows yet", async () => {
    await mount({ connected: true, usage: "free", envs: [], launch_ready: true });
    expect(pillOn()).toBe(true);
    expect(serveButtons()).toHaveLength(0);
    await rerender({ connected: true, usage: "free", envs: [] });
    expect(pillOn()).toBe(true);
    expect(serveButtons()).toHaveLength(0);
  });

  it("does not read connected when the serve has no model, and offers the restart", async () => {
    const reload = vi.fn();
    await mount({ connected: true, usage: "free", envs: [], launch_ready: false }, reload);
    expect(pillOn()).toBe(false);
    const buttons = serveButtons();
    expect(buttons).toHaveLength(1);
    await click(buttons[0]);
    expect(apiJSON).toHaveBeenCalledWith("api/connections/opencode/serve/restart", "POST", {});
    expect(reload).toHaveBeenCalled();
  });

  it("judges the answer only for the route it was given for", async () => {
    // The Agent answered for "own"; the member has since picked "free" here.
    await mount({ connected: true, usage: "own", envs: [], launch_ready: false });
    expect(pillOn()).toBe(true);
    expect(serveButtons()).toHaveLength(0);
  });

  it("does not light the pill from connected alone", async () => {
    // A stored key the policy hides is still counted by the Agent's connected: the card keeps
    // going by the keys and account it may show.
    setSettings({ opencodeCatalog: "go" });
    await mount({ connected: true, usage: "go", envs: [] });
    expect(pillOn()).toBe(false);
  });

  it("offers one restart button when a change is pending too", async () => {
    await mount({
      connected: true,
      usage: "free",
      envs: [],
      launch_ready: false,
      restart_required: { reasons: ["opencode usage changed: go → free"], since: "2026-09-17T22:00:00+09:00" },
    });
    expect(serveButtons()).toHaveLength(1);
  });

  it("says nothing about models while off, even before the Agent's answer catches up", async () => {
    setSettings({ opencodeCatalog: "off" });
    await mount({ connected: true, usage: "off", envs: [], launch_ready: false });
    expect(hint()).toBe(false);
  });

  const connGets = () => api.mock.calls.filter((c) => c[0] === "api/connections").length;
  const advance = async (ms: number) => {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(ms);
    });
  };

  it("asks again, GET /connections alone, for about half a minute while the listing is read", async () => {
    vi.useFakeTimers();
    const reload = vi.fn();
    await mount({ connected: true, usage: "free", envs: [], launch_ready_pending: true }, reload);
    // A first read slower than 10 s is still waited for.
    for (const wait of [2000, 4000, 8000]) await advance(wait);
    expect(connGets()).toBe(3);
    await rerender({ connected: true, usage: "free", envs: [], launch_ready: false }, reload);
    expect(serveButtons()).toHaveLength(1);
    // Nothing but the connections was asked again: reload also refetches the member catalogue.
    expect(reload).not.toHaveBeenCalled();
  });

  it("stops asking after the last wait", async () => {
    vi.useFakeTimers();
    await mount({ connected: true, usage: "free", envs: [], launch_ready_pending: true });
    for (const wait of [2000, 4000, 8000, 16000, 30000, 30000]) await advance(wait);
    expect(connGets()).toBe(4);
  });

  it("follows a route chosen after an earlier choice ran out of asks", async () => {
    vi.useFakeTimers();
    const oldAnswer = { connected: true, usage: "free", envs: [], launch_ready: true };
    await mount(oldAnswer);
    await click(host!.querySelector<HTMLButtonElement>('[data-route="go"]')!);
    // The save to "go" failed: every answer is still for "free", and the four asks run out.
    for (const wait of [2000, 4000, 8000, 16000]) {
      await advance(wait);
      await rerender({ ...oldAnswer });
    }
    expect(connGets()).toBe(4);
    await advance(30000);
    expect(connGets()).toBe(4);
    // Choosing "own" is followed afresh, and its answer shows the hint.
    await click(host!.querySelector<HTMLButtonElement>('[data-route="own"]')!);
    await advance(2000);
    expect(connGets()).toBe(5);
    await rerender({ connected: true, usage: "own", envs: [], launch_ready: false });
    expect(serveButtons()).toHaveLength(1);
  });

  it("asks at most twelve times in a row, even when the reason keeps changing", async () => {
    vi.useFakeTimers();
    const pending = { connected: true, usage: "free", envs: [], launch_ready_pending: true };
    const otherRoute = { connected: true, usage: "own", envs: [] };
    await mount(pending);
    for (let i = 0; i < 20; i++) {
      await advance(2000);
      await rerender(i % 2 === 0 ? otherRoute : pending);
    }
    expect(connGets()).toBe(12);
    // A new choice is followed afresh.
    await click(host!.querySelector<HTMLButtonElement>('[data-route="go"]')!);
    await advance(2000);
    expect(connGets()).toBe(13);
  });

  it("goes on after a failed request, without telling the page", async () => {
    vi.useFakeTimers();
    api.mockImplementation((path: string) =>
      Promise.resolve(path === "api/connections" ? { error: { code: "http_503", message: "down" } } : {}),
    );
    const reload = vi.fn();
    await mount({ connected: true, usage: "free", envs: [], launch_ready_pending: true }, reload);
    for (const wait of [2000, 4000]) await advance(wait);
    expect(connGets()).toBe(2);
    expect(reload).not.toHaveBeenCalled();
  });

  it("follows a restart until the new serve answers", async () => {
    vi.useFakeTimers();
    const reload = vi.fn();
    await mount({ connected: true, usage: "free", envs: [], launch_ready: false }, reload);
    await click(serveButtons()[0]);
    expect(reload).toHaveBeenCalled();
    // The old serve is gone and the new one is not live yet: no answer, and not pending either.
    await rerender({ connected: true, usage: "free", envs: [] }, reload);
    expect(serveButtons()).toHaveLength(0);
    await advance(2000);
    expect(connGets()).toBe(1);
    await rerender({ connected: true, usage: "free", envs: [], launch_ready_pending: true }, reload);
    await advance(2000);
    expect(connGets()).toBe(2);
    await rerender({ connected: true, usage: "free", envs: [], launch_ready: false }, reload);
    expect(serveButtons()).toHaveLength(1);
  });

  it("still reads the listing when the serve goes live only at the restart's last ask", async () => {
    vi.useFakeTimers();
    const reload = vi.fn();
    await mount({ connected: true, usage: "free", envs: [], launch_ready: false }, reload);
    await click(serveButtons()[0]);
    await rerender({ connected: true, usage: "free", envs: [] }, reload);
    for (const wait of [2000, 4000, 8000]) {
      await advance(wait);
      await rerender({ connected: true, usage: "free", envs: [] }, reload);
    }
    await advance(16000);
    expect(connGets()).toBe(4);
    // The fourth answer: the serve is live now and its listing is being read.
    await rerender({ connected: true, usage: "free", envs: [], launch_ready_pending: true }, reload);
    await advance(2000);
    expect(connGets()).toBe(5);
    await rerender({ connected: true, usage: "free", envs: [], launch_ready: false }, reload);
    expect(serveButtons()).toHaveLength(1);
  });

  it("does not spend the listing's asks while the restarted serve is still starting", async () => {
    vi.useFakeTimers();
    const reload = vi.fn();
    const busy = { connected: true, usage: "free", envs: [], launch_ready_busy: true };
    await mount({ connected: true, usage: "free", envs: [], launch_ready: false }, reload);
    await click(serveButtons()[0]);
    await rerender({ ...busy }, reload);
    for (const wait of [2000, 4000, 8000]) {
      await advance(wait);
      await rerender({ ...busy }, reload);
    }
    await advance(16000);
    expect(connGets()).toBe(4);
    // The fourth answer: the serve is live and its listing is being read now.
    await rerender({ connected: true, usage: "free", envs: [], launch_ready_pending: true }, reload);
    await advance(2000);
    expect(connGets()).toBe(5);
    await rerender({ connected: true, usage: "free", envs: [], launch_ready: false }, reload);
    expect(serveButtons()).toHaveLength(1);
  });

  it("asks for the new route's answer, however long its save takes", async () => {
    vi.useFakeTimers();
    await mount({ connected: true, usage: "free", envs: [], launch_ready: true });
    const own = host!.querySelector<HTMLButtonElement>('[data-route="own"]');
    expect(own).toBeTruthy();
    await click(own!);
    // The Agent still answers for "free" (the save has not landed): ask again.
    await advance(2000);
    expect(connGets()).toBe(1);
    await rerender({ connected: true, usage: "free", envs: [], launch_ready: true });
    await advance(4000);
    expect(connGets()).toBe(2);
    // The answer for "own": the serve may start, and has no model on it.
    await rerender({ connected: true, usage: "own", envs: [], launch_ready: false });
    expect(serveButtons()).toHaveLength(1);
    for (const wait of [30000, 30000]) await advance(wait);
    expect(connGets()).toBe(2);
  });

  it("can be pressed again after a request that got no answer", async () => {
    apiJSON.mockImplementationOnce(() => Promise.reject(new Error("network down")));
    await mount({ connected: true, usage: "free", envs: [], launch_ready: false });
    await click(serveButtons()[0]);
    expect(toast).toHaveBeenCalled();
    expect(serveButtons()[0].disabled).toBe(false);
    await click(serveButtons()[0]);
    expect(apiJSON).toHaveBeenCalledTimes(2);
  });

  it("sends one restart while one is out, whichever row offers the button", async () => {
    let finish: (v: unknown) => void = () => {};
    apiJSON.mockImplementationOnce(() => new Promise((r) => (finish = r)));
    const st = { connected: true, usage: "free", envs: [], launch_ready: false };
    await mount(st);
    await click(serveButtons()[0]);
    // A change saved during the drain swaps in the pending row and its own button.
    await rerender({ ...st, restart_required: { reasons: ["key stored: A"], since: "2026-09-17T22:00:00+09:00" } });
    const [b] = serveButtons();
    expect(b.disabled).toBe(true);
    await click(b);
    expect(apiJSON).toHaveBeenCalledTimes(1);
    await act(async () => finish({}));
  });
});

// On "own" the keys are on the provider cards, so the page hands them over as props (#6010).
describe("OpencodeCard pill on the own route", () => {
  const pillOn = () => !!host?.querySelector(".p-status")?.classList.contains("p-status--on");
  const mountOwn = async ({ custom, ...props }: { directKeys?: string[]; engine?: boolean; custom?: boolean }) => {
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => {
      root!.render(
        <OpencodeCard
          running
          st={{ connected: true, usage: "own", envs: ["OPENCODE_API_KEY"], launch_ready: true, custom_servable: custom }}
          reload={() => {}}
          allowed={ALL_ROUTES}
          {...props}
        />,
      );
    });
  };
  beforeEach(() => setSettings({ opencodeCatalog: "own" }));
  afterEach(() => setSettings(settingsDefaults()));

  it("reads connected with an allowed direct key", async () => {
    await mountOwn({ directKeys: ["ANTHROPIC_API_KEY"] });
    expect(pillOn()).toBe(true);
  });
  it("reads connected on an engine", async () => {
    await mountOwn({ engine: true });
    expect(pillOn()).toBe(true);
  });
  it("reads connected on the approved custom endpoint alone", async () => {
    await mountOwn({ custom: true });
    expect(pillOn()).toBe(true);
  });
  // connected is true in both: it also counts keys the policy hides from the page.
  it("does not read connected on the opencode.ai key alone", async () => {
    await mountOwn({ custom: false });
    expect(pillOn()).toBe(false);
  });
  it("does not read connected when the Agent does not send custom_servable", async () => {
    await mountOwn({});
    expect(pillOn()).toBe(false);
  });
});

// The sign-in finishes in another tab; the card must notice without a modal reopen.
describe("OpencodeCard account sign-in wait", () => {
  const startFlow = async (reload: () => void) => {
    api.mockImplementation((path: string) =>
      Promise.resolve(path.endsWith("/oauth/start") ? { url: "https://x.test/device?user_code=AAAA-BBBB", flow_id: "f1", user_code: "AAAA-BBBB" } : {}),
    );
    setSettings({ ...settingsDefaults, opencodeCatalog: "zen" });
    await mount({}, reload);
    const signIn = [...host!.querySelectorAll<HTMLButtonElement>("button.p-opt")].find((b) =>
      b.textContent?.includes(t("agents.oc_account_connect")),
    )!;
    await act(async () => signIn.click());
  };
  const polls = () => apiJSON.mock.calls.filter((c) => c[0] === "api/connections/opencode/oauth/poll").length;

  it("polls at once when the window regains focus, and ends the wait on connected", async () => {
    const reload = vi.fn();
    apiJSON.mockImplementation(() => Promise.resolve({ status: "pending", connected: false }));
    await startFlow(reload);
    expect(host!.textContent).toContain(t("git.oauth_waiting"));
    apiJSON.mockImplementation(() => Promise.resolve({ status: "complete", connected: true }));
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    expect(polls()).toBe(1);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(host!.textContent).not.toContain(t("git.oauth_waiting"));
  });

  it("says so after repeated poll failures instead of waiting silently", async () => {
    apiJSON.mockImplementation(() => Promise.resolve({ error: { code: "oauth_poll_failed", message: "x" } }));
    await startFlow(() => {});
    for (let i = 0; i < 4; i++) {
      await act(async () => {
        window.dispatchEvent(new Event("focus"));
      });
    }
    expect(host!.textContent).toContain(t("agents.oc_account_poll_error"));
  });

  it("shares one request between overlapping focus events", async () => {
    let release: (v: unknown) => void = () => {};
    apiJSON.mockImplementation(() => new Promise((r) => (release = r)));
    await startFlow(() => {});
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
      document.dispatchEvent(new Event("visibilitychange"));
      window.dispatchEvent(new Event("focus"));
    });
    expect(polls()).toBe(1);
    await act(async () => release({ status: "pending" }));
  });

  it("ignores a response that lands after the attempt was cancelled", async () => {
    const reload = vi.fn();
    // Only the poll hangs; the cancel call that follows must not replace its resolver.
    let release: (v: unknown) => void = () => {};
    apiJSON.mockImplementationOnce(() => new Promise((r) => (release = r)));
    await startFlow(reload);
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    const cancel = [...host!.querySelectorAll("button")].find((b) => b.textContent === t("common.cancel"))!;
    await act(async () => cancel.click());
    await act(async () => release({ status: "complete", connected: true }));
    expect(reload).not.toHaveBeenCalled();
  });

  it("expires an attempt whose poll lands past the deadline,", async () => {
    vi.useFakeTimers();
    try {
      let release: (v: unknown) => void = () => {};
      apiJSON.mockImplementationOnce(() => new Promise((r) => (release = r)));
      await startFlow(() => {});
      await act(async () => {
        window.dispatchEvent(new Event("focus"));
      });
      await act(async () => {
        vi.setSystemTime(Date.now() + 10 * 60 * 1000 + 1000);
        release({ status: "pending" });
      });
      expect(host!.textContent).toContain(t("git.oauth_expired"));
    } finally {
      vi.useRealTimers();
    }
  });

  it("expires at once on a focus after the deadline even while a poll is still in flight", async () => {
    vi.useFakeTimers();
    try {
      apiJSON.mockImplementationOnce(() => new Promise(() => {}));
      await startFlow(() => {});
      await act(async () => {
        window.dispatchEvent(new Event("focus"));
      });
      await act(async () => {
        vi.setSystemTime(Date.now() + 10 * 60 * 1000 + 1000);
        window.dispatchEvent(new Event("focus"));
      });
      expect(host!.textContent).toContain(t("git.oauth_expired"));
      expect(polls()).toBe(1);
    } finally {
      vi.useRealTimers();
    }
  });
});
