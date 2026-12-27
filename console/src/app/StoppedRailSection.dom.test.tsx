// A stopped workspace still offers the Assistant: the Control Plane's facts are readable then.
import { afterEach, describe, expect, it } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { StoppedAssistantSection } from "./StoppedRailSection.tsx";
import { useLayoutStore } from "../layout/store.ts";
import { allPanes } from "../layout/ops.ts";

let root: Root;
afterEach(async () => {
  await act(async () => root.unmount());
  document.body.innerHTML = "";
});

describe("StoppedAssistantSection", () => {
  it("opens the main conversation", async () => {
    const host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    await act(async () => root.render(<StoppedAssistantSection />));
    expect(host.querySelector(".section-empty")).not.toBeNull();
    await act(async () => host.querySelector<HTMLElement>(".chat-row--main .chat-open")!.click());
    expect(allPanes(useLayoutStore.getState().layout).some((p) => p.content.kind === "assistant")).toBe(true);
  });
});
