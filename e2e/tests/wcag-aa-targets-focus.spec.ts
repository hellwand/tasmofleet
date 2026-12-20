import type { Locator, Page } from "@playwright/test";
import { frameScroll } from "../support/devicelist";
import { test, expect } from "../support/fixtures";
import { openSavedLayoutList, ownerWindow } from "../support/saved-layout";
import { App, Devenv, freePort, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// WCAG 2.2 AA failures of the layout that #1170 measured: the 24 px target of a sort link (2.5.8, #1272), the full
// name of a device under the text-spacing override (1.4.12, #1273) and focus that ends under a fixed bar or a pinned
// table column (2.4.11, #1274, #1275). Each check reads what the page does with the keyboard, so a
// stylesheet that stops doing it fails here whatever rule it moved. The poll interval is an hour, but the list still
// reloads under a walk: every device event (a probe, an inventory publish of the simulated fleet coming online) reloads
// #devtable 0.5 s later. The reload keeps the keyboard focus on the control it replaced (#1568), so a walk needs
// no quiet moment before it starts, and no timer to wait one out.
let app: App;
let env: Devenv;
const adm = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };

test.beforeAll(async () => {
  test.setTimeout(240_000);
  env = await startDevenv();
  const fwPort = await freePort();
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_OPERATOR_GROUPS: "ops",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_MQTT_URL: env.vars.TASMOFLEET_MQTT_URL,
      TASMOFLEET_POLL_INTERVAL: "1h",
      TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE: env.vars.DEVENV_UPSTREAM_GITHUB_URL,
      TASMOFLEET_FIRMWARE_LISTEN: `127.0.0.1:${fwPort}`,
      TASMOFLEET_FIRMWARE_BASE_URL: `http://127.0.0.1:${fwPort}`,
    },
  });
  app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)]);
  // the first poll fills the rows (status, Wi-Fi, firmware); the next one is an hour away
  const total = String(Object.keys(env.devices).length);
  await expect
    .poll(
      async () => {
        const html = await (await fetch(app.url + "/devices", { headers: adm })).text();
        return /Online<\/span>\s*<span class="chip-n">(\d+)<\/span>/.exec(html)?.[1];
      },
      { timeout: 120_000, intervals: [1000] },
    )
    .toBe(total);
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

const widths = [
  { name: "1280", width: 1280, height: 800 },
  { name: "375", width: 375, height: 667 },
];

async function settle(page: Page) {
  await page.evaluate(() => document.fonts.ready);
  await page.waitForTimeout(300);
}

/** sortLinks measures every sort link a header shows on screen. */
async function sortLinks(page: Page): Promise<{ label: string; w: number; h: number }[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>("th .sortlink")]
      .filter((a) => a.getClientRects().length > 0)
      .map((a) => {
        const r = a.getBoundingClientRect();
        return { label: (a.textContent ?? "").trim(), w: Math.round(r.width * 10) / 10, h: Math.round(r.height * 10) / 10 };
      }),
  );
}

for (const vp of widths) {
  test(`sort links of a table header are 24 x 24 targets at ${vp.name} px (WCAG 2.5.8, #1272)`, { tag: "@core" }, async ({ page }) => {
    await page.setExtraHTTPHeaders(adm);
    await page.setViewportSize({ width: vp.width, height: vp.height });
    const seen: { label: string; w: number; h: number }[] = [];
    for (const path of ["/devices", "/audit"]) {
      await page.goto(app.url + path);
      await settle(page);
      seen.push(...(await sortLinks(page)));
    }
    // Below 45rem the device list is cards and a dense table hides its header too (the audit log's links are in the
    // markup, display none), so a phone has no sort link on screen to measure. A wide screen must have some, so a
    // page that lost its links cannot pass by having nothing to measure.
    if (vp.width >= 720) expect(seen.length, "sort links on screen").toBeGreaterThan(0);
    const small = seen.filter((l) => l.w < 24 || l.h < 24);
    expect(small, "sort links under 24 x 24 px").toEqual([]);
  });
}

/**
 * focusTarget is what the person sees for the focused element. A switch is a visually hidden checkbox under its
 * track, so the box itself is not what the eye finds: its stand-in is the track next to it, or the label it belongs
 * to. Every other element stands for itself.
 */
const FOCUS_TARGET = `
  (a) => {
    if (!(a instanceof HTMLInputElement)) return a;
    const r = a.getBoundingClientRect();
    if (getComputedStyle(a).opacity !== "0" && r.width >= 8 && r.height >= 8) return a;
    const next = a.nextElementSibling;
    if (next && next.matches(".sw") && next.getBoundingClientRect().width > 0) return next;
    return (a.labels && a.labels[0]) || a;
  }
`;

/**
 * walk presses Tab (Shift+Tab with back) `steps` times, or until the focus leaves the page, and lists every focused
 * element whose centre is not itself on top: a fixed bar or a pinned column lies over it (WCAG 2.4.11), or it is
 * outside the window. An element with no box (a skip link while hidden) is not judged.
 */
