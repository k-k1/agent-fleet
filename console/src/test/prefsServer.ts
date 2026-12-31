// Stand-ins for the Agent's ui-prefs, for tests that mock core/api/client.ts.
import { isMap, sameJSON, type PrefsChange, type PrefsCopy } from "../lib/settings/edits.ts";

const PREFS = "api/env/ui-prefs";
type Fn = (...a: any[]) => any;

const MAX_BYTES = 64 * 1024;
// Go escapes U+2028 and U+2029, three bytes each otherwise, as six.
const bytes = (text: string): number => new TextEncoder().encode(text.replace(/[\u2028\u2029]/g, "      ")).length;

// The Agent's edit (workspace/agent/internal/uiprefs/edit.go), on its own so that it does not share a
// mistake with the code under test: every change is checked before any is made.
function applyEdit(copy: PrefsCopy, body: any): { copy: PrefsCopy } | { error: { code: string; status: number } } {
  const bad = { error: { code: "bad_edit", status: 400 } };
  const text = JSON.stringify(body);
  if (new TextEncoder().encode(text).length > 4 * MAX_BYTES) return { error: { code: "too_large", status: 413 } };
  const changes = JSON.parse(text).changes as PrefsChange[];
  if (!Array.isArray(changes) || !changes.length || changes.length > 512) return bad;
  const paths = changes.map((c) => c.path);
  if (paths.some((p) => !Array.isArray(p) || p.some((n) => typeof n !== "string") || !p.length || p.length > 8 || p[0] === "")) return bad;
  if (paths.some((p, i) => paths.some((q, j) => i < j && p.slice(0, q.length).every((n, x) => n === q[x])))) return bad;
  for (const { path, was } of changes) {
    let v: unknown = copy;
    for (const name of path) {
      if (v == null) break;
      if (!isMap(v)) return { error: { code: "prefs_conflict", status: 409 } }; // something is in the way
      v = Object.hasOwn(v, name) ? v[name] : undefined;
    }
    if (!sameJSON(v ?? undefined, was ?? undefined)) return { error: { code: "prefs_conflict", status: 409 } };
  }
  const out = structuredClone(copy);
  for (const { path, now } of changes) {
    let at = out;
    for (const name of path.slice(0, -1)) at = (at[name] ??= {}) as PrefsCopy;
    if (now == null) delete at[path[path.length - 1]];
    else at[path[path.length - 1]] = now;
  }
  for (const k of ["memoryReview", "memoryReviewAuto"]) delete out[k]; // retiredPrefKeys
  if (bytes(JSON.stringify(out)) > MAX_BYTES) return { error: { code: "too_large", status: 413 } };
  return { copy: out };
}

/** The two client functions for a test that looks at what a save leaves stored rather than at how it
 *  is sent: an edit reaches the mock as the PUT of the copy it makes, and the mock's answer is the
 *  edit's. The copy is the last one the mock handed out, with what was written after it was asked. */
export function editsAsPut(apiMock: Fn, apiJSONMock: Fn): { api: Fn; apiJSON: Fn } {
  let copy: PrefsCopy = {};
  const written: PrefsChange[][] = [];
  return {
    api: async (path: string, ...rest: unknown[]) => {
      const since = written.length;
      const res = await apiMock(path, ...rest);
      if (path === PREFS && res && typeof res === "object" && !res.error) {
        copy = structuredClone(res);
        for (const changes of written.slice(since)) {
          const made = applyEdit(copy, { changes });
          if ("copy" in made) copy = made.copy;
        }
      }
      return res;
    },
    apiJSON: async (path: string, method: string, body: any, ...rest: unknown[]) => {
      if (path !== `${PREFS}/edit`) return apiJSONMock(path, method, body, ...rest);
      const made = applyEdit(copy, body);
      if (!("copy" in made)) return made;
      const res = await apiJSONMock(PREFS, "PUT", made.copy);
      if (!res?.error) {
        copy = structuredClone(made.copy);
        written.push(body.changes);
      }
      return res;
    },
  };
}

/** An Agent that compares and stores like the real one. `down` makes every request fail; `loseAnswer`
 *  stores the next edit and answers as a proxy that lost the Agent. `old` has no edit route,
 *  and only it takes the whole object. */
export class FakePrefsAgent {
  requests: { method: string; path: string; body?: any }[] = [];
  down = false;
  loseAnswer = false;
  old = false;
  constructor(public stored: PrefsCopy = {}) {}

  api = async (path: string): Promise<any> => {
    if (path !== PREFS) return {};
    this.requests.push({ method: "GET", path });
    if (this.down) return http(502);
    // The client answers an unchanged copy (a 304) with the very object it handed out before.
    const text = JSON.stringify(this.stored);
    if (this.last?.text !== text) this.last = { text, json: JSON.parse(text) };
    return this.last.json;
  };
  private last: { text: string; json: unknown } | null = null;

  apiJSON = async (path: string, method: string, body: any): Promise<any> => {
    if (!path.startsWith(PREFS)) return {};
    this.requests.push({ method, path, body: structuredClone(body) });
    if (this.down) return http(502);
    if (method === "PUT") {
      if (!this.old) return { error: { code: "reload_required", status: 410 } };
      this.stored = JSON.parse(JSON.stringify(body));
      return { ok: true };
    }
    if (this.old) return http(404);
    const made = applyEdit(this.stored, body);
    if (!("copy" in made)) return made;
    this.stored = sorted(made.copy) as PrefsCopy;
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
