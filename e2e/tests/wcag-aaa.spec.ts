import type { Locator, Page } from "@playwright/test";
import { contrast, flatColours, ratio } from "../support/contrast";
import { test, expect } from "../support/fixtures";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";
import { openSchedule } from "../support/nav";

// #1269: colour pairs that met WCAG 1.4.3 (4.5:1) but not 1.4.6 (7:1), and a focus ring that is smaller than a 2 px
// perimeter where a clipping container pushes it inside the box (2.4.13). The pairs are the rows 29 to 43 of
// docs/spec/design-references.md. They are read from the tokens the page resolves, in both themes, so a token
// that drifts back below 7:1 fails here whichever rule uses it. A person with low vision reads these pairs all day:
// body text on an inset block, links, the label of the primary and the destructive button, the status text colours.
let app: App;
test.beforeAll(async () => {
  app = await startApp({
    env: { TASMOFLEET_AUTH_MODE: "header", TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32", TASMOFLEET_ADMIN_GROUPS: "adm" },
  });
});
test.afterAll(async () => app?.stop());

const admin = { "X-authentik-username": "maren", "X-authentik-groups": "adm" };

async function open(page: Page, width: number, scheme: "light" | "dark"): Promise<void> {
  await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width, height: 900 });
  await page.goto(app.url + "/styleguide");
  await page.evaluate(() => document.fonts.ready);
}

/** token reads the colour the page resolves for a custom property on :root. */
const token = (page: Page, name: string): Promise<string> =>
  page.evaluate((n) => getComputedStyle(document.documentElement).getPropertyValue(n).trim(), name);

// [row of design-references.md, foreground token, ground tokens]
const pairs: [number, string, string[]][] = [
  [29, "--color-text-2", ["--color-surface-2"]],
  [30, "--color-text-3", ["--color-bg", "--color-surface", "--color-surface-2"]],
  [31, "--color-accent-fg", ["--color-bg", "--color-surface", "--color-surface-2", "--color-accent-bg"]],
  [32, "--color-accent", ["--color-surface"]],
  [33, "--color-on-accent", ["--color-accent", "--color-accent-hover"]],
  [35, "--color-on-danger", ["--color-danger-solid", "--color-danger-solid-hover"]],
  [37, "--color-ok-fg", ["--color-ok-bg", "--color-surface"]],
  [38, "--color-warn-fg", ["--color-warn-bg", "--color-surface"]],
  [39, "--color-danger-fg", ["--color-danger-bg", "--color-surface", "--color-surface-2"]],
  [40, "--color-neutral-fg", ["--color-neutral-bg", "--color-surface"]],
  [42, "--color-term-dim", ["--color-term-bg"]],
];

