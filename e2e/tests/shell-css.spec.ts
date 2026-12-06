import type { Page } from "@playwright/test";
import { contrast } from "../support/contrast";
import { test, expect } from "../support/fixtures";
import {
  App,
  Devenv,
  freePort,
  startApp,
  startDevenv,
  writeTasmoAdminDir,
} from "../support/stack";

// QA v0.9.0 follow-up, packages B, C and H: global CSS and shell, native controls, dialogs.
// Classic scrollbars are switched on (Playwright hides them by default): the QA findings only
// show with a reserved or visible scrollbar. Components that no seeded page shows in the needed
// state are mounted into a sandbox on a real page, so the app's own stylesheet decides.
test.use({ launchOptions: { ignoreDefaultArgs: ["--hide-scrollbars"] } });

let app: App;
let env: Devenv;
test.beforeAll(async () => {
  env = await startDevenv();
  const fwPort = await freePort();
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_MQTT_URL: env.vars.TASMOFLEET_MQTT_URL,
      TASMOFLEET_POLL_INTERVAL: "5s",
      TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE: env.vars.DEVENV_UPSTREAM_URL,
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

const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };

async function open(
  page: Page,
  path: string,
  width = 1280,
  scheme: "light" | "dark" = "light",
): Promise<void> {
  await page.emulateMedia({ colorScheme: scheme });
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width, height: 800 });
  await page.goto(app.url + path);
  await page.evaluate(() => document.fonts.ready);
}

/** mount adds markup to the page (classes only: inline styles would trip the CSP); set sizes through the CSSOM. */
async function mount(page: Page, html: string): Promise<void> {
  await page.evaluate((h) => {
    document.getElementById("sandbox")?.remove();
    const box = document.createElement("div");
    box.id = "sandbox";
    box.innerHTML = h;
    document.querySelector("main")!.append(box);
  }, html);
}

// Why: the flash once sat at top:1rem, over the brand and the menu button. As a toast (design
// v2) it sits bottom right inside the window, clear of the top bar, and a success fades away.
for (const width of [1280, 375]) {
  test(`the flash is a toast bottom right at ${width}px`, async ({ page }) => {
    await open(page, "/devices?ok=restarted", width);
    const toast = page.locator("#toasts .toast");
    await expect(toast).toContainText("Restart sent.");
    await expect(page.locator("main [data-flash]")).toHaveCount(0);
    const m = await page.evaluate(() => {
      const t = document
        .querySelector("#toasts .toast")!
        .getBoundingClientRect();
      return {
        right: innerWidth - t.right,
        bottom: innerHeight - t.bottom,
        left: t.left,
        top: t.top,
        bar: document.querySelector("header.top")!.getBoundingClientRect()
          .bottom,
      };
    });
    expect(m.right).toBeGreaterThanOrEqual(15);
    expect(m.bottom).toBeGreaterThanOrEqual(15);
    expect(m.left).toBeGreaterThanOrEqual(0);
    expect(m.top).toBeGreaterThan(m.bar);
    await expect(toast).toHaveCount(0, { timeout: 7_000 });
  });
}

// Why: the drawer rows are list rows: every link and Sign out start at the row padding, and the
// group headings are small capitals (the prototype's drawer).
test("the phone drawer: rows start at the row padding, group headings upper-case", async ({
  page,
}) => {
  await open(page, "/", 375);
  await page.getByLabel("Open navigation", { exact: true }).click();
  const m = await page.evaluate(() => {
    const btn = document.querySelector<HTMLElement>(
      "#nav-drawer .dr-foot form button",
    )!;
    const r = document.createRange();
    r.selectNodeContents(btn);
    return {
      gap: r.getBoundingClientRect().left - btn.getBoundingClientRect().left,
      label: getComputedStyle(document.querySelector("#nav-drawer .dr-label")!)
        .textTransform,
    };
  });
  expect(
    m.gap,
    "Sign out starts at the row padding, like the links",
  ).toBeLessThan(24);
  expect(m.label).toBe("uppercase");
});

