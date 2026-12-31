import { describe, it, expect, afterEach } from "vitest";
import { setFormatPrefs } from "../../lib/intl.ts";
import {
  type ScheduleDTO,
  readScheduleList,
  statusTone,
  statusIcon,
  runStatusLabelKey,
  isManualRun,
  scheduleTitle,
  specSummary,
  formatInterval,
  sortSchedules,
  scheduleTargets,
  nextRunText,
  nextRunDetail,
  canonicalTargets,
  gateFormOf,
  gateFormError,
  gatePatchOf,
  gateVerdictLine,
} from "./read.ts";

const base: ScheduleDTO = { id: "sch_1", spec_kind: "cron", spec: "0 9 * * *", enabled: true };

describe("statusTone", () => {
  it("maps scheduler status tokens to the four tones", () => {
    expect(statusTone("fired")).toBe("ok");
    expect(statusTone("fired_noop")).toBe("ok");
    expect(statusTone("skipped_quota")).toBe("warn");
    expect(statusTone("skipped_stopped")).toBe("warn");
    expect(statusTone("error:boom")).toBe("danger");
    expect(statusTone("")).toBe("muted");
    expect(statusTone(undefined)).toBe("muted");
  });
});

describe("statusIcon", () => {
  it("picks the codicon per tone", () => {
    expect(statusIcon("fired")).toBe("pass-filled");
    expect(statusIcon("error:x")).toBe("error");
    expect(statusIcon("skipped_quota")).toBe("circle-slash");
    expect(statusIcon("")).toBe("circle-outline");
  });
});

describe("runStatusLabelKey", () => {
  // A gate that could not be checked has its own label, still in the failure tone.
  it("labels an error:gate:… run as a gate failure, in the danger tone", () => {
    expect(runStatusLabelKey("error:gate:agent said 500")).toBe("sched.status_gate_fail");
    expect(runStatusLabelKey("error:gate:not_delivered")).toBe("sched.status_gate_fail");
    expect(statusTone("error:gate:agent said 500")).toBe("danger");
    expect(runStatusLabelKey("error:gateway timeout")).toBe("sched.status_fail");
  });

  it("maps a run outcome to its friendly label key by tone", () => {
    expect(runStatusLabelKey("fired")).toBe("sched.status_ok");
    expect(runStatusLabelKey("fired_rotated")).toBe("sched.status_ok");
    expect(runStatusLabelKey("skipped_overlap")).toBe("sched.status_skip");
    expect(runStatusLabelKey("skipped_target_missing")).toBe("sched.status_skip");
    // An archived target is told apart from a deleted one, in the same soft-skip tone.
    expect(runStatusLabelKey("skipped_target_archived")).toBe("sched.status_skip_archived");
    expect(statusTone("skipped_target_archived")).toBe("warn");
    expect(runStatusLabelKey("skipped_project_paused")).toBe("sched.status_skip_paused");
    expect(runStatusLabelKey("error:boom")).toBe("sched.status_fail");
    expect(runStatusLabelKey("")).toBe("sched.status_pending");
    expect(runStatusLabelKey(undefined)).toBe("sched.status_pending");
  });

  // #1560: a run that answered with the silent sentinel succeeded and said nothing; the history
  // says so instead of a plain "success" that would read as a missing report.
  it("labels a silent run apart from a plain success, with the same tone", () => {
    expect(runStatusLabelKey("fired_silent")).toBe("sched.status_silent");
    expect(statusTone("fired_silent")).toBe("ok");
  });
});

describe("delivery targets", () => {
  it("reads an absent or empty list as the operator alone (an older CP)", () => {
    expect(scheduleTargets({ id: "a", spec_kind: "cron", spec: "x", enabled: true })).toEqual(["operator"]);
    expect(scheduleTargets({ id: "a", spec_kind: "cron", spec: "x", enabled: true, deliver_to: [] })).toEqual(["operator"]);
    expect(scheduleTargets({ id: "a", spec_kind: "cron", spec: "x", enabled: true, deliver_to: ["slack"] })).toEqual(["slack"]);
  });

  it("orders targets canonically and drops unknown words", () => {
    expect(canonicalTargets(["slack", "operator", "webhook"])).toEqual(["operator", "slack"]);
  });
});

describe("isManualRun", () => {
  it("is true only for a run-now trigger", () => {
    expect(isManualRun("manual")).toBe(true);
    expect(isManualRun("scheduled")).toBe(false);
    expect(isManualRun("")).toBe(false);
    expect(isManualRun(undefined)).toBe(false);
  });
});

