// copilot's own screen suggests /login when it is signed out. A Workspace has no keychain, so that
// ends in offering to keep the token in a plain-text file: the Console's Copilot failure strings
// point to the GitHub connection and never to /login (#6621).
import { describe, it, expect } from "vitest";
import { errors as enErr } from "./locales/en/errors.ts";
import { errors as jaErr } from "./locales/ja/errors.ts";
import { sessions as enSessions } from "./locales/en/sessions.ts";
import { sessions as jaSessions } from "./locales/ja/sessions.ts";

const locales = [
  {
    locale: "en",
    errors: enErr,
    sessions: enSessions,
    remedy: ["GitHub connection", "Copilot plan", "stop and resume"],
    copy: /copy/i,
  },
  {
    locale: "ja",
    errors: jaErr,
    sessions: jaSessions,
    remedy: ["GitHub 接続", "Copilot のプラン", "停止して再開"],
    copy: /コピー/,
  },
] as const;

describe("Copilot sign-in failure strings", () => {
  for (const { locale, errors, sessions, remedy, copy } of locales) {
    it(`point to the GitHub connection, not /login (${locale})`, () => {
      for (const text of [
        errors["err.copilot_sign_in"],
        errors["err.prompt_left_in_box_model_failed"],
        sessions["start.initial_prompt_copilot_sign_in"],
        sessions["start.initial_prompt_left_model_load_failed"],
      ]) {
        for (const want of remedy) expect(text).toContain(want);
        expect(text).not.toContain("/login");
      }
    });

    // Stopping the session can lose what is still in the terminal's input box.
    it(`say to copy a held prompt before stopping the session (${locale})`, () => {
      for (const text of [
        errors["err.copilot_sign_in"],
        errors["err.prompt_left_in_box_model_failed"],
        sessions["start.initial_prompt_left_model_load_failed"],
      ]) {
        expect(text).toMatch(copy);
        expect(text.search(copy)).toBeLessThan(text.indexOf(remedy[2]));
      }
    });
  }
});
