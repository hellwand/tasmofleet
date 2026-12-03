import { test, expect } from "../support/fixtures";
import { contrast } from "../support/contrast";
import { menuFloatProblem } from "../support/layout";
import { hitBox } from "../support/target";
import { openAdvanced, pickForUpdate, quickPick, sendToDevices, txnState } from "../support/updates";
import type { Page } from "@playwright/test";
import { App, Devenv, freePort, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// Updates and transactions: the behaviour of the pages that only a browser shows
// (script hints, the device list on a phone, the open log while the page refreshes).
let app: App;
let env: Devenv;
test.beforeAll(async () => {
  env = await startDevenv(["-releases", "3"]); // three releases: the oldest folds under "Older releases"
  const fwPort = await freePort(); // the transaction pages come with the firmware server
  app = await startApp({
    env: {
      TASMOFLEET_FIRMWARE_LISTEN: `127.0.0.1:${fwPort}`,
      TASMOFLEET_FIRMWARE_BASE_URL: `http://127.0.0.1:${fwPort}`,
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_POLL_INTERVAL: "5s",
      TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE: env.vars.DEVENV_UPSTREAM_GITHUB_URL,
    },
  });
  expect(app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)])).toContain("created: plug-4m-http");
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };

test("push where possible with an ESP8266 selected: the form says it downloads instead", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await pickForUpdate(page, app.url, []);
  const hint = page.locator("[data-push-hint]");
  await openAdvanced(page);
  const delivery = page.locator("select[name=delivery]");
  await expect(hint).toBeHidden();
  await page.getByLabel("Select plug-4m-http").check();
  await expect(hint).toBeHidden(); // download delivery: every chip family can take it
  await delivery.selectOption("push");
  await expect(hint).toBeVisible();
  await expect(hint).toContainText("ESP32 devices only");
  await expect(hint).toContainText("1 selected device is an ESP8266");
  await expect(hint).toContainText("downloads its file instead");
  await delivery.selectOption("");
  await expect(hint).toBeHidden();
  // an ESP32 alone is fine for a push
  await delivery.selectOption("push");
  await page.getByLabel("Select plug-4m-http").uncheck();
  await page.getByLabel("Select esp32-dimmer").check();
  await expect(hint).toBeHidden();
});

/** scrollBoxes names the elements inside the roots that scroll on their own: overflow auto or scroll together with a
 *  computed max-height (the quick-select menu is a floating panel, not a box in the flow). */
const scrollBoxes = (page: Page, roots: string) =>
  page.evaluate((sel) => {
    const out: string[] = [];
    for (const root of document.querySelectorAll(sel)) {
      for (const el of [root, ...root.querySelectorAll("*")]) {
        if (el.closest(".menu-panel")) continue;
        const cs = getComputedStyle(el);
        if (/(auto|scroll)/.test(cs.overflowY) && cs.maxHeight !== "none") out.push(`${el.tagName}.${el.className}`);
      }
    }
    return out;
  }, roots);

// Why (#1146, A4-003): the picker was capped at 340 px and the review at 420 px, each a scroll box inside a page that
// scrolls too. With 41 devices it cut the eleventh row in half, there was no cue what was hidden, and on a phone the
// boxes trapped the page scroll. The page scrolls; no element of the picker or the review has overflow auto with a
// max-height, and every row of the list is whole.
for (const vp of [{ width: 1280, height: 800 }, { width: 375, height: 812 }]) {
  test(`the update picker and the review have no box that scrolls inside the page at ${vp.width} px`, async ({ page }) => {
    await page.setViewportSize(vp);
    await page.setExtraHTTPHeaders(admin);
    await page.goto(app.url + "/updates/new");
    expect(await scrollBoxes(page, ".upd-pick, .upd-prev")).toEqual([]);
    const list = page.locator(".upd-pick-list");
    expect(await list.evaluate((el) => el.scrollHeight <= el.clientHeight + 1)).toBe(true); // nothing is cut
    // a row is one tap target: the whole row ticks its device
    const row = page.locator("label.upd-pick-row", { hasText: "esp32-dimmer" });
    const before = await row.locator("input").isChecked();
    await row.locator(".upd-pick-name").click();
    expect(await row.locator("input").isChecked()).toBe(!before);
    await page.getByRole("button", { name: "Review update" }).click();
    await expect(page.getByRole("heading", { name: /^5 · Review/ })).toBeVisible();
    expect(await scrollBoxes(page, ".upd-pick, .upd-prev")).toEqual([]);
    const prev = page.locator(".upd-prev-list");
    expect(await prev.evaluate((el) => el.scrollHeight <= el.clientHeight + 1)).toBe(true);
  });
}

