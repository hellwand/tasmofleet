import { test, expect } from "../support/fixtures";
import { App, freePort, startApp, startIngressProxy } from "../support/stack";
import type { Server } from "node:http";

// The visible part of Home Assistant ingress (#443). Home Assistant owns the session, so inside the sidebar the
// menus say how the person signed in instead of offering a Sign out that ends nothing; the Users page is view only
// and points to Home Assistant; the Sign-in tab shows values as text because nothing there can be confirmed.
// The direct port keeps everything as before (users-page.spec.ts and the older specs guard that).
let app: App;
let proxyURL: string;
let proxy: Server;
test.beforeAll(async () => {
  const port = await freePort();
  app = await startApp({
    env: { TASMOFLEET_ALLOW_INSECURE_HTTP: "true", TASMOFLEET_INGRESS_LISTEN: `127.0.0.1:${port}`, TASMOFLEET_INGRESS_PEER: "127.0.0.2" },
  });
  ({ url: proxyURL, server: proxy } = await startIngressProxy(`http://127.0.0.1:${port}`));
});
test.afterAll(async () => {
  proxy.close();
  await app.stop();
});

const admin = { "X-Test-HA-User-Id": "8f3c2a8f3c2a8f3c2a8f3c2a8f3c2a8f", "X-Test-HA-Name": "Alex Morgan", "X-Test-HA-Groups": "system-users,system-admin" };
const line = "Signed in through Home Assistant";

// Why: Sign out ends a TasmoFleet session and there is none inside the sidebar; the line takes its place so a person who
// looks for the button sees why it is not there.
test("the account menu says it is signed in through Home Assistant and has no Sign out", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto(proxyURL + "/about");
  await page.locator("details.usermenu > summary").click();
  const menu = page.locator("details.usermenu");
  await expect(menu.locator(".um-name")).toHaveText("Alex Morgan");
  await expect(menu.locator(".um-role")).toHaveText("Admin");
  await expect(menu.locator("p.um-via")).toHaveText(line);
  await expect(menu.getByRole("button", { name: "Sign out" })).toHaveCount(0);
  await expect(page.locator("form[action$='/logout']")).toHaveCount(0);
});

test("at 375 the account sheet and the drawer say it too", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 375, height: 800 });
  await page.goto(proxyURL + "/about");
  await page.getByRole("link", { name: "Account", exact: true }).first().click();
  const sheet = page.locator("dialog#account-sheet");
  await expect(sheet.locator("p.um-via")).toHaveText(line);
  await expect(sheet.getByRole("button", { name: "Sign out" })).toHaveCount(0);
  await page.keyboard.press("Escape");
  await page.getByLabel("Open navigation", { exact: true }).click();
  const drawer = page.locator("dialog#nav-drawer");
  await expect(drawer.locator("p.dr-via")).toHaveText(line);
  await expect(drawer.locator("p.dr-via")).toBeInViewport({ ratio: 1 });
  await expect(drawer.getByRole("button", { name: "Sign out" })).toHaveCount(0);
});

// Why (safety rule 5): a Home Assistant administrator only views the Users page, and the people are managed in Home
// Assistant, so the page says that instead of sending the person to sign in as a local admin.
test("the Users page lists the Home Assistant admin, view only, with no Safeguards card", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.goto(proxyURL + "/users");
  await expect(page.getByText("managed in Home Assistant, under Settings › People")).toBeVisible();
  await expect(page.getByText("Sign in as a local or SSO admin")).toHaveCount(0);
  await expect(page.getByRole("link", { name: "Add local user" })).toHaveCount(0);
  await expect(page.locator("#users-safe-h")).toHaveCount(0);
  const row = page.locator(".urow", { hasText: "Alex Morgan" });
  await expect(row.locator(".urow-meta", { hasText: "Home Assistant" })).toBeVisible();
  await expect(row.locator(".urow-sub")).toHaveCount(0);
  await expect(row.getByRole("link", { name: /Details/ })).toBeVisible();
  await expect(row.locator("details.rowmenu")).toHaveCount(0);
});

test("the account page is facts only", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.goto(proxyURL + "/account");
  await expect(page.getByText("set in Home Assistant, under Settings › People")).toBeVisible();
  await expect(page.getByLabel("Display name")).toHaveCount(0);
  await expect(page.getByText("Email")).toHaveCount(0);
});

// Why: the sign-in settings ask to confirm every change and a Home Assistant sign-in cannot, so the tab shows values
// as text; the sidebar sign-in is a row of its own and AUTH_MODE is the direct port.
test("the Sign-in tab is view only with the sidebar row", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.goto(proxyURL + "/settings/system?tab=signin");
  const tab = page.locator("#sec-signin");
  await expect(tab.getByText("View only.")).toBeVisible();
  await expect(tab.locator(".sf[data-key='INGRESS']")).toContainText("Home Assistant administrators, as Admin");
  await expect(tab.locator(".sf[data-key='AUTH_MODE'] .lbl")).toHaveText("Direct port");
  await expect(tab.locator("input, select, textarea")).toHaveCount(0);
  await expect(tab.getByText("Asks you to confirm")).toHaveCount(0);
  await expect(tab.getByRole("button", { name: "Test sign-in provider" })).toHaveCount(0);
});