// Why: a font that kerns a capital with the following space makes "HTTP scan" read "HTTPscan" (Archivo did, so
// 0.9.0 switched kerning off; Geist does not, and the prototype keeps the default kerning). The space must keep its width.
test("a space after a capital keeps its width", async ({ page }) => {
  await open(page, "/about");
  await mount(
    page,
    `<span class="kt">HTTP scan</span><span class="kt">HTTPscan</span>`,
  );
  const d = await page.evaluate(() => {
    const [a, b] = [...document.querySelectorAll<HTMLElement>("#sandbox .kt")];
    for (const e of [a, b]) {
      e.style.fontSize = "100px";
      e.style.fontWeight = "700";
      e.style.whiteSpace = "pre";
      e.style.position = "absolute";
    }
    return a.getBoundingClientRect().width - b.getBoundingClientRect().width;
  });
  expect(d, "the space is at least 18% of the font size wide").toBeGreaterThan(
    18,
  );
});

// Why: dark-mode contrast of the sort icons (about 2:1); they need 3:1 or better. (The pre-v2 dashboard zero tile,
// .stat.zero, left with the v1 stylesheet in #1069; the stat tiles are covered below.)
for (const scheme of ["light", "dark"] as const) {
  test(`sort icons are readable (${scheme})`, async ({
    page,
  }) => {
    await open(page, "/about", 1280, scheme);
    await mount(
      page,
      `<table><thead><tr><th><a class="sortlink"><span class="sortmark"></span></a></th></tr></thead></table>`,
    );
    const m = await page.evaluate(() => {
      const th = getComputedStyle(document.querySelector("#sandbox th")!);
      const mark = getComputedStyle(
        document.querySelector("#sandbox .sortmark")!,
      );
      return {
        thColor: th.color,
        thBg: th.backgroundColor,
        opacity: Number(mark.opacity),
        page: getComputedStyle(document.body).backgroundColor,
      };
    });
    // the icon is the header colour at `opacity` over the page: blend it, then measure
    const blended = await page.evaluate(
      ([fg, bgc, o]) => {
        const c = document
          .createElement("canvas")
          .getContext("2d", { willReadFrequently: true })!;
        const px = (col: string) => {
          c.clearRect(0, 0, 1, 1);
          c.fillStyle = col;
          c.fillRect(0, 0, 1, 1);
          return [...c.getImageData(0, 0, 1, 1).data];
        };
        const [f, b] = [px(fg as string), px(bgc as string)];
        return `rgb(${[0, 1, 2].map((i) => Math.round(f[i] * (o as number) + b[i] * (1 - (o as number)))).join(",")})`;
      },
      [m.thColor, m.page, m.opacity] as const,
    );
    expect(
      await contrast(page, blended, m.page),
      "sort icon",
    ).toBeGreaterThanOrEqual(3);
  });
}

// Why (#513): the device overview and Policy header coloured the stat value with the tone's fill
// (`--t`): amber 2.19:1 and grey 2.62:1 on the light surface, below even the 3:1 of large text.
// The number carries the device's state, so every tone must be readable in both themes. 4.5:1 is
// asked (not only 3:1) because a phone tile is 20 px, which is not large text.
for (const scheme of ["light", "dark"] as const) {
  test(`info tile values, numbers and words, meet 4.5:1 for every tone (${scheme})`, async ({
    page,
  }) => {
    await open(page, "/about", 1280, scheme);
    const tones = ["", "t-ok", "t-warn", "t-danger", "t-neutral", "t-accent"];
    await mount(
      page,
      `<div class="itiles">${tones
        .map(
          (t) =>
            `<div class="itile"><div class="itile-l">L</div><div class="itile-v ${t}">12</div></div>` +
            `<div class="itile"><div class="itile-l">L</div><div class="itile-v itile-word ${t}">MQTT</div></div>`,
        )
        .join("")}</div>`,
    );
    // a number and a word (ui.InfoTile): the word is smaller, so it must read at 4.5:1 as well
    const m = await page.evaluate(() =>
      [...document.querySelectorAll("#sandbox .itile")].map((tile) => ({
        tone: tile.querySelector(".itile-v")!.className,
        fg: getComputedStyle(tile.querySelector(".itile-v")!).color,
        bg: getComputedStyle(tile).backgroundColor,
      })),
    );
    expect(m).toHaveLength(tones.length * 2);
    for (const x of m) {
      const ratio = await contrast(page, x.fg, x.bg);
      expect(
        ratio,
        `${scheme} ${x.tone}: ${x.fg} on ${x.bg} is ${ratio.toFixed(2)}:1`,
      ).toBeGreaterThanOrEqual(4.5);
    }
  });
}