async function walk(page: Page, steps: number, back = false): Promise<string[]> {
  const problems: string[] = [];
  for (let i = 0; i < steps; i++) {
    await page.keyboard.press(back ? "Shift+Tab" : "Tab");
    const found = await page.evaluate((src) => {
      const a = document.activeElement as HTMLElement | null;
      if (!a || a === document.body || a === document.documentElement) return { stop: true as const };
      const pick = (0, eval)(src) as (e: Element) => Element;
      const t = pick(a) as HTMLElement;
      const r = t.getBoundingClientRect();
      const desc = `${a.tagName.toLowerCase()}${a.id ? "#" + a.id : ""}${a.className && typeof a.className === "string" ? "." + a.className.trim().split(/\s+/).join(".") : ""} "${(a.textContent ?? "").trim().slice(0, 24)}"`;
      if (r.width < 2 || r.height < 2) return { stop: false as const, skip: true as const, desc };
      const cx = r.left + r.width / 2;
      const cy = r.top + r.height / 2;
      if (cx < 0 || cy < 0 || cx > innerWidth || cy > innerHeight) return { stop: false as const, bad: `${desc} lies outside the window (${Math.round(cx)}, ${Math.round(cy)})` };
      const hit = document.elementFromPoint(cx, cy);
      const label = a instanceof HTMLInputElement ? a.labels?.[0] : null;
      // the top element is the target, something inside it, or (a switch's track ignores the pointer) its label, or
      // a box around it (a control that takes no pointer, like a blocked button, hands the point to its wrapper):
      // none of these covers it; only a different element on top does
      if (hit && (hit === t || t.contains(hit) || a.contains(hit) || hit.contains(t) || (label && label.contains(hit)))) return { stop: false as const };
      const over = hit ? `${hit.tagName.toLowerCase()}${hit.id ? "#" + hit.id : ""}${hit.className && typeof hit.className === "string" ? "." + hit.className.trim().split(/\s+/).join(".") : ""}` : "nothing";
      return { stop: false as const, bad: `${desc} is under ${over} at (${Math.round(cx)}, ${Math.round(cy)}), scrollY ${Math.round(scrollY)}` };
    }, FOCUS_TARGET);
    if (found.stop) break;
    if ("bad" in found && found.bad) problems.push(found.bad);
  }
  return problems;
}

/**
 * walkTable presses Tab through a table that is scrolled sideways and judges every stop: a focused element that is not
 * a pinned (sticky) cell must be on top, not under a pinned column, and its focus ring (outline plus offset) must
 * be clear of the pinned cells too (a ring half under the divider is the defect again, 4 px wide); and a focus that
 * lands in a pinned cell must not move the table at all. It reports the first stop that breaks either, and how many stops lay in a pinned cell.
 */
async function walkTable(page: Page, steps: number): Promise<{ problems: string[]; pinnedStops: number; scrolledStops: number }> {
  const problems: string[] = [];
  let pinnedStops = 0;
  let scrolledStops = 0;
  let before = await page.evaluate(() => document.querySelector<HTMLElement>("#devtable .tablescroll")!.scrollLeft);
  for (let i = 0; i < steps; i++) {
    await page.keyboard.press("Tab");
    const r = await page.evaluate(() => {
      const a = document.activeElement as HTMLElement | null;
      const frame = document.querySelector<HTMLElement>("#devtable .tablescroll")!;
      const cell = a?.closest("td, th") as HTMLElement | null | undefined;
      if (!a || !cell || !frame.contains(cell)) return { out: true as const, left: frame.scrollLeft };
      const desc = `${a.tagName.toLowerCase()}${a.className && typeof a.className === "string" ? "." + a.className.trim().split(/\s+/).join(".") : ""} "${(a.textContent ?? "").trim().slice(0, 24)}"`;
      const pinned = getComputedStyle(cell).position === "sticky";
      const rect = a.getBoundingClientRect();
      const cx = rect.left + rect.width / 2;
      const cy = rect.top + rect.height / 2;
      const hit = rect.width < 2 || rect.height < 2 ? a : document.elementFromPoint(cx, cy);
      const centreTop = !!hit && (hit === a || a.contains(hit) || hit.contains(a));
      // the ring too: the outline and its offset grow the rect; no sticky cell of the row may lie over that
      const cs = getComputedStyle(a);
      const ring = Math.max(0, parseFloat(cs.outlineWidth) + parseFloat(cs.outlineOffset) || 0);
      const under = [...(cell.parentElement?.children ?? [])].some((c) => {
        if (c === cell || getComputedStyle(c).position !== "sticky") return false;
        const r = c.getBoundingClientRect();
        return r.width > 0 && rect.left - ring < r.right - 0.5 && rect.right + ring > r.left + 0.5;
      });
      return { out: false as const, left: frame.scrollLeft, pinned, top: centreTop && !under, desc, cx: Math.round(cx), cell: cell.className, ring };
    });
    if (r.out) break; // the walk starts inside the table: focus has left it
    if (r.pinned) {
      pinnedStops++;
      if (Math.abs(r.left - before) > 0.5) problems.push(`${r.desc} is in a pinned cell and the table moved from ${before} to ${r.left}`);
    } else {
      if (!r.top) problems.push(`${r.desc} (${r.cell}) or its ${r.ring}px focus ring is under a pinned column at x ${r.cx}, scrollLeft ${r.left}`);
    }
    if (r.left > 1) scrolledStops++;
    before = r.left;
  }
  return { problems, pinnedStops, scrolledStops };
}

for (const vp of widths) {
  for (const path of ["/styleguide", "/devices"]) {
    test(`keyboard focus on ${path} is never under a fixed bar at ${vp.name} px (WCAG 2.4.11, #1274)`, async ({ page }) => {
      test.setTimeout(180_000);
      await page.setExtraHTTPHeaders(adm);
      await page.setViewportSize({ width: vp.width, height: vp.height });
      await page.goto(app.url + path);
      await settle(page);
      // forward from the top: the focus walks down and each new control lands at the lower edge, over the status bar
      const down = await walk(page, 300);
      // and back up from where it stopped: each lands at the upper edge, under the sticky header
      const up = await walk(page, 300, true);
      expect([...down, ...up], "focused controls covered by a bar").toEqual([]);
    });
  }
}

