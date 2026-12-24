// copilot's own screen suggests /login when it is signed out. A Workspace has no keychain, so that
// ends in offering to keep the token in a plain-text file: the Console's Copilot failure strings
// point to the GitHub connection and never to /login (#6621).
import { describe, it, expect } from "vitest";
import { errors as enErr } from "./locales/en/errors.ts";
import { errors as jaErr } from "./locales/ja/errors.ts";
import { sessions as enSessions } from "./locales/en/sessions.ts";
import { sessions as jaSessions } from "./locales/ja/sessions.ts";

describe("Copilot sign-in failure strings", () => {
  for (const [locale, errors, sessions] of [
    ["en", enErr, enSessions],
    ["ja", jaErr, jaSessions],
  ] as const) {
    it(`point to the GitHub connection, not /login (${locale})`, () => {
      for (const text of [
        errors["err.copilot_sign_in"],
        errors["err.prompt_left_in_box_model_failed"],
        sessions["start.initial_prompt_copilot_sign_in"],
      ]) {
        expect(text).toContain("GitHub");
        expect(text).not.toContain("/login");
      }
    });
  }
});
