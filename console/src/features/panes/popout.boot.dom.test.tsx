// A pop-out pins the request side to its descriptor's tenant at boot. The tenant store must say the
// same from then on: it read the shared selection when its module loaded, and a launch from a
// received handoff refuses to begin while the store and the request side differ.
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { getTenant, setTenant } from "../../core/api/client.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { consumePopoutBoot, takePendingPopout } from "./popout.ts";
import { encodePopoutDescriptor, popoutKey } from "../../layout/popout.ts";
import { blankPane } from "../../layout/types.ts";

const NONCE = "0123456789abcdef0123456789abcdef";

beforeEach(() => {
  localStorage.clear();
  setTenant("");
  useTenantStore.setState({ tenant: "" });
});
afterEach(() => {
  takePendingPopout();
  history.replaceState(null, "", "/");
});

describe("consumePopoutBoot", () => {
  it("makes the store's tenant the pinned one even when the shared selection was another", () => {
    // The shared selection (and so the store at module load) said B; the descriptor says A.
    setTenant("b");
    useTenantStore.setState({ tenant: "b" });
    const pane = { ...blankPane("p0"), session: "s1", content: { kind: "terminal" as const, chat: false } };
    localStorage.setItem(popoutKey(NONCE), encodePopoutDescriptor(pane, "popout", "a", Date.now()));
    history.replaceState(null, "", "/?pane=" + NONCE);
    consumePopoutBoot();
    expect(getTenant()).toBe("a");
    expect(useTenantStore.getState().tenant).toBe("a");
  });
});
