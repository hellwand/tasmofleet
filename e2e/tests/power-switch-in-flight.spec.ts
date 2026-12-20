import type { Page, Route } from "@playwright/test";
import { test, expect } from "../support/fixtures";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// Two seconds is enough for what the page does by itself; the next telemetry would repair the switch much later.
// #1730: a live update that put a fresh, enabled switch in the place of one whose toggle was still out let a second
// press turn the relay back. The held-back update must not be lost either: a toggle whose answer never arrives swaps
// nothing, and the switch would offer the old state although the device switched.
const adam = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };
let app: App;
let env: Devenv;
test.beforeAll(async () => {
  test.setTimeout(120_000);
  env = await startDevenv();
  app = await startApp({
    env: { TASMOFLEET_AUTH_MODE: "header", TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32", TASMOFLEET_ADMIN_GROUPS: "adm" },
  });
  app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)]);
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

/** openList opens the device list and returns the id of the first device whose switch can be used */
async function openList(page: Page): Promise<string> {
  await page.setExtraHTTPHeaders(adam);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(app.url + "/devices");
  const row = page.locator("#devtable tbody tr").filter({ has: page.locator("td.pcell button:enabled") }).first();
  await expect(row).toBeVisible({ timeout: 30_000 });
  return (await row.getAttribute("data-id"))!;
}

/** hold keeps the toggle of device id out until release is called; end says what then happens to it */
async function hold(page: Page, id: string, end: (r: Route) => Promise<void>) {
  let release = () => {};
  const held = new Promise<void>((r) => (release = r));
  await page.route(`**/devices/${id}/power/*`, async (route) => {
    await held;
    await end(route);
  });
  return () => release();
}

const refresh = (page: Page) =>
  page.evaluate(() => (window as unknown as { htmx: { trigger(s: string, n: string): void } }).htmx.trigger("#devlive", "sse:resync"));

test("the device page leaves a switch alone while its toggle is out, also for a refresh already on its way", async ({ page }) => {
  const id = await openList(page);
  await page.goto(`${app.url}/devices/${id}`);
  const sw = page.locator("#devlive .dev-relay button").first();
  await expect(sw).toBeEnabled();
  const state = await sw.getAttribute("aria-checked");

  // a refresh asked for before the press, answered after it
  let answer = () => {};
  const late = new Promise<void>((r) => (answer = r));
  let asked = 0;
  await page.route(`**/devices/${id}/live?*`, async (route) => {
    asked++;
    await late;
    await route.continue();
  });
  await refresh(page);
  await expect.poll(() => asked).toBeGreaterThan(0);
  const release = await hold(page, id, (r) => r.continue());
  await sw.click();
  await expect(sw, "the switch is off while its request is out").toBeDisabled();
  const before = asked;
  const answered = page.waitForResponse((r) => r.url().includes(`/devices/${id}/live?`));
  answer();
  await (await answered).finished();
  await refresh(page);
  await page.waitForTimeout(500);
  expect(asked, "no refresh is asked for while the toggle is out").toBe(before);
  await expect(sw, "the late refresh did not bring an enabled switch").toBeDisabled();

  release();
  await expect(sw, "the device switched").not.toHaveAttribute("aria-checked", state!, { timeout: 20_000 });
  await expect(sw, "the switch can be used again").toBeEnabled();
});

test("the device page shows the new state when the answer to a toggle is lost", async ({ page }) => {
  const id = await openList(page);
  await page.goto(`${app.url}/devices/${id}`);
  const sw = page.locator("#devlive .dev-relay button").first();
  await expect(sw).toBeEnabled();
  const state = await sw.getAttribute("aria-checked");
  const release = await hold(page, id, async (r) => {
    await r.fetch(); // the device switches
    await page.waitForTimeout(1000); // its state event arrives and is held back
    await r.abort("connectionreset");
  });
  await sw.click();
  release();
  await expect(sw, "the state the device has now").not.toHaveAttribute("aria-checked", state!, { timeout: 2_000 });
  await expect(sw).toBeEnabled();
});

test("the device list shows the new state when the answer to a toggle is lost", async ({ page }) => {
  const id = await openList(page);
  const cell = page.locator(`#devtable tr[data-id="${id}"] td.pcell`);
  const sw = cell.locator("button").first();
  const state = await sw.getAttribute("aria-checked");
  await cell.evaluate((c) => {
    const w = window as unknown as { heldBack: number };
    w.heldBack = 0;
    document.addEventListener("htmx:sseBeforeMessage", (e) => {
      if (e.target === c && e.defaultPrevented && c.querySelector(".htmx-request")) w.heldBack++;
    });
  });
  const release = await hold(page, id, async (r) => {
    await r.fetch(); // the device switches
    await expect.poll(() => page.evaluate(() => (window as unknown as { heldBack: number }).heldBack)).toBeGreaterThan(0);
    await r.abort("connectionreset");
  });
  await sw.click();
  release();
  await expect(sw, "the state the device has now").not.toHaveAttribute("aria-checked", state!, { timeout: 2_000 });
  await expect(sw).toBeEnabled();
});

test("the lost answer of one relay leaves the other relay's switch alone while that one is out", async ({ page }) => {
  const id = await openList(page);
  const cell = page.locator(`#devtable tr[data-id="${id}"] td.pcell`);
  // the development devices have one relay each: give the cell a second one, as the server draws it
  await cell.evaluate((c) => {
    const b = c.querySelector("button")!.cloneNode(true) as HTMLElement;
    b.setAttribute("hx-post", b.getAttribute("hx-post")!.replace(/1$/, "2"));
    c.append(b);
    (window as unknown as { htmx: { process(e: Element): void } }).htmx.process(b);
  });
  const [one, two] = [cell.locator("button").nth(0), cell.locator("button").nth(1)];
  let lose = () => {};
  const lost = new Promise<void>((r) => (lose = r));
  let calls = 0;
  await page.route("**/devices/*/power/*", async (route) => {
    if (++calls === 1) {
      await lost;
      await route.abort("connectionreset");
    } // the second one stays out
  });
  await one.click();
  await two.click();
  await expect.poll(() => calls).toBe(2);
  // a state event of the device, held back by both
  await cell.evaluate((c) => c.dispatchEvent(new CustomEvent("htmx:sseBeforeMessage", { bubbles: true, cancelable: true, detail: { data: "<button>fresh</button>" } })));
  lose();
  await expect(one, "the toggle without an answer is over").toBeEnabled();
  await expect(two, "the other one is not").toBeDisabled();
});