/**
 * A phone shows the filter chips of /devices as one strip that scrolls sideways, and fades the edge that has more
 * (#1133, #1079). Chromium scrolls a focused element into view only when none of it shows, so Tab onto a chip that
 * is half in the strip left it where it was: the person saw a few pixels of it, inside the fade, and the Filters
 * button next to the strip lay over its centre (the nightly walk above found that). So a chip that takes the
 * keyboard focus must lie whole inside the strip and clear of the faded edge (WCAG 2.4.11). The walk above only
 * asks for an uncovered centre; the clearance from the fade is what this adds, so it is not a duplicate of it.
 */
test("a chip that takes keyboard focus on /devices at 375 px lies whole inside its strip, clear of the fade (WCAG 2.4.11, #1274)", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setExtraHTTPHeaders(adm);
  await page.setViewportSize({ width: 375, height: 667 });
  await page.goto(app.url + "/devices");
  await settle(page);
  const strip = page.locator(".dv-list .dv-chips");
  await expect(strip).toBeVisible();
  const chips = await strip.locator("a.chip, button.chip").count();
  expect(chips, "chips in the strip").toBeGreaterThan(4);
  // the strip must really scroll here, or there is nothing to test
  expect(await strip.evaluate((s) => s.scrollWidth > s.clientWidth + 1), "the strip scrolls sideways").toBe(true);

  /** reach is how far the focused chip lies over the strip's edge or into the fade of an edge that has more. */
  const reach = () =>
    page.evaluate(() => {
      const a = document.activeElement as HTMLElement | null;
      const s = document.querySelector<HTMLElement>(".dv-list .dv-chips");
      if (!a || !s || !s.contains(a)) return { inStrip: false as const };
      // the width of the fade is the token itself, measured the way the stylesheet reads it
      const probe = document.createElement("div");
      probe.style.width = "var(--sp-32)";
      document.body.append(probe);
      const fade = probe.getBoundingClientRect().width;
      probe.remove();
      const c = a.getBoundingClientRect();
      const r = s.getBoundingClientRect();
      const left = s.hasAttribute("data-more-start") ? fade : 0;
      const right = s.hasAttribute("data-more-end") ? fade : 0;
      return {
        inStrip: true as const,
        label: (a.textContent ?? "").trim().slice(0, 24),
        reach: Math.max(0, Math.round(r.left + left - c.left), Math.round(c.right - (r.right - right))),
        pageX: Math.round(document.scrollingElement!.scrollLeft),
      };
    });

  // Tab from the top of the page into the strip and on through every chip, then Shift+Tab back through all of them.
  // The key press is what makes the focus visible by keyboard (:focus-visible); a script's focus() is not the test.
  let key = "Tab";
  let inside = 0;
  for (let step = 0; step < 60; step++) {
    await page.keyboard.press(key);
    const now = await reach();
    if (!now.inStrip) {
      if (inside === 0) continue; // still on the way to the strip
      if (key === "Tab") {
        key = "Shift+Tab"; // left the strip at its end: walk back through it
        inside = 0;
        continue;
      }
      break;
    }
    inside++;
    // the focus lands at once (no smooth scrolling), but the strip's own scroll event updates the fade attributes a
    // frame later: poll the DOM state, never a timer
    await expect.poll(reach, { message: `chip ${now.label} (${key})`, timeout: 5_000 }).toMatchObject({ inStrip: true, reach: 0, pageX: 0 });
  }
  expect(inside, "chips walked through on the way back").toBe(chips);
});

test("the name of a device is shown in full under the text-spacing override (WCAG 1.4.12, #1273)", async ({ page }) => {
  await page.setExtraHTTPHeaders(adm);
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto(app.url + "/devices");
  await settle(page);
  const link = page.locator("table.devtable td.dv-name > a").first();
  await expect(link).toBeVisible();
  // the four values of 1.4.12, on everything (the paragraph spacing has no paragraph here), and a name that needs more than two lines
  // (a constructed sheet: the page's CSP refuses an inline <style>)
  await page.evaluate(() => {
    const sheet = new CSSStyleSheet();
    sheet.replaceSync("* { line-height: 1.5 !important; letter-spacing: 0.12em !important; word-spacing: 0.16em !important; }");
    document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
  });
  // The live refresh replaces #devtable's rows by itself (every device event, 0.5 s after the last of a burst), and a
  // detached link has an empty computed line-height: lines = NaN (nightlies 46327367114 and 47512010939). A
  // locator.evaluate is two calls (resolve the element, then run on it), so a refresh between them detaches the row. The
  // row is found and measured in ONE page.evaluate, whose body runs without a task switch, so nothing can swap it in
  // between. The guard below replaces the row on EVERY task (a MessageChannel loop, not the htmx refresh, whose swap
  // only lands between two protocol calls by chance), so a swap always falls between two calls: with the two-call read
  // it gives NaN every time, so this fails if the read is made in two calls again. The loop only runs between
  // evaluates, so it is started in its own evaluate and stopped at the start of the measuring one. scrollHeight is the
  // height of all the text, also of what a clamp or overflow hides.
  await page.evaluate(() => {
    const w = window as unknown as { __storm?: boolean };
    w.__storm = true;
    const ch = new MessageChannel();
    ch.port1.onmessage = () => {
      if (!w.__storm) return;
      const row = document.querySelector("table.devtable td.dv-name > a")?.closest("tr");
      row?.replaceWith(row.cloneNode(true));
      ch.port2.postMessage(0);
    };
    ch.port2.postMessage(0);
  });
  const box = await page.evaluate(() => {
    (window as unknown as { __storm?: boolean }).__storm = false;
    const a = document.querySelector<HTMLElement>("table.devtable td.dv-name > a");
    if (!a) throw new Error("no device name link in the list");
    a.textContent = "Workshop ceiling lights north east corner relays, west wall spotlight controller and the long cable run to the garage";
    return { text: a.textContent.length, scroll: a.scrollHeight, client: a.clientHeight, lines: Math.round(a.scrollHeight / parseFloat(getComputedStyle(a).lineHeight)) };
  });
  expect(box.text, "a long name").toBeGreaterThan(48);
  expect(box.lines, "the spacing makes the name longer than the two lines the clamp showed").toBeGreaterThanOrEqual(3);
  expect(box.scroll, "no part of the name is cut off").toBeLessThanOrEqual(box.client);
});