// Why (#1086): the Policy header is a summary line, not a row of tiles, so its toned parts (compliant green,
// deviating amber, the live check's state) sit on the page background and not on a tile's surface. They use the
// tone's text variant like the tiles did, and must read at 4.5:1 on it in both themes.
for (const scheme of ["light", "dark"] as const) {
  test(`the Policy summary's toned text meets 4.5:1 (${scheme})`, async ({ page }) => {
    await open(page, "/about", 1280, scheme);
    await mount(
      page,
      `<div class="pol-sum"><p class="pol-sum-line"><span class="t-ok">1 of 2 compliant</span> · <span class="t-warn">1 deviating</span> · 0 not judged</p>` +
        `<div class="pol-sum-live"><p class="pol-sum-state"><span class="pol-sum-v t-ok">Running</span> · hourly <span class="pol-sum-v t-danger">Failed</span> <span class="pol-sum-v t-warn">Paused</span></p></div></div>`,
    );
    const m = await page.evaluate(() => {
      // the first opaque background above the summary: it sits on the page, not on a card
      let n: Element | null = document.querySelector("#sandbox");
      let bg = "rgba(0, 0, 0, 0)";
      for (; n && bg === "rgba(0, 0, 0, 0)"; n = n.parentElement) bg = getComputedStyle(n).backgroundColor;
      return [
        ...[...document.querySelectorAll("#sandbox .pol-sum-line > span, #sandbox .pol-sum-v")].map((el) => ({
          what: `${el.className} ${el.textContent}`,
          fg: getComputedStyle(el).color,
        })),
        { what: "the line's plain text", fg: getComputedStyle(document.querySelector("#sandbox .pol-sum-line")!).color },
        { what: "the state text", fg: getComputedStyle(document.querySelector("#sandbox .pol-sum-state")!).color },
      ].map((x) => ({ ...x, bg }));
    });
    expect(m.length).toBeGreaterThanOrEqual(7);
    for (const x of m) {
      const ratio = await contrast(page, x.fg, x.bg);
      expect(ratio, `${scheme} ${x.what}: ${x.fg} on ${x.bg} is ${ratio.toFixed(2)}:1`).toBeGreaterThanOrEqual(4.5);
    }
  });
}

// Why: the select-all box sat 3-5px left of the row boxes.
test("the select-all box is on the row boxes' vertical line", async ({
  page,
}) => {
  await open(page, "/devices");
  await page.waitForSelector("tbody td.sel input");
  const m = await page.evaluate(() => {
    const centre = (e: Element) => {
      const r = e.getBoundingClientRect();
      return r.left + r.width / 2;
    };
    return {
      all: centre(document.querySelector("thead [data-select-all]")!),
      row: centre(document.querySelector("tbody td.sel input")!),
    };
  });
  expect(Math.abs(m.all - m.row)).toBeLessThan(1);
});

// Why: the divider of a confirmation card overshot the card's border by 4px on phones (the card
// has 12px side padding there, the divider's negative margin was 16px). The v2 confirmation page
// (ui.ConfirmPage) keeps its buttons inside the card's padding at every width.
test("the confirmation foot stays inside the card", async ({ page }) => {
  await open(page, "/devices");
  const href = await page
    .locator("tbody a[href*='/devices/']")
    .first()
    .getAttribute("href");
  for (const width of [375, 1280]) {
    await page.setViewportSize({ width, height: 800 });
    await page.goto(app.url + href!.replace(app.url, "") + "/restart"); // the delete page is no ConfirmPage (N2)
    const m = await page.evaluate(() => {
      const card = document.querySelector("section.confirm-card")!;
      const c = card.getBoundingClientRect();
      const f = card.querySelector(".udlg-foot")!.getBoundingClientRect();
      const pad = parseFloat(getComputedStyle(card).paddingLeft);
      return { dl: f.left - c.left, dr: c.right - f.right, pad };
    });
    expect(m.dl, `left at ${width}px`).toBeGreaterThanOrEqual(m.pad - 0.5);
    expect(m.dr, `right at ${width}px`).toBeGreaterThanOrEqual(m.pad - 0.5);
    expect(
      m.dr,
      `right at ${width}px: the buttons end at the padding`,
    ).toBeLessThan(m.pad + 3);
  }
});

