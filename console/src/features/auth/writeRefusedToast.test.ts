import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { signalWriteRefused } from "../../core/auth/writeRefused.ts";
import { t } from "../../lib/i18n/index.ts";
import { registerToastSink } from "../../ui/toast.ts";
import { wireWriteRefusedToast } from "./writeRefusedToast.ts";

const sink = vi.fn();
let stop: () => void;
beforeEach(() => {
  vi.useFakeTimers();
  sink.mockClear();
  registerToastSink(sink);
  stop = wireWriteRefusedToast();
});
afterEach(() => {
  stop();
  registerToastSink(null);
  vi.useRealTimers();
});

it("says whose page this is, once a minute however many writes are refused", () => {
  signalWriteRefused("first");
  signalWriteRefused("first");
  expect(sink.mock.calls).toEqual([[t("err.signed_in_as_other", { user: "first" }), { kind: "error", key: "signed-in-as-other" }]]);
  signalWriteRefused("second");
  expect(sink).toHaveBeenCalledTimes(2);
  vi.advanceTimersByTime(60_000);
  signalWriteRefused("second");
  expect(sink).toHaveBeenCalledTimes(3);
});

it("shows it later when no toast could be shown yet", () => {
  registerToastSink(null);
  signalWriteRefused("first");
  registerToastSink(sink);
  signalWriteRefused("first");
  expect(sink).toHaveBeenCalledTimes(1);
});
