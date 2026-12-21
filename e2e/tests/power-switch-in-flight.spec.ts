import type { Locator, Page, Route } from "@playwright/test";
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
  env = await startDevenv(["-overview-shapes"]);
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

// Why (#1749): the answer for one relay draws the switches of all relays. An enabled switch in the place of one whose
// toggle is still out would let a second press turn that relay back, so only the pressed one may change.
for (const where of ["list", "page"] as const) {
  test(`the answer for one relay leaves the other relay's switch in flight (${where})`, async ({ page }) => {
    await openList(page);
    const row = page.locator("#devtable tbody tr").filter({ hasText: "ov-double-switch" });
    await expect(row.locator("td.pcell button:enabled")).toHaveCount(2, { timeout: 30_000 });
    const id = (await row.getAttribute("data-id"))!;
    if (where === "page") await page.goto(`${app.url}/devices/${id}`);
    const sw = page.locator(where === "list" ? `#devtable tr[data-id="${id}"] td.pcell button` : "#devlive .dev-relay button");
    await expect(sw).toHaveCount(2);
    const [one, two] = [sw.nth(0), sw.nth(1)];
    const [was1, was2] = [await one.getAttribute("aria-checked"), await two.getAttribute("aria-checked")];
    let release = () => {};
    const held = new Promise<void>((r) => (release = r));
    let calls = 0;
    await page.route(`**/devices/${id}/power/*`, async (route) => {
      calls++;
      if (route.request().url().endsWith("/power/2")) await held;
      else await expect.poll(() => calls).toBe(2); // the first answer comes after the second press
      await route.continue();
    });
    await one.click();
    await two.click();
    await expect(one, "the first relay shows its new state").not.toHaveAttribute("aria-checked", was1!, { timeout: 20_000 });
    await expect(one, "and can be used again").toBeEnabled();
    await expect(two, "the second one is still out").toBeDisabled();
    await expect(two).toHaveAttribute("aria-checked", was2!);
    release();
    await expect(two, "its own answer brings its state").not.toHaveAttribute("aria-checked", was2!, { timeout: 20_000 });
    await expect(two).toBeEnabled();
    await expect(one, "and leaves the first where it was").not.toHaveAttribute("aria-checked", was1!);
    expect(calls).toBe(2);
  });
}

// Why (#1749): a refusal for one relay must be readable although the cell is not drawn again.
test("the error of one relay is shown while the other relay is still out", async ({ page }) => {
  await openList(page);
  const cell = page.locator("#devtable tbody tr").filter({ hasText: "ov-double-switch" }).locator("td.pcell");
  await expect(cell.locator("button:enabled")).toHaveCount(2, { timeout: 30_000 });
  const html = await cell.innerHTML();
  await page.route("**/devices/*/power/*", async (route) => {
    if (route.request().url().endsWith("/power/2")) return; // stays out
    await page.waitForTimeout(300);
    await route.fulfill({ status: 502, contentType: "text/html", body: html + ' <small class="error" role="alert">The device is unreachable.</small>' });
  });
  await cell.locator("button").nth(0).click();
  await cell.locator("button").nth(1).click();
  await expect(cell.getByRole("alert")).toHaveText("The device is unreachable.");
  await expect(cell.locator("button").nth(0)).toBeEnabled();
  await expect(cell.locator("button").nth(1)).toBeDisabled();
});

// A press before htmx has taken the switch over is not sent.
const wired = (sw: Locator) =>
  expect.poll(() => sw.evaluateAll((bs) => bs.length === 2 && bs.every((b) => "htmx-internal-data" in b && !b.classList.contains("htmx-added")))).toBe(true);

// Why (#1749, review): a person at the keyboard presses relay 1, tabs on and presses relay 2. Whichever answer comes
// first, the focus must stay on the switch they pressed last, not fall back to the top of the page (#1568).
test("the relay pressed last keeps the focus when it is answered first", async ({ page }) => {
  await openList(page);
  const sw = page.locator("#devtable tbody tr").filter({ hasText: "ov-double-switch" }).locator("td.pcell button");
  await expect(sw.and(page.locator(":enabled"))).toHaveCount(2, { timeout: 30_000 });
  let release = () => {};
  const held = new Promise<void>((r) => (release = r));
  await page.route("**/devices/*/power/*", async (route) => {
    if (route.request().url().endsWith("/power/1")) await held;
    await route.continue();
  });
  await wired(sw);
  await sw.nth(0).focus();
  await page.keyboard.press("Space");
  await expect(sw.nth(0), "relay 1 is out").toBeDisabled();
  await sw.nth(1).focus();
  await page.keyboard.press("Space");
  await expect(sw.nth(1), "relay 2 is answered").toBeEnabled({ timeout: 20_000 });
  await expect(sw.nth(0), "relay 1 is still out").toBeDisabled();
  await expect(sw.nth(1)).toBeFocused();
  release();
  await expect(sw.nth(0)).toBeEnabled({ timeout: 20_000 });
  await expect(sw.nth(1), "also after the last answer").toBeFocused();
});

// Why (#1749, review): the second relay's success came a moment after the first one's refusal and wiped it unread.
test("the error of one relay survives the success of the other", async ({ page }) => {
  await openList(page);
  const cell = page.locator("#devtable tbody tr").filter({ hasText: "ov-double-switch" }).locator("td.pcell");
  await expect(cell.locator("button:enabled")).toHaveCount(2, { timeout: 30_000 });
  await wired(cell.locator("button"));
  const html = await cell.innerHTML();
  let release = () => {};
  const held = new Promise<void>((r) => (release = r));
  let calls = 0;
  await page.route("**/devices/*/power/*", async (route) => {
    calls++;
    if (route.request().url().endsWith("/power/2")) {
      await held;
      return route.continue();
    }
    await expect.poll(() => calls).toBe(2);
    await route.fulfill({ status: 502, contentType: "text/html", body: html + ' <small class="error" role="alert">The device is unreachable.</small>' });
  });
  await cell.locator("button").nth(0).click();
  await cell.locator("button").nth(1).click();
  await expect(cell.getByRole("alert")).toHaveText("The device is unreachable.");
  release();
  await expect(cell.locator("button").nth(1), "the success is in").toBeEnabled({ timeout: 20_000 });
  await expect(cell.getByRole("alert")).toHaveText("The device is unreachable.");
});
