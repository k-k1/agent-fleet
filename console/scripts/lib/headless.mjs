// Foundation for real-browser checks (used by scripts/pdf and scripts/doc).
//
// For checks that need neither CP nor Agent, it holds only three things: serve a temp directory
// over plain http, start headless Chromium, and drive CDP over a raw WebSocket. No puppeteer or
// playwright - the chromium baked into the image is used as it comes.
//
// Always take port 0: sessions share one container, and a fixed port collides with another
// session's server. On collision chromium silently falls back to the IPv6 side, so the failure
// shows up as "we were attached to a different browser" and is never noticed.
import { spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { sandboxArgs } from "./chromium-launch.mjs";

export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

const TYPES = {
  ".html": "text/html",
  ".js": "text/javascript",
  ".mjs": "text/javascript",
  ".css": "text/css",
  ".pdf": "application/pdf",
  ".wasm": "application/wasm", // drop this and wasm falls out of instantiateStreaming
  ".json": "application/json",
};

/** Serve a directory on a free port of 127.0.0.1.
 *
 *  The returned `requests` is the record of what was served (an array of `{ path, status }`).
 *  It is needed because what the page actually fetched never shows up in the DOM: measured, with
 *  the copy of the bundled assets (pdf.js cMaps / the standard 14 fonts) removed entirely,
 *  pdf:check still passed with all 11 checks OK. The only way to see it is the URLs requested and
 *  whether they could be served. */
export function serveDir(dir) {
  const requests = [];
  const server = http.createServer((req, res) => {
    const urlPath = req.url.split("?")[0];
    const file = path.join(dir, decodeURIComponent(urlPath));
    if (!file.startsWith(dir) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) {
      requests.push({ path: urlPath, status: 404 });
      res.writeHead(404).end("not found");
      return;
    }
    requests.push({ path: urlPath, status: 200 });
    res.writeHead(200, { "Content-Type": TYPES[path.extname(file)] || "application/octet-stream" });
    const body = fs.createReadStream(file);
    // A read error with no handler leaves the response open forever: the browser keeps waiting on
    // a body that will never come, and the check spends its whole deadline on a request that is
    // already dead. Cut the socket instead — a network error the page can see and report beats a
    // hang that only shows up as a timeout with no cause in it.
    body.on("error", () => res.destroy());
    body.pipe(res);
  });
  return new Promise((r) =>
    server.listen(0, "127.0.0.1", () => r({ server, requests, port: server.address().port })),
  );
}

// Where the real browser lives. It differs per environment and any of them may be absent:
//   - this Workspace container - /usr/bin/chromium (baked into the image)
//   - GitHub ubuntu-latest     - both /usr/bin/chromium and /usr/bin/google-chrome exist
//     (measured with a throwaway probe in ci.yml: Chromium 151.0.7922.0 /
//      Google Chrome 151.0.7922.173, CHROME_BIN=/usr/bin/google-chrome)
// Holding the default as a single path string is correct while that path exists and, on the day it
// stops existing, fails as "the debugging port never opens" without naming the cause (spawn's
// ENOENT goes nowhere because stdio is discarded). List the candidates and name the one chosen.
//
// The runner has no Japanese font at all (measured: `fc-list :lang=ja` returns 0; this container
// has Noto CJK baked in). Today's pdf:check / doc:check only look at whether something was drawn
// and whether the assets could be served, so the verdicts still hold - the Japanese sample stays
// green while it is drawn as tofu. But adding glyph, advance-width or screenshot comparison on top
// of this foundation would break in CI only, and that would need a font-install step.
const CHROMIUM_CANDIDATES = ["/usr/bin/chromium", "/usr/bin/chromium-browser", "/usr/bin/google-chrome", "/usr/bin/google-chrome-stable"];

const usable = (p) => {
  try {
    fs.accessSync(p, fs.constants.X_OK);
    return true;
  } catch {
    return false;
  }
};

/** Decide which browser binary to use. An explicitly named one (argument / CHROMIUM / CHROME_BIN)
 *  is never silently swapped for another - measuring with something other than what was asked for
 *  is the hardest failure to see. */
export function resolveChromium(explicit = "") {
  const asked = explicit || process.env.CHROMIUM || "";
  if (asked) {
    if (usable(asked)) return asked;
    throw new Error(`the specified browser is not executable: ${asked} (given via CHROMIUM or an argument)`);
  }
  const tried = [...CHROMIUM_CANDIDATES, process.env.CHROME_BIN || ""].filter(Boolean);
  const found = tried.find(usable);
  if (found) return found;
  throw new Error(
    "no real browser found. Point CHROMIUM=<path> at one, or install chromium. Looked in: " + tried.join(" "),
  );
}

/** Wait for the tab to exist and return its CDP target.
 *
 *  The debugging port opens BEFORE the first tab does: `/json/list` answers, with a list that
 *  has no `type === "page"` in it yet. Reading that list once and taking `.find(...)` blew up
 *  as `Cannot read properties of undefined (reading 'webSocketDebuggerUrl')` — measured twice
 *  on CI (2026-09-20 PR #806, 2026-09-22 PR #878), both times on a PR that touched no console
 *  file at all, and both times green on a re-run. Its fingerprint is SPEED: the step fails
 *  ~0.8s in, where the other known flake here (a docx check that misses its first document)
 *  takes the full 15s of an `until` timeout. So: wait for the tab, the same way the port above
 *  is waited for.
 *
 *  `fetchList` and `pause` are injected so the wait can be driven without a browser.
 *
 *  @param {number} port
 *  @param {{ tries?: number,
 *            fetchList?: (() => Promise<{type: string, webSocketDebuggerUrl?: string}[]>) | null,
 *            pause?: (ms: number) => Promise<void> }} [opts]
 */
export async function pickPageTarget(port, { tries = 100, fetchList = null, pause = sleep } = {}) {
  const list = fetchList || (async () => (await fetch(`http://127.0.0.1:${port}/json/list`)).json());
  let last = "";
  for (let i = 0; i < tries; i++) {
    try {
      const targets = await list();
      const page = targets.find((t) => t.type === "page" && t.webSocketDebuggerUrl);
      if (page) return page;
      // Say what WAS there. An endpoint answering with only a `browser` target and one
      // answering with nothing at all are different failures, and neither is visible
      // from the message this used to throw.
      last = `saw ${targets.length} target(s): ${targets.map((t) => t.type).join(", ") || "none"}`;
    } catch (e) {
      // The port is open, the endpoint is not serving yet: also "not there yet".
      last = `/json/list did not answer: ${e.message}`;
    }
    await pause(100);
  }
  throw new Error(`chromium opened a debugging port but never a page target (${last})`);
}

/** Start headless Chromium and return a handle with CDP connected. */
export async function startBrowser({ chromium = "", size = "1000,760" } = {}) {
  const bin = resolveChromium(chromium);
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "af-headless-"));
  const proc = spawn(bin, [
    "--headless=new", ...sandboxArgs(), "--disable-gpu", "--hide-scrollbars",
    "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0",
    `--user-data-dir=${dir}`, `--window-size=${size}`,
    // Headless answers "no hover, no pointer" by default. This is required when checking the
    // desktop appearance (workspace-notes, "Headless browser").
    "--blink-settings=primaryHoverType=2,availableHoverTypes=2,primaryPointerType=4,availablePointerTypes=4",
    "about:blank",
  ], { stdio: ["ignore", "ignore", "ignore"] });

  // A spawn failure (ENOENT / EACCES) is invisible by default: stdio is discarded, so it turns
  // into "the debugging port never opens" after a 12 second wait. Fail carrying the real reason.
  let spawnErr = null;
  proc.on("error", (e) => (spawnErr = e));
  const dispose = () => {
    proc.kill();
    try {
      fs.rmSync(dir, { recursive: true, force: true });
    } catch {}
  };
  // Until the handle is returned nobody else can end this browser, so a start that fails ends it.
  try {
    return await connect({ bin, dir, dispose, spawnError: () => spawnErr });
  } catch (e) {
    dispose();
    throw e;
  }
}

