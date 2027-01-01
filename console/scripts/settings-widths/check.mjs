// Every settings page, measured at the widths between a phone and a desktop: no text is crushed to
// a few characters a line, and nothing is cut off at the side (#7603).
//
//   npm --prefix console run build
//   node console/scripts/settings-widths/check.mjs [--locale en|ja] [--only key,key] [--out DIR] [--port N]
//
// Two checks, because either alone misses the other's fault: a label that gives way to a wide
// control breaks into one character per line and overflows nothing, and a table that keeps its lines
// whole crushes nothing and runs out of the page.
//
// The pages come from the real bundle on the screenshot stub, with the fixtures that fill them
// turned on together (STUB_ENV). Each page is opened once and resized through the widths, and the
// pages are shared out between a few browsers: one to two minutes on a busy host. --out writes one
// picture per page and width, the page grown to its content.
import { spawn } from "node:child_process";
import fs from "node:fs";
import net from "node:net";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { checker, sleep, startBrowser, until } from "../lib/headless.mjs";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, "../../..");
const argv = process.argv.slice(2);
const arg = (n, d) => {
  const i = argv.indexOf(`--${n}`);
  return i >= 0 && argv[i + 1] ? argv[i + 1] : d;
};
const LOCALE = arg("locale", "ja");
if (!["en", "ja"].includes(LOCALE)) {
  console.error(`--locale must be en or ja, not ${LOCALE}`);
  process.exit(2);
}
const ONLY = arg("only", "").split(",").filter(Boolean);
const OUT = arg("out", "");
if (OUT) fs.mkdirSync(OUT, { recursive: true });
const WIDTHS = [390, 585, 800, 1280];
const BROWSERS = 5;
const SCOPES = ["me", "agents", "connections", "tenant", "deployment", "reports"];
// Crushed today, and rebuilt by part 2 of #7569, which takes them off this list. Printed, not failed.
const REBUILT = new Set(["ssm", "gcp", "tokens", "ssh"]);
const STUB_ENV = Object.fromEntries(
  [
    "SHOT_WIDE_SETTINGS", "SHOT_AGENTS_GUIDE", "SHOT_WS_GUIDE", "SHOT_OPS", "SHOT_CHAT", "SHOT_GCP", "SHOT_SSM_HOSTS", "SHOT_MCP_GUIDE",
    "SHOT_OUTSIDE_GUIDE", "SHOT_SETTINGS_GUIDE", "SHOT_TEAM_GUIDE", "SHOT_PREVIEW_GUIDE", "SHOT_MEMORY_GUIDE", "SHOT_MEMIO_GUIDE",
    "SHOTS_ADMIN", "SHOT_ADMIN_GUIDE", "SHOT_ADMIN_OUTSIDE", "SHOT_MACHINE_CLASSES",
    "SHOT_OPERATE_RUN", "SHOT_OPERATE_KEYS", "SHOT_OPERATE_SECURE", "SHOT_OPERATE_SIGNIN", "SHOT_OPERATE_GPU",
  ].map((k) => [k, "1"]),
);

const freePort = () =>
  new Promise((res, rej) => {
    const s = net.createServer();
    s.once("error", rej);
    s.listen(0, "127.0.0.1", () => {
      const { port } = s.address();
      s.close(() => res(port));
    });
  });
const PORT = Number(arg("port", 0)) || (await freePort());
const BASE = `http://127.0.0.1:${PORT}/`;

const ACCOUNT_BTN = "[...document.querySelectorAll('button')].find((b) => (b.textContent || '').includes('@'))";
const setWidth = (cdp, width, height = 900) => cdp.send("Emulation.setDeviceMetricsOverride", { width, height, deviceScaleFactor: 1, mobile: false });

async function openSettings(cdp) {
  await cdp.goto(BASE);
  const lang = await until(cdp.evaluate, "document.documentElement.lang", (v) => v === LOCALE, 100);
  if (lang !== LOCALE) throw new Error(`the Console came up in "${lang}", not "${LOCALE}"`);
  await until(cdp.evaluate, `!!${ACCOUNT_BTN}`, (v) => v, 200);
  await cdp.evaluate(`${ACCOUNT_BTN}.click()`);
  await until(cdp.evaluate, "document.querySelectorAll('[role=menuitem]').length", (v) => v > 0, 50);
  await cdp.evaluate("[...document.querySelectorAll('[role=menuitem]')].find((m) => /設定|Settings/.test(m.textContent || '')).click()");
  await until(cdp.evaluate, "document.querySelectorAll('.settings-rail-item').length", (v) => v > 0, 100);
}