// A focused control must not end under a pinned column (WCAG 2.4.11, #1275): the pinned cells lie over the scroll
// frame, so the browser counts a cell scrolled under them as visible and does not bring it out. The cure must not
// move the table when focus lands in a pinned cell itself: scroll-padding-inline on the frame did (PR #1290, the
// table jumped 358 -> 0 on every pinned cell, because the browser measures a sticky cell at its stuck place), so
// this test also fails a fix that moves the table for a pinned cell. A saved layout wider than the frame is the
// case: the default layout never scrolls sideways.
test("keyboard focus in a scrolled table is never under a pinned column and does not move the table at a pinned cell (WCAG 2.4.11, #1275)", async ({ page }) => {
  test.setTimeout(180_000);
  await openSavedLayoutList(page, app.url, { width: ownerWindow });
  // halfway: columns lie under both the left and the right pinned group. Set and read through frameScroll, never a
  // frame Locator: a list reload between its two calls left it on the detached frame (#1656)
  expect(await frameScroll(page, "half"), "the table is scrolled sideways").toBeGreaterThan(100);
  // the pinned columns exist at this width, or the walk would judge nothing
  const pinned = await page.evaluate(() => [...document.querySelectorAll("#devtable tbody td")].filter((c) => getComputedStyle(c).position === "sticky").length);
  expect(pinned, "pinned cells in the list").toBeGreaterThan(0);
  // start at the first control of the header and walk the header and the rows: a header cell's sort link and resize
  // handle are the controls that lie between the pinned groups
  await page.locator("#devtable thead").locator("a, button, input, [tabindex]").first().focus();
  // The first Tab must start from here: the frame still scrolled and the focus in the header. A list reload between
  // the focus and the first Tab used to drop the focus to the page (#1522, #1568) and the Tab left the table.
  expect(await frameScroll(page), "the table is still scrolled sideways before the first Tab").toBeGreaterThan(100);
  expect(await page.evaluate(() => !!document.activeElement?.closest("#devtable thead")), "the focus sits in the header before the first Tab").toBe(true);
  const { problems, pinnedStops, scrolledStops } = await walkTable(page, 120);
  expect(scrolledStops, "stops of the walk in a table that is scrolled sideways").toBeGreaterThan(5);
  expect(pinnedStops, "stops of the walk in a pinned cell").toBeGreaterThan(0);
  expect(problems, "focused controls under a pinned column, or a table moved by a pinned cell").toEqual([]);
});

/**
 * #1568: a device event reloads #devtable (innerHTML) 0.5 s after the last one of a burst, which throws away the
 * element that has the keyboard focus. A person who walks the list with the keyboard, or hears it through a screen
 * reader, then starts again from the top of the page every few seconds (WCAG 2.4.3, focus order). The reload must
 * put the focus back on the same control, found by what it is (its table, row, column and place in the cell), not by
 * an id that only the name link has. These helpers fire the reload the way a device event does (sse:resync on
 * #devtable) and wait for the settle of the request they saw swap.
 */
async function describeFocus(page: Page): Promise<string> {
  return page.evaluate(() => {
    const a = document.activeElement as HTMLElement | null;
    if (!a || a === document.body) return "BODY";
    const row = a.closest("tr, li.dcard") as HTMLElement | null;
    const cell = a.closest("td, th") as HTMLTableCellElement | null;
    const where = row ? (row.closest("thead") ? "header" : `row ${row.dataset.id}`) : a.closest("#devtable") ? "in the list" : "outside the list";
    const name = a.getAttribute("aria-label") ?? a.getAttribute("aria-labelledby") ?? a.textContent?.trim().slice(0, 30) ?? "";
    return `${a.tagName.toLowerCase()} ${a.getAttribute("type") ?? a.getAttribute("role") ?? ""} "${name}" in ${where}, column ${cell?.cellIndex ?? "-"}`;
  });
}

/** reloadList fires the list's own reload trigger and resolves once the table of that request is swapped and settled */
async function reloadList(page: Page): Promise<void> {
  await page.evaluate(
    () =>
      new Promise<void>((done) => {
        let request: unknown = null;
        const onSwap = (e: Event) => {
          if ((e.target as Element).id === "devtable") request = (e as CustomEvent<{ xhr: XMLHttpRequest }>).detail.xhr;
        };
        const onSettle = (e: Event) => {
          if ((e.target as Element).id !== "devtable" || request === null) return;
          if ((e as CustomEvent<{ xhr: XMLHttpRequest }>).detail.xhr !== request) return;
          document.removeEventListener("htmx:afterSwap", onSwap);
          document.removeEventListener("htmx:afterSettle", onSettle);
          done();
        };
        document.addEventListener("htmx:afterSwap", onSwap);
        document.addEventListener("htmx:afterSettle", onSettle);
        (window as unknown as { htmx: { trigger(s: string, n: string): void } }).htmx.trigger("#devtable", "sse:resync");
      }),
  );
}

