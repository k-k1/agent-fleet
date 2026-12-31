// The guard for a dom test file whose beforeEach holds settings saves back with
// cancelPrefsTimersForTest. Without that call a test there still passes on a fast run: the hydrate
// retry and the save delay only run out on a loaded host. This looks at what is armed instead.
import { expect, it } from "vitest";

type Settings = typeof import("../lib/settings.ts");

/** Declare before the file's other tests: the sync module stops arming hydrate retries after a few,
 *  and a later test would then find nothing armed with or without the hold. */
export function itHoldsPrefsSaves({ getSettings, setSettings, cancelPrefsTimersForTest }: Settings): void {
  it("holds settings saves back", () => {
    setSettings({ ttsEnabled: !getSettings().ttsEnabled });
    expect(cancelPrefsTimersForTest()).toEqual({ save: false, hydrateRetry: false });
  });
}
