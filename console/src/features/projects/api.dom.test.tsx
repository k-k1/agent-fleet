import { afterEach, expect, it, vi } from "vitest";
import { createProject, listProjects } from "./api.ts";

const answer = (status: number, body: string) => vi.stubGlobal("fetch", async () => new Response(body, { status }));
const draft = { name: "a", instructions: "", repos: [] };
afterEach(() => vi.unstubAllGlobals());

it("takes a sign-in page for neither a list nor a save", async () => {
  answer(200, "<!doctype html><title>Sign in</title>");
  expect(await listProjects()).toEqual({ error: "unclear" });
  expect(await createProject(draft)).toEqual({ error: "unclear" });
});

it("tells the Agent's refusal from an answer that leaves the save open", async () => {
  answer(409, '{"error":{"code":"project_changed","message":"x"}}');
  expect(await createProject(draft)).toMatchObject({ error: { code: "project_changed" } });
  answer(503, '{"error":{"code":"projects_busy","message":"x"}}');
  expect(await createProject(draft)).toMatchObject({ error: { code: "projects_busy" } });
  for (const [status, body] of [[504, "Gateway Timeout"], [502, '{"error":{"code":"agent_unreachable","message":"x"}}']] as const) {
    answer(status, body);
    expect(await createProject(draft)).toEqual({ error: "unclear" });
  }
  vi.stubGlobal("fetch", async () => Promise.reject(new TypeError("network")));
  expect(await createProject(draft)).toEqual({ error: "unclear" });
  answer(200, '{"id":"prj_1","revision":1}');
  expect(await createProject(draft)).toEqual({ id: "prj_1", revision: 1 });
});
