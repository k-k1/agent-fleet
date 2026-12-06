// The SSM empty-state sentence is three i18n strings around a link. The English strings carry
// the separating spaces themselves, so trimming one of them reads "hosts.Settings → …/SSMto
// register one." with no failing test; this pins the assembled sentence in both locales.
import { afterEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { setLocale } from "../../lib/i18n/index.ts";

vi.mock("../../core/api/client.ts", async (orig) => {
  const real = (await orig()) as Record<string, unknown>;
  return { ...real, api: () => Promise.resolve([]) };
});

const { SsmStage } = await import("./SsmStage.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");

let root: Root | null = null;

async function render(locale: string): Promise<string> {
  setLocale(locale);
  const host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ToastProvider>
        <SsmStage busy={false} setBusy={() => {}} ssmProfiles={[]} onStarted={() => {}} layout="inline" onClose={() => {}} />
      </ToastProvider>,
    );
  });
  const hint = host.querySelector(".ui-field-hint");
  return hint?.textContent ?? "";
}

afterEach(async () => {
  await act(async () => root?.unmount());
  root = null;
  document.body.innerHTML = "";
  setLocale("ja");
});

describe("SsmStage empty state", () => {
  it("en: spaces around the Settings link", async () => {
    expect(await render("en")).toBe("No registered hosts. Settings → AWS profiles/SSM to register one.");
  });
  it("ja: no spaces are inserted", async () => {
    expect(await render("ja")).toBe("登録済みのホストがありません。設定 → AWS プロファイル/SSMで登録してください。");
  });
});