async function connect({ bin, dir, dispose, spawnError }) {
  let port = 0;
  for (let i = 0; i < 120 && !port; i++) {
    await sleep(100);
    if (spawnError()) throw new Error(`cannot start the browser: ${bin}: ${spawnError().message}`);
    try {
      port = Number(fs.readFileSync(path.join(dir, "DevToolsActivePort"), "utf8").split("\n")[0]) || 0;
    } catch {}
  }
  if (!port) throw new Error(`chromium did not open a debugging port (${bin})`);

  const ws = new WebSocket((await pickPageTarget(port)).webSocketDebuggerUrl);
  await new Promise((res, rej) => {
    const timer = setTimeout(() => rej(new Error("chromium did not accept the debugging connection within 10 s")), 10_000);
    ws.onopen = () => (clearTimeout(timer), res());
    ws.onerror = () => (clearTimeout(timer), rej(new Error("chromium refused the debugging connection")));
  });
  let id = 0;
  const pending = new Map();
  const logs = [];
  ws.onmessage = (e) => {
    const m = JSON.parse(e.data);
    if (m.id && pending.has(m.id)) {
      pending.get(m.id)(m);
      pending.delete(m.id);
    }
    if (m.method === "Runtime.exceptionThrown") {
      logs.push("exception: " + (m.params.exceptionDetails.exception?.description || m.params.exceptionDetails.text));
    }
  };
  const send = (method, params = {}) =>
    new Promise((res, rej) => {
      const i = ++id;
      pending.set(i, (m) => (m.error ? rej(new Error(`${method}: ${m.error.message}`)) : res(m.result)));
      ws.send(JSON.stringify({ id: i, method, params }));
    });
  const evaluate = async (expression) => {
    const r = await send("Runtime.evaluate", { expression, returnByValue: true, awaitPromise: true });
    if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description || "evaluate failed");
    return r.result.value;
  };
  await send("Page.enable");
  await send("Runtime.enable");
  // Where the page actually is. Two ways this does not answer, and both mean "not there yet"
  // rather than a failure of its own: Runtime.evaluate throws while the execution context is
  // being swapped for a new document, and it never answers AT ALL while a navigation is pending
  // on a server that has accepted the connection without replying (measured: the evaluation for
  // a page that never commits stays unresolved past two minutes, so awaiting it without a bound
  // hangs the whole check instead of failing it).
  const at = async () => {
    try {
      return await Promise.race([evaluate("location.href + '|' + document.readyState"), sleep(250).then(() => "")]);
    } catch {
      return "";
    }
  };
  return {
    send,
    evaluate,
    logs,
    // Page.navigate resolves when the navigation has been ISSUED, not when the document asked for
    // exists. A navigation issued while the browser is still bringing up its first tab can be
    // dropped outright, and then every later wait runs its full deadline against the PREVIOUS
    // document (about:blank on the first one) — a red run whose output holds no trace of the
    // cause. Measured in CI: doc:check took 16.7 s instead of 1.8 s and reported only
    // "missing: …" for the first of its three conversions, the rest green. So wait for the
    // document to be the one that was asked for, and re-issue the navigation once if it is not.
    // The deadline is wall-clock rather than a number of polls, because a poll that goes
    // unanswered is exactly the case being waited out.
    goto: async (url, ms = 5000) => {
      let last = "";
      for (let attempt = 0; attempt < 2; attempt++) {
        // Started, not awaited: Page.navigate answers when the navigation commits or fails, so a
        // server that accepts the connection and then says nothing leaves it unanswered forever
        // (measured: no reply in two minutes, with the whole check stopped on it). The verdict
        // comes from the document below; this only carries a refusal back.
        let navErr = "";
        send("Page.navigate", { url }).then(
          (r) => (navErr = r.errorText || ""),
          (e) => (navErr = e.message),
        );
        const deadline = Date.now() + ms;
        while (Date.now() < deadline) {
          if (navErr) throw new Error(`cannot open ${url}: ${navErr}`);
          last = await at();
          const [href, state] = last.split("|");
          if (href === url && state !== "loading") return;
          await sleep(50);
        }
      }
      throw new Error(`the page never became ${url} — it is at ${last || "a document that cannot be read"}`);
    },
    screenshot: async (out) => {
      const shot = await send("Page.captureScreenshot", { format: "png" });
      fs.writeFileSync(out, Buffer.from(shot.data, "base64"));
    },
    close: () => {
      ws.close();
      dispose();
    },
  };
}

/** Poll until the condition holds and return the last value read (returned even if it never holds). */
export async function until(evaluate, expression, want, tries = 100, waitMs = 100) {
  let last;
  for (let i = 0; i < tries; i++) {
    last = await evaluate(expression);
    if (want(last)) return last;
    await sleep(waitMs);
  }
  return last;
}

/** Result tally. Add with check(condition, label, detail); report() prints and decides the exit code. */
export function checker() {
  const ok = [];
  const bad = [];
  return {
    check: (cond, label, detail = "") => (cond ? ok : bad).push(label + (detail ? ` — ${detail}` : "")),
    report: () => {
      for (const line of ok) console.log("  OK   " + line);
      for (const line of bad) console.log("  NG   " + line);
      console.log(bad.length ? `\n${bad.length} NG` : `\nall ${ok.length} OK`);
      return bad.length ? 1 : 0;
    },
  };
}
