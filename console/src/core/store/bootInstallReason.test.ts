import { describe, expect, it } from "vitest";
import { bootReasonKey } from "./bootInstallReason.ts";

describe("bootReasonKey", () => {
  it("maps every reason the Agent writes to its own string", () => {
    expect(bootReasonKey("no_space")).toBe("env.boot_reason_no_space");
    expect(bootReasonKey("network")).toBe("env.boot_reason_network");
    expect(bootReasonKey("checksum")).toBe("env.boot_reason_checksum");
    expect(bootReasonKey("egress")).toBe("env.boot_reason_egress");
  });

  it("reads anything else as other", () => {
    expect(bootReasonKey("bogus")).toBe("env.boot_reason_other");
    expect(bootReasonKey(undefined)).toBe("env.boot_reason_other");
  });
});
