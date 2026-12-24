// The skill button is one glyph wide, so a long trigger (pi's "/skill:") is drawn as its mark
// and named in full in the tooltip; the "show more" row drops the doubled-trigger hint for it.
import { describe, it, expect, afterEach } from "vitest";
import { act, createRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SkillButton, SkillList } from "./SkillList.tsx";
import { AGENTS } from "../../../agents/registry.ts";
import { setLocale } from "../../../lib/i18n/index.ts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root | null = null;
let host: HTMLDivElement | null = null;

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  setLocale("ja");
});

function render(node: React.ReactNode): HTMLDivElement {
  act(() => root?.unmount());
  host?.remove();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  act(() => root!.render(node));
  return host;
}

function button(trigger: string): HTMLButtonElement {
  const el = render(<SkillButton btnRef={createRef()} open={false} disabled={false} trigger={trigger} onToggle={() => {}} />);
  return el.querySelector("button")!;
}

function list(trigger: string): HTMLDivElement {
  return render(
    <SkillList
      popRef={createRef()}
      selRef={createRef()}
      passive={false}
      skills={[]}
      items={[]}
      more={3}
      trigger={trigger}
      sel={0}
      query=""
      onHover={() => {}}
      onPick={() => {}}
      onMore={() => {}}
    />,
  );
}

function moreKey(trigger: string): { row: string; key: string | null } {
  const row = list(trigger).querySelector(".mirror-skill-more")!;
  return { row: row.textContent ?? "", key: row.querySelector("kbd")?.textContent ?? null };
}

describe("SkillButton", () => {
  it("draws pi's trigger as a one-character mark and names it in full in the tooltip", () => {
    const btn = button(AGENTS.pi.skillTrigger);
    expect(btn.textContent).toBe("/");
    expect(btn.title).toContain("/skill:");
  });

  it("never labels the button with more than one character, whatever the kind", () => {
    for (const a of Object.values(AGENTS)) {
      if (!a.caps.slashSkills) continue;
      const label = button(a.skillTrigger).textContent ?? "";
      expect([...label], a.id).toHaveLength(1);
    }
  });

  it("shows the generic glyph for a button-only kind", () => {
    expect(button("").textContent).toBe("✦");
  });
});

describe.each([
  ["ja", "スキル / コマンド"],
  ["en", "Skills / commands"],
])("wording in %s", (locale, name) => {
  it("names the whole trigger in the tooltip, and promises none to a button-only kind", () => {
    setLocale(locale);
    for (const trigger of [AGENTS.pi.skillTrigger, AGENTS.codex.skillTrigger]) {
      const title = button(trigger).title;
      expect(title.startsWith(name), title).toBe(true);
      expect(title).toContain(` ${trigger} `);
    }
    expect(button("").title).toBe(name);
  });

  it("names the list without any trigger wording", () => {
    setLocale(locale);
    expect(list(AGENTS.pi.skillTrigger).querySelector('[role="listbox"]')!.getAttribute("aria-label")).toBe(name);
  });
});

describe("SkillList show-more row", () => {
  it("names the doubled shortcut for a one-character trigger", () => {
    expect(moreKey("/").key).toBe("//");
    expect(moreKey("$").key).toBe("$$");
  });

  it("shows no shortcut for pi's trigger", () => {
    const { row, key } = moreKey(AGENTS.pi.skillTrigger);
    expect(key).toBeNull();
    expect(row).not.toContain("/skill:");
  });
});
