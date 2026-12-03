import { test, expect } from "../support/fixtures";
import { realisticPolicyRules } from "../support/seed";
import { App, Devenv, freePort, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// The device overview (maintainer feedback, items 7d, 9; #145): sibling cards never touch (they
// keep the gap token) and the overview links to the complete Activity list.
const adam = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };
let app: App;
let env: Devenv;

test.beforeAll(async () => {
  test.setTimeout(120_000);
  env = await startDevenv();
  const fwPort = await freePort();
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_MQTT_URL: env.vars.TASMOFLEET_MQTT_URL,
      TASMOFLEET_POLL_INTERVAL: "5s",
      TASMOFLEET_POLICY_RULES: realisticPolicyRules, // a rule makes the fourth tile (Policy), which halves the Reachability tile on a phone
      TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE: env.vars.DEVENV_UPSTREAM_GITHUB_URL,
      TASMOFLEET_FIRMWARE_LISTEN: `127.0.0.1:${fwPort}`,
      TASMOFLEET_FIRMWARE_BASE_URL: `http://127.0.0.1:${fwPort}`,
    },
  });
  app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)]);
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

async function deviceHref(page: import("@playwright/test").Page, name: string): Promise<string> {
  await page.goto(app.url + "/devices");
  // the first health reports carry the relay state the power control needs
  await page.locator("table[data-table=devices] .pwr:not([disabled])").first().waitFor({ state: "attached", timeout: 30_000 });
  return (await page.getByRole("link", { name, exact: true }).first().getAttribute("href"))!;
}

for (const width of [1440, 1100, 800, 600, 375]) {
  test(`overview cards keep the gap token between siblings at ${width}px`, async ({ page }) => {
    await page.setExtraHTTPHeaders(adam);
    await page.setViewportSize({ width, height: 900 });
    const href = await deviceHref(page, "esp32-dimmer");
    await page.goto(app.url + href);
    await expect(page.locator(".devcard").first()).toBeVisible();
    const bad = await page.evaluate(() => {
      const gap = parseFloat(getComputedStyle(document.querySelector(".devlive")!).getPropertyValue("--card-gap")) || 16;
      const cards = [...document.querySelectorAll(".devcard")].filter((c) => c.getBoundingClientRect().height > 0);
      const name = (c: Element) => c.querySelector("h2")?.textContent ?? "?";
      const out: string[] = [];
      for (const a of cards) {
        const r = a.getBoundingClientRect();
        for (const b of cards) {
          if (a === b) continue;
          const q = b.getBoundingClientRect();
          const sharesColumn = Math.min(r.right, q.right) - Math.max(r.left, q.left) > 1;
          const sharesRow = Math.min(r.bottom, q.bottom) - Math.max(r.top, q.top) > 1;
          if (sharesColumn && sharesRow) out.push(`${name(a)} overlaps ${name(b)}`);
          else if (sharesColumn && q.top >= r.bottom - 0.5 && q.top - r.bottom < gap - 0.5) out.push(`${name(b)} is ${(q.top - r.bottom).toFixed(1)}px under ${name(a)} (gap ${gap})`);
          else if (sharesRow && q.left >= r.right - 0.5 && q.left - r.right < gap - 0.5) out.push(`${name(b)} is ${(q.left - r.right).toFixed(1)}px beside ${name(a)} (gap ${gap})`);
        }
      }
      return out;
    });
    expect(bad).toEqual([]);
  });
}