// Why (#1146): "N selected" and the filter are the controls of a long list, so they stay in view while the list scrolls
// with the page, under the page header.
test("the update picker's head sticks under the page header while the list scrolls", async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 667 });
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/updates/new");
  await page.evaluate(() => window.scrollTo(0, 500));
  const header = (await page.locator("header.top").boundingBox())!;
  const head = (await page.locator(".upd-pick-head").boundingBox())!;
  expect(Math.abs(head.y - (header.y + header.height))).toBeLessThanOrEqual(1.5);
  await expect(page.locator("[data-select-n]")).toBeInViewport();
});

// Why (#1146, A4-004): with every outdated device preselected and 40 rows, the only way to narrow was the menu. The
// filter hides rows by name, chip or version; select all and the quick picks act on the shown rows only (a pick that
// also changed rows the person cannot see would be a surprise), and the count says how many selected rows the filter
// hides, because those still go to the review. Enter in the filter must not submit the form.
test("the update picker filters the list and picks only what it shows", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await expect(async () => {
    // the picker offers a device once the first health poll has seen it
    await page.goto(app.url + "/updates/new");
    for (const n of ["esp32-dimmer", "plug-4m-http", "plug-4m"]) await expect(page.getByLabel(`Select ${n}`, { exact: true })).toBeEnabled({ timeout: 1000 });
  }).toPass({ timeout: 30_000 });
  const filter = page.getByRole("searchbox", { name: "Filter devices" });
  await expect(filter).toBeVisible();
  const rows = page.locator("label.upd-pick-row");
  const shown = page.locator("label.upd-pick-row:not([hidden])");
  const total = await rows.count();
  expect(total).toBeGreaterThan(4);
  const count = page.locator("[data-select-n]");
  await quickPick(page, "Devices that can be updated");
  const all = Number((await count.innerText()).split(" ")[0]);
  expect(all).toBeGreaterThan(2);
  // by name, and a second word narrows further
  await filter.fill("plug-4m");
  await expect(shown).toHaveCount(2);
  await filter.fill("plug-4m http");
  await expect(shown).toHaveCount(1);
  // Enter does not submit
  await filter.press("Enter");
  await expect(page).toHaveURL(/\/updates\/new$/);
  // None clears only the shown row; the rest keeps its tick and the count says so
  await quickPick(page, "None");
  await expect(page.getByLabel("Select plug-4m-http", { exact: true })).not.toBeChecked();
  await expect(count).toHaveText(`${all - 1} selected (${all - 1} hidden by the filter)`);
  await filter.fill("");
  await expect(shown).toHaveCount(total);
  await expect(count).toHaveText(`${all - 1} selected`);
  // a pick acts on the shown rows: only the dimmer comes back after None on everything
  await quickPick(page, "None");
  await filter.fill("dimmer");
  await expect(shown).toHaveCount(1);
  await quickPick(page, "Devices that can be updated");
  await expect(count).toHaveText("1 selected");
  await filter.fill("");
  await expect(count).toHaveText("1 selected");
  await expect(page.getByLabel("Select esp32-dimmer", { exact: true })).toBeChecked();
  // a filter that matches nothing says so
  await filter.fill("no such device");
  await expect(shown).toHaveCount(0);
  await expect(page.getByText("No device matches the filter.")).toBeVisible();
});

