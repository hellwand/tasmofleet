import { test, expect } from "../support/fixtures";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir, freePort } from "../support/stack";
import { checkTablePage, tablePageCases } from "../support/table-pages";

// The GPIO templates page, the Templates tab of Devices (#327, #1457), against the simulator fleet (devenv -template-shapes):
// groups, the chosen model layout, the preview that is confirmed once with the Apply button, and a transaction that
// applies the model layout to the deviating plug and ends with the tab showing Same.
let app: App;
let env: Devenv;
async function startTemplatesStack(): Promise<{ app: App; env: Devenv }> {
  const env = await startDevenv(["-template-shapes"]);
  const fwPort = await freePort();
  const app = await startApp({
    env: {
      TASMOFLEET_FIRMWARE_LISTEN: `127.0.0.1:${fwPort}`,
      TASMOFLEET_FIRMWARE_BASE_URL: `http://127.0.0.1:${fwPort}`,
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_OPERATOR_GROUPS: "ops",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_POLICY_RULES: JSON.stringify([{ command: "PowerOnState", want: "2", note: "e2e target" }]),
    },
  });
  expect(app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)])).toContain("created: tpl-nous-1");
  return { app, env };
}
test.beforeAll(async () => {
  ({ app, env } = await startTemplatesStack());
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

const operator = { "X-authentik-username": "olivia", "X-authentik-groups": "ops" };
const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };

async function readAll(page: import("@playwright/test").Page) {
  await page.goto(app.url + "/devices/templates");
  await page.getByRole("button", { name: "Read again" }).click();
  await expect(page.locator(".gt-card", { hasText: "tpl-nous-dev" })).toBeVisible({ timeout: 60_000 });
}

// Why: operators compare templates but never change devices.
test("templates tab: operators see the groups and no Apply", async ({ page }) => {
  await page.setExtraHTTPHeaders(operator);
  await readAll(page);
  await expect(page.getByRole("heading", { name: "GPIO templates", level: 1 })).toBeVisible();
  await expect(page.locator(".gt-row", { hasText: "tpl-nous-dev" }).getByText("Different pins")).toBeVisible();
  await expect(page.getByRole("button", { name: /^Make \d+ devices? match/ })).toHaveCount(0);
  await expect(page.locator("input[name=pick]")).toHaveCount(0);
  const r = await page.request.post(app.url + "/devices/templates/preview", { headers: operator, form: { csrf: "x", family: "esp8266", name: "x", ref: "1" } });
  expect(r.status()).toBe(403);
});

// Why (#1457): the templates are hardware setup used now and then, so they are the last tab under Devices and no
// longer a Policy tab. An address saved before the move (a bookmark, a link in an old message) still lands on the page,
// with its query.
test("templates tab: last under Devices, not a Policy tab, and the old address redirects", async ({ page }) => {
  await page.setExtraHTTPHeaders(operator);
  await page.goto(app.url + "/devices/templates");
  const tabs = page.getByRole("navigation", { name: "Devices", exact: true }).getByRole("link");
  await expect(tabs).toHaveText(["List", "Policy", "Device backups", "Templates"]);
  await expect(page.getByRole("navigation", { name: "Devices", exact: true }).getByRole("link", { name: "Templates" })).toHaveAttribute("aria-current", "page");
  await expect(page.getByRole("navigation", { name: "Policy views" })).toHaveCount(0);
  await page.goto(app.url + "/policy");
  await expect(page.getByRole("navigation", { name: "Policy views" }).getByRole("link")).toHaveText([/^Rules/, /^Deviating devices/, /^History/, /^Import \/ export/]);
  await page.goto(app.url + "/policy/templates?ref=1");
  await expect(page).toHaveURL(/\/devices\/templates\?ref=1$/);
  await expect(page.getByRole("heading", { name: "GPIO templates", level: 1 })).toBeVisible();
});

// Why: the "Make N devices match <name>…" button carries the model layout device's name, which a person chooses
// (a Tasmota DeviceName is up to 32 characters). .btn does not wrap, so on a phone a long name pushed the button
// past the card and the page scrolled sideways.
test("templates tab: a long device name in the Make button wraps instead of widening the card at 375 px", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 375, height: 800 });
  await readAll(page);
  const btn = page.getByRole("button", { name: /^Make \d+ devices? match/ }).first();
  await btn.evaluate((b) => {
    b.textContent = "Make 3 devices match kitchen-spotlight-with-a-32-char-n…";
  });
  const over = await page.evaluate(() => {
    const card = document.querySelector<HTMLElement>(".gt-card .gt-go")!.closest<HTMLElement>(".gt-card")!;
    return { card: card.scrollWidth - card.clientWidth, page: document.documentElement.scrollWidth - document.documentElement.clientWidth };
  });
  expect(over.card, "the card's content is wider than the card").toBeLessThanOrEqual(0);
  expect(over.page, "the page scrolls sideways").toBeLessThanOrEqual(0);
});