// Kinds that fail today are the proof of the fix; "guard" kinds already worked (the name link has an id that htmx
// restores, the resize handle is restored by tables.js) and stay here so a change cannot take them away again.
const deskKinds: { kind: string; guard?: true; locator: string }[] = [
  { kind: "Columns button (in the list box, in no cell)", locator: "#devtable details.colmenu > summary" },
  { kind: "select-all box in the header", locator: "#devtable thead input[data-select-all]" },
  { kind: "sort link in the header", locator: "#devtable thead th a >> nth=3" },
  { kind: "resize handle (guard)", guard: true, locator: "#devtable thead .colhandle >> nth=2" },
  { kind: "row checkbox", locator: "#devtable tbody tr >> nth=2 >> td.sel input" },
  { kind: "name link of a row (guard)", guard: true, locator: "#devtable tbody tr >> nth=2 >> td.dv-name a" },
  { kind: "address link of a row", locator: "#devtable tbody tr >> nth=2 >> td a.ext" },
  { kind: "power switch of a row", locator: "#devtable tbody tr >> nth=2 >> td.pcell button" },
];

test("a list reload keeps the keyboard focus on the control it was on, in the header and in the rows (WCAG 2.4.3, #1568)", async ({ page }) => {
  test.setTimeout(180_000);
  await openSavedLayoutList(page, app.url, { width: ownerWindow });
  await frameScroll(page, "half");
  const results: { kind: string; before: string; after: string; scrollKept: boolean }[] = [];
  const expected: typeof results = [];
  for (const k of deskKinds) {
    const el = page.locator(k.locator);
    if ((await el.count()) === 0 || !(await el.isEnabled())) throw new Error(`${k.kind}: no enabled control at ${k.locator}`);
    await el.focus();
    const before = await describeFocus(page);
    const left = await frameScroll(page);
    await reloadList(page);
    results.push({ kind: k.kind, before, after: await describeFocus(page), scrollKept: Math.abs((await frameScroll(page)) - left) < 1 });
    expected.push({ kind: k.kind, before, after: before, scrollKept: true });
  }
  expect(results, "the control that had the focus still has it after the list reloaded, and the table did not move").toEqual(expected);
});

test("a list reload keeps the keyboard focus on a phone card (WCAG 2.4.3, #1568)", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setExtraHTTPHeaders(adm);
  await page.setViewportSize({ width: 375, height: 667 });
  await page.goto(app.url + "/devices");
  await expect(page.locator("#devtable li.dcard").first()).toBeVisible({ timeout: 40_000 });
  const results: { kind: string; before: string; after: string }[] = [];
  const expected: typeof results = [];
  for (const [kind, locator] of [
    ["card checkbox", "#devtable li.dcard >> nth=2 >> .dcard-sel input"],
    ["card title link", "#devtable li.dcard >> nth=2 >> a.dcard-title"],
    ["card power switch", "#devtable li.dcard >> nth=2 >> .pcell button"],
  ]) {
    const el = page.locator(locator);
    if ((await el.count()) === 0 || !(await el.isEnabled())) throw new Error(`${kind}: no enabled control at ${locator}`);
    await el.focus();
    const before = await describeFocus(page);
    await reloadList(page);
    results.push({ kind, before, after: await describeFocus(page) });
    expected.push({ kind, before, after: before });
  }
  expect(results, "the card control that had the focus still has it after the list reloaded").toEqual(expected);
});

test("a list reload puts the focus on a neighbour when its control is gone, and never takes it from outside the list (WCAG 2.4.3, #1568)", async ({ page }) => {
  test.setTimeout(120_000);
  await openSavedLayoutList(page, app.url, { width: ownerWindow });
  const row = (n: number) => page.locator(`#devtable tbody tr >> nth=${n}`);
  const idOf = (n: number) => row(n).getAttribute("data-id");
  const gone = await idOf(2);
  const next = await idOf(3);
  expect(gone && next && gone !== next, "two rows to work with").toBeTruthy();
  // the device of the focused row leaves the list (deleted, or filtered out by a change of its state): the response
  // of the next reload is the real one without that row
  await page.route("**/devices/table?*", async (route) => {
    const res = await route.fetch();
    const body = (await res.text()).replace(new RegExp(`<tr data-id="${gone}">[\\s\\S]*?</tr>`), "");
    await route.fulfill({ response: res, body });
  });
  await row(2).locator("td.sel input").focus();
  await reloadList(page);
  expect(await describeFocus(page), "the focus moved on to the checkbox of the row that took its place").toContain(`row ${next}, column 0`);
  expect(await describeFocus(page)).toContain("input checkbox");
  await page.unroute("**/devices/table?*");

  // every row gone (a filter that matches nothing): the focus must stay in the list box, not on the page
  await page.route("**/devices/table?*", async (route) => {
    await route.fulfill({ response: await route.fetch({ url: route.request().url() + "&q=no-such-device-anywhere" }) });
  });
  await row(0).locator("td.sel input").focus();
  await reloadList(page);
  expect(await page.evaluate(() => document.querySelector("#devtable table") === null), "the response has no table").toBe(true);
  expect(await page.evaluate(() => !!document.activeElement?.closest("#devtable")), "the focus stays inside the list box").toBe(true);
  // the "Clear filters" link of that answer is in no cell: a reload to the same answer keeps the focus on it
  const clear = page.locator("#devtable a", { hasText: "Clear filters" });
  await clear.focus();
  const clearBefore = await describeFocus(page);
  expect(clearBefore, "the focus is on the Clear filters link").toContain("Clear filters");
  await reloadList(page);
  expect(await describeFocus(page), "the Clear filters link still has the focus after the reload").toBe(clearBefore);
  await page.unroute("**/devices/table?*");

  // focus outside the list is never taken: the person is typing in the search field while the list reloads
  await page.goto(app.url + "/devices");
  await expect(page.locator("#devtable tbody tr").first()).toBeAttached({ timeout: 40_000 });
  await page.locator("input.dv-q").focus();
  await reloadList(page);
  expect(await describeFocus(page), "the search field keeps the focus").toContain("Filter devices");
});