// Why: a form right under a table (its buttons) touched the table's last row.
test("a form below a table has a gap", async ({ page }) => {
  await open(page, "/about");
  await mount(
    page,
    `<section class="ucard"><table><tbody><tr><td>x</td></tr></tbody></table><form><button type="button" class="btn">Export</button></form></section>`,
  );
  const gap = await page.evaluate(
    () =>
      document.querySelector("#sandbox table + form")!.getBoundingClientRect()
        .top -
      document.querySelector("#sandbox table")!.getBoundingClientRect().bottom,
  );
  expect(gap).toBeGreaterThanOrEqual(12);
});

// Why: native progress was blue, rounded and 140px wide.
// Design v2 rounds bars with the small token radius (4px) and they stay no pills. A filter chip is a pill
// (ui.Chip, #1095): the design system says so, and one chip radius is what the eight old families lacked.
test("native controls are flat and full width", async ({ page }) => {
  await open(page, "/about");
  await mount(
    page,
    `<section class="ucard"><progress max="10" value="4"></progress><progress aria-label="x"></progress><label class="chip"><input type="checkbox"> name</label><input type="file"><input type="checkbox" aria-invalid="true"></section>`,
  );
  const m = await page.evaluate(() => {
    const q = (s: string) =>
      getComputedStyle(document.querySelector("#sandbox " + s)!);
    const card = document
      .querySelector("#sandbox .ucard")!
      .getBoundingClientRect();
    const pr = document
      .querySelector("#sandbox progress")!
      .getBoundingClientRect();
    return {
      appearance: q("progress").appearance,
      radius: q("progress").borderRadius,
      width: pr.width,
      cardWidth: card.width,
      chip: q("label.chip").borderRadius,
      file: getComputedStyle(
        document.querySelector("#sandbox input[type=file]")!,
        "::file-selector-button",
      ).height,
      invalidShadow: q("input[aria-invalid]").boxShadow,
    };
  });
  expect(m.appearance).toBe("none");
  expect(m.radius, "a progress bar has the small radius").toBe("4px");
  expect(m.width, "progress fills its card").toBeGreaterThan(m.cardWidth * 0.8);
  expect(m.chip, "a chip is a pill").toBe("999px");
  // #329 made .btn-sm and the pager/toolbar size one --ctl-sm token, 32px on desktop (it was 28px); the
  // file button follows that token, so this test pins "same as button.sm", not an old pixel value.
  expect(m.file, "the file button is a button.sm (--ctl-sm, 32px)").toBe("32px");
  expect(m.invalidShadow, "no red bar through an invalid checkbox").toBe(
    "none",
  );
});

// Why: a field the server refused must stand out by its red frame (the prototype's error state,
// add-manual "attic heater"); the base input rule's border once outranked it, so only the red
// sentence below showed which input was wrong.
test("a refused form field has the danger border", async ({ page }) => {
  await open(page, "/about");
  await mount(
    page,
    `<label class="ufield"><span class="ufield-label">Address</span><input name="a" aria-invalid="true"></label><label class="ufield"><input name="b"></label>`,
  );
  const m = await page.evaluate(() => {
    const probe = document.createElement("span");
    probe.style.color = "var(--color-danger)"; // CSSOM, not an attribute in markup: no CSP issue
    document.getElementById("sandbox")!.append(probe);
    return {
      danger: getComputedStyle(probe).color,
      invalid: getComputedStyle(
        document.querySelector("#sandbox input[name=a]")!,
      ).borderTopColor,
      plain: getComputedStyle(document.querySelector("#sandbox input[name=b]")!)
        .borderTopColor,
    };
  });
  expect(m.invalid, "the refused field is framed in the danger colour").toBe(
    m.danger,
  );
  expect(m.plain, "a valid field keeps its normal border").not.toBe(m.danger);
});

