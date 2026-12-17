import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { act, useRef, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Settings } from "../../../lib/settings.ts";
import { SendColumn } from "./SendColumn.tsx";
import { SuggestRow } from "./SuggestRow.tsx";
import { useReplySuggest } from "./useReplySuggest.ts";

beforeAll(() => {
  HTMLElement.prototype.scrollIntoView = () => {}; // jsdom has none
});
let root: Root | null = null;
afterEach(() => {
  act(() => root?.unmount());
  root = null;
  document.body.innerHTML = "";
});

function render(node: ReactNode) {
  const host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root!.render(node));
}

/** The real chip row, ring handler and send column, laid out as MirrorComposer lays them out. */
function Composer({
  showMode,
  modeDisabled = false,
  sendDisabled = true,
  onQueue,
}: {
  showMode: boolean;
  modeDisabled?: boolean;
  sendDisabled?: boolean;
  onQueue?: () => void;
}) {
  const inputRef = useRef<HTMLTextAreaElement>(null);
  const suggest = useReplySuggest({
    session: "s",
    settings: {
      quickRepliesEnabled: false,
      quickRepliesPinned: [],
    } as unknown as Settings,
    draft: "",
    setDraft: vi.fn(),
    setHistIdx: vi.fn(),
    inputRef,
    composerLocked: false,
    modSend: false,
    lastReplyText: "",
    send: vi.fn(async () => {}),
    toast: vi.fn(),
    wsDown: () => false,
  });
  return (
    <div className="mirror-compose">
      <SuggestRow
        rowRef={suggest.rowRef}
        chips={[{ text: "one", llm: false }, { text: "two", llm: false }]}
        pinned={[]}
        cycledText={null}
        aiEnabled={false}
        suggesting={false}
        running
        onFetchLlm={vi.fn()}
        onNav={suggest.onNav}
        onChipKeyDown={suggest.onChipKeyDown}
        onChipClick={vi.fn()}
        chipProps={suggest.chipMenu.chipProps}
      />
      <textarea ref={inputRef} />
      <SendColumn
        showMode={showMode}
        isPlan={false}
        modeLabel="Normal"
        modeDisabled={modeDisabled}
        sendDisabled={sendDisabled}
        onQueue={onQueue}
        onToggleMode={vi.fn()}
        onSend={vi.fn()}
      />
    </div>
  );
}

const buttons = (label: string) =>
  Array.from(document.querySelectorAll("button")).filter((b) => b.textContent === label);
const button = (label: string) => buttons(label)[0];
const input = () => document.querySelector("textarea");
const tab = (el: HTMLElement, shiftKey = false) => {
  el.focus();
  act(() => {
    el.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", shiftKey, bubbles: true, cancelable: true }));
  });
};

describe("Tab out of the suggestion chips", () => {
  it("goes from the last chip on to the mode toggle", () => {
    render(<Composer showMode />);
    tab(button("one"));
    expect(document.activeElement).toBe(button("two"));
    tab(button("two"));
    expect(document.activeElement).toBe(button("Normal"));
  });

  it("returns to the input when no button in the send column can be pressed", () => {
    render(<Composer showMode modeDisabled />);
    tab(button("two"));
    expect(document.activeElement).toBe(input());
  });

  it("goes to the send button when there is no mode toggle", () => {
    render(<Composer showMode={false} sendDisabled={false} />);
    tab(button("two"));
    expect(document.activeElement).toBe(document.querySelector(".mirror-send"));
  });

  it("goes to the split send button while a turn runs and the mode toggle is disabled", () => {
    render(<Composer showMode modeDisabled sendDisabled={false} onQueue={vi.fn()} />);
    tab(button("two"));
    expect(document.activeElement).toBe(document.querySelector(".mirror-send-split .mirror-send"));
  });

  it("returns to the input with Shift+Tab from the first chip", () => {
    render(<Composer showMode />);
    tab(button("one"), true);
    expect(document.activeElement).toBe(input());
  });

  it("stays inside its own composer when several panes are mounted", () => {
    render(<><Composer showMode /><Composer showMode /></>);
    tab(buttons("two")[1]);
    expect(document.activeElement).toBe(buttons("Normal")[1]);
  });
});