// Why: the "Select" quick selection is a menu like the row menus. In the preview review
//  it opened in the flow of the "1 · Devices" head, which grew to the menu's
// height and pushed the list down. It must float over the list instead, whole and on top (the
// list's card clips its overflow), on a desktop and on a phone.
for (const vp of [{ width: 1280, height: 800 }, { width: 375, height: 812 }]) {
  test(`the update picker's Select menu floats over the device list at ${vp.width} px`, async ({ page }) => {
    await page.setViewportSize(vp);
    await page.setExtraHTTPHeaders(admin);
    await page.goto(app.url + "/updates/new");
    const summary = page.locator(".upd-quick > summary");
    expect(await menuFloatProblem(summary)).toBeNull();
    const head = page.locator(".upd-pick .ulist-head");
    const h = (await head.boundingBox())!.height;
    await summary.click();
    const none = page.locator(".upd-quick .menu-item", { hasText: "None" });
    await expect(none).toBeVisible();
    expect((await head.boundingBox())!.height).toBe(h);
    // on top: the menu's last item is what a click there hits, not the list below it
    const b = (await none.boundingBox())!;
    expect(await page.evaluate(([x, y]) => !!document.elementFromPoint(x, y)?.closest(".upd-quick .menu-item"), [b.x + b.width / 2, b.y + b.height / 2])).toBe(true);
    await none.click();
    await expect(page.locator("[data-select-n]")).toHaveText("0 selected");
  });
}

/** openTxnLog sends a command to two devices and opens the log of the second one on the finished transaction's page. */
async function openTxnLog(page: Page): Promise<string> {
  await page.setExtraHTTPHeaders(admin);
  await sendToDevices(page, app.url, ["plug-4m-http", "plug-4m"]);
  const second = page.locator(".upd-row").nth(1);
  const name = (await second.locator(".upd-row-name").innerText()).trim();
  await second.click();
  await expect(page).toHaveURL(/\?job=\d+$/);
  await expect(page.locator("#log-h")).toHaveText(`Log · ${name}`);
  return name;
}

// Why: the page re-reads itself on every job event and every 3 s while it runs; the reader's open
// log must stay on the device they picked, also when two refreshes are in flight at once.
test("the open log stays on its device while the page refreshes itself", async ({ page }) => {
  const name = await openTxnLog(page);
  await page.evaluate(async () => {
    const htmx = (window as unknown as { htmx: { ajax: (m: string, u: string, o: object) => Promise<unknown> } }).htmx;
    const url = document.getElementById("txn")!.getAttribute("hx-get") ?? ""; // drawn with the log the page opened with: the refresh asks for the open one (batch.js)
    // the page keeps one refresh in flight (hx-sync): the second replaces the first, whose promise is rejected
    await Promise.allSettled([1, 2].map(() => htmx.ajax("GET", url, { source: "#txn", target: "#txn", swap: "none" })));
  });
  await page.waitForTimeout(300); // the settle step runs after the swap
  await expect(page.locator("#log-h")).toHaveText(`Log · ${name}`);
  await expect(page.locator(".upd-row[aria-current=true] .upd-row-name")).toHaveText(name);
});

type HtmxPage = { htmx: { trigger: (sel: string, ev: string) => void } };