// Resolves once the page has not changed for QUIET ms, or after the limit: a page that polls never
// goes quiet, and has drawn its answers long before.
const settled = (quiet = 400, limit = 2500) => `new Promise((res) => {
  const el = document.querySelector(".settings-content");
  let t = setTimeout(done, ${quiet});
  const end = setTimeout(done, ${limit});
  const ob = new MutationObserver(() => { clearTimeout(t); t = setTimeout(done, ${quiet}); });
  ob.observe(el, { subtree: true, childList: true, characterData: true });
  function done() { ob.disconnect(); clearTimeout(t); clearTimeout(end); res(el.innerText.length); }
})`;

// Crushed: a text on three lines or more that holds a few characters a line; in a button two lines are
// enough. Counted per text node from its line boxes, so a wrapped paragraph (many characters a line)
// and a column of short words (a node each) are not it. Cut off: a text whose box starts or ends
// beyond the page, or beyond an ancestor that hides its overflow without an ellipsis. Cut short: an
// ellipsis that leaves a few characters of it. What scrolls sideways in a box of its own is reached.
//
// The dates under a chart are placed, not flowed, so they are also held to their own axis: inside it
// and clear of each other. No fixture puts a tick at both ends, so the outermost two are moved there
// for a second look.
const MEASURE = `(() => {
  const content = document.querySelector(".settings-content");
  const page = content.getBoundingClientRect();
  const found = [];
  let texts = 0;
  const where = (el) => {
    const names = [];
    for (let n = el; n && n !== content && names.length < 3; n = n.parentElement) names.unshift(n.tagName.toLowerCase() + (n.className && typeof n.className === "string" ? "." + n.className.trim().split(/\\s+/).join(".") : ""));
    return names.join(" > ");
  };
  const walker = document.createTreeWalker(content, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const text = node.data.replace(/\\s+/g, " ").trim();
    const el = node.parentElement;
    if (!text || el.closest("option, style, script, .settings-crumb, svg")) continue;
    const range = document.createRange();
    range.selectNodeContents(node);
    // Only for a screen reader: clipped to a pixel (captions, legends).
    let unseen = false;
    for (let n = el; n && n !== content; n = n.parentElement) if (n.clientWidth <= 1 && getComputedStyle(n).position === "absolute") unseen = true;
    if (unseen) continue;
    const rects = [...range.getClientRects()].filter((r) => r.width > 0 && r.height > 0);
    if (!rects.length || getComputedStyle(el).visibility === "hidden") continue;
    texts++;
    const lines = new Set(rects.map((r) => Math.round(r.top))).size;
    const perLine = text.length / lines;
    if (lines >= (el.closest("button") ? 2 : 3) && perLine < 5) found.push(["crushed", text.slice(0, 40), lines + " lines of " + perLine.toFixed(1), where(el)]);
    const right = Math.max(...rects.map((r) => r.right));
    const left = Math.min(...rects.map((r) => r.left));
    let limit = page.right;
    let start = page.left;
    let by = "the page";
    let startBy = "the page";
    for (let n = el; n && n !== content; n = n.parentElement) {
      const cs = getComputedStyle(n);
      if (cs.overflowX === "auto" || cs.overflowX === "scroll") { limit = Infinity; start = -Infinity; break; }
      if (cs.overflowX !== "visible") {
        if (cs.textOverflow === "ellipsis" || cs.webkitLineClamp !== "none") {
          if (n.scrollWidth > n.clientWidth + 1 && n.clientWidth < 5 * parseFloat(cs.fontSize)) found.push(["cut short", text.slice(0, 40), "to " + n.clientWidth + "px", where(el)]);
          limit = Infinity;
          start = -Infinity;
          break;
        }
        const box = n.getBoundingClientRect();
        if (box.right < limit) { limit = box.right; by = where(n); }
        if (box.left > start) { start = box.left; startBy = where(n); }
      }
    }
    if (right > limit + 1) found.push(["cut off", text.slice(0, 40), Math.round(right - limit) + "px beyond " + by, where(el)]);
    if (left < start - 1) found.push(["cut off", text.slice(0, 40), Math.round(start - left) + "px before " + startBy, where(el)]);
  }
  const axes = [...content.querySelectorAll(".lh-xaxis")];
  for (const axis of axes) {
    const box = axis.getBoundingClientRect();
    const dates = [...axis.children].filter((d) => d.getClientRects().length);
    const inside = (d, when) => {
      const r = d.getBoundingClientRect();
      if (r.left < box.left - 1 || r.right > box.right + 1) found.push(["off the axis", d.textContent, when, where(d)]);
    };
    if (dates.length < 2) found.push(["no dates on the axis", "", dates.length + " shown", where(axis)]);
    dates.forEach((d, i) => {
      inside(d, "at its own place");
      if (i && d.getBoundingClientRect().left < dates[i - 1].getBoundingClientRect().right) found.push(["overlap", dates[i - 1].textContent + " / " + d.textContent, "", where(d)]);
    });
    for (const [d, at] of dates.length < 2 ? [] : [[dates[0], "0"], [dates[dates.length - 1], "1"]]) {
      const own = d.style.getPropertyValue("--at");
      d.style.setProperty("--at", at);
      inside(d, "moved to " + at);
      d.style.setProperty("--at", own);
    }
  }
  const over = content.scrollWidth - content.clientWidth;
  if (over > 1) found.push(["overflow", "", over + "px wider than the page", ""]);
  return { found, texts, axes: axes.length };
})()`;

