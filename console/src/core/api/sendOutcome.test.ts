import { describe, expect, it } from "vitest";
import { deliveryUnconfirmed } from "./sendOutcome.ts";

describe("deliveryUnconfirmed", () => {
  it.each(["delivery_unconfirmed", "flush_failed", "tmux_failed", "prompt_left_in_box", "http_502", "http_504"])(
    "counts %s as a send that may have arrived",
    (code) => expect(deliveryUnconfirmed(code)).toBe(true),
  );

  it.each([undefined, "", "terminal_busy", "not_running", "runtime_failed", "http_404", "http_5"])(
    "counts %s as a refusal",
    (code) => expect(deliveryUnconfirmed(code)).toBe(false),
  );
});
