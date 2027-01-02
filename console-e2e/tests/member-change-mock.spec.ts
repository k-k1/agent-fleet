// A sign-in that expires and another member's in the same browser, with no logout between them
// (#7668). Drives the real build (console/dist); needs neither CP nor Docker.
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { test, expect, type Page } from "@playwright/test";

const dist = path.join(path.resolve(__dirname, "../.."), "console", "dist");
let server: http.Server;
let origin = "";

test.beforeAll(async () => {
  server = http.createServer((req, res) => {
    const u = new URL(req.url || "/", "http://local");
    const relative =
      u.search === "?af-bootstrap" ? "base-bootstrap.js" : u.pathname === "/" ? "index.html" : u.pathname.replace(/^\/+/, "");
    const file = path.join(dist, relative);
    if (!file.startsWith(dist) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) {
      res.writeHead(404).end();
      return;
    }
    const type = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css" }[path.extname(file)];
    res.writeHead(200, { "content-type": type ?? "application/octet-stream" });
    fs.createReadStream(file).pipe(res);
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  origin = `http://127.0.0.1:${(server.address() as { port: number }).port}`;
});

test.afterAll(async () => {
  if (server) await new Promise<void>((resolve) => server.close(() => resolve()));
});

// The memo draft, the launch form's prompt and its held attachment, as stored. Names are cut at
// the logout generation (console/src/lib/generation.ts).
const held = (page: Page) =>
  page.evaluate(async () => {
    const live = (name: string) => {
      const marks = Object.keys(localStorage).filter((k) => k.startsWith("af.signed-out.")).sort();
      const mark = marks.at(-1)?.slice("af.signed-out.".length);
      return mark ? `${name}\u0001${mark}` : name;
    };
    const db = await new Promise<IDBDatabase>((ok) => {
      const req = indexedDB.open("af-drafts", 1);
      req.onsuccess = () => ok(req.result);
    });
    const attachment = await new Promise<unknown>((ok) => {
      const req = db.transaction("attachments").objectStore("attachments").get(live("af.launch-attach.repo"));
      req.onsuccess = () => ok(req.result);
    });
    db.close();
    const all = Object.entries({ ...localStorage }).map(([, v]) => v);
    return {
      memo: localStorage.getItem(live("af.memo-draft")),
      prompt: localStorage.getItem(live("af.launch-prompt.repo")),
      attachment: !!attachment,
      anywhere: all.some((v) => v.includes("first member's")),
    };
  });

test("another member finds nothing of the one whose sign-in expired", async ({ page }) => {
  let who: string | null = "key-a";
  let release = () => {};
  let gate: Promise<void> | null = null;
  await page.route("**/api/**", async (route) => {
    const { pathname } = new URL(route.request().url());
    if (pathname === "/api/whoami") {
      if (gate) await gate;
      if (!who) return route.fulfill({ status: 401, json: { error: { code: "unauthorized" } } });
      return route.fulfill({ json: { resolved_user: who, email: `${who}@example.invalid`, auth_mode: "oauth" } });
    }
    if (pathname === "/api/tenants") return route.fulfill({ json: { tenants: [] } });
    if (pathname === "/api/workspace") return route.fulfill({ json: { state: "stopped" } });
    return route.fulfill({ status: 404, json: {} });
  });
  const console_ = page.getByRole("button", { name: /key-.@example\.invalid/ });
  await page.goto(origin);
  await expect(console_).toBeVisible();
  await page.evaluate(async () => {
    localStorage.setItem("af.memo-draft", "first member's memo");
    localStorage.setItem("af.launch-prompt.repo", "first member's prompt");
    const db = await new Promise<IDBDatabase>((ok) => {
      const req = indexedDB.open("af-drafts", 1);
      req.onupgradeneeded = () => {
        if (!req.result.objectStoreNames.contains("attachments")) req.result.createObjectStore("attachments", { keyPath: "key" });
      };
      req.onsuccess = () => ok(req.result);
    });
    await new Promise<void>((ok) => {
      const tx = db.transaction("attachments", "readwrite");
      tx.objectStore("attachments").put({ key: "af.launch-attach.repo", at: Date.now(), items: [{ name: "a.txt", path: "/a" }] });
      tx.oncomplete = () => ok();
    });
    db.close();
  });
  const kept = { memo: "first member's memo", prompt: "first member's prompt", attachment: true, anywhere: true };

  // The sign-in expires: nothing of the Console is drawn, and nothing goes.
  who = null;
  await page.reload();
  await expect(page.locator(".identity-wait")).toBeVisible();
  await expect(console_).toHaveCount(0);
  expect(await held(page)).toEqual(kept);

  // The same member signs in again.
  who = "key-a";
  await page.reload();
  await expect(console_).toBeVisible();
  expect(await held(page)).toEqual(kept);

  // Another one does; until whoami has answered, nothing is drawn.
  who = "key-b";
  gate = new Promise((done) => (release = done));
  await page.reload({ waitUntil: "domcontentloaded" });
  await expect(page.locator(".identity-wait")).toBeVisible();
  await expect(console_).toHaveCount(0);
  gate = null;
  release();
  await expect(page.getByRole("button", { name: /key-b@example\.invalid/ })).toBeVisible();
  expect(await held(page)).toEqual({ memo: null, prompt: null, attachment: false, anywhere: false });
});