async function shoot(cdp, width, name) {
  const h = await cdp.evaluate("document.querySelector('.settings-content').scrollHeight");
  await setWidth(cdp, width, Math.min(6000, h + 160));
  await sleep(150);
  await cdp.screenshot(path.join(OUT, `${name}-${width}.png`));
}

async function measurePage(cdp, scope, key, check) {
  const name = `${scope}/${key}`;
  const length = await cdp.evaluate(settled());
  check(length > 0, `${name}: draws something`, `${length} characters`);
  for (const width of WIDTHS) {
    await setWidth(cdp, width);
    await sleep(150);
    const { found, texts, axes } = await cdp.evaluate(MEASURE);
    check(texts > 0, `${name} at ${width}: has text to measure`, `${texts}`);
    if (key === "subscription") check(axes > 0, `${name} at ${width}: has a chart to measure`, `${axes}`);
    const said = found.map((f) => f.filter(Boolean).join(" | ")).join("\n         ");
    if (REBUILT.has(key) && said) console.log(`  #7569 ${name} at ${width} — ${said}`);
    else check(found.length === 0, `${name} at ${width}`, said);
    if (OUT) await shoot(cdp, width, `${scope}-${key.replace(/[^\w-]/g, "_")}`);
  }
  await setWidth(cdp, 1280);
  await sleep(100);
}

const railKeys = (cdp) => cdp.evaluate("[...document.querySelectorAll('.settings-rail-item')].map((e) => e.dataset.section)");
// A tenant or a deployment page fetches its rail; wait until it stops growing.
async function showScope(cdp, scope) {
  const there = await cdp.evaluate(`!!document.querySelector('.settings-scope[data-scope="${scope}"]')`);
  if (!there) throw new Error(`the stub shows no ${scope} scope`);
  await cdp.evaluate(`document.querySelector('.settings-scope[data-scope="${scope}"]').click()`);
  let keys = [];
  for (let same = 0, i = 0; same < 4 && i < 40; i++) {
    await sleep(150);
    const now = await railKeys(cdp);
    same = now.length && now.join() === keys.join() ? same + 1 : 0;
    keys = now;
  }
  return keys;
}

