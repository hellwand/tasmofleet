import type { Page } from "@playwright/test";
import { contrast, flatColours, ratio } from "../support/contrast";
import { test, expect } from "../support/fixtures";
import { App, startApp } from "../support/stack";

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