// Why: the health line wrapped inside "wifi 36%" on phones. Since design v2 (P3) the signal is in the
// Wi-Fi tile (#145): its readings stay on one line each on a phone.
test("the Wi-Fi readings never split over two lines on a phone", async ({
  page,
}) => {
  await open(page, "/devices", 375);
  // a device row's link (the menu's Add entry, /devices/new, comes first in the page since #410)
  const href = await page
    .locator("#devtable a[href*='/devices/']")
    .filter({ hasText: /\S/ })
    .first()
    .getAttribute("href");
  const wifi = page.locator("[data-tile=wifi]");
  // the first poll has to land before there is a signal to show
  await expect(async () => {
    await page.goto(app.url + href!.replace(app.url, ""));
    await expect(wifi.locator(".itile-v", { hasText: /dBm/ })).toHaveCount(1, {
      timeout: 1000,
    });
  }).toPass({ timeout: 30_000 });
  const n = await wifi.locator(".itile-v").evaluateAll((els) =>
    els.map((e) => {
      const r = document.createRange();
      r.selectNodeContents(e);
      return [
        e.textContent,
        new Set([...r.getClientRects()].map((x) => Math.round(x.top))).size,
      ];
    }),
  );
  for (const [text, lines] of n) expect(lines, `${text}`).toBe(1);
});

// Why: the row Actions menu stayed open behind the modal it had just opened.
test("opening a dialog from a row menu closes the menu", async ({ page }) => {
  await open(page, "/devices");
  await page.waitForSelector("tbody details.rowmenu summary");
  await page.locator("tbody details.rowmenu summary").first().click();
  await expect(page.locator("details.rowmenu[open]")).toHaveCount(1);
  await page.locator("details.rowmenu[open] a[data-dialog]").first().click();
  await expect(page.locator("dialog#dlg-row[open]")).toHaveCount(1);
  await expect(page.locator("details.rowmenu[open]")).toHaveCount(0);
  // the dismissing button says "Cancel" unless the opener names it
  await expect(page.locator("dialog#dlg-row [data-fill=dismiss]")).toHaveText(
    "Cancel",
  );
});

// Why: "Cancel" beside "Cancel transaction" is ambiguous; the opener can name the dismiss button, and
// the shared dialog resets it for the next opener.
test("the shared dialog takes its dismiss label from the opener and resets it", async ({
  page,
}) => {
  await open(page, "/devices");
  await page.waitForSelector("tbody details.rowmenu summary");
  await page.evaluate(() =>
    document
      .querySelector("tbody details.rowmenu a[data-dialog]")!
      .setAttribute("data-dlg-dismiss", "Keep running"),
  );
  await page.locator("tbody details.rowmenu summary").first().click();
  await page.locator("details.rowmenu[open] a[data-dialog]").first().click();
  await expect(page.locator("dialog#dlg-row [data-fill=dismiss]")).toHaveText(
    "Keep running",
  );
  await page.locator("dialog#dlg-row [data-fill=dismiss]").click();
  await page.locator("tbody details.rowmenu summary").nth(1).click();
  await page.locator("details.rowmenu[open] a[data-dialog]").first().click();
  await expect(page.locator("dialog#dlg-row [data-fill=dismiss]")).toHaveText(
    "Cancel",
  );
});

// Why (v0.10.1): clicking through the menu made the page jump sideways, between the main pages
// and between a device's tabs alike. Without a reserved scrollbar gutter (dropped in 0.10.0) a
// page with a scrollbar laid out 15 px narrower than one without, so the top bar's content and
// the page header moved on every switch between a short and a long page. The gutter is kept on
// every page; the top bar's items and the page's crumb and title must sit at the same place on
// all of them.
test("the top bar and the page header do not move between pages", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await open(page, "/devices", 1280);
  const dev = (await page
    .locator("table[data-table=devices] td.p1 a")
    .first()
    .getAttribute("href"))!;
  const paths = [
    "/",
    "/devices",
    "/firmware",
    "/updates/new",
    "/transactions",
    "/policy",
    "/devices/new",
    "/discovery/scan",
    "/settings/system/snapshots",
    "/audit",
    "/users",
    "/settings/system",
    "/about",
    "/styleguide",
  ];
  for (const tab of [
    "",
    "/settings",
    "/console",
    "/backups",
    "/replace",
    "/edit",
  ])
    paths.push(dev + tab);
  await page.setViewportSize({ width: 1280, height: 720 });
  const seen: {
    path: string;
    scrolls: boolean;
    top: number[];
    head: number[];
  }[] = [];
  for (const path of paths) {
    await page.goto(path.startsWith("http") ? path : app.url + path);
    await page.evaluate(() => document.fonts.ready);
    seen.push({
      path,
      ...(await page.evaluate(() => ({
        scrolls:
          document.documentElement.scrollHeight >
          document.documentElement.clientHeight,
        top: Array.from(
          document.querySelectorAll(
            ".tb-in > .brand, .tb-in > .tb-groups, .tb-in > details.usermenu",
          ),
          (c) => Math.round(c.getBoundingClientRect().left * 2) / 2,
        ),
        head: Array.from(
          document.querySelectorAll("main .crumbs, main .crumb, main h1"),
          (c) => Math.round(c.getBoundingClientRect().left * 2) / 2,
        ).slice(0, 2),
      }))),
    });
  }
  expect(
    seen.some((s) => s.scrolls),
    "some pages scroll",
  ).toBe(true);
  expect(
    seen.some((s) => !s.scrolls),
    "some pages do not scroll",
  ).toBe(true);
  for (const s of seen) {
    expect(s.top, `top bar items on ${s.path}`).toEqual(seen[0].top);
    expect(s.head[s.head.length - 1], `title on ${s.path}`).toBe(
      seen[0].head[seen[0].head.length - 1],
    );
    if (s.head.length > 1)
      expect(s.head[0], `crumb on ${s.path}`).toBe(s.head[1]);
  }
});