describe("scheduleTitle", () => {
  it("prefers the natural-language label", () => {
    expect(scheduleTitle({ ...base, spec_label: "毎朝9時レビュー" })).toBe("毎朝9時レビュー");
  });
  it("falls back to a spec summary when unlabeled", () => {
    expect(scheduleTitle({ ...base, spec_label: "" })).toBe("0 9 * * *");
    expect(scheduleTitle({ ...base, spec_label: "   " })).toBe("0 9 * * *");
  });
});

describe("specSummary", () => {
  it("renders each kind", () => {
    expect(specSummary({ ...base, spec_kind: "cron", spec: "*/15 * * * *" })).toBe("*/15 * * * *");
    // interval goes through i18n (default locale ja), which renders it as "every <interval>".
    expect(specSummary({ ...base, spec_kind: "interval", spec: "3600" })).toBe("1h ごと");
    expect(specSummary({ ...base, spec_kind: "once", spec: "2026-07-24T09:00:00Z" })).toBe("2026-07-24T09:00:00Z");
  });
});

describe("formatInterval", () => {
  it("compacts seconds into d/h/m", () => {
    expect(formatInterval("3600")).toBe("1h");
    expect(formatInterval("5400")).toBe("1h 30m");
    expect(formatInterval("90000")).toBe("1d 1h");
    expect(formatInterval("300")).toBe("5m");
    expect(formatInterval("45")).toBe("45s");
  });
  it("passes odd input through", () => {
    expect(formatInterval("nope")).toBe("nope");
  });
});

describe("sortSchedules", () => {
  it("enabled before paused, then by soonest next_run", () => {
    const a: ScheduleDTO = { ...base, id: "a", enabled: true, next_run: "2026-07-24T09:00:00Z" };
    const b: ScheduleDTO = { ...base, id: "b", enabled: true, next_run: "2026-07-23T09:00:00Z" };
    const c: ScheduleDTO = { ...base, id: "c", enabled: false, next_run: "" };
    const d: ScheduleDTO = { ...base, id: "d", enabled: true, next_run: "" };
    const order = sortSchedules([a, c, b, d]).map((s) => s.id);
    // enabled with next_run soonest-first (b, a), then enabled w/o next_run (d), then paused (c).
    expect(order).toEqual(["b", "a", "d", "c"]);
  });
  it("does not mutate the input array", () => {
    const arr = [base];
    const out = sortSchedules(arr);
    expect(out).not.toBe(arr);
  });
});

// How the GET /api/schedules response is read. api() resolves a CP error as {error} rather
// than throwing, so reading "not an array" as "empty" turns a 401/5xx into "nothing yet".
describe("readScheduleList", () => {
  it("adopts an array payload (including a genuinely empty list)", () => {
    expect(readScheduleList([base])).toEqual({ items: [base], error: null });
    expect(readScheduleList([])).toEqual({ items: [], error: null });
  });

  it("never reads an {error} payload as an empty list", () => {
    const err = { code: "unauthenticated", message: "no gateway identity" };
    const r = readScheduleList({ error: err });
    expect(r.items).toBeNull(); // keep the previous rows: nothing must look deleted
    expect(r.error).toEqual(err); // the caller renders the reason via errText
  });

  it("still fails (items=null) for a shape that is neither (old CP / proxy page)", () => {
    for (const res of [null, undefined, {}, "boom", 0]) {
      expect(readScheduleList(res).items).toBeNull();
    }
  });
});

describe("nextRunText / nextRunDetail (#3217)", () => {
  // 2026-03-08 13:00Z: after New York's spring-forward, so 09:00 EDT.
  const s = { next_run: "2026-03-08T13:00:00Z", next_run_local: "2026-03-08 09:00 EDT" };
  afterEach(() => setFormatPrefs("auto", "auto"));

  it("keeps the server text while both settings are auto", () => {
    setFormatPrefs("auto", "auto");
    expect(nextRunText(s)).toBe("2026-03-08 09:00 EDT");
    expect(nextRunDetail(s)).toBe("2026-03-08 09:00 EDT");
  });

  it("formats next_run in the member's explicit zone", () => {
    setFormatPrefs("auto", "Asia/Tokyo");
    expect(nextRunText(s)).toMatch(/2026.*22:00.*(GMT\+9|JST)/);
    expect(nextRunDetail(s)).toContain("(2026-03-08 09:00 EDT)");
  });

  it("follows an explicit region format", () => {
    setFormatPrefs("en-GB", "America/New_York");
    expect(nextRunText(s)).toBe("08/03/2026, 09:00 GMT-4");
    // a far one-shot keeps its year
    expect(nextRunText({ ...s, next_run: "2031-03-08T13:00:00Z" })).toContain("2031");
  });

  it("falls back to the server text when next_run is missing or invalid", () => {
    setFormatPrefs("en-GB", "Asia/Tokyo");
    expect(nextRunText({ next_run_local: "x" })).toBe("x");
    expect(nextRunText({ next_run: "garbage", next_run_local: "x" })).toBe("x");
    expect(nextRunText({})).toBe("");
  });

  it("an unknown zone name is still auto", () => {
    setFormatPrefs("auto", "Not/AZone");
    expect(nextRunText(s)).toBe(s.next_run_local);
  });
});