// Why: the two folds (Pins on the tab, Show the exact command on the preview) have no marker of their own: they
// rely on the browser's disclosure triangle. display: flex on a <summary> removes that triangle, which left them
// looking like plain grey text; a tap target of 44 px on a phone must be reached with padding, not with flex.
test("templates folds: the summaries keep their disclosure triangle and are 44 px tall at 375 px", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 375, height: 800 });
  await readAll(page);
  const check = async (sel: string) => {
    const s = page.locator(sel).first();
    await expect(s).toBeVisible();
    expect(await s.evaluate((e) => getComputedStyle(e).display), sel + " display").toBe("list-item");
    const box = await s.boundingBox();
    expect(box!.height, sel + " height").toBeGreaterThanOrEqual(44);
  };
  await check(".gt-pins > summary");
  await page.locator(".gt-card", { hasText: "tpl-offline" }).getByRole("button", { name: /^Make \d+ devices? match/ }).click();
  await check(".gt-exact > summary");
});

// Why: a tie names no model layout; choosing one is the person's decision and is not stored.
test("templates tab: a tied group asks for a model layout, choosing one compares against it", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await readAll(page);
  const tie = page.locator(".gt-card", { hasText: "tpl-tie-1" });
  await expect(tie.getByText("Choose a model layout.")).toBeVisible();
  await expect(tie.getByRole("button", { name: /^Make \d+ devices? match/ })).toHaveCount(0);
  await tie.locator(".gt-row", { hasText: "tpl-tie-1" }).getByRole("link", { name: "Use as model layout" }).click();
  await expect(page).toHaveURL(/\?ref=\d+/);
  const chosen = page.locator(".gt-card", { hasText: "tpl-tie-1" });
  await expect(chosen.getByText("Model layout: chosen")).toBeVisible();
  await expect(chosen.getByRole("link", { name: "Back to most common" })).toBeVisible();
});

// Why (#599): the tab must not look empty or stale while the devices answer. The readings taken before
// are drawn at once, each with its age; the page reads the devices by itself (the ring meanwhile) and
// swaps the result in.
test("templates tab: cached readings and their age are there at once, the refresh follows", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await readAll(page); // fills the cache
  let release!: () => void;
  const gate = new Promise<void>((r) => (release = r));
  let reads = 0;
  await page.route("**/devices/templates/read", async (route) => {
    reads++;
    await gate; // slow devices
    await route.continue();
  });
  await page.goto(app.url + "/devices/templates");
  const row = page.locator(".gt-row", { hasText: "tpl-nous-dev" });
  await expect(row).toBeVisible(); // while the refresh is still held
  await expect(row.locator(".gt-meta")).toContainText(/(just now|\d+s ago|\d+m ago)/);
  const busy = page.locator(".gt-refresh"); // the ring beside Read again; its words are for a screen reader
  await expect(busy).toHaveAttribute("aria-busy", "true");
  await expect(busy).toContainText("Reading the devices now");
  await expect(page.locator(".gt-bar").getByRole("button", { name: "Read again" })).toBeVisible();
  release();
  await expect(page.locator(".gt-refresh[aria-busy=true]")).toHaveCount(0); // locked-plug cannot be read: the line then says so
  await expect(page.locator("p.agebar")).toContainText("Refresh failed for 1 device");
  await expect(row).toBeVisible();
  expect(reads).toBe(1);
});

