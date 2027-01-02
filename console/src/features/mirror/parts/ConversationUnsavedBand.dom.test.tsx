// The band says which of the two states the session is in, and nothing when the change is saved.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";

vi.mock("../../sessions/store.ts", () => ({ useSessionListIsCurrent: () => true }));

import { ConversationUnsavedBand } from "./ConversationUnsavedBand.tsx";
import type { Session } from "../../../types/session.ts";
import { t as tr, setLocale } from "../../../lib/i18n/index.ts";

let root: Root | null = null;
let host: HTMLDivElement;

function show(conversationUnsaved?: Session["conversationUnsaved"]) {
  host = document.createElement("div");
  root = createRoot(host);
  act(() => root!.render(<ConversationUnsavedBand session={{ name: "s", conversationUnsaved } as Session} />));
  return host.textContent;
}

afterEach(() => {
  act(() => root?.unmount());
  root = null;
});

describe("ConversationUnsavedBand", () => {
  it("names the state", () => {
    setLocale("en");
    expect(show("pending")).toBe(tr("mirror.conversation_pending"));
    act(() => root!.unmount());
    expect(show("lost")).toBe(tr("mirror.conversation_lost"));
    act(() => root!.unmount());
    expect(show(undefined)).toBe("");
  });
});