describe("gate form", () => {
  const gate = { kind: "work_items", query_id: "q1", fingerprint: "keys+updated", max_fires_per_day: 5, min_fire_gap_s: 90 };

  it("sends nothing while the form equals the stored gate", () => {
    expect(gatePatchOf(gate, gateFormOf(gate))).toBeUndefined();
    expect(gatePatchOf(undefined, gateFormOf(undefined))).toBeUndefined();
  });

  it("round-trips every field when one of them changes", () => {
    const f = { ...gateFormOf(gate), queryId: "q2" };
    // The caps and the mode ride along: the CP rebuilds the spec from the object, so dropping
    // them would reset them to the defaults.
    expect(gatePatchOf(gate, f)).toEqual({ kind: "work_items", query_id: "q2", fingerprint: "keys+updated", max_fires_per_day: 5, min_fire_gap_s: 90 });
  });

  it("does not send output-only fields", () => {
    const withLedger = { ...gate, fired_at: "x", last_eval_at: "y", last_verdict: "fire" };
    const p = gatePatchOf(withLedger, { ...gateFormOf(withLedger), maxFires: "3" })!;
    expect(Object.keys(p).sort()).toEqual(["fingerprint", "kind", "max_fires_per_day", "min_fire_gap_s", "query_id"]);
  });

  it("omits blank caps so the CP applies its defaults", () => {
    const f = { on: true, queryId: "q1", fingerprint: "keys", maxFires: "", minGap: "" };
    expect(gatePatchOf(undefined, f)).toEqual({ kind: "work_items", query_id: "q1", fingerprint: "keys" });
  });

  it("removes the gate with kind none, only when there was one", () => {
    expect(gatePatchOf(gate, { ...gateFormOf(gate), on: false })).toEqual({ kind: "none" });
    expect(gatePatchOf(undefined, { ...gateFormOf(undefined), on: false })).toBeUndefined();
  });

  it("refuses a missing query and out-of-range caps", () => {
    const ok = { on: true, queryId: "q1", fingerprint: "keys", maxFires: "", minGap: "" };
    expect(gateFormError(ok)).toBe("");
    expect(gateFormError({ ...ok, queryId: "" })).toBe("query");
    expect(gateFormError({ ...ok, maxFires: "0" })).toBe("caps");
    expect(gateFormError({ ...ok, maxFires: "25" })).toBe("caps");
    expect(gateFormError({ ...ok, minGap: "59" })).toBe("caps");
    expect(gateFormError({ ...ok, minGap: "86401" })).toBe("caps");
    expect(gateFormError({ ...ok, minGap: "1h" })).toBe("caps");
    expect(gateFormError({ ...ok, maxFires: "24", minGap: "60" })).toBe("");
    expect(gateFormError({ ...ok, on: false, queryId: "", maxFires: "x" })).toBe("");
  });
});

describe("gateVerdictLine", () => {
  const now = Date.parse("2026-11-11T12:00:00Z");
  it("names the known verdicts and echoes an unknown one instead of throwing", () => {
    expect(gateVerdictLine({ last_verdict: "clear", last_eval_at: "2026-11-11T11:30:00Z" }, now).text).toBe("該当なし");
    expect(gateVerdictLine({ last_verdict: "unchanged" }, now).text).toBe("前回の実行から変化なし");
    expect(gateVerdictLine({ last_verdict: "fire" }, now).text).toBe("実行しました");
    expect(gateVerdictLine({ last_verdict: "claimed" }, now).text).toBe("実行しました");
    expect(gateVerdictLine({ last_verdict: "capped_day" }, now).text).toBe("変化ありですが実行上限で見送り");
    expect(gateVerdictLine({ last_verdict: "brand_new_verdict" }, now).text).toBe("brand_new_verdict");
    expect(gateVerdictLine({ last_verdict: "error:gate:query gone" }, now).text).toContain("gate:query gone");
    expect(gateVerdictLine(undefined, now)).toEqual({ at: "", text: "" });
  });
  it("shows hh:mm for today and tolerates a bad timestamp", () => {
    expect(gateVerdictLine({ last_verdict: "clear", last_eval_at: "2026-11-11T11:30:00Z" }, now).at).toMatch(/\d{2}:\d{2}$/);
    expect(gateVerdictLine({ last_verdict: "clear", last_eval_at: "garbage" }, now).at).toBe("");
  });
});