for (const scheme of ["light", "dark"] as const) {
  test(`every AA pair of the table reaches 7:1 in the ${scheme} theme`, async ({ page }) => {
    await open(page, 1280, scheme);
    const short: string[] = [];
    for (const [row, fg, grounds] of pairs) {
      for (const g of grounds) {
        const got = await contrast(page, await token(page, fg), await token(page, g));
        if (got < 7) short.push(`row ${row}: ${fg} on ${g} is ${got.toFixed(2)}:1`);
      }
    }
    expect(short, "pairs below 7:1 (WCAG 1.4.6)").toEqual([]);
  });

  // The hover fill is a visible step darker (light) or lighter (dark) than its base, or the button shows no hover.
  // Today's steps are the floor: 0.06 for the accent, 0.05 for the destructive fill, in OKLCH lightness.
  test(`the hover fills stay a visible step from their base in the ${scheme} theme`, async ({ page }) => {
    await open(page, 1280, scheme);
    const lightness = (v: string) => parseFloat(/oklch\(\s*([\d.]+)/.exec(v)![1]);
    const step = async (base: string, hover: string) =>
      Math.abs(lightness(await token(page, hover)) - lightness(await token(page, base)));
    expect(await step("--color-accent", "--color-accent-hover"), "accent hover step").toBeGreaterThanOrEqual(0.06 - 1e-9);
    expect(await step("--color-danger-solid", "--color-danger-solid-hover"), "danger-solid hover step").toBeGreaterThanOrEqual(
      0.05 - 1e-9,
    );
  });

  // The console placeholder is a translucent mix over the prompt's fill over the terminal panel: the browser composites it.
  test(`the console placeholder reaches 7:1 on its prompt in the ${scheme} theme`, async ({ page }) => {
    await open(page, 1280, scheme);
    await page.evaluate(() => {
      const box = document.createElement("div");
      box.id = "sandbox";
      box.innerHTML =
        '<div class="console"><form class="console-form"><input name="command" placeholder="Status 0"></form></div>';
      document.querySelector("main")!.append(box);
    });
    const [panel, fill, hint] = await page.evaluate(() => {
      const input = document.querySelector("#sandbox .console-form input")!;
      return [
        getComputedStyle(document.querySelector("#sandbox .console")!).backgroundColor,
        getComputedStyle(input).backgroundColor,
        getComputedStyle(input, "::placeholder").color,
      ];
    });
    const ground = await flatColours(page, [panel, fill]);
    const text = await flatColours(page, [panel, fill, hint]);
    expect(ratio(text, ground), "placeholder on the prompt (WCAG 1.4.6)").toBeGreaterThanOrEqual(7);
  });

  // 2.4.13: a ring inside a clipping container is at least as large as a 2 px perimeter only when it is 3 px wide, and it
  // sits fully inside the box (offset = minus its width). The segmented control clips (overflow: hidden). A ring
  // outside the box stays 2 px.
  test(`the focus ring of a clipped control is 3 px and fully inside, outside rings stay 2 px in the ${scheme} theme`, async ({
    page,
  }) => {
    await open(page, 1280, scheme);
    const input = page.locator(".useg input").first();
    await input.focus();
    // a keyboard moves the focus here: the ring shows for keyboard focus
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Tab");
    // Tab lands on the checked radio of the group, not necessarily the first: read the one that has the focus
    const inside = await page.evaluate(() => {
      const cs = getComputedStyle(document.activeElement!.nextElementSibling!);
      return { style: cs.outlineStyle, width: parseFloat(cs.outlineWidth), offset: parseFloat(cs.outlineOffset) };
    });
    expect(inside.style, "the segment shows a ring").not.toBe("none");
    expect(inside.width, "inside ring width").toBe(3);
    expect(inside.offset, "the ring sits fully inside the box").toBe(-inside.width);

    const btn = page.locator("main button.btn").first();
    await btn.focus();
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Tab");
    const outside = await page.evaluate(() => {
      const cs = getComputedStyle(document.activeElement!);
      return { style: cs.outlineStyle, width: parseFloat(cs.outlineWidth), offset: parseFloat(cs.outlineOffset) };
    });
    expect(outside.style, "a button shows a ring").not.toBe("none");
    expect(outside.width, "outside ring width").toBe(2);
    expect(outside.offset, "the ring sits outside the box").toBeGreaterThan(0);
  });
}

// #1271: type sizes and line heights. A phone is read at arm's length, so below 45rem the body text, a table cell and
// the controls measure 17 px (Apple HIG Body 17/22), a hint 13 px and a badge 12 px. WCAG 1.4.8 asks 1.5 for the
// line height of a text block, so the body line is 1.5 at every width, a heading is set at 1.3 and the stat tile
// value at 1.2. The sizes are read from the computed style of real components on /styleguide: a rule that writes its
// own size instead of the token fails here whichever rule it is.
test.describe("type sizes and line heights (#1271)", () => {
  const sample = (page: Page) =>
    page.evaluate(() => {
      const cs = (sel: string) => {
        const e = document.querySelector<HTMLElement>(sel);
        if (!e) throw new Error("the styleguide has no " + sel);
        const c = getComputedStyle(e);
        return { size: parseFloat(c.fontSize), lh: c.lineHeight === "normal" ? 0 : parseFloat(c.lineHeight) / parseFloat(c.fontSize) };
      };
      return { body: cs("body"), td: cs("td"), hint: cs(".stat-hint"), badge: cs(".bdg"), h1: cs("h1"), stat: cs(".stat-value") };
    });

  test("body text, a table cell, a hint and a badge are 17, 17, 13 and 12 px at 375 px", async ({ page }) => {
    await open(page, 375, "light");
    const s = await sample(page);
    expect(s.body.size, "body text").toBe(17);
    expect(s.body.lh, "body line height (WCAG 1.4.8)").toBeCloseTo(1.5, 2);
    expect(s.td.size, "table cell").toBe(17);
    expect(s.hint.size, "hint").toBe(13);
    expect(s.badge.size, "badge").toBe(12);
    expect(s.h1.size, "the page title stays above the body").toBeGreaterThan(17);
  });

  test("desktop keeps its sizes and gets the new line heights at 1280 px", async ({ page }) => {
    await open(page, 1280, "light");
    const s = await sample(page);
    expect([s.body.size, s.td.size, s.hint.size, s.badge.size], "desktop density stays").toEqual([14, 13, 12, 11.5]);
    expect(s.body.lh, "body line height (WCAG 1.4.8)").toBeCloseTo(1.5, 2);
    expect(s.h1.lh, "title line height").toBeCloseTo(1.3, 2);
    expect(s.stat.lh, "stat tile value line height").toBeCloseTo(1.2, 2);
  });
});

// #1270: targets and the space between buttons (Apple HIG: 28 pt with a pointer, 44 pt on a phone, about 12 pt around a
// bezeled control; WCAG 2.5.5: 44 px). A person with a tremor or a finger misses a 16 px info button or a 20 px Copy
// button and hits the one beside it. Every compact control the issue lists answers elementFromPoint in a box of the
// size centred on it (a hit area drawn by an ::after counts: a finger hits it), 28 x 28 with a pointer and 44 x 44 at 375.
// An enlarged hit area must also leave its neighbours alone: the centre of every target answers to the target itself.
test.describe("target sizes and spacing (#1270)", () => {
  let env: Devenv;
  let fleet: App;
  let bare: App;
  test.beforeAll(async () => {
    test.setTimeout(120_000);
    env = await startDevenv();
    fleet = await startApp({
      env: {
        TASMOFLEET_AUTH_MODE: "header",
        TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
        TASMOFLEET_ADMIN_GROUPS: "adm",
        TASMOFLEET_MQTT_URL: env.vars.TASMOFLEET_MQTT_URL,
        TASMOFLEET_POLL_INTERVAL: "1h",
      },
    });
    fleet.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)]);
    // header mode whose only trusted proxy is not the browser: the browser meets the sign-in page
    bare = await startApp({
      env: { TASMOFLEET_AUTH_MODE: "header", TASMOFLEET_TRUSTED_PROXIES: "127.0.0.2/32", TASMOFLEET_ADMIN_GROUPS: "adm" },
    });
  });
  test.afterAll(async () => {
    await fleet?.stop();
    await bare?.stop();
    await env?.stop();
  });

  const widths: [number, number][] = [
    [1280, 28],
    [375, 44],
  ];

  /** devicePath is the first imported device's page. */
  async function devicePath(page: Page): Promise<string> {
    await page.goto(fleet.url + "/devices");
    const href = await page.getByRole("link", { name: "plug-4m-http", exact: true }).first().getAttribute("href");
    return href!;
  }

  /** inject appends markup the fixture does not produce (an update, a stored hash, a linked badge) to a real element. */
  async function inject(page: Page, parent: string, html: string, into?: string): Promise<void> {
    await page.evaluate(
      ([p, h, i]) => {
        const host = document.querySelector(p)!;
        const box = document.createElement("div");
        box.className = "sandbox";
        box.innerHTML = h;
        (i ? host.querySelector(i)! : host).append(box);
      },
      [parent, html, into ?? ""],
    );
  }

  /**
   * probe is support/target.ts's hitBox for a control with rounded corners: the corners of the size x size box are probed
   * where a rounded corner still is (a point 0.3 radii inside, the circle's own inset), so a 44 px button with a 7 px
   * radius is not failed for the 2 px its corner rounds away. The edge midpoints stay a hair inside the edge.
   * The box is centred on the hit area, not on the drawing: WCAG 2.5.5 asks for a 44 x 44 target, not one centred on
   * what is drawn, and the linked badge's ::after reaches further above it than below, so it ends before the next row's
   * device link (devices-backups-height.spec.ts). The hit area is the run of points along the drawing's centre lines
   * that answer to the element.
   */
  async function probe(loc: Locator, size: number): Promise<string[]> {
    await loc.evaluate((el) => el.scrollIntoView({ block: "center" }));
    return loc.evaluate((el, n) => {
      const r = el.getBoundingClientRect();
      const mid = (x: number, y: number, dx: number, dy: number) => {
        const on = (k: number) => {
          const hit = document.elementFromPoint(x + dx * k, y + dy * k);
          return !!hit && el.contains(hit);
        };
        let lo = 0;
        let hi = 0;
        while (lo > -n && on(lo - 1)) lo--;
        while (hi < n && on(hi + 1)) hi++;
        return (lo + hi) / 2;
      };
      const dx0 = r.x + r.width / 2;
      const dy0 = r.y + r.height / 2;
      const cx = dx0 + mid(dx0, dy0, 1, 0);
      const cy = dy0 + mid(dx0, dy0, 0, 1);
      const d = n / 2 - 0.5;
      const round = (parseFloat(getComputedStyle(el).borderTopLeftRadius) || 0) * 0.3;
      const c = d - round;
      const misses: string[] = [];
      for (const [dx, dy] of [[-c, -c], [0, -d], [c, -c], [-d, 0], [d, 0], [-c, c], [0, d], [c, c]]) {
        const hit = document.elementFromPoint(cx + dx, cy + dy);
        if (!hit || !el.contains(hit)) {
          const what = hit ? `${hit.tagName.toLowerCase()}.${String(hit.className).trim().split(/\s+/).join(".")}` : "nothing";
          misses.push(`${dx.toFixed(1)},${dy.toFixed(1)} hits ${what}`);
        }
      }
      const label = `${el.tagName.toLowerCase()}.${String(el.className).trim().split(/\s+/).join(".")} (${Math.round(r.width)} x ${Math.round(r.height)} px drawn)`;
      return misses.length ? [`${label}: ${misses.join("; ")}`] : [];
    }, size);
  }

  /**
   * reach probes every visible element of sel (at most 8) with probe at size px and checks that nothing else covers its
   * centre. It returns what missed; an empty list is a pass, and no match is a finding of its own (a selector that
   * stopped matching must not pass silently).
   */
  async function reach(page: Page, sel: string, size: number, label = sel): Promise<string[]> {
    const els = page.locator(sel);
    const n = await els.count();
    const miss: string[] = [];
    let seen = 0;
    for (let i = 0; i < n && seen < 8; i++) {
      const el = els.nth(i);
      if (!(await el.isVisible())) continue;
      seen++;
      miss.push(...(await probe(el, size)));
      const covered = await el.evaluate((e) => {
        const r = e.getBoundingClientRect();
        const hit = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2);
        return hit && !e.contains(hit) ? `${hit.tagName.toLowerCase()}.${String(hit.className).trim().split(/\s+/).join(".")}` : "";
      });
      if (covered) miss.push(`${label}: its centre answers to ${covered}`);
    }
    if (seen === 0) miss.push(`${label}: no visible element on the page`);
    return miss;
  }

  for (const [width, size] of widths) {
    test(`the compact controls are ${size} x ${size} targets at ${width} px and leave their neighbours alone`, async ({ page }) => {
      test.setTimeout(120_000);
      await page.emulateMedia({ reducedMotion: "reduce" });
      await page.setExtraHTTPHeaders(admin);
      await page.setViewportSize({ width, height: 900 });
      const miss: string[] = [];
      const phone = width < 720;

      // two stored values that differ from their defaults, so the reset controls show (the second width finds them stored)
      await page.goto(fleet.url + "/devices/backups");
      await openSchedule(page);
      if ((await page.locator("label.srst").count()) === 0) {
        await page.locator("input[name='v.BACKUP_KEEP']").fill("5");
        await page.locator("input[name='v.BACKUP_MAX_AGE']").fill("2");
        await page.getByRole("button", { name: "Save settings" }).click();
        await page.waitForLoadState("load");
        await page.goto(fleet.url + "/devices/backups");
        await openSchedule(page);
      }
      miss.push(...(await reach(page, "label.srst", size)), ...(await reach(page, ".uinfo", size)));
      // the selection boxes and the table links of the backups table, and a linked badge (an accent badge in a cell)
      miss.push(...(await reach(page, phone ? "td.sel label.hit" : "th.sel label.hit", size, "backups select")));
      miss.push(...(await reach(page, "td.sel label.hit", size, "backups row select")));
      await inject(page, "td[data-label='Files']", '<a class="bdg" href="#backups">Partial</a>');
      miss.push(...(await reach(page, ".sandbox a.bdg", size, "badge link in a cell")));
      miss.push(...(await reach(page, "td a", size, "backups table link")));

      // the device list: its select-all, its row boxes and its links
      await page.goto(fleet.url + "/devices");
      await page.waitForSelector("td.sel", { state: "attached" });
      if (phone) {
        miss.push(...(await reach(page, "label.dcard-sel", size, "card select")));
      } else {
        miss.push(...(await reach(page, "th.sel label.hit", size, "list select-all")));
        miss.push(...(await reach(page, "td.sel label.hit", size, "list row select")));
        miss.push(...(await reach(page, "td a", size, "list table link")));
      }
      await page.goto(fleet.url + "/audit");
      miss.push(...(await reach(page, "td a", size, "audit table link")));

      // a device's page: the crumb, Copy, and the update button (the fixture offers none: one is added in the page's own markup)
      await page.goto(fleet.url + (await devicePath(page)));
      miss.push(...(await reach(page, "nav.crumbs a", size, "crumb link")));
      miss.push(...(await reach(page, "button[data-copy-text]", size, "Copy")));
      await inject(page, "main", '<div class="devhd-meta"><form class="devhd-upd" onsubmit="return false"><button type="submit">Update to 16.1.0</button></form></div>');
      miss.push(...(await reach(page, ".devhd-upd button", size, "update button")));

      // the style guide: toast close, the hash with its Copy button and the switches
      await page.goto(fleet.url + "/styleguide");
      miss.push(...(await reach(page, ".toast .toast-x", size, "toast close")));
      await inject(page, "main", '<span class="mono fw-sum"><code>0123abcd</code><button type="button" class="btn btn-sm">Copy</button></span>');
      miss.push(...(await reach(page, ".fw-sum .btn", size, "hash Copy")));
      miss.push(...(await reach(page, ".utoggle", size, "setting switch (whole row)")));

      // a setting's bare switch (the system settings draw the track alone, 22 px high)
      await page.goto(fleet.url + "/settings/system?tab=general");
      miss.push(...(await reach(page, ".uswitch", size, "system settings switch")));

      // the sign-in page of a fresh install: the brand link is the way home
      await page.goto(bare.url + "/login");
      miss.push(...(await reach(page, "main .brand", size, "sign-in brand")));

      expect(miss, `targets under ${size} x ${size} px or covered at ${width} px`).toEqual([]);
    });
  }

  // Why: a link a cell cuts with an ellipsis (a long device name of the backups table, a long audit target) must keep the
  // ellipsis when it takes its 28 px target (#1270): inline-flex has none, and the name would be cut off hard (#993).
  test("a long name in a backups or audit cell is cut with an ellipsis and keeps its 28 px line at 1280 px", async ({ page }) => {
    test.setTimeout(120_000);
    await page.emulateMedia({ reducedMotion: "reduce" });
    await page.setExtraHTTPHeaders(admin);
    await page.setViewportSize({ width: 1280, height: 900 });
    const long = "a-device-with-a-name-that-is-much-too-long-for-any-column-of-a-table-".repeat(3);
    for (const [path, sel] of [
      ["/devices/backups", ".bk-table td.dv-name .bk-nm > a"],
      ["/audit", "td.nowrap > a"],
    ]) {
      await page.goto(fleet.url + path);
      const link = page.locator(sel).first();
      await link.evaluate((a, text) => (a.textContent = text), long);
      const got = await link.evaluate((a) => {
        const cs = getComputedStyle(a);
        return { cut: a.scrollWidth > a.clientWidth, ellipsis: cs.textOverflow, h: a.getBoundingClientRect().height, box: cs.display };
      });
      expect(got.cut, `${path}: the long name is not cut`).toBe(true);
      expect(got.ellipsis, `${path}: the cut name has no ellipsis (${got.box})`).toBe("ellipsis");
      expect(got.box, `${path}: text-overflow draws nothing on a flex container`).not.toMatch(/flex/);
      expect(got.h, `${path}: the link is under 28 px`).toBeGreaterThanOrEqual(28);
    }
  });

  // Why: the ellipsis rule for a cut audit link must not reach the external link of the device list's Address cell
  // (a.ext, also a direct link of a td.nowrap): it is an inline-flex row of the address and a 12 px icon, and a block
  // box would close the 4 px gap between them and could clip the icon (#1270).
  test("the Address link of the device list stays an inline-flex row with a gap before its icon at 1280 px", async ({ page }) => {
    test.setTimeout(120_000);
    await page.setExtraHTTPHeaders(admin);
    await page.setViewportSize({ width: 1280, height: 900 });
    await page.goto(fleet.url + "/devices");
    const link = page.locator('table[data-table="devices"] td[data-label="Address"] a.ext').first();
    await expect(link).toBeVisible();
    const got = await link.evaluate((a) => {
      const range = document.createRange();
      range.selectNodeContents(a.firstChild!);
      const text = range.getBoundingClientRect();
      const icon = a.querySelector(".ico")!.getBoundingClientRect();
      return { display: getComputedStyle(a).display, gap: icon.left - text.right, h: a.getBoundingClientRect().height };
    });
    expect(got.display, "the Address link is no longer an inline-flex row").toBe("inline-flex");
    expect(got.gap, "the icon touches the address").toBeGreaterThanOrEqual(3);
    expect(got.h, "the Address link is under 28 px").toBeGreaterThanOrEqual(28);
  });

  // Why: the Copy button of the Identity row is a 28 px target, but it must not push its value off the label's line: the
  // value's text and the label's text share one line (#1270).
  test("the Copy button of an identity row leaves the value on the line of its label at 1280 px", async ({ page }) => {
    test.setTimeout(120_000);
    await page.setExtraHTTPHeaders(admin);
    await page.setViewportSize({ width: 1280, height: 900 });
    await page.goto(fleet.url + (await devicePath(page)));
    const got = await page.evaluate(() => {
      const row = document.querySelector("dd.ukv-copy .btn")!.closest(".ukv-row")!;
      const top = (n: Node) => {
        const r = document.createRange();
        r.selectNodeContents(n);
        return r.getBoundingClientRect().top;
      };
      const dd = row.querySelector("dd")!;
      const value = [...dd.childNodes].find((n) => n.nodeType === Node.TEXT_NODE && n.textContent!.trim() !== "")!;
      const label = [...row.querySelector("dt")!.childNodes].find((n) => n.nodeType === Node.TEXT_NODE && n.textContent!.trim() !== "")!;
      return { dy: Math.abs(top(value) - top(label)), copy: dd.querySelector(".btn")!.getBoundingClientRect().height };
    });
    expect(got.copy).toBeGreaterThanOrEqual(28);
    expect(got.dy, "the Copy button moved the value off its label's line").toBeLessThan(1.5);
  });

  // 12 px between bezeled buttons side by side (Apple HIG: about 12 pt of padding around a bezeled element); WCAG 2.5.8
  // asks 24 px targets or the space. The gap is one token, so the row of Cancel and Delete, the page header's actions
  // and the device header's buttons cannot drift apart.
  for (const [width] of widths) {
    test(`bezeled buttons side by side are at least 12 px apart at ${width} px`, async ({ page }) => {
      test.setTimeout(120_000);
      await page.emulateMedia({ reducedMotion: "reduce" });
      await page.setExtraHTTPHeaders(admin);
      await page.setViewportSize({ width, height: 900 });
      const dev = await devicePath(page);
      const tight: string[] = [];
      for (const path of ["/styleguide", dev, dev + "/delete", dev + "/console", dev + "/edit", "/settings/system?tab=general", "/devices/backups", "/devices"]) {
        await page.goto(fleet.url + path);
        await page.evaluate(() => document.fonts.ready);
        const found = await page.evaluate(() => {
          const btns = [...document.querySelectorAll<HTMLElement>(".btn")].filter((b) => {
            const r = b.getBoundingClientRect();
            return r.width > 0 && r.height > 0 && !b.closest("dialog:not([open]), [hidden], details:not([open]) > :not(summary), .sandbox");
          });
          const name = (e: Element) => `"${(e.textContent || "").trim().slice(0, 20)}" in .${(e.parentElement?.className || "").trim().split(/\s+/).join(".")}`;
          const out: string[] = [];
          for (let i = 0; i < btns.length; i++)
            for (let j = i + 1; j < btns.length; j++) {
              const a = btns[i].getBoundingClientRect();
              const b = btns[j].getBoundingClientRect();
              const sameRow = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 4;
              const gap = Math.max(b.left - a.right, a.left - b.right);
              // a gap of 0 or less is one joined control (a segmented group), not two buttons
              if (sameRow && gap > 0.5 && gap < 11.5) out.push(`${name(btns[i])} and ${name(btns[j])} are ${gap.toFixed(1)} px apart`);
            }
          return out;
        });
        for (const f of found) tight.push(`${path}: ${f}`);
      }
      expect(tight, "buttons closer than 12 px").toEqual([]);
    });
  }
});
