import { test, expect } from "../support/fixtures";
import { App, startApp, startProxy } from "../support/stack";
import type { Server } from "node:http";

// Header mode behind a tiny forward-auth proxy. The only trusted peer is
// 127.0.0.2, which is the proxy's source address; direct connections from
// 127.0.0.1 must have their identity headers ignored.
let app: App;
let proxyURL: string;
let proxy: Server;
test.beforeAll(async () => {
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.2/32",
      TASMOFLEET_OPERATOR_GROUPS: "Tasmofleet Users",
      TASMOFLEET_ADMIN_GROUPS: "Tasmofleet Admins",
    },
  });
  ({ url: proxyURL, server: proxy } = await startProxy(app.url));
});
test.afterAll(async () => {
  proxy.close();
  await app.stop();
});

test("operator sees the app but not admin pages", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders({ "X-Test-User": "olivia", "X-Test-Groups": "Tasmofleet Users" });
  await page.goto(proxyURL + "/");
  await expect(page.getByRole("heading", { name: "Dashboard", exact: true })).toBeVisible();
  await expect(page.locator("summary.um-btn").getByText("olivia")).toBeVisible();
  await expect(page.getByRole("link", { name: "Audit" })).toHaveCount(0);
  const res = await page.goto(proxyURL + "/audit");
  expect(res?.status()).toBe(403);
});

test("admin sees the audit log", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders({ "X-Test-User": "adam", "X-Test-Groups": "Tasmofleet Users|Tasmofleet Admins" });
  await page.goto(proxyURL + "/audit");
  await expect(page.getByRole("heading", { name: "Audit log" })).toBeVisible();
});

test("a user without a mapped group is denied", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders({ "X-Test-User": "nina", "X-Test-Groups": "Unrelated" });
  const res = await page.goto(proxyURL + "/");
  expect(res?.status()).toBe(403);
  // #1085: no app shell whose links all refuse again; the card offers Sign out
  await expect(page.locator("nav[aria-label='Main']")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Sign out" })).toBeVisible();
});

test("forged identity headers on a direct connection are ignored", { tag: "@core" }, async ({ request }) => {
  const res = await request.get(app.url + "/devices", {
    headers: { "X-authentik-username": "mallory", "X-authentik-groups": "Tasmofleet Admins" },
    maxRedirects: 0,
  });
  expect(res.status()).not.toBe(200);
});

// Review F1: an anonymous client must not get its (multipart or huge) body parsed.
test("anonymous multipart and oversized posts are refused early", { tag: "@core" }, async ({ request }) => {
  const multipart = await request.post(app.url + "/devices/new", {
    multipart: { file: { name: "x.bin", mimeType: "application/octet-stream", buffer: Buffer.alloc(1024) } },
  });
  expect([403, 415]).toContain(multipart.status());
  const big = await request.post(app.url + "/devices/new", {
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    data: "a=" + "x".repeat(2 << 20),
  });
  expect(big.status()).toBe(403);
});

// #1599: the proxy's headers of an open event stream never change, so the server cannot see there that the proxy
// no longer admits the user. A header stream therefore ends at its first re-check (SSERecheck, 20 s, no setting on
// purpose) and the browser reconnects through the proxy, which checks the user again. The page must take that end
// as a reconnect, not as the end of live updates: the server closes the first stream, a second one opens and the
// indicator stays live. This waits for one real stream end, about 25 s.
test("a header stream ends at its re-check and reconnects through the proxy", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setExtraHTTPHeaders({ "X-Test-User": "adam", "X-Test-Groups": "Tasmofleet Users|Tasmofleet Admins" });
  const opened: string[] = [];
  const ended: string[] = [];
  page.on("request", (r) => {
    if (new URL(r.url()).pathname.endsWith("/events")) opened.push(r.url());
  });
  page.on("requestfinished", (r) => {
    if (new URL(r.url()).pathname.endsWith("/events")) ended.push(r.url());
  });
  await page.addInitScript(() => {
    const w = window as unknown as { __states: string[] };
    w.__states = [];
    new MutationObserver(() => w.__states.push(document.documentElement.getAttribute("data-live") ?? "")).observe(document.documentElement, {
      attributes: true,
      attributeFilter: ["data-live"],
    });
  });
  await page.goto(proxyURL + "/");
  await expect(page.getByRole("heading", { name: "Dashboard", exact: true })).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("data-live", "live", { timeout: 20_000 });
  // the server ended the first stream (the re-check), and the browser opened a new one through the proxy
  await expect.poll(() => ended.length, { timeout: 60_000, intervals: [1000] }).toBeGreaterThanOrEqual(1);
  await expect.poll(() => opened.length, { timeout: 30_000, intervals: [1000] }).toBeGreaterThanOrEqual(2);
  await expect(page.locator("html")).toHaveAttribute("data-live", "live", { timeout: 20_000 });
  const states = await page.evaluate(() => (window as unknown as { __states: string[] }).__states);
  expect(states.filter((s) => s !== "live"), "the indicator never left live").toEqual([]);
});
