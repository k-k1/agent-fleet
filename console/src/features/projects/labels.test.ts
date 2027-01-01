import { expect, it } from "vitest";
import { projectLabels } from "./labels.ts";
import type { Project } from "./api.ts";

const p = (id: string, name: string, ...folders: string[]) => ({ id, name, repos: folders.map((folder) => ({ folder, state: "ok" })) }) as Project;

it("tells projects of one name apart by their repositories, then by the id", () => {
  expect([...projectLabels([p("prj_1111", "Shop", "web"), p("prj_2222", "Docs")]).values()]).toEqual(["Shop", "Docs"]);
  expect([...projectLabels([p("prj_1111", "Shop", "web"), p("prj_2222", "Shop", "api")]).values()]).toEqual(["Shop (web)", "Shop (api)"]);
  expect([...projectLabels([p("prj_1111", "Shop", "web"), p("prj_2222", "Shop", "web")]).values()]).toEqual(["Shop (web) #1111", "Shop (web) #2222"]);
  expect([...projectLabels([p("prj_1111", "Shop"), p("prj_2222", "Shop")]).values()]).toEqual(["Shop #1111", "Shop #2222"]);
});