// The pages are shared out by a counter, not by scope: the scopes differ in size by ten times.
const pages = [];
let next = 0;
let listing = true;
// Every browser asked for, so that a run that fails or is stopped closes all of them, also those
// still starting.
const browsers = [];
async function work(check, list) {
  browsers.push(startBrowser({ size: "1280,900" }));
  const cdp = await browsers.at(-1);
  await cdp.send("Page.addScriptToEvaluateOnNewDocument", {
    source: `try { localStorage.setItem("af-display-settings", ${JSON.stringify(JSON.stringify({ locale: LOCALE }))}); } catch (e) {}`,
  });
  await setWidth(cdp, 1280);
  await openSettings(cdp);
  if (list) await list(cdp);
  let shown = "";
  while (listing || next < pages.length) {
    if (next >= pages.length) {
      await sleep(100);
      continue;
    }
    const [scope, key, add] = pages[next++];
    if (shown !== scope) await showScope(cdp, scope);
    shown = scope;
    const sel = (k) => `.settings-rail-item[data-section="${k}"]`;
    if (add) {
      await cdp.evaluate(`document.querySelector('${sel("addconnection")}').click()`);
      await until(cdp.evaluate, `!!document.querySelector('[data-add="${key}"]')`, (v) => v, 50);
      await cdp.evaluate(`document.querySelector('[data-add="${key}"]').click()`);
    } else {
      await until(cdp.evaluate, `!!document.querySelector('${sel(key)}')`, (v) => v, 50);
      await cdp.evaluate(`document.querySelector('${sel(key)}').click()`);
    }
    await measurePage(cdp, scope, key, check);
  }
  for (const l of cdp.logs) console.log("[page]", l);
}

const server = spawn(process.execPath, [path.join(ROOT, "console/scripts/shots/server.mjs"), "--port", String(PORT), "--locale", LOCALE], {
  stdio: ["ignore", "pipe", "inherit"],
  env: { ...process.env, ...STUB_ENV },
});
async function closeAll() {
  server.kill();
  await Promise.allSettled(browsers.map(async (b) => (await b).close()));
}
// A caller's timeout stops this with SIGTERM, which would leave the stub and the browsers running.
for (const signal of ["SIGTERM", "SIGINT"]) process.once(signal, () => closeAll().then(() => process.exit(1)));
await new Promise((res, rej) => {
  let out = "";
  const timer = setTimeout(() => rej(new Error("the stub did not start within 15 s")), 15000);
  server.stdout.on("data", (d) => {
    out += d;
    if (out.includes(`127.0.0.1:${PORT}`)) {
      clearTimeout(timer);
      res();
    }
  });
  server.once("exit", (c) => {
    clearTimeout(timer);
    rej(new Error(`the stub exited (${c}) before listening`));
  });
}).catch((e) => {
  console.error(e.message);
  server.kill();
  process.exit(2);
});
server.stdout.resume();

let code = 1;
try {
  const { check, report } = checker();
  // One browser lists the pages while the others already measure them.
  const list = async (cdp) => {
    const add = (scope, keys, ...rest) => pages.push(...keys.filter((k) => !ONLY.length || ONLY.includes(k)).map((k) => [scope, k, ...rest]));
    try {
      for (const scope of SCOPES) {
        const keys = await showScope(cdp, scope);
        check(keys.length > 0, `${scope}: has pages`, `${keys.length}`);
        add(scope, keys);
        if (scope !== "connections") continue;
        // The services that are not connected are behind "Add a connection".
        await cdp.evaluate(`document.querySelector('.settings-rail-item[data-section="addconnection"]').click()`);
        await cdp.evaluate(settled());
        add(scope, (await cdp.evaluate("[...document.querySelectorAll('[data-add]')].map((e) => e.dataset.add)")).filter((k) => !keys.includes(k)), true);
      }
    } finally {
      listing = false;
    }
  };
  const jobs = Array.from({ length: BROWSERS }, (_, i) => work(check, i === 0 ? list : null));
  await Promise.all(jobs);
  // A page that was renamed must not turn a run over the old name green.
  for (const k of ONLY) check(pages.some((p) => p[1] === k), `--only ${k}: is a settings page`);
  if (!ONLY.length) check(pages.length > 70, "found the pages of every scope", `${pages.length}`);
  code = report();
} catch (e) {
  console.error(e);
} finally {
  await closeAll();
}
process.exit(code);
