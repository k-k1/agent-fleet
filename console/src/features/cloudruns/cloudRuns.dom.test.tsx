// Where the run rows appear (ADR 0126 decision 2): between the mirror's turns by time, and in
// Settings' "Recent runs" with their session.
import { afterEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

let runsReply: unknown = { runs: [] };
vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  getTenant: () => "",
  api: vi.fn(async (path: string) => (path.startsWith("api/aws-runs") ? runsReply : {})),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));

const { RecentCloudRuns, cloudRunCards, CloudRunGroup } = await import("./cloudRuns.tsx");
const { TranscriptView } = await import("../mirror/transcript/TranscriptView.tsx");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root | null = null;
let host: HTMLDivElement;

async function render(node: React.ReactNode): Promise<void> {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(node);
  });
  await act(async () => {
    await new Promise((r) => setTimeout(r, 0));
  });
}

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host?.remove();
});

const run = (id: string, startedAt: string, extra: Record<string, unknown> = {}) => ({
  id,
  provider: "aws",
  startedAt,
  profile: "prod",
  account: "123456789012",
  role: "Dev",
  ...extra,
});

describe("RecentCloudRuns", () => {
  it("lists the runs with their session, and a run without one", async () => {
    runsReply = { runs: [run("b", "2026-10-30T12:00:02Z", { session: "deployer" }), run("a", "2026-10-30T12:00:01Z")] };
    await render(<RecentCloudRuns />);
    const items = [...host.querySelectorAll(".cloud-runs-list li")];
    expect(items).toHaveLength(2);
    expect(items[0].textContent).toContain("deployer");
    expect(items[0].textContent).toContain("123456789012 / Dev");
    expect(items[1].textContent).toContain(t("cloudruns.no_session"));
  });
  it("keeps one cloud's rows for that cloud's tab", async () => {
    runsReply = { runs: [run("b", "2026-10-30T12:00:02Z", { provider: "gcp", profile: "gdev" }), run("a", "2026-10-30T12:00:01Z")] };
    await render(<RecentCloudRuns provider="gcp" />);
    const { api } = await import("../../core/api/client.ts");
    expect(api).toHaveBeenCalledWith("api/aws-runs?provider=gcp");
    const items = [...host.querySelectorAll(".cloud-runs-list li")];
    expect(items).toHaveLength(1);
    expect(items[0].textContent).toContain("gdev");
  });
  it("says so when there are none, and when the list cannot be read", async () => {
    runsReply = { runs: [] };
    await render(<RecentCloudRuns />);
    expect(host.textContent).toContain(t("cloudruns.recent_empty"));
    act(() => root?.unmount());
    host.remove();
    runsReply = { error: { message: "agent down" } };
    await render(<RecentCloudRuns />);
    expect(host.textContent).toContain("agent down");
  });
});

describe("cloudRunCards in the mirror", () => {
  it("places a run between the turns it happened between", async () => {
    const groups = [
      { role: "user", text: "first", ts: "2026-10-30T12:00:00Z", idx: 0 },
      { role: "user", text: "second", ts: "2026-10-30T12:10:00Z", idx: 1 },
    ];
    const caps = { session: "s1" } as never;
    await render(
      <TranscriptView
        groups={groups as never}
        caps={caps}
        inlineCards={cloudRunCards([run("r1", "2026-10-30T12:05:00Z") as never], groups.map((g) => g.ts))}
      />,
    );
    const text = host.textContent ?? "";
    const at = text.indexOf("123456789012 / Dev");
    expect(at).toBeGreaterThan(text.indexOf("first"));
    expect(at).toBeLessThan(text.indexOf("second"));
  });

  it("puts runs after the last turn when no turn has a time, in the order they started", async () => {
    const groups = [
      { role: "user", text: "first", idx: 0 },
      { role: "user", text: "second", idx: 1 },
    ];
    const caps = { session: "s1" } as never;
    const runs = [run("r1", "2026-10-30T12:05:00Z", { profile: "alpha" }), run("r2", "2026-10-30T12:06:00Z", { profile: "beta" })];
    await render(
      <TranscriptView groups={groups as never} caps={caps} inlineCards={cloudRunCards(runs as never, groups.map(() => undefined))} />,
    );
    const text = host.textContent ?? "";
    expect(text.indexOf("alpha")).toBeGreaterThan(text.indexOf("second"));
    expect(text.indexOf("beta")).toBeGreaterThan(text.indexOf("alpha"));
  });
});