// The Power cell is also swapped by itself: a toggle is answered by the POST (the cell is its target) and by the
// device's own state event (a live cell, which fires no htmx:beforeSwap). A person who flips a switch with the
// keyboard keeps working on it: Space again must flip it back, which needs the focus to be where it was.
test("a power switch keeps the keyboard focus after it was toggled with the keyboard (WCAG 2.4.3, #1568)", async ({ page }) => {
  test.setTimeout(120_000);
  await openSavedLayoutList(page, app.url, { width: ownerWindow });
  const sw = page.locator("#devtable tbody tr >> nth=2 >> td.pcell button");
  await expect(sw).toBeEnabled();
  const state = await sw.getAttribute("aria-checked");
  await sw.focus();
  const before = await describeFocus(page);
  await page.keyboard.press("Space");
  await expect(sw, "the device switched").not.toHaveAttribute("aria-checked", state!, { timeout: 20_000 });
  await expect(sw, "the switch can be used again").toBeEnabled();
  expect(await describeFocus(page), "the focus is still on the switch that was toggled").toBe(before);
});


/**
 * untilLive waits until no swap of the switch, its cell or the list is between its swap and its settle. htmx wires a
 * swapped-in control up only at the settle, and a press or click before it does nothing (a separate, older fault:
 * the live fleets swap cells often, and a loaded machine stretches that gap to hundreds of milliseconds).
 */
async function untilLive(sw: Locator): Promise<void> {
  await expect
    .poll(() => sw.evaluate((el) => !el.closest(".htmx-swapping, .htmx-settling, .htmx-added")), { message: "the switch is wired up" })
    .toBe(true);
}

// A toggle can take longer than a frame, and the switch is disabled while its request is out (hx-disabled-elt): the
// browser takes the focus off a disabled control at its next frame, so when the answer swaps the switch, the focus is
// on the page. Space again must still flip the same switch back: the focus has to come back to it after every swap
// the toggle brings (the answer, the device's own state event, the list reload after them). The test above passes
// when the answer is quicker than a frame; this one holds the answer back, as a slow device or network does.
test("a power switch keeps the keyboard focus when the answer to its toggle comes late (WCAG 2.4.3, #1568)", async ({ page }) => {
  test.setTimeout(120_000);
  await openSavedLayoutList(page, app.url, { width: ownerWindow });
  const row = page.locator("#devtable tbody tr >> nth=2");
  const id = await row.getAttribute("data-id");
  const sw = row.locator("td.pcell button");
  await expect(sw).toBeEnabled();
  const state = await sw.getAttribute("aria-checked");
  let release = () => {};
  const held = new Promise<void>((r) => (release = r));
  let sent = () => {};
  const out = new Promise<void>((r) => (sent = r));
  await page.route(`**/devices/${id}/power/*`, async (route) => {
    sent();
    await held;
    await route.continue();
  });
  await sw.focus();
  const before = await describeFocus(page);
  await untilLive(sw);
  await page.keyboard.press("Space");
  await out;
  // Chromium takes the focus off a disabled control in a task of its own, which a loaded machine runs frames later: so
  // every look lets two frames pass, for longer than the 5 s default.
  await expect(sw, "the switch is disabled while its request is out").toBeDisabled();
  // a state event of the device in that time must not put a fresh, enabled switch there: a second press toggles back
  const kept = await row.locator("td.pcell").evaluate((c) => !c.dispatchEvent(new CustomEvent("htmx:sseBeforeMessage", { bubbles: true, cancelable: true, detail: { data: "x" } })));
  expect(kept, "a live update leaves the switch alone while its toggle is out (#1730)").toBe(true);
  await expect
    .poll(
      async () => {
        await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
        return describeFocus(page);
      },
      { message: "the browser took the focus off the disabled switch", timeout: 30_000 },
    )
    .toBe("BODY");
  // a list reload asked for now waits until the toggle is over (select.js, #463), then swaps the whole list
  const reloaded = reloadList(page);
  release();
  await reloaded;
  expect(await describeFocus(page), "the answer and the reload after it put the focus back on the switch").toBe(before);
  await expect(sw, "the device switched").not.toHaveAttribute("aria-checked", state!, { timeout: 20_000 });
  await expect(sw, "the switch can be used again").toBeEnabled();
  expect(await describeFocus(page), "the focus is still on the switch that was toggled").toBe(before);
  await page.unroute(`**/devices/${id}/power/*`);
});

