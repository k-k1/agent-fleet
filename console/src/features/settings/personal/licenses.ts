// Opens the Console's third-party licence file in the Markdown pane.
//
// The file is generated at build time (scripts/afLicenses.js) and served at the Console's root.
// The pane carries only its URL, not its ~100 kB of text: the layout is written to storage on
// every change (DocView, layout/types.ts docUrl).
import { t } from "../../../lib/i18n/index.ts";
import { useLayoutStore } from "../../../layout/store.ts";
import { useSettingsUI } from "../store.ts";

/** The Markdown source and the same bytes as plain text, for a deployment that downloads `.md`. */
export const LICENSES_MD = "third-party-licenses.md";
export const LICENSES_TXT = "third-party-licenses.txt";

export function openThirdPartyLicenses(): void {
  // Settings is a modal over the layout: left open it would hide the pane this call opens.
  useSettingsUI.getState().closeSettingsThen(() =>
    useLayoutStore.getState().openTarget({
      content: { kind: "doc", docTitle: t("about.licenses_title"), docContent: "", docUrl: LICENSES_MD },
    }),
  );
}