// Why (v0.10.1): the fonts were the only static files without the ?v= hash, so every
// navigation revalidated them (a 304 round trip) while the page painted in the fallback font
// first and swapped to the real one afterwards: the text flashed and reflowed on every page. The font
// URLs are versioned and cached immutable, so the next page has Geist before its first paint. Geist
// Mono (addresses, versions, ids) is preloaded the same way and must also come from the cache.
test("the next page has its font from the cache before it paints", async ({
  page,
}) => {
  await page.addInitScript(() => {
    document.addEventListener("DOMContentLoaded", () => {
      (window as unknown as { __fontAtDCL: boolean }).__fontAtDCL =
        document.fonts.check("16px Geist", "a");
    });
  });
  await open(page, "/about");
  await page.goto(app.url + "/devices");
  const m = await page.evaluate(() => ({
    atDCL: (window as unknown as { __fontAtDCL: boolean }).__fontAtDCL,
    fonts: performance
      .getEntriesByType("resource")
      .filter((e) => /geist(-mono)?-latin\.woff2/.test(e.name))
      .map((e) => ({
        name: e.name,
        bytes: (e as PerformanceResourceTiming).transferSize,
      })),
  }));
  expect(
    m.fonts.length,
    "the page loads Geist and Geist Mono",
  ).toBeGreaterThanOrEqual(2);
  for (const f of m.fonts) {
    expect(f.name, "versioned font URL").toMatch(/\?v=[0-9a-f]{8}$/);
    expect(f.bytes, `${f.name} comes from the cache, without a request`).toBe(
      0,
    );
  }
  expect(m.atDCL, "Geist is ready when the page is parsed").toBe(true);
});

// Why (design v2, F2 review): v1 was square everywhere, so a framed box that never declared a radius looked
// right. In v2 every frame takes a token radius (control, card, panel, banner, code, badge); a box that still
// has square corners next to rounded buttons and cards is a v1 leftover. Tables and their cells stay square.
test("every framed box is rounded (no v1 square corners left)", async ({
  page,
}) => {
  for (const [path, width] of [
    ["/styleguide", 1280],
    ["/devices", 1280],
    ["/audit", 1280],
    ["/about", 375],
  ] as const) {
    await open(page, path, width);
    const square = await page.evaluate(() => {
      const out = new Set<string>();
      for (const e of document.querySelectorAll<HTMLElement>("body *")) {
        const cs = getComputedStyle(e);
        if (
          !e.getBoundingClientRect().width ||
          ["TABLE", "THEAD", "TBODY", "TR", "TD", "TH", "HR"].includes(
            e.tagName,
          )
        )
          continue;
        const framed = ["Top", "Right", "Bottom", "Left"].every(
          (s) =>
            parseFloat(cs.getPropertyValue(`border-${s.toLowerCase()}-width`)) >
              0 &&
            cs.getPropertyValue(`border-${s.toLowerCase()}-style`) !== "none",
        );
        if (framed && cs.borderTopLeftRadius === "0px")
          out.add(`${e.tagName.toLowerCase()}.${[...e.classList].join(".")}`);
      }
      return [...out];
    });
    expect(
      square,
      `${path} at ${width}px: framed boxes with square corners`,
    ).toEqual([]);
  }
});