/** onScreen says whether what the person sees of the focused control lies in the window, clear of the bars */
async function onScreen(page: Page): Promise<string> {
  return page.evaluate((src) => {
    const a = document.activeElement as HTMLElement;
    const t = ((0, eval)(src) as (e: Element) => Element)(a);
    const r = t.getBoundingClientRect();
    const cx = r.left + r.width / 2;
    const cy = r.top + r.height / 2;
    if (cx < 0 || cy < 0 || cx > innerWidth || cy > innerHeight) return `outside the window (${Math.round(cx)}, ${Math.round(cy)})`;
    const hit = document.elementFromPoint(cx, cy);
    const label = a instanceof HTMLInputElement ? a.labels?.[0] : null;
    if (hit && (hit === t || t.contains(hit) || a.contains(hit) || hit.contains(t) || (label && label.contains(hit)))) return "on screen";
    return `under ${hit?.tagName.toLowerCase()}.${hit?.className} at (${Math.round(cx)}, ${Math.round(cy)})`;
  }, FOCUS_TARGET);
}

async function openPhoneList(page: Page): Promise<number> {
  await page.setExtraHTTPHeaders(adm);
  await page.setViewportSize({ width: 375, height: 667 });
  await page.goto(app.url + "/devices");
  await expect(page.locator("#devtable li.dcard").first()).toBeVisible({ timeout: 40_000 });
  return page.locator("#devtable li.dcard").count();
}

// A phone shows the list as cards, and a person on the keyboard is somewhere in the middle of it. The reload throws
// the cards away and the focus comes back to the same control; the browser's scroll anchoring must not then move the
// page (it scrolled about 440 px and the focused control ended above the window, the focus walk at 375 px found it).
test("a list reload on a phone leaves the page where it was and the focused card control on screen (WCAG 2.4.11, #1568)", async ({ page }) => {
  test.setTimeout(120_000);
  const n = await openPhoneList(page);
  const card = page.locator(`#devtable li.dcard >> nth=${Math.floor(n / 2)}`);
  await card.evaluate((c) => c.scrollIntoView({ block: "center" }));
  await card.locator(".dcard-sel input").focus();
  const before = await describeFocus(page);
  const y = await page.evaluate(() => scrollY);
  expect(y, "the page is scrolled into the list").toBeGreaterThan(100);
  await reloadList(page);
  expect(await describeFocus(page), "the focus is on the same card control").toBe(before);
  expect(await page.evaluate(() => scrollY), "the page did not move").toBe(y);
  expect(await onScreen(page), "the focused control").toBe("on screen");
});

// The reload can put the focused device somewhere else (the sort order changed with its state). The person was
// looking at that control: the focus brings it into view, as a Tab would, instead of leaving it off screen.
test("a list reload that moves the focused card brings its control into view (WCAG 2.4.11, #1568)", async ({ page }) => {
  test.setTimeout(120_000);
  const n = await openPhoneList(page);
  expect(n, "enough cards to move one off screen").toBeGreaterThan(6);
  const card = page.locator("#devtable li.dcard >> nth=1");
  const id = await card.getAttribute("data-id");
  await card.locator(".dcard-sel input").focus();
  const before = await describeFocus(page);
  expect(await onScreen(page), "the control is on screen before the reload").toBe("on screen");
  // the answer of the reload has this card second to last
  await page.route("**/devices/table?*", async (route) => {
    const res = await route.fetch();
    const body = await res.text();
    const mark = '<li class="dcard" data-id=';
    const start = body.indexOf(`${mark}"${id}"`);
    const next = body.indexOf(mark, start + 1);
    const last = body.lastIndexOf(mark);
    expect(start > 0 && next > start && last > next, "the card and the cards after it").toBe(true);
    const own = body.slice(start, next);
    await route.fulfill({ response: res, body: body.slice(0, start) + body.slice(next, last) + own + body.slice(last) });
  });
  await reloadList(page);
  await page.unroute("**/devices/table?*");
  expect(await describeFocus(page), "the focus is on the same card control").toBe(before);
  expect(await onScreen(page), "the focused control").toBe("on screen");
});

// A mouse user clicks a control and scrolls on; the list reloads under them. The focus goes back to that control, but
// the scroll is theirs: the restore must not pull the page back to what they clicked.
test("a list reload does not scroll the page to a focused control that was off screen (#1568)", async ({ page }) => {
  test.setTimeout(120_000);
  const n = await openPhoneList(page);
  expect(n, "enough cards to scroll past one").toBeGreaterThan(6);
  const box = page.locator("#devtable li.dcard >> nth=1 >> .dcard-sel input");
  await box.click();
  expect(await describeFocus(page), "the click put the focus on the checkbox").toContain("input checkbox");
  const before = await describeFocus(page);
  await page.mouse.move(180, 400);
  await page.mouse.wheel(0, 1200);
  await expect.poll(() => onScreen(page), { message: "the clicked control scrolled out of view" }).toContain("outside the window");
  const y = await page.evaluate(() => scrollY);
  await reloadList(page);
  expect(await describeFocus(page), "the focus is on the same card control").toBe(before);
  expect(await page.evaluate(() => scrollY), "the page stays where the person scrolled it").toBe(y);
});

