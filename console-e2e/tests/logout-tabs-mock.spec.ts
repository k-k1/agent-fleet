// Two tabs of one browser profile, and a logout in one of them while the other is in the middle of
// something (#7666). Drives the real build (console/dist); needs neither CP nor Docker. Only a real
// browser shows the order: a busy tab does not see the other tab's removals until its task ends.
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { test, expect, type BrowserContext, type Page } from "@playwright/test";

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

async function open(context: BrowserContext): Promise<Page> {
  const page = await context.newPage();
  await page.route("**/api/**", (route) => {
    const { pathname } = new URL(route.request().url());
    if (pathname === "/api/whoami") return route.fulfill({ json: { email: "me@example.invalid", auth_mode: "oauth" } });
    if (pathname === "/api/tenants") return route.fulfill({ json: { tenants: [] } });
    if (pathname === "/api/workspace") return route.fulfill({ json: { state: "stopped" } });
    return route.fulfill({ status: 404, json: {} });
  });
  await page.route("**/oauth2/logout", (route) => route.fulfill({ contentType: "text/html", body: "signed out" }));
  await page.goto(origin);
  await expect(page.locator("#root")).not.toBeEmpty();
  return page;
}

/** Through the account menu, as the member does it. */
async function signOut(page: Page) {
  await page.getByRole("button", { name: /me@example\.invalid/ }).click();
  await page.getByRole("menuitem", { name: /ログアウト/ }).click();
  await page.waitForURL("**/oauth2/logout");
}

// The stored names, the generation after a logout (console/src/lib/generation.ts) cut off.
const drafts = (page: Page) =>
  page.evaluate(() => Object.keys(localStorage).filter((k) => k.includes("draft")).map((k) => k.split("\u0001")[0]));

for (const full of [false, true]) {
  test(`a busy tab's late write does not outlive a logout${full ? ", with the store full" : ""}`, async ({ context }) => {
    const a = await open(context);
    const b = await open(context);
    if (full) {
      await a.evaluate(() => {
        // The Console's own keys fill the origin, so not even the mark fits before the clearing.
        let size = 1 << 20;
        for (let i = 0; size > 0; i++) {
          try {
            localStorage.setItem(`af.toolchains.fill${i}`, "x".repeat(size));
          } catch {
            size = Math.floor(size / 2);
          }
        }
      });
      await b.waitForTimeout(500);
    }
    // b reads, is busy across the logout, and writes what it held.
    const late = b.evaluate(
      () =>
        new Promise<void>((done) => {
          setTimeout(() => {
            const until = Date.now() + 4000;
            while (Date.now() < until);
            try {
              localStorage.setItem("af.memo-draft", "typed in b");
            } catch {
              /* with the store full, b's old view of it still refuses */
            }
            done();
          }, 0);
        }),
    );
    await signOut(a);
    await late;
    await expect(b.getByRole("alertdialog")).toBeVisible();
    await expect.poll(() => drafts(b)).toEqual([]);
    await b.evaluate(() => localStorage.setItem("af.memo-draft", "typed on"));
    expect(await drafts(b)).toEqual([]);

    await Promise.all([b.waitForEvent("load"), b.getByRole("alertdialog").getByRole("button").click()]);
    await expect(b.getByRole("alertdialog")).toHaveCount(0);
    await b.evaluate(() => localStorage.setItem("af.memo-draft", "after signing in"));
    expect(await drafts(b)).toEqual(["af.memo-draft"]);
  });
}
