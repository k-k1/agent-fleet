// Props for a control that must not open the browser's autofill or password-manager popup: notes,
// titles, filters, search boxes, names of things, numbers, and secrets (API keys, tokens, client
// secrets) in `type="password"`. Without an `autoComplete`/`name`, Chrome guesses a contact field
// and covers the UI with the saved e-mail address and "Manage addresses…".
//
// Spread it on every `<input>` Chrome fills (text/search/url/number/password/email/tel or no type)
// and every `<textarea>`: `<input {...NO_AUTOFILL} … />`. Only fields holding the user's own name,
// e-mail or login name keep an explicit `autoComplete` ("name", "email", "username").
// noAutofill.guard.test.ts fails on a control with neither, and on one that spells out "off".
//
// Never "off": Chrome ignores it for address/e-mail Autofill and honours it only for form history
// (Chromium issues 40093420 and 41239842, closed WontFix), which is how the popup kept showing on
// the project tree's filter with "off" in place. A token that is no autofill field type makes Chrome
// classify the field as unrecognised and offer no address suggestions for it; keep it a value the
// autocomplete spec will never define. Headless Chromium cannot show the popup, so a change here is
// checked in desktop Chrome with a saved address.
export const NO_AUTOFILL = { autoComplete: "af-no-autofill" } as const;