// #420: the Reachability value "MQTT · HTTP" ran past its half-width tile on a phone. Layout guard:
// no tile text may reach past the tile it sits in, at the narrowest phone and the widest. The second
// run puts the longest Reachability wordings (#416, #435) into the tile: it must wrap, not overflow.
const reachWordings: [string, string][] = [
  ["MQTT · HTTP", "Connected · Reachable"],
  ["No live link", "HTTP not checked lately, last answered 3d 4h ago · MQTT not configured"],
  ["MQTT", "Connected · HTTP not checked lately, last answered 3d 4h ago"],
  ["Login refused", "HTTP not reachable, last answered 12d 23h ago"],
];
for (const width of [320, 375, 430, 768, 1280]) {
  for (const [value, sub] of reachWordings) {
    test(`overview tile values stay inside their tile at ${width}px: ${value}`, async ({ page }) => {
      await page.setExtraHTTPHeaders(adam);
      await page.setViewportSize({ width, height: 900 });
      const href = await deviceHref(page, "esp32-dimmer");
      await page.goto(app.url + href);
      await expect(page.locator(".itile").first()).toBeVisible();
      await expect(page.locator(".itile")).toHaveCount(4); // the phone layout with a half-width Reachability tile
      // freeze the live refresh (it would put the real wording back) and show the wording under test
      await page.evaluate(([v, s]) => {
        document.querySelector("#devlive")?.removeAttribute("hx-trigger");
        document.querySelector("[data-tile=reach] .itile-v")!.textContent = v;
        document.querySelector("[data-tile=reach] .itile-s")!.textContent = s;
      }, [value, sub]);
      await page.evaluate(() => document.fonts.ready);
      const bad = await page.evaluate(() => {
        const out: string[] = [];
        for (const tile of document.querySelectorAll(".itile")) {
          const t = tile.getBoundingClientRect();
          for (const el of tile.querySelectorAll(".itile-l, .itile-v, .itile-s")) {
            const range = document.createRange();
            range.selectNodeContents(el);
            for (const r of range.getClientRects()) {
              if (r.right > t.right + 0.5 || r.left < t.left - 0.5) {
                out.push(`${tile.getAttribute("data-tile")} ${el.className} "${el.textContent}" reaches ${Math.round(r.right)} past the tile edge ${Math.round(t.right)}`);
                break;
              }
            }
          }
        }
        return out;
      });
      expect(bad).toEqual([]);
    });
  }
}