// Why (#1076): the live region is the one thing a screen reader is told about the counts. It was rebuilt with the whole
// body on every job event and every 3 s, so a reader could not tell a change from a refresh. It is one element now, its
// text is the counts in words, and a refresh that brings the same counts touches neither it nor any other part: the
// keyboard focus on the log's button stays where it is.
test("the live region changes only with the counts, and a refresh leaves what did not change alone", async ({ page }) => {
  test.setTimeout(90_000);
  await openTxnLog(page);
  const asked: string[] = [];
  page.on("request", (r) => {
    if (r.url().includes("/live")) asked.push(r.url());
  });
  await page.getByRole("button", { name: "Copy log" }).focus();
  await page.evaluate(() => {
    const w = window as unknown as { __kept: { live: Element; log: Element; mutations: number } };
    const live = document.getElementById("txn-live")!;
    w.__kept = { live, log: document.getElementById("log-lines")!, mutations: 0 };
    new MutationObserver((m) => {
      w.__kept.mutations += m.length;
    }).observe(live, { subtree: true, childList: true, characterData: true, attributes: true });
  });
  for (let i = 0; i < 6; i++) {
    await page.evaluate(() => (window as unknown as HtmxPage).htmx.trigger("#txn", "sse:resync"));
    await page.waitForTimeout(1700); // 10 s in all
  }
  expect(asked.length, "the page asked for its refresh").toBeGreaterThanOrEqual(6);
  const kept = await page.evaluate(() => {
    const w = window as unknown as { __kept: { live: Element; log: Element; mutations: number } };
    return {
      sameLive: document.getElementById("txn-live") === w.__kept.live,
      sameLog: document.getElementById("log-lines") === w.__kept.log,
      mutations: w.__kept.mutations,
      focus: document.activeElement?.textContent,
      statusInBody: document.querySelectorAll("#txn [role=status], #txn [aria-live]").length,
    };
  });
  expect(kept).toEqual({ sameLive: true, sameLog: true, mutations: 0, focus: "Copy log", statusInBody: 0 });
  await expect(page.locator("#txn-live")).toHaveText("2 of 2 done");
});

// Why (#1243): the name of a device in a row is the way to the device; the rest of the row selects the log. A click on
// the name does not select the row (it leaves the page), and a modified click is the browser's.
test("the device's name in a row opens the device, the rest of the row its log", async ({ page }) => {
  const name = await openTxnLog(page);
  const row = page.locator(".upd-row[aria-current=true]");
  await expect(row.locator(".upd-row-dev")).toHaveText(name);
  const url = page.url();
  await row.locator(".upd-row-dev").click();
  await expect(page).toHaveURL(/\/devices\/\d+$/);
  await page.goBack();
  await expect(page).toHaveURL(url); // the selection is in the address: Back lands on the same row
  await expect(page.locator(".upd-row[aria-current=true] .upd-row-name")).toHaveText(name);
});

// Why (#1075): the quick selection and "Older releases" are the design system's link buttons (32 px target), and
// the log's links reach 24 px: they were 18, 24 and 15 px tall, too small for a finger or a tremor (WCAG 2.5.8).
test("the new update's links are real targets at 1280 px", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.setExtraHTTPHeaders(admin);
  const older = page.locator(".upd-older > summary");
  await expect(async () => {
    await page.goto(app.url + "/updates/new");
    await expect(older).toBeVisible({ timeout: 1000 }); // the releases come from the fake upstream once it is fetched
  }).toPass({ timeout: 30_000 });
  const quick = page.locator(".upd-quick > summary");
  const missed = [...(await hitBox(quick)), ...(await hitBox(older))];
  expect(missed).toEqual([]);
  for (const [what, el] of [["Select", quick], ["Older releases", older]] as const) {
    const h = (await el.boundingBox())!.height;
    expect(h, `${what} is a link button: 32 px high`).toBeGreaterThanOrEqual(32);
  }
  // making them taller must not make the head taller
  const head = (await page.locator("#dev-h").evaluate((e) => e.closest(".ulist-head")!.getBoundingClientRect().height));
  expect(head).toBeLessThan(50);
});

test("the open log's links are 24 px targets at 1280 px", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await openTxnLog(page);
  const links = page.locator(".upd-log-acts a, .upd-log-acts button");
  expect(await links.count()).toBeGreaterThan(0);
  const missed: string[] = [];
  for (let i = 0; i < (await links.count()); i++) missed.push(...(await hitBox(links.nth(i))));
  expect(missed).toEqual([]);
});