// Why: devices restart and relays may switch: the preview must say so and show what changes before anything else
// (the command is behind a fold), and the Apply button is the one confirmation: one click starts the transaction,
// which applies the model layout to one device and the tab ends up showing Same.
test("templates apply: the preview shows the changes first, one click applies, the tab shows Same", { tag: "@core" }, async ({ page }) => {
  test.setTimeout(180_000);
  await page.setExtraHTTPHeaders(admin);
  await readAll(page);
  const card = page.locator(".gt-card", { hasText: "tpl-nous-dev" });
  await expect(card.getByText(/most common/)).toBeVisible();
  await card.getByLabel("Include tpl-offline").uncheck(); // only the plug this test is about
  await card.getByRole("button", { name: /^Make \d+ devices? match/ }).click();
  await expect(page.getByRole("heading", { level: 1 })).toContainText("template to 1 device");
  await expect(page.getByText("Restarts the device.", { exact: true })).toBeVisible();
  await expect(page.getByText("A backup is taken first")).toBeVisible();
  await expect(page.locator("input[type=checkbox]")).toHaveCount(0); // one confirmation: the button
  // the exact command is there for whoever wants it, behind a fold, after the changes
  const dev = page.locator(".gt-card", { hasText: "tpl-nous-dev" }).first();
  await expect(dev.locator(".gt-exact")).not.toHaveAttribute("open", "");
  await dev.getByText("Show the exact command").click();
  await expect(dev.locator(".gt-cmd")).toContainText("Template {");
  // a click on Apply is the consent: no tick, no second step
  await page.getByRole("button", { name: /^Apply and restart 1 device/ }).click();
  await expect(page).toHaveURL(/\/transactions\/\d+/);
  await expect(page.getByRole("heading", { name: "Apply GPIO template", level: 1 })).toBeVisible();
  const done = page.locator(".upd-dev", { hasText: "tpl-nous-dev" });
  await expect(done.getByText("Applied", { exact: true })).toBeVisible({ timeout: 90_000 });
  await expect(page.locator("#txn-state")).toHaveText("Succeeded", { timeout: 30_000 });

  await readAll(page);
  await page.goto(app.url + "/devices/templates");
  await page.getByRole("button", { name: "Read again" }).click();
  await expect(page.locator(".gt-card", { hasText: "tpl-nous-dev" }).locator(".gt-row", { hasText: "tpl-nous-dev" }).getByText("Same", { exact: true })).toBeVisible({ timeout: 60_000 });
});

// Why: the devices can change between the preview and Apply (here one goes offline): Apply must not
// send anything on the old plan, it shows the fresh preview and starts no transaction.
test("templates apply: a device that vanished after the preview stops the apply", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setExtraHTTPHeaders(admin);
  await readAll(page);
  const card = page.locator(".gt-card", { hasText: "tpl-offline" });
  await card.getByRole("button", { name: /^Make \d+ devices? match/ }).click();
  await expect(page.locator(".gt-cmd").first()).toContainText("Template {");
  const r = await fetch(env.vars.DEVENV_CONTROL_URL + "/device/tpl-offline/off", { method: "POST" });
  expect(r.ok).toBeTruthy();
  await page.getByRole("button", { name: /^Apply and restart/ }).click();
  await expect(page.getByText(/changed since you looked/).first()).toBeVisible();
  await expect(page).not.toHaveURL(/\/transactions\/\d+$/);
  await page.goto(app.url + "/transactions");
  await expect(page.getByText("TX-0002")).toHaveCount(0);
});

// Why: a template transaction is never re-run, and operators are read-only for it.
test("template transaction: operators cannot cancel or retry it", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  for (const p of ["/transactions/1/cancel", "/transactions/1/retry"]) {
    const r = await page.request.get(app.url + p, { headers: operator });
    expect(r.status(), p).toBe(403);
  }
  const r = await page.request.get(app.url + "/transactions/1/retry", { headers: admin });
  expect(r.status()).toBe(409);
});

// Why: the preview and "Read again" read the devices live and Apply changes them, so none may be
// triggered cross-site: a POST without the CSRF token is refused, and a GET is not served at all.
test("templates routes: no CSRF token is refused, a GET does nothing", async ({ page }) => {
  const form = { family: "esp8266", name: "NOUS A1T", ref: "1", pick: "2", confirm: "1", digest: "x" };
  for (const p of ["/devices/templates/preview", "/devices/templates/read", "/devices/templates/apply"]) {
    const post = await page.request.post(app.url + p, { headers: admin, form });
    expect(post.status(), "POST " + p).toBe(403);
    const get = await page.request.get(app.url + p + "?family=esp8266&name=x&ref=1&pick=2", { headers: admin });
    expect([404, 405], "GET " + p).toContain(get.status());
  }
});

