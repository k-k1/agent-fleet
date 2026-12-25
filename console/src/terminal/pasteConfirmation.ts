import { t } from "../lib/i18n/index.ts";
import { askConfirm } from "../ui/confirmBridge.ts";

const PASTE_WARN_CHARS = 1000;

/** Whether a paste needs the member's consent. guarded: the pane is a shell or an SSM session,
 * where a pasted line can run on the machine behind it, so bracketed paste does not exempt it.
 * Elsewhere a program that asked for bracketed paste (an agent CLI's composer) receives the text
 * without running it. */
export function pasteNeedsConfirmation(text: string, guarded: boolean, bracketed: boolean): boolean {
  if (!guarded && bracketed) return false;
  return /[\r\n]/.test(text) || text.length > PASTE_WARN_CHARS;
}

export function confirmPaste(text: string): Promise<boolean> {
  const newline = /[\r\n]/.test(text);
  return askConfirm({
    title: t("onb.paste_confirm_title"),
    body:
      t("onb.paste_chars", { count: text.length }) +
      (newline ? t("onb.paste_lines", { lines: text.split(/\r\n|[\r\n]/).length }) : "") +
      t("onb.paste_suffix") +
      (newline ? t("onb.paste_newline_warn") : ""),
    confirmLabel: t("onb.paste_confirm"),
    danger: true,
  });
}

/** The bytes a paste sends: line ends become CR, as the Enter key sends them. Other control
 * characters except Tab become visible symbols or go: pasted text must not end a bracketed paste
 * early or press keys, and the dialog could not show them. */
export function normalizePaste(text: string): string {
  return (
    text
      .replace(/\r?\n/g, "\r")
      // eslint-disable-next-line no-control-regex
      .replace(/[\x00-\x08\x0b\x0c\x0e-\x1f]/g, (c) => String.fromCharCode(0x2400 + c.charCodeAt(0)))
      .replace(/\x7f/g, "\u2421")
      // eslint-disable-next-line no-control-regex
      .replace(/[\x80-\x9f]/g, "")
  );
}
