import { describe, expect, it, vi } from "vitest";

const apiJSON = vi.fn(async (..._a: unknown[]): Promise<unknown> => ({}));
vi.mock("../../core/api/client.ts", () => ({ api: vi.fn(), raw: vi.fn(), apiJSON: (...a: unknown[]) => apiJSON(...a) }));

const { scheduleUpdate } = await import("./api.ts");
const { isScheduleChanged } = await import("./read.ts");

describe("scheduleUpdate", () => {
  it("carries the version the edit was made from beside the changed fields (#5492)", async () => {
    await scheduleUpdate("sch/1", 7, { reuse_target: "sTwo" });
    expect(apiJSON).toHaveBeenCalledWith("api/schedules/sch%2F1", "PATCH", { reuse_target: "sTwo", generation: 7 });
  });
});

describe("isScheduleChanged", () => {
  it("is true only for the CP's schedule_changed refusal", () => {
    expect(isScheduleChanged({ error: { code: "schedule_changed" } })).toBe(true);
    for (const other of [{ error: { code: "bad_spec" } }, { error: "schedule_changed" }, { id: "sch_1" }, null, undefined]) {
      expect(isScheduleChanged(other)).toBe(false);
    }
  });
});