// Why (#419-U review): between 45rem and 75rem the card stacks are two balanced columns, so the Devices
// card is only half the page wide there; a second column of rows squeezed the names to a letter per
// line. Two columns of rows only where the wide stack spans two columns (from 75rem).
for (const width of [800, 1024]) {
  test(`the update picker keeps device names readable at ${width} px`, async ({ page }) => {
    test.setTimeout(120_000);
    await page.setViewportSize({ width, height: 900 });
    await page.setExtraHTTPHeaders(admin);
    await page.goto(app.url + "/updates/new");
    // the longest row: a device whose login failed carries the reason beside its chip and version
    await expect(async () => {
      await page.reload();
      await expect(page.locator(".upd-pick-why", { hasText: "Login to the device failed" })).toBeVisible();
    }).toPass({ timeout: 60_000 });
    const squeezed = await page
      .locator(".upd-pick-name")
      .evaluateAll((els) => els.filter((e) => e.getBoundingClientRect().width < 96).map((e) => e.textContent?.trim()));
    expect(squeezed, "device names narrower than 6rem").toEqual([]);
  });
}

// Why (#419-U review): the update preview splits the free width 3:2 between the devices and "What
// happens" (flex 2 1 300px); the New update page's plan rule must not reach it and shrink it to 1 part.
test("the update preview keeps What happens at two parts of the width", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.setExtraHTTPHeaders(admin);
  await pickForUpdate(page, app.url, ["esp32-dimmer"]);
  await page.getByRole("button", { name: "Review update" }).click();
  const what = page.locator(".upd-what");
  await expect(what).toBeVisible();
  expect(await what.evaluate((e) => getComputedStyle(e).flexGrow)).toBe("2");
});

// Why (#1073): the progress bar drew each state in a tint of its hue, the running part at 55 % opacity: 2.2 to 2.7:1
// against the track (3:1 is the least a graphic needs), and done and running differed by hue alone, so a user who
// cannot tell green and blue apart could not read the progress. Every part now reaches 3:1 in both themes, and the
// states differ by shape: done is one solid bar, running is stripes with gaps, failed is a checker over two rows.
// The styleguide's transaction card has all three.
for (const scheme of ["light", "dark"] as const) {
  test(`the transaction bar's parts reach 3:1 against the track and differ by shape (${scheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await page.setExtraHTTPHeaders(admin);
    await page.goto(app.url + "/styleguide");
    const bar = page.locator(".txn-card .seg-bar").first();
    await expect(bar).toBeVisible();
    const track = await bar.evaluate((el) => getComputedStyle(el).backgroundColor);
    const parts = await bar.locator("rect").evaluateAll((rs) =>
      rs.map((r) => {
        const cs = getComputedStyle(r);
        return { tone: [...r.classList].find((c) => c.startsWith("t-")) ?? "", fill: cs.fill, opacity: cs.opacity, y: r.getAttribute("y"), x: Number(r.getAttribute("x")), w: Number(r.getAttribute("width")) };
      }),
    );
    expect(parts.length).toBeGreaterThan(3);
    for (const p of parts) {
      expect(p.opacity, `${p.tone}: a dimmed part loses contrast`).toBe("1");
      expect(await contrast(page, p.fill, track), `${scheme}: ${p.tone} ${p.fill} on the track ${track}`).toBeGreaterThanOrEqual(3);
    }
    const of = (tone: string) => parts.filter((p) => p.tone === tone);
    expect(of("t-ok"), "done is one solid bar").toHaveLength(1);
    const run = of("t-accent");
    expect(run.length, "running is stripes").toBeGreaterThan(2);
    for (let i = 1; i < run.length; i++) expect(run[i].x, "a gap between two stripes").toBeGreaterThan(run[i - 1].x + run[i - 1].w);
    expect(new Set(of("t-danger").map((p) => p.y)).size, "failed is a checker over two rows").toBe(2);
  });
}

// Why (#1135, A4-006): the release cards drew a hidden radio and a hairline border at 1.29:1 against the card, so an unselected
// release was hard to see as a choice at all. The release is a radio card like every other (visible 16 px radio), and the
// card in the update flow, here the release and the preview's When, has the control border: 3:1 or more in both themes
// (WCAG 1.4.11).
for (const scheme of ["light", "dark"] as const) {
  test(`the update flow's radio cards have a visible radio and a 3:1 border (${scheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await page.setExtraHTTPHeaders(admin);
    await pickForUpdate(page, app.url, ["esp32-dimmer"]);
    const check = async (card: ReturnType<Page["locator"]>, where: string) => {
      const m = await card.evaluate((el) => {
        const cs = getComputedStyle(el);
        const r = getComputedStyle(el.querySelector("input")!);
        const box = el.querySelector("input")!.getBoundingClientRect();
        return { border: cs.borderTopColor, surface: getComputedStyle(el.parentElement!.closest(".ucard") ?? document.body).backgroundColor, opacity: r.opacity, w: box.width };
      });
      expect(m.opacity, `${where}: the radio is drawn`).toBe("1");
      expect(m.w, `${where}: the radio is a real control`).toBeGreaterThanOrEqual(16);
      expect(await contrast(page, m.border, m.surface), `${scheme} ${where}: border ${m.border} on ${m.surface}`).toBeGreaterThanOrEqual(3);
    };
    await check(page.locator(".upd-rel .rcard:not(:has(input:checked))").first(), "an unselected release");
    await page.getByRole("button", { name: "Review update" }).click();
    await expect(page.locator(".upd-when")).toBeVisible();
    await check(page.locator(".upd-when .rcard:not(:has(input:checked))").first(), "the unselected When card");
  });
}