// Why: a media query in px ignores the root font size, and a width picked per component makes layouts switch at
// points nobody can name. The design system lists the widths (Usage rules, Breakpoints): phone up to 44.99rem,
// tablet from 45rem to 74.99rem, desktop from 75rem, and the component widths 50.99, 60, 64.99 and
// 72/71.99rem. The same list is in internal/web/tokens_test.go (breakpointList), which judges the stylesheet
// text; this test judges what the browser parsed, so a width that arrives some other way (a second stylesheet, an @import) is caught too. A new
// width is added in the design system and in both places or not at all (#1102).
test("every media query width is rem and on the breakpoint list", async ({
  page,
}) => {
  await open(page, "/styleguide", 1280);
  const found = await page.evaluate(() => {
    const out: string[] = [];
    const walk = (rules: CSSRuleList) => {
      for (const r of Array.from(rules)) {
        if (r instanceof CSSMediaRule) out.push(r.conditionText);
        if ("cssRules" in r) walk((r as CSSGroupingRule).cssRules);
      }
    };
    for (const s of Array.from(document.styleSheets)) walk(s.cssRules);
    return out;
  });
  expect(found.length, "the walker saw the app's media queries").toBeGreaterThan(
    100,
  );
  const list: Record<string, string[]> = {
    "min-width": ["45rem", "72rem", "75rem"],
    "max-width": ["44.99rem", "50.99rem", "60rem", "64.99rem", "71.99rem", "74.99rem"],
  };
  const off = [...new Set(found)].filter((q) => {
    if (/^\(prefers-[a-z-]+: [a-z-]+\)$/.test(q)) return false;
    const conds = [...q.matchAll(/\((min|max)-width:\s*([^)]*?)\s*\)/g)];
    const rest = q
      .replace(/\((min|max)-width:\s*[^)]*\)/g, "")
      .replace(/and/g, "")
      .trim();
    return (
      conds.length === 0 ||
      rest !== "" ||
      conds.some((c) => !list[`${c[1]}-width`].includes(c[2]))
    );
  });
  expect(off, "media queries off the breakpoint list").toEqual([]);
});

// Why: a toast, a banner and a note draw their dot and border from the one tone system (.t-ok ... .t-accent).
// toast.js once wrote a class of the old tone family for whatever name it was given, so "info" (form.js, "Still working") and a name
// nobody styled got the success green by default; now the five names draw their own tone and any other name is
// neutral, the same as ui.Tone.class() on the server. A tone that paints nothing would show a failure as a calm dot.
test("a live toast takes the colour of its tone, and an unknown name is neutral", async ({
  page,
}) => {
  await open(page, "/styleguide", 1280);
  const got = await page.evaluate(() => {
    const colour = (token: string) => {
      const e = document.createElement("i");
      e.style.background = `var(${token})`;
      document.body.append(e);
      const c = getComputedStyle(e).backgroundColor;
      e.remove();
      return c;
    };
    const out: Record<string, { cls: string; dot: string; want: string }> = {};
    const toast = (window as unknown as { tfToast: (t: string, tone?: string) => void }).tfToast;
    for (const [name, token] of [
      ["ok", "--color-ok"],
      ["accent", "--color-accent"],
      ["warn", "--color-warn"],
      ["danger", "--color-danger"],
      ["neutral", "--color-neutral"],
      ["info", "--color-neutral"],
      ["bad", "--color-neutral"],
    ]) {
      toast(`toast ${name}`, name);
      const t = [...document.querySelectorAll<HTMLElement>("#toasts .toast")].find((e) => e.textContent!.includes(`toast ${name}`))!;
      out[name] = {
        cls: [...t.classList].filter((c) => c.startsWith("t-")).join(" "),
        dot: getComputedStyle(t.querySelector(".toast-dot")!).backgroundColor,
        want: colour(token),
      };
    }
    return out;
  });
  for (const [name, g] of Object.entries(got)) {
    expect(g.dot, `toast "${name}" (${g.cls})`).toBe(g.want);
  }
  expect(got.ok.cls).toBe("t-ok");
  expect(got.accent.cls).toBe("t-accent");
  expect(got.info.cls, "an unknown name is drawn neutral").toBe("t-neutral");
});
