import { describe, expect, it } from "vitest";
import { SETTINGS_ITEMS } from "../items/index.ts";
import { isOffered, type OfferedBy } from "./offered.ts";

const item = SETTINGS_ITEMS.find((i) => i.id === "assistant.model.cursor")!;
const by = (kinds: [string, object][], off: boolean) =>
  ({ facts: {}, catalog: { kinds: new Map(kinds), addable: new Set() }, severalTenants: false, off: () => off, teamsConnected: false }) as unknown as OfferedBy;

describe("the assistant model of a kind that runs no assistant chat", () => {
  it("is not found, whether the catalogue lists the kind or the member switched it off", () => {
    expect(isOffered(item, by([["cursor", { chat: true, assistantChat: false }]], false))).toBe(false);
    expect(isOffered(item, by([], true))).toBe(false);
    expect(isOffered(item, by([["cursor", { chat: true, assistantChat: true }]], false))).toBe(true);
  });
});
