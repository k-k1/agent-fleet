// What the space delete SENDS: the names the member was shown, so the Agent settles nothing beyond
// them, and what a space_sessions_changed refusal does: the sessions it names join the list, and the
// next press (after a second look) sends them too.
import { afterEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const deleteSpace = vi.fn();
vi.mock("./store.ts", async (orig) => {
  const real = (await orig()) as Record<string, unknown>;
  return { ...real, deleteSpace: (...a: unknown[]) => deleteSpace(...a) };
});
vi.mock("../../layout/store.ts", () => ({
  useLayoutStore: (sel: (s: unknown) => unknown) => sel({ closeSessionPanes: vi.fn() }),
}));

const { SpaceDeleteModal } = await import("./SpaceDeleteModal.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useSpacesStore, spacesOwner } = await import("./store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { t } = await import("../../lib/i18n/index.ts");
type Session = import("../../types/session.ts").Session;

let root: Root | null = null;
let host: HTMLDivElement;

afterEach(async () => {
  await act(async () => root?.unmount());
  host?.remove();
  root = null;
  deleteSpace.mockReset();
});

const button = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label);

const click = async (label: string) => {
  const b = button(label);
  if (!b) throw new Error("no button " + label);
  await act(async () => b.click());
};

describe("SpaceDeleteModal", () => {
  it("names the folders inside the space that its sessions work in", async () => {
    const dir = "/home/dev/spaces/p";
    const line = (folders: string) => t("pj.space_delete_folders", { folders });
    const show = async (sessions: Session[]) => {
      useSpacesStore.setState({ spaces: [{ folder: "p", name: "", dir }] });
      useSessionsStore.setState({ sessions });
      host = document.createElement("div");
      document.body.appendChild(host);
      root = createRoot(host);
      await act(async () => {
        root!.render(
          <ToastProvider>
            <SpaceDeleteModal folder="p" label="p" owner="o" onClose={() => {}} />
          </ToastProvider>,
        );
      });
    };
    const parent = { name: "parent", kind: "claude", dir } as Session;
    await show([
      parent,
      { name: "child2", kind: "claude", dir, subdir: "writing" } as Session,
      { name: "child1", kind: "claude", dir, subdir: "research" } as Session,
    ]);
    expect(document.body.textContent).toContain(line("research, writing"));
    await act(async () => root?.unmount());
    host.remove();
    await show([parent]);
    expect(document.body.textContent).not.toContain(line(""));
  });

  it("sends the names it showed and adds the ones the Agent names", async () => {
    const dir = "/home/dev/spaces/c";
    useSpacesStore.setState({ spaces: [{ folder: "c", name: "", dir }] });
    useSessionsStore.setState({
      sessions: [
        { name: "aishow1", kind: "claude", dir } as Session,
        { name: "shhide1", kind: "shell", dir: "/home/dev/alias" } as Session,
      ],
    });
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => {
      root!.render(
        <ToastProvider>
          <SpaceDeleteModal folder="c" label="c" owner="o" onClose={() => {}} />
        </ToastProvider>,
      );
    });

    // The named shell has no row yet: the list is read again before anything else is sent.
    const reread = vi.fn(async () => {
      useSessionsStore.setState({
        sessions: [...useSessionsStore.getState().sessions, { name: "shnew01", kind: "shell", dir: "/home/dev/alias2" } as Session],
      });
      return true;
    });
    useSessionsStore.setState({ reread });
    deleteSpace.mockReset();
    deleteSpace.mockResolvedValueOnce({
      error: { code: "space_sessions_changed", message: "x", sessions: ["shhide1", "shnew01"] },
    });
    await click(t("pj.space_delete_do"));
    expect(deleteSpace).toHaveBeenLastCalledWith("c", "o", ["aishow1"]);
    expect(reread).toHaveBeenCalled();

    // The named shell is now part of the space as shown: the button waits for a second look.
    expect(button(t("pj.space_delete_do"))?.disabled).toBe(true);
    await click(t("pj.space_delete_review"));
    deleteSpace.mockResolvedValueOnce(null);
    await click(t("pj.space_delete_do"));
    expect(deleteSpace).toHaveBeenLastCalledWith("c", "o", expect.arrayContaining(["aishow1", "shhide1", "shnew01"]));
  });

  it("adds a running session the refusal names and the dialog did not list", async () => {
    const dir = "/home/dev/spaces/c";
    const owner = spacesOwner();
    useSpacesStore.setState({ spaces: [{ folder: "c", name: "", dir }] });
    // The row's process root moved to space b, so the dialog dropped it as stale; the Agent's guard
    // resolves Dir and still holds it.
    const stale = { name: "airun01", title: "runner", kind: "claude", alive: true, dir: "/home/dev/links/current", space: "b", spaceFromRoot: true, place: { kind: "space", id: "c" } } as Session;
    useSessionsStore.setState({ sessions: [{ name: "aishow1", kind: "claude", dir } as Session, stale] });
    const reread = vi.fn(async () => true);
    useSessionsStore.setState({ reread });
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => {
      root!.render(
        <ToastProvider>
          <SpaceDeleteModal folder="c" label="c" owner={owner} onClose={() => {}} />
        </ToastProvider>,
      );
    });
    deleteSpace.mockResolvedValueOnce({
      error: { code: "space_sessions_running", message: "x", sessions: ["airun01"] },
    });
    await click(t("pj.space_delete_do"));
    expect(deleteSpace).toHaveBeenLastCalledWith("c", owner, ["aishow1"]);
    expect(reread).toHaveBeenCalled();
    // The running row is part of the space as shown now: the button waits for a second look, and
    // then the running row blocks it.
    expect(button(t("pj.space_delete_do"))?.disabled).toBe(true);
    await click(t("pj.space_delete_review"));
    expect(document.body.textContent).toContain(t("pj.space_delete_running", { names: "runner" }));
    expect(button(t("pj.space_delete_do"))?.disabled).toBe(true);
  });

  it("keeps the plain refusal for a running answer that names nothing new", async () => {
    const dir = "/home/dev/spaces/c";
    const owner = spacesOwner();
    useSpacesStore.setState({ spaces: [{ folder: "c", name: "", dir }] });
    useSessionsStore.setState({ sessions: [{ name: "aishow1", kind: "claude", dir } as Session] });
    const reread = vi.fn(async () => true);
    useSessionsStore.setState({ reread });
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => {
      root!.render(
        <ToastProvider>
          <SpaceDeleteModal folder="c" label="c" owner={owner} onClose={() => {}} />
        </ToastProvider>,
      );
    });
    deleteSpace.mockResolvedValueOnce({ error: { code: "space_sessions_running", message: "x" } });
    await click(t("pj.space_delete_do"));
    expect(reread).not.toHaveBeenCalled();
    expect(document.body.textContent).toContain(t("pj.space_delete_running_error"));
  });

  it("keeps the plain refusal for a running answer naming only sessions the dialog listed", async () => {
    const dir = "/home/dev/spaces/c";
    const owner = spacesOwner();
    useSpacesStore.setState({ spaces: [{ folder: "c", name: "", dir }] });
    useSessionsStore.setState({ sessions: [{ name: "aishow1", kind: "claude", dir } as Session] });
    const reread = vi.fn(async () => true);
    useSessionsStore.setState({ reread });
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => {
      root!.render(
        <ToastProvider>
          <SpaceDeleteModal folder="c" label="c" owner={owner} onClose={() => {}} />
        </ToastProvider>,
      );
    });
    deleteSpace.mockResolvedValueOnce({ error: { code: "space_sessions_running", message: "x", sessions: ["aishow1"] } });
    await click(t("pj.space_delete_do"));
    expect(reread).not.toHaveBeenCalled();
    expect(document.body.textContent).toContain(t("pj.space_delete_running_error"));
  });

  it("asks for another read, not another delete, when the list could not be read again", async () => {
    const dir = "/home/dev/spaces/c";
    const owner = spacesOwner();
    useSpacesStore.setState({ spaces: [{ folder: "c", name: "", dir }] });
    useSessionsStore.setState({ sessions: [{ name: "aishow1", kind: "claude", dir } as Session] });
    const savedReread = useSessionsStore.getState().reread;
    let arrives = false;
    const reread = vi.fn(async () => {
      if (!arrives) return false;
      useSessionsStore.setState({
        sessions: [
          ...useSessionsStore.getState().sessions,
          { name: "shnew01", kind: "shell", dir: "/home/dev/alias" } as Session,
        ],
      });
      return true;
    });
    useSessionsStore.setState({ reread });
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    try {
      await act(async () => {
        root!.render(
          <ToastProvider>
            <SpaceDeleteModal folder="c" label="c" owner={owner} onClose={() => {}} />
          </ToastProvider>,
        );
      });
      deleteSpace.mockResolvedValueOnce({
        error: { code: "space_sessions_changed", message: "x", sessions: ["shnew01"] },
      });
      await click(t("pj.space_delete_do"));
      expect(document.body.textContent).toContain(t("pj.space_delete_unread"));
      expect(document.body.textContent).not.toContain(t("pj.space_delete_changed_agent"));
      expect(button(t("pj.space_delete_do"))?.disabled).toBe(true);

      // A second read that fails too changes nothing.
      await click(t("pj.space_delete_reload"));
      expect(button(t("pj.space_delete_do"))?.disabled).toBe(true);

      arrives = true;
      await click(t("pj.space_delete_reload"));
      expect(button(t("pj.space_delete_reload"))).toBeUndefined();
      // The row is here now, so the member looks at it before the button works.
      expect(button(t("pj.space_delete_do"))?.disabled).toBe(true);
      await click(t("pj.space_delete_review"));
      expect(button(t("pj.space_delete_do"))?.disabled).toBe(false);
      expect(deleteSpace).toHaveBeenCalledOnce();
    } finally {
      useSessionsStore.setState({ reread: savedReread });
    }
  });

  it("lets the press through once a read brings a list without the named session", async () => {
    const dir = "/home/dev/spaces/c";
    const owner = spacesOwner();
    useSpacesStore.setState({ spaces: [{ folder: "c", name: "", dir }] });
    useSessionsStore.setState({ sessions: [] });
    const savedReread = useSessionsStore.getState().reread;
    const reread = vi.fn().mockResolvedValueOnce(false).mockResolvedValueOnce(true);
    useSessionsStore.setState({ reread });
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    try {
      await act(async () => {
        root!.render(
          <ToastProvider>
            <SpaceDeleteModal folder="c" label="c" owner={owner} onClose={() => {}} />
          </ToastProvider>,
        );
      });
      deleteSpace.mockResolvedValueOnce({
        error: { code: "space_sessions_changed", message: "x", sessions: ["shgone1"] },
      });
      await click(t("pj.space_delete_do"));
      expect(button(t("pj.space_delete_do"))?.disabled).toBe(true);
      await click(t("pj.space_delete_reload"));
      expect(button(t("pj.space_delete_reload"))).toBeUndefined();
      expect(button(t("pj.space_delete_do"))?.disabled).toBe(false);
    } finally {
      useSessionsStore.setState({ reread: savedReread });
    }
  });

  it("says nothing once it was closed during the re-read", async () => {
    const dir = "/home/dev/spaces/c";
    const owner = spacesOwner();
    useSpacesStore.setState({ spaces: [{ folder: "c", name: "", dir }] });
    useSessionsStore.setState({ sessions: [] });
    const savedReread = useSessionsStore.getState().reread;
    let finish!: (fresh: boolean) => void;
    useSessionsStore.setState({ reread: vi.fn(() => new Promise<boolean>((r) => (finish = r))) });
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    const show = (open: boolean) =>
      act(async () => {
        root!.render(
          <ToastProvider>
            {open && <SpaceDeleteModal folder="c" label="c" owner={owner} onClose={() => {}} />}
          </ToastProvider>,
        );
      });
    try {
      await show(true);
      deleteSpace.mockResolvedValueOnce({
        error: { code: "space_sessions_changed", message: "x", sessions: ["shnew01"] },
      });
      await click(t("pj.space_delete_do"));
      await show(false);
      await act(async () => finish(false));
      expect(document.body.textContent).not.toContain(t("pj.space_delete_unread"));
    } finally {
      useSessionsStore.setState({ reread: savedReread });
    }
  });

  it("keeps the usual wording when a failed read hides no session", async () => {
    const dir = "/home/dev/spaces/c";
    const owner = spacesOwner();
    useSpacesStore.setState({ spaces: [{ folder: "c", name: "", dir }] });
    useSessionsStore.setState({
      sessions: [{ name: "shhide1", kind: "shell", dir: "/home/dev/alias" } as Session],
    });
    const savedReread = useSessionsStore.getState().reread;
    useSessionsStore.setState({ reread: vi.fn(async () => false) });
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    try {
      await act(async () => {
        root!.render(
          <ToastProvider>
            <SpaceDeleteModal folder="c" label="c" owner={owner} onClose={() => {}} />
          </ToastProvider>,
        );
      });
      deleteSpace.mockResolvedValueOnce({
        error: { code: "space_sessions_changed", message: "x", sessions: ["shhide1"] },
      });
      await click(t("pj.space_delete_do"));
      expect(document.body.textContent).toContain(t("pj.space_delete_changed_agent"));
      expect(document.body.textContent).not.toContain(t("pj.space_delete_unread"));
      await click(t("pj.space_delete_review"));
      expect(button(t("pj.space_delete_do"))?.disabled).toBe(false);
    } finally {
      useSessionsStore.setState({ reread: savedReread });
    }
  });

  it("reports a space that moved despite a session write failure", async () => {
    const dir = "/home/dev/spaces/c";
    const refreshSpaces = vi.fn(async () => {});
    const refreshSessions = vi.fn(async () => {});
    const savedSpacesRefresh = useSpacesStore.getState().refresh;
    const savedSessionsRefresh = useSessionsStore.getState().refresh;
    const close = vi.fn();
    useSpacesStore.setState({ spaces: [{ folder: "c", name: "", dir }], refresh: refreshSpaces });
    useSessionsStore.setState({ sessions: [], refresh: refreshSessions });
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    try {
      await act(async () => {
        root!.render(
          <ToastProvider>
            <SpaceDeleteModal folder="c" label="c" owner="o" onClose={close} />
          </ToastProvider>,
        );
      });
      deleteSpace.mockResolvedValueOnce({
        error: { code: "space_sessions_settle_failed", message: "could not shelve session aishelf" },
      });
      await click(t("pj.space_delete_do"));
      expect(close).toHaveBeenCalledOnce();
      expect(refreshSpaces).toHaveBeenCalledOnce();
      expect(refreshSessions).toHaveBeenCalledOnce();
      expect(document.body.textContent).toContain(t("pj.space_delete_sessions_settle_failed"));
      expect(document.body.textContent).toContain("aishelf");
    } finally {
      useSpacesStore.setState({ refresh: savedSpacesRefresh });
      useSessionsStore.setState({ refresh: savedSessionsRefresh });
    }
  });
});
