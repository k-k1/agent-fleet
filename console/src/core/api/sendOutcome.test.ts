import { describe, expect, it } from "vitest";
import { deliveryUnconfirmed, promptLeftInBox, sendMayHaveLanded } from "./sendOutcome.ts";

describe("send outcome codes", () => {
  it.each(["delivery_unconfirmed", "flush_failed", "tmux_failed", "http_502", "http_504"])(
    "counts %s as a delivery that may have arrived",
    (code) => {
      expect(deliveryUnconfirmed(code)).toBe(true);
      expect(sendMayHaveLanded(code)).toBe(true);
    },
  );

  // Nothing was submitted: the transcript settles nothing, so it is not an unconfirmed delivery,
  // but the text may sit in the terminal's box and a send from here would add a second copy.
  it("keeps prompt_left_in_box apart from an unconfirmed delivery", () => {
    expect(promptLeftInBox("prompt_left_in_box")).toBe(true);
    expect(deliveryUnconfirmed("prompt_left_in_box")).toBe(false);
    expect(sendMayHaveLanded("prompt_left_in_box")).toBe(true);
  });

  it.each([undefined, "", "terminal_busy", "not_running", "runtime_failed", "http_404", "http_5"])(
    "counts %s as a refusal that sent nothing",
    (code) => {
      expect(deliveryUnconfirmed(code)).toBe(false);
      expect(promptLeftInBox(code)).toBe(false);
      expect(sendMayHaveLanded(code)).toBe(false);
    },
  );
});