// Why (#1146, WCAG 2.4.11): the picker's head sticks under the header at every width and, on a phone, the Review
// update row is fixed above the status bar. A person tabbing through 40 checkboxes must never have the focused row
// hidden under either, so the page keeps scroll padding for both (the same rule as the Activity heads, #1487).
// the fleet of the test stack is short, so the window is low enough that the list has to scroll
for (const vp of [{ width: 1280, height: 420 }, { width: 375, height: 667 }]) {
  test(`keyboard focus in the update picker never lands under its sticky head or the action row at ${vp.width} px`, async ({ page }) => {
    test.setTimeout(120_000);
    await page.setViewportSize(vp);
    await page.setExtraHTTPHeaders(admin);
    await page.goto(app.url + "/updates/new");
    const covered: string[] = [];
    const probe = () =>
      page.evaluate(() => {
        const el = document.activeElement as HTMLElement;
        if (!el || !el.closest(".upd-pick-row")) return "";
        const r = el.getBoundingClientRect();
        const head = document.querySelector(".upd-pick-head")!.getBoundingClientRect().bottom;
        const go = document.querySelector(".upd-go")!;
        const goTop = getComputedStyle(go).position === "fixed" ? go.getBoundingClientRect().top : Infinity;
        const name = (el.getAttribute("aria-label") || "").slice(0, 24);
        if (r.top < head - 1) return `${name} top ${Math.round(r.top)} < head bottom ${Math.round(head)}`;
        if (r.bottom > goTop + 1) return `${name} bottom ${Math.round(r.bottom)} > action row top ${Math.round(goTop)}`;
        return "";
      });
    // backwards from the last row (the head is the obstacle), then forwards from the filter (the fixed row is)
    await page.evaluate(() => window.scrollTo(0, document.body.scrollHeight));
    await page.locator("label.upd-pick-row input:not([disabled])").last().focus();
    for (let i = 0; i < 40; i++) {
      await page.keyboard.press("Shift+Tab");
      const c = await probe();
      if (c) covered.push(c);
    }
    await page.evaluate(() => window.scrollTo(0, 0));
    await page.getByRole("searchbox", { name: "Filter devices" }).focus();
    for (let i = 0; i < 40; i++) {
      await page.keyboard.press("Tab");
      const c = await probe();
      if (c) covered.push(c);
    }
    expect(covered).toEqual([]);
  });
}