// What the person sees of the layout: the cards in reading order (the r1, r2 ... classes), the column
// stack each one sits in, the side of the page it is drawn on (what the person sees: at tablet width
// the browser may flow the stacks into columns by real height), and the device rows of each card in order.
async function layout(page: import("@playwright/test").Page) {
  return page.evaluate(() => {
    const cards = [...document.querySelectorAll<HTMLElement>(".cstack .gt-card")].map((c) => ({
      label: c.getAttribute("aria-label") ?? "",
      rank: Number([...c.classList].find((k) => /^r\d+$/.test(k))?.slice(1)),
      column: [...document.querySelectorAll(".cstack")].indexOf(c.closest(".cstack")!),
      side: c.getBoundingClientRect().left + c.getBoundingClientRect().width / 2 < window.innerWidth / 2 ? "left" : "right",
      rows: [...c.querySelectorAll(".gt-row .gt-name")].map((n) => n.textContent ?? ""),
    }));
    return cards.sort((a, b) => a.rank - b.rank).map((c) => `${c.rank} ${c.label} column ${c.column} ${c.side}: ${c.rows.join(", ")}`);
  });
}

// This test comes last: it runs a transaction of its own, and the tests above count on the transaction numbers.
// Why (#549, #547): the page refreshes itself while the person reads it, so a device's new verdict
// must not move any card. Here the Dimmer Board group goes from "one board differs" to "all match": the
// groups keep their order and their columns, and every group keeps its rows in the same order (the
// reference first, the others by id): only the chips change. The reference is the first row of its
// group, in its own colour. Checked at desktop width and at tablet width (800 px), where the cards must
// stay on the same side of the page too, although their height changes when a verdict does.
test("templates tab: a verdict that changes between two reads moves no group and no row", async ({ page }) => {
  test.setTimeout(180_000);
  await page.setExtraHTTPHeaders(admin);
  await readAll(page);
  const before = await layout(page);
  expect(before.length).toBeGreaterThanOrEqual(3);
  await page.setViewportSize({ width: 800, height: 1000 });
  const beforeTablet = await layout(page);
  expect(beforeTablet.some((l) => l.includes(" left:")) && beforeTablet.some((l) => l.includes(" right:")), "two columns at 800 px").toBe(true);
  await page.setViewportSize({ width: 1280, height: 720 });
  const card = () => page.locator(".gt-card", { hasText: "tpl-esp32-3" });
  const row = () => card().locator(".gt-row", { hasText: "tpl-esp32-3" });
  await expect(row().getByText("Different pins")).toBeVisible();
  // the reference of a group is its first row, in its own colour, and the only one (a tie has none)
  for (const g of await page.locator(".gt-card").all()) {
    if ((await g.locator(".gt-row").count()) === 0 || (await g.locator(".gt-choose").count()) > 0) continue;
    await expect(g.locator(".gt-row.is-ref")).toHaveCount(1);
    await expect(g.locator(".gt-row").first()).toHaveClass(/is-ref/);
  }

  await card().getByRole("button", { name: /^Make \d+ devices? match/ }).click();
  await page.getByRole("button", { name: /^Apply and restart 1 device/ }).click();
  await expect(page).toHaveURL(/\/transactions\/\d+/);
  await expect(page.locator("#txn-state")).toHaveText("Succeeded", { timeout: 90_000 });

  await page.goto(app.url + "/devices/templates");
  await expect(page.locator(".gt-refresh[aria-busy=true]")).toHaveCount(0, { timeout: 60_000 }); // the page's own read is done and swapped in
  await expect(row().getByText("Same", { exact: true })).toBeVisible();
  expect(await layout(page)).toEqual(before);
  await page.setViewportSize({ width: 800, height: 1000 });
  expect(await layout(page)).toEqual(beforeTablet);
});

// #821: the pin tables of the groups and the reference table of the preview page get the table layout
// guards at 1280 and 375 px like every other table (the list of pages is support/table-pages.ts).
// Why a stack of their own: the tests above apply templates and take a plug offline, so on their stack
// "Make N devices match" ends at "Nothing to apply" (no reference table) once they have run; the preview page
// is only a table on the fleet as the simulator starts it.
test.describe("table guards on a fresh stack", () => {
  let fresh: { app: App; env: Devenv };
  test.beforeAll(async () => {
    fresh = await startTemplatesStack();
  });
  test.afterAll(async () => {
    await fresh?.app.stop();
    await fresh?.env.stop();
  });
  for (const { page: tp, width } of tablePageCases({ lamp: () => "" }, "templates")) {
    test(`table page ${tp.name}: table guards at ${width}px`, async ({ page }) => {
      test.setTimeout(240_000);
      await checkTablePage(page, fresh.app.url, tp, width);
    });
  }
});