// Item 10 (#145): the overview shows a short Activity list and links to the complete, paged one,
// and to the device's transactions.
test("the device overview links to the complete activity list", async ({ page }) => {
  await page.setExtraHTTPHeaders(adam);
  const href = await deviceHref(page, "esp32-dimmer");
  await page.goto(app.url + href);
  await page.getByRole("link", { name: "All activity" }).click();
  await expect(page).toHaveURL(/\/devices\/\d+\/history$/);
  await expect(page.getByRole("heading", { name: "Activity" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Back to the overview" })).toBeVisible();
});

// #1305: the header scrolled away with the name, the status, the actions and the tabs, so on a long tab the person no
// longer saw which device and which tab they were on. Once the page is scrolled the same header shrinks to one line under
// the top bar: name, status and tabs (and the actions on a wide screen); the address line stays at the top. The line must
// not move the content below it (that would let scroll anchoring unstick it again) and must not hide a focused control.
for (const [width, height] of [
  [1280, 800],
  [375, 812],
] as const) {
  test(`the device head sticks as one line under the top bar once scrolled at ${width}px`, async ({ page }) => {
    await page.setExtraHTTPHeaders(adam);
    await page.setViewportSize({ width, height });
    const href = await deviceHref(page, "esp32-dimmer");
    await page.goto(app.url + href);
    const head = page.locator(".devhd-stick");
    await expect(head).toBeVisible();
    await expect(page.locator(".devhd-meta")).toBeVisible(); // at the top: address, chip and firmware
    await expect(head).not.toHaveAttribute("data-stuck", /.*/);
    // scrollIntoViewIfNeeded would not scroll at all on a window that already shows the heading
    await page.evaluate(() => [...document.querySelectorAll("h3")].find((h) => h.textContent === "Recent restarts")!.scrollIntoView({ block: "start" }));
    await expect(head).toHaveAttribute("data-stuck", "");
    const m = await page.evaluate(() => {
      const box = (s: string) => document.querySelector(s)!.getBoundingClientRect();
      const bar = document.querySelector("header.top")!.getBoundingClientRect();
      const vis = (s: string) => {
        const e = document.querySelector(s) as HTMLElement | null;
        return !!e && e.getClientRects().length > 0 && getComputedStyle(e).visibility !== "hidden";
      };
      const h = box(".devhd-stick");
      const line = (el: Element) => Math.round(el.getBoundingClientRect().top + el.getBoundingClientRect().height / 2);
      return {
        barBottom: bar.bottom,
        headTop: h.top,
        headH: h.height,
        h1: box(".devhd h1"),
        h1Visible: vis(".devhd h1"),
        badge: vis(".devhd-name .bdg"),
        tab: box('.devhd-stick [aria-current="page"]'),
        tabs: vis(".devhd-stick .utabs"),
        meta: vis(".devhd-meta"),
        acts: vis(".devhd-acts"),
        centres: [line(document.querySelector(".devhd h1")!), line(document.querySelector('.devhd-stick [aria-current="page"]')!)],
        vh: innerHeight,
      };
    });
    expect(Math.abs(m.headTop - m.barBottom)).toBeLessThanOrEqual(1); // right under the top bar
    expect(m.h1Visible && m.badge && m.tabs).toBe(true);
    expect(m.h1.top).toBeGreaterThanOrEqual(m.barBottom - 1);
    expect(m.tab.top).toBeGreaterThanOrEqual(m.barBottom - 1);
    expect(m.tab.bottom).toBeLessThanOrEqual(m.headTop + m.headH + 1);
    expect(Math.abs(m.centres[0] - m.centres[1])).toBeLessThanOrEqual(6); // one line: name and tab share it
    expect(m.meta).toBe(false);
    expect(m.acts).toBe(width >= 720); // a phone keeps its actions at the top
    expect(m.headH).toBeLessThan(70); // one line, not the header's 110+ px plus the tabs

    await page.evaluate(() => scrollTo(0, 0));
    await expect(head).not.toHaveAttribute("data-stuck", /.*/);
    await expect(page.locator(".devhd-meta")).toBeVisible();
  });

  // Why: the compact line is shorter than the header was. Without the height it lost given back below the head, the
  // content would move up by that much the moment the head sticks, scroll anchoring would pull the page back, the head
  // would unstick, grow, and stick again: a flicker in a band of the lost height. Walk across the threshold in single
  // pixels: the head switches once, and nothing below it moves.
  test(`the device head does not move the content when it shrinks at ${width}px`, async ({ page }) => {
    await page.setExtraHTTPHeaders(adam);
    await page.setViewportSize({ width, height });
    const href = await deviceHref(page, "esp32-dimmer");
    await page.goto(app.url + href);
    await expect(page.locator(".devhd-stick")).toBeVisible();
    const r = await page.evaluate(async () => {
      const head = document.querySelector(".devhd-stick")!;
      const frame = () => new Promise((res) => requestAnimationFrame(() => requestAnimationFrame(res)));
      // looked up again each time: the live refresh replaces cards, and a node that left the page measures 0
      const docY = () => Math.round(document.querySelector("#dc-stab")!.getBoundingClientRect().top + scrollY);
      const from = docY();
      const start = Math.round(head.getBoundingClientRect().top + scrollY - parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--header-h")) || 0);
      const log: string[] = [];
      const ys = new Set<number>();
      let flips = 0;
      let last = head.hasAttribute("data-stuck");
      const bar = document.querySelector("header.top")!.getBoundingClientRect().bottom;
      for (let y = Math.max(0, start - 30); y < start + 90; y += 3) {
        scrollTo(0, y);
        await frame();
        const now = head.hasAttribute("data-stuck");
        if (now !== last) flips++;
        last = now;
        ys.add(docY());
        log.push(`${y}:${now ? 1 : 0}`);
      }
      return { flips, moved: [...ys].filter((v) => v !== from), from, bar, last, log: log.join(" ") };
    });
    expect(r.flips, r.log).toBe(1); // sticks once, no flicker around the threshold
    expect(r.moved, `content moved while the head shrank (${r.log})`).toEqual([]);
  });

  test(`keyboard focus never lands under the sticky device head at ${width}px`, async ({ page }) => {
    await page.setExtraHTTPHeaders(adam);
    await page.setViewportSize({ width, height });
    const href = await deviceHref(page, "esp32-dimmer");
    await page.goto(app.url + href);
    await page.evaluate(() => [...document.querySelectorAll("h3")].find((h) => h.textContent === "Recent restarts")!.scrollIntoView({ block: "start" }));
    await expect(page.locator(".devhd-stick")).toHaveAttribute("data-stuck", "");
    // start from the last control of the page and walk up through Activity and Identity: the browser scrolls a
    // control it finds above the window to the top edge, which must be under the line, not under the top bar
    await page.locator("main a[href], main button:not([disabled])").last().focus();
    const covered: string[] = [];
    for (let i = 0; i < 25; i++) {
      await page.keyboard.press("Shift+Tab");
      const c = await page.evaluate(() => {
        const el = document.activeElement as HTMLElement;
        if (!el || el === document.body) return "";
        if (el.closest(".devhd-stick, header.top")) return "";
        const r = el.getBoundingClientRect();
        const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
        return hit && (hit === el || el.contains(hit) || hit.contains(el)) ? "" : `${el.tagName} "${(el.textContent || "").trim().slice(0, 20)}" at ${Math.round(r.top)} is covered by ${hit?.className}`;
      });
      if (c) covered.push(c);
    }
    expect(covered).toEqual([]);
  });
}

// Why: when the head sticks, the tab strip gets only what the name and the buttons leave, much narrower than at the top.
// If the strip does not recentre the current tab and update its fade then, the person on Backups, Changes or Replace
// device sees a line of tabs that does not show which one they are on, and no hint that more tabs are cut off: the
// reason for the compact line (see which device and which tab) fails exactly on the later tabs of a phone.
for (const [width, height] of [
  [375, 812],
  [800, 700],
] as const) {
  test(`the stuck head keeps the current tab in sight and the strip's fade true at ${width}px`, async ({ page }) => {
    await page.setExtraHTTPHeaders(adam);
    await page.setViewportSize({ width, height });
    const href = await deviceHref(page, "esp32-dimmer");
    await page.goto(app.url + href + "/replace");
    await page.evaluate(() => scrollTo(0, document.body.scrollHeight));
    await expect(page.locator(".devhd-stick")).toHaveAttribute("data-stuck", "");
    await expect
      .poll(
        () =>
          page.evaluate(() => {
            const strip = document.querySelector(".devhd-stick .utabs")!;
            const s = strip.getBoundingClientRect();
            const c = strip.querySelector('[aria-current="page"]')!.getBoundingClientRect();
            return c.left >= s.left - 1 && c.right <= s.right + 1;
          }),
        { message: "the current tab lies inside the stuck strip" },
      )
      .toBe(true);
    const f = await page.evaluate(() => {
      const strip = document.querySelector(".devhd-stick .utabs")!;
      return { over: strip.scrollWidth > strip.clientWidth + 1, more: strip.hasAttribute("data-more-start") || strip.hasAttribute("data-more-end") };
    });
    expect(f.over ? f.more : true, "a strip that overflows says so").toBe(true);
  });
}

// #1305: the maintainer asked for the relays and the stability to be visible without scrolling on a laptop. A laptop
// window is about 1280x650 after the browser's own bars. The tiles were a 116 px row that left barely half of the
// Stability card above the status bar; the compact row shows at least three quarters of it (its verdict and the restart
// numbers), and a healthy value carries no colour.
test("the tiles are one compact row and the relays and Stability start in the first screen of a laptop", async ({ page }) => {
  await page.setExtraHTTPHeaders(adam);
  await page.setViewportSize({ width: 1280, height: 650 });
  const href = await deviceHref(page, "esp32-dimmer");
  await page.goto(app.url + href);
  await expect(page.locator(".itile").first()).toBeVisible();
  const m = await page.evaluate(() => {
    const top = (s: string) => document.querySelector(s)!.getBoundingClientRect();
    const tiles = [...document.querySelectorAll(".itile")].map((t) => t.getBoundingClientRect());
    const sbar = document.querySelector(".sb")?.getBoundingClientRect().top ?? innerHeight; // the fixed status bar covers the foot of the window
    return {
      rows: new Set(tiles.map((t) => Math.round(t.top))).size,
      tileH: Math.max(...tiles.map((t) => t.height)),
      relays: top("#dc-relays").bottom,
      stab: top("#dc-stab").top,
      stabCard: (document.querySelector("#dc-stab")!.closest(".devcard") as HTMLElement).getBoundingClientRect().toJSON(),
      usable: sbar,
      ok: document.querySelectorAll(".devlive .itile .t-ok").length,
    };
  });
  expect(m.rows).toBe(1);
  expect(m.relays).toBeLessThan(m.usable);
  const shown = (Math.min(m.stabCard.bottom, m.usable) - m.stabCard.top) / m.stabCard.height;
  expect(shown, `${Math.round(shown * 100)} % of the Stability card is above the status bar`).toBeGreaterThanOrEqual(0.75);
  expect(m.ok, "a healthy tile is not green").toBe(0);
});
