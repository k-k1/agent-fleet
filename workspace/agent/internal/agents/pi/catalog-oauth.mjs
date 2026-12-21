import { readSync, writeSync } from "node:fs";

const nativeFetch = globalThis.fetch;

// Pi can wait for its auth file lock before reaching fetch. Admit the
// exchange here, after that wait, and let Pi commit the rotated credential.
async function catalogFetch(input, options) {
  if (input !== "https://auth.openai.com/api/accounts/oauth/token" ||
      options?.method !== "POST" || options.body?.get("grant_type") !== "refresh_token") {
    throw new Error("Unexpected network request while resolving Pi catalog authentication");
  }
  const answer = Buffer.alloc(1);
  writeSync(3, "R");
  if (readSync(4, answer) !== 1 || answer[0] !== 89) {
    throw new Error("Pi catalog token refresh is no longer allowed");
  }
  const response = await nativeFetch(input, { ...options, redirect: "error" });
  let rejected = response.status === 401 || response.status === 403;
  if (response.status === 400) {
    const detail = await response.clone().json().catch(() => null);
    rejected = detail?.error === "invalid_grant";
  }
  if (rejected) writeSync(3, "U");
  return response;
}

// Pi's dispatcher setup assigns Undici's fetch during startup. Keep the
// gate installed for the entire lifetime of this auth-only process.
Object.defineProperty(globalThis, "fetch", {
  get: () => catalogFetch,
  set: () => {},
  configurable: false,
});