describe("CloudRunGroup", () => {
  const click = async (el: Element) => {
    await act(async () => {
      (el as HTMLElement).click();
    });
  };
  it("draws several runs as one line with a count, and opens to each run", async () => {
    const runs = [run("a", "2026-10-30T12:00:01Z"), run("b", "2026-10-30T12:00:02Z"), run("c", "2026-10-30T12:00:03Z")];
    await render(<CloudRunGroup runs={runs as never} />);
    const head = host.querySelector("button.cloud-run-head")!;
    expect(host.querySelectorAll(".cloud-run")).toHaveLength(1);
    expect(head.textContent).toContain("prod · 123456789012 / Dev");
    expect(head.textContent).toContain("3 runs");
    expect(head.getAttribute("aria-expanded")).toBe("false");
    // The provider is the WS bar's brand icon, named for a screen reader.
    expect(head.querySelector('[role="img"]')?.getAttribute("aria-label")).toBe("AWS");
    expect(head.querySelector(".codicon")?.className).not.toContain("codicon-cloud");
    await click(head);
    expect(head.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelectorAll(".cloud-run-list .cloud-run")).toHaveLength(3);
    // One identity: the head names it, the lines under it do not repeat it.
    for (const line of host.querySelectorAll(".cloud-run-list .cloud-run")) {
      expect(line.textContent).not.toContain("123456789012");
      expect(line.getAttribute("title")).toContain("123456789012 / Dev");
    }
  });
  it("keeps each line's identity when the runs ran as different identities", async () => {
    const runs = [run("a", "2026-10-30T12:00:01Z"), run("b", "2026-10-30T12:00:02Z", { profile: "other", account: "210987654321" })];
    await render(<CloudRunGroup runs={runs as never} />);
    await act(async () => (host.querySelector("button.cloud-run-head") as HTMLElement).click());
    const lines = [...host.querySelectorAll(".cloud-run-list .cloud-run")].map((e) => e.textContent);
    expect(lines[0]).toContain("123456789012 / Dev");
    expect(lines[1]).toContain("210987654321 / Dev");
  });
  it("shows a refused run without opening the group", async () => {
    const runs = [run("a", "2026-10-30T12:00:01Z"), run("b", "2026-10-30T12:00:02Z", { refused: "login_required" })];
    await render(<CloudRunGroup runs={runs as never} />);
    const head = host.querySelector("button.cloud-run-head")!;
    expect(head.classList.contains("cloud-run--failed")).toBe(true);
    expect(head.querySelector(".cloud-run-failed")?.textContent).toBe("1 failed");
  });
  it("draws one run as its own line, with nothing to open", async () => {
    await render(<CloudRunGroup runs={[run("a", "2026-10-30T12:00:01Z", { provider: "gcp", project: "p1", principal: "me@example.com" })] as never} />);
    expect(host.querySelector("button")).toBeNull();
    expect(host.querySelector('[role="img"]')?.getAttribute("aria-label")).toBe("Google Cloud");
    expect(host.textContent).toContain("p1 / me@example.com");
  });
  it("names the group under a tool call for assistive technology", async () => {
    await render(<CloudRunGroup runs={[run("a", "2026-10-30T12:00:01Z")] as never} placement="tool" />);
    const g = host.querySelector(".cloud-run-group")!;
    expect(g.getAttribute("role")).toBe("group");
    expect(g.getAttribute("aria-label")).toBe(t("cloudruns.on_tool"));
  });
  it("collapses the loose runs of one place into one group", () => {
    const cards = cloudRunCards(
      [run("a", "2026-10-30T12:05:00Z"), run("b", "2026-10-30T12:06:00Z"), run("c", "2026-10-30T12:20:00Z")] as never,
      ["2026-10-30T12:00:00Z", "2026-10-30T12:10:00Z"],
    );
    expect(cards).toHaveLength(2);
  });
});

// The work fold must count exactly what it hides: not a carded call, which draws no note, and
// not a call after the answer, which its own row counts.
describe("foldNote positions", () => {
  it("names the calls each closed fold holds, as a turn grows past its answer", async () => {
    const caps = {
      agentName: "Claude",
      toolCard: (p: { tool?: string }) => (p.tool === "Card" ? <div className="test-card" /> : null),
      foldNote: (_: unknown, parts: number[], work: boolean) => {
        return <span className="test-fold-note">{(work ? "work:" : "run:") + parts.join(",")}</span>;
      },
    };
    const tool = (name: string) => ({ kind: "tool", tool: name, info: name });
    const parts = [tool("Card"), tool("Bash"), tool("Read"), { kind: "text", text: "Here is the final answer." }];
    const view = (p: unknown[]) => (
      <TranscriptView
        groups={[{ role: "assistant", idx: 1, parts: p, origins: p.map(() => "") }] as never}
        caps={caps as never}
        autoCollapseWork
      />
    );
    await render(view(parts));
    const notes = () => [...host.querySelectorAll(".test-fold-note")].map((n) => n.textContent);
    expect(notes().sort()).toEqual(["run:1,2", "work:1,2"]);

    // Tools after the answer: the latched boundary stays, and they are their own fold.
    await act(async () => root!.render(view([...parts, tool("Bash"), tool("Read")])));
    expect(notes().sort()).toEqual(["run:1,2", "run:4,5", "work:1,2"]);
  });
});
