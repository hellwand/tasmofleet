import { test, expect } from "../support/fixtures";
import { App, freePort, ingressPrefix, startApp, startIngressProxy } from "../support/stack";
import type { Server } from "node:http";

// Home Assistant ingress (#443): a second listener next to the direct one. Only the Supervisor's proxy
// (here startIngressProxy, connecting from 127.0.0.2) may talk to it, and it signs every request in from
// the X-Remote-User-* headers: Home Assistant administrators are admins, everybody else is refused. The
// direct listener keeps local sign-in and never reads those headers.
let app: App;
let ingressURL: string;
let proxyURL: string;
let proxy: Server;
test.beforeAll(async () => {
  const port = await freePort();
  ingressURL = `http://127.0.0.1:${port}`;
  app = await startApp({
    env: { TASMOFLEET_ALLOW_INSECURE_HTTP: "true", TASMOFLEET_INGRESS_LISTEN: `127.0.0.1:${port}`, TASMOFLEET_INGRESS_PEER: "127.0.0.2" },
  });
  ({ url: proxyURL, server: proxy } = await startIngressProxy(ingressURL));
});
test.afterAll(async () => {
  proxy.close();
  await app.stop();
});

const admin = { "X-Test-HA-User-Id": "8f3c2a", "X-Test-HA-Name": "Anna Admin", "X-Test-HA-Groups": "system-users,system-admin" };

test("a Home Assistant admin opens TasmoFleet from the sidebar", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.goto(proxyURL + "/");
  await expect(page.getByRole("heading", { name: "Dashboard", exact: true })).toBeVisible();
  await expect(page.locator("summary.um-btn")).toContainText("Anna"); // the menu shows the first name
  // every link stays under the ingress path, so the next click goes through the Supervisor again
  await expect(page.locator(`nav[aria-label='Main'] a[href^="${ingressPrefix}/"]`).first()).toBeVisible();
  // an admin page: the Users list, where the Home Assistant admin is listed as managed by Home Assistant
  const users = await page.goto(proxyURL + "/users");
  expect(users?.status()).toBe(200);
  await expect(page.getByText("Home Assistant", { exact: true }).first()).toBeVisible();
});

// Why: the form is the Mode card's switch on Settings: the one account form a Home Assistant user had (the display name)
// is gone since the sidebar shows no form for a name that Home Assistant sets (#443).
test("a form posts through the ingress proxy with the browser's own origin headers", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.goto(proxyURL + "/settings/system?tab=general");
  const card = page.locator("#card-uimode");
  await card.getByRole("button", { name: "Switch to Simple mode" }).click();
  await expect(page).toHaveURL(new RegExp(`${ingressPrefix}/settings/system`));
  await expect(page.getByText("Simple mode is on.")).toBeVisible();
  await expect(page.locator("#card-uimode").getByRole("button", { name: "Switch to Full mode" })).toBeVisible();
});

test("a Home Assistant user who is not an admin is refused", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders({ ...admin, "X-Test-HA-User-Id": "u2", "X-Test-HA-Name": "Uma User", "X-Test-HA-Groups": "system-users" });
  const css: number[] = []; // the page's stylesheet comes through the Supervisor with the same user headers
  page.on("response", (r) => {
    if (/\/static\/[^?]+\.css/.test(r.url())) css.push(r.status());
  });
  const res = await page.goto(proxyURL + "/", { waitUntil: "load" });
  expect(res?.status()).toBe(403);
  expect(css.length).toBeGreaterThan(0);
  expect(css.every((s) => s === 200)).toBe(true);
  await expect(page.getByText("Only Home Assistant administrators can open TasmoFleet.")).toBeVisible();
  await expect(page.locator("nav[aria-label='Main']")).toHaveCount(0);
  await expect(page.getByRole("link", { name: /sign in/i })).toHaveCount(0);
});

test("without the Supervisor's user headers the page says to open it from the sidebar", { tag: "@core" }, async ({ page }) => {
  const res = await page.goto(proxyURL + "/");
  expect(res?.status()).toBe(403);
  await expect(page.getByText("Open TasmoFleet from the Home Assistant sidebar.", { exact: false })).toBeVisible();
  await expect(page.getByText("2026.10.4 or later", { exact: false })).toBeVisible();
});

test("the ingress port answers nobody but the Supervisor", { tag: "@core" }, async ({ request }) => {
  const forged = { "X-Remote-User-Id": "8f3c2a", "X-Remote-User-Groups": "system-admin" };
  expect((await request.get(ingressURL + "/", { headers: forged, maxRedirects: 0 })).status()).toBe(403);
  expect((await request.get(ingressURL + "/healthz", { maxRedirects: 0 })).status()).toBe(403);
  expect((await request.get(proxyURL + "/healthz", { maxRedirects: 0 })).status()).toBe(200);
});

test("forged Home Assistant headers on the direct port are ignored", { tag: "@core" }, async ({ request }) => {
  const res = await request.get(app.url + "/devices", {
    headers: { "X-Remote-User-Id": "8f3c2a", "X-Remote-User-Display-Name": "Mallory", "X-Remote-User-Groups": "system-admin" },
    maxRedirects: 0,
  });
  expect(res.status()).toBe(303);
  expect(res.headers()["location"]).toContain("/login");
});
