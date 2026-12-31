// Stand-ins for the Agent's ui-prefs, for tests that mock core/api/client.ts.
import { sameJSON, valueAt, withChanges, type PrefsChange, type PrefsCopy } from "../lib/settings/edits.ts";

const PREFS = "api/env/ui-prefs";
type Fn = (...a: any[]) => any;

/** The two client functions for a test that looks at what a save leaves stored rather than at how it
 *  is sent: an edit reaches the mock as the PUT of the copy it makes, and the mock's answer is the
 *  edit's. The copy is the last one the mock handed out, with what was written after it was asked. */
export function editsAsPut(apiMock: Fn, apiJSONMock: Fn): { api: Fn; apiJSON: Fn } {
  let copy: PrefsCopy = {};
  const written: PrefsChange[] = [];
  return {
    api: async (path: string, ...rest: unknown[]) => {
      const since = written.length;
      const res = await apiMock(path, ...rest);
      if (path === PREFS && res && typeof res === "object" && !res.error) {
        copy = withChanges(structuredClone(res), written.slice(since));
      }
      return res;
    },
    apiJSON: async (path: string, method: string, body: any, ...rest: unknown[]) => {
      if (path !== `${PREFS}/edit`) return apiJSONMock(path, method, body, ...rest);
      const next = withChanges(copy, body.changes);
      const res = await apiJSONMock(PREFS, "PUT", next);
      if (!res?.error) {
        copy = structuredClone(next);
        written.push(...body.changes);
      }
      return res;
    },
  };
}

/** An Agent that compares and stores like the real one. `down` makes every request fail; `loseAnswer`
 *  stores the next edit and answers as a proxy that lost the Agent. `old` has no edit route. */
export class FakePrefsAgent {
  requests: { method: string; path: string; body?: any }[] = [];
  down = false;
  loseAnswer = false;
  old = false;
  constructor(public stored: PrefsCopy = {}) {}

  api = async (path: string): Promise<any> => {
    if (path !== PREFS) return {};
    this.requests.push({ method: "GET", path });
    return this.down ? http(502) : structuredClone(this.stored);
  };

  apiJSON = async (path: string, method: string, body: any): Promise<any> => {
    if (!path.startsWith(PREFS)) return {};
    this.requests.push({ method, path, body: structuredClone(body) });
    if (this.down) return http(502);
    if (method === "PUT") {
      this.stored = JSON.parse(JSON.stringify(body));
      return { ok: true };
    }
    if (this.old) return http(404);
    const changes = JSON.parse(JSON.stringify(body)).changes as PrefsChange[];
    if (!changes.length || changes.length > 512) return { error: { code: "bad_edit", status: 400 } };
    if (changes.some((c) => !sameJSON(valueAt(this.stored, c.path), c.was ?? undefined))) {
      return { error: { code: "prefs_conflict", status: 409 } };
    }
    this.stored = sorted(withChanges(this.stored, changes)) as PrefsCopy;
    if (this.loseAnswer) {
      this.loseAnswer = false;
      return http(502);
    }
    return structuredClone(this.stored);
  };

  edits(): PrefsChange[][] {
    return this.requests.filter((r) => r.path === `${PREFS}/edit`).map((r) => r.body.changes);
  }
}

const http = (status: number) => ({ error: { code: `http_${status}`, message: "" } });

// Go writes a map with its names sorted.
function sorted(v: unknown): unknown {
  if (Array.isArray(v)) return v.map(sorted);
  if (!v || typeof v !== "object") return v;
  return Object.fromEntries(Object.entries(v).sort(([a], [b]) => (a < b ? -1 : 1)).map(([k, x]) => [k, sorted(x)]));
}
