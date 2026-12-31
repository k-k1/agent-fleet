import { beforeEach, expect, it, vi } from "vitest";
import { setUser } from "../../core/api/client.ts";
import { foldScopeKey } from "../../lib/foldStore.ts";
import { t } from "../../lib/i18n/index.ts";

const reads: ((r: unknown) => void)[] = [];
vi.mock("./api.ts", () => ({ listProjects: () => new Promise((r) => reads.push(r)) }));
const { useProjectsStore } = await import("./store.ts");
const list = (id: string) => ({ projects: [{ id }] });
const ids = () => useProjectsStore.getState().projects?.map((p) => p.id);

beforeEach(() => {
  reads.length = 0;
  setUser("me");
  useProjectsStore.setState({ owner: null, projects: null, error: "" });
});

it("drops an answer that comes under another member, also when they are back since", async () => {
  const mine = useProjectsStore.getState().load();
  setUser("other");
  const theirs = useProjectsStore.getState().load();
  reads[0](list("mine"));
  await mine;
  expect(ids()).toBeUndefined();
  setUser("me");
  reads[1](list("theirs"));
  await theirs;
  expect(ids()).toBeUndefined();
});

it("keeps the list of an overtaken read when the later one fails", async () => {
  const both = [useProjectsStore.getState().load(), useProjectsStore.getState().load()];
  reads[0](list("a"));
  reads[1]({ error: "unclear" });
  await Promise.all(both);
  expect(ids()).toEqual(["a"]);
  expect(useProjectsStore.getState()).toMatchObject({ owner: foldScopeKey(), error: t("pjx.load_failed") });
});

it("does not go back to an older list", async () => {
  const both = [useProjectsStore.getState().load(), useProjectsStore.getState().load()];
  reads[1](list("new"));
  await both[1];
  reads[0](list("old"));
  await both[0];
  expect(ids()).toEqual(["new"]);
});

it("does not show the error of the member before with the list of the next", async () => {
  const failed = useProjectsStore.getState().load();
  reads[0]({ error: "unclear" });
  await failed;
  expect(useProjectsStore.getState().error).not.toBe("");
  setUser("other");
  const first = useProjectsStore.getState().load();
  void useProjectsStore.getState().load(); // still on its way
  reads[1](list("theirs"));
  await first;
  expect(useProjectsStore.getState()).toMatchObject({ owner: foldScopeKey(), error: "" });
  expect(ids()).toEqual(["theirs"]);
});