// A mouse or touch user flips a switch on a phone and scrolls on while the device answers. The click put the focus on
// the switch, its request disabled it and the browser took the focus off; the swap of the answer gives it back. That
// switch is off screen by now, and the scroll is the person's: the restore must not pull the page back to the switch.
test("a power switch clicked and scrolled away from gets its focus back without moving the page (#1568)", async ({ page }) => {
  test.setTimeout(120_000);
  const n = await openPhoneList(page);
  expect(n, "enough cards to scroll past one").toBeGreaterThan(6);
  const card = page.locator("#devtable li.dcard >> nth=1");
  const id = await card.getAttribute("data-id");
  const sw = card.locator(".pcell button");
  await expect(sw).toBeEnabled();
  const state = await sw.getAttribute("aria-checked");
  let release = () => {};
  const held = new Promise<void>((r) => (release = r));
  let sent = () => {};
  const out = new Promise<void>((r) => (sent = r));
  await page.route(`**/devices/${id}/power/*`, async (route) => {
    sent();
    await held;
    await route.continue();
  });
  await untilLive(sw);
  await sw.click();
  await out;
  await page.mouse.move(180, 400);
  await page.mouse.wheel(0, 1200);
  await expect
    .poll(() => sw.evaluate((el) => el.getBoundingClientRect().bottom < 0), { message: "the clicked switch scrolled out of view" })
    .toBe(true);
  const y = await page.evaluate(() => scrollY);
  release();
  await expect(sw, "the device switched").not.toHaveAttribute("aria-checked", state!, { timeout: 20_000 });
  await expect(sw, "the switch can be used again").toBeEnabled();
  await reloadList(page);
  expect(await sw.evaluate((el) => el === document.activeElement), `the focus is back on the switch that was clicked (it is on ${await describeFocus(page)})`).toBe(true);
  expect(await page.evaluate(() => scrollY), "the page stays where the person scrolled it").toBe(y);
  await page.unroute(`**/devices/${id}/power/*`);
});

// A device with two or more relays has one switch per relay in its Power cell. While a toggle is out, its switch is
// disabled; the focus must still come back to that switch and not to the first one of the cell: the next key press would
// otherwise switch another relay of the same device.
test.describe("a device with several relays", () => {
  let relApp: App;
  let relEnv: Devenv;
  test.beforeAll(async () => {
    test.setTimeout(240_000);
    relEnv = await startDevenv(["-overview-shapes"]);
    relApp = await startApp({
      env: {
        TASMOFLEET_AUTH_MODE: "header",
        TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
        TASMOFLEET_ADMIN_GROUPS: "adm",
        TASMOFLEET_MQTT_URL: relEnv.vars.TASMOFLEET_MQTT_URL,
        TASMOFLEET_POLL_INTERVAL: "1h",
      },
    });
    relApp.cli(["import", "tasmoadmin", writeTasmoAdminDir(relEnv.devices)]);
    // as above: the first poll brings the fleet online, and the list stops reloading for every device that comes in
    const total = String(Object.keys(relEnv.devices).length);
    await expect
      .poll(
        async () => {
          const html = await (await fetch(relApp.url + "/devices", { headers: adm })).text();
          return /Online<\/span>\s*<span class="chip-n">(\d+)<\/span>/.exec(html)?.[1];
        },
        { timeout: 120_000, intervals: [1000] },
      )
      .toBe(total);
  });
  test.afterAll(async () => {
    await relApp?.stop();
    await relEnv?.stop();
  });

  test("the focus comes back to the toggled relay's switch, not the first of the cell (WCAG 2.4.3, #1568)", async ({ page }) => {
    test.setTimeout(120_000);
    await openSavedLayoutList(page, relApp.url, { width: ownerWindow });
    const row = page.locator("#devtable tbody tr").filter({ has: page.getByRole("link", { name: "ov-double-switch", exact: true }) });
    const id = await row.getAttribute("data-id");
    const switches = row.locator("td.pcell button");
    await expect(switches, "one switch per relay").toHaveCount(2, { timeout: 60_000 });
    const sw = switches.nth(1);
    await expect(sw).toBeEnabled({ timeout: 60_000 });
    const state = await sw.getAttribute("aria-checked");
    let release = () => {};
    const held = new Promise<void>((r) => (release = r));
    let sent = () => {};
    const out = new Promise<void>((r) => (sent = r));
    await page.route(`**/devices/${id}/power/*`, async (route) => {
      sent();
      await held;
      await route.continue();
    });
    // This fleet reloads the list every second or two. A press that lands between a list swap and its settle is lost
    // (htmx wires the new switch up only at the settle; a separate, older fault), so the list waits while the toggle
    // runs: the swaps under test are the toggle's own, its answer and the device's state event.
    let releaseList = () => {};
    const listHeld = new Promise<void>((r) => (releaseList = r));
    let listWaits = false;
    await page.route("**/devices/table?*", async (route) => {
      listWaits = true;
      await listHeld;
      await route.continue();
    });
    // a reload sent before the route can still swap: wait until the list is idle, or its only request is the held one
    await expect
      .poll(
        async () => {
          const t = await page.evaluate(() => document.querySelector("#devtable")!.className);
          return !/htmx-swapping|htmx-settling/.test(t) && (!/htmx-request/.test(t) || listWaits);
        },
        { message: "no list swap is under way" },
      )
      .toBe(true);
    await sw.focus();
    const before = await describeFocus(page);
    expect(before, "the second relay's switch has the focus").toContain("rly-2");
    // Enter activates a button on keydown, Space only at the keyup: one window less for a cell swap to lose the press
    await untilLive(sw);
    await page.keyboard.press("Enter");
    await out;
    release();
    await expect(sw, "relay 2 switched").not.toHaveAttribute("aria-checked", state!, { timeout: 20_000 });
    await expect(sw, "the switch can be used again").toBeEnabled();
    expect(await describeFocus(page), "the focus is on relay 2's switch, where the next press flips relay 2 back").toBe(before);
    // and the list reload that waited keeps it there too
    releaseList();
    await page.unroute("**/devices/table?*");
    await reloadList(page);
    expect(await describeFocus(page), "after the list reload the focus is still on relay 2's switch").toBe(before);
    await page.unroute(`**/devices/${id}/power/*`);
  });
});
