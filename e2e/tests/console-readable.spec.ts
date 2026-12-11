import type { Page } from "@playwright/test";
import { flatColours, lowContrast, ratio, textRuns } from "../support/contrast";
import { smallTargets } from "../support/layout";
import { test, expect } from "../support/fixtures";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// #1121: the console is the entry to everything the form pages hide, and it was the one place a person could not read:
// the reply was one wrapped JSON line, the quick buttons sat outside the panel with no word on what they do, the panel
// was 580 px tall with half of it empty, and the page's blue focus ring (2.75:1 in the light theme) was too faint on
// the near-black panel. These specs measure the panel the way a person meets it, at both widths in both themes.
const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };
let app: App;
let env: Devenv;
let consolePath = "";

test.beforeAll(async () => {
  test.setTimeout(120_000);
  env = await startDevenv();
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_MQTT_URL: env.vars.TASMOFLEET_MQTT_URL,
      TASMOFLEET_POLL_INTERVAL: "5s",
    },
  });
  expect(app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)])).toContain("created: plug-4m-http");
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

async function openConsole(page: Page, width: number, scheme: "light" | "dark", query = "") {
  await page.emulateMedia({ colorScheme: scheme });
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width, height: 900 });
  if (!consolePath) {
    await page.goto(app.url + "/devices");
    const href = await page.getByRole("link", { name: "plug-4m-http", exact: true }).first().getAttribute("href");
    consolePath = href! + "/console";
  }
  await page.goto(app.url + consolePath + query);
  await expect(page.locator(".console")).toBeVisible();
}

/** styleOf reads computed colours of the first element matching sel (pseudo as in getComputedStyle). */
async function styleOf(page: Page, sel: string, props: string[], pseudo?: string): Promise<string[]> {
  return page.locator(sel).first().evaluate((el, a) => {
    const cs = getComputedStyle(el, a.pseudo);
    return a.props.map((p) => cs.getPropertyValue(p));
  }, { props, pseudo });
}

for (const width of [1280, 375]) {
  for (const scheme of ["light", "dark"] as const) {
    const at = `${width}px ${scheme}`;

    // The prompt, the output and the quick buttons all have to reach 4.5:1 on the panel. The quick buttons are part
    // of the panel now (they sat on the page background, below it), so the same measure covers them.
    test(`the console's text, prompt and quick buttons reach 4.5:1 at ${at}`, async ({ page }) => {
      test.setTimeout(120_000);
      await openConsole(page, width, scheme);
      await page.locator(".console-quick button[value='Status 11']").click();
      await expect(page.locator(".console-line.is-reply")).toBeVisible();

      const chips = page.locator(".console .console-quick .console-chip");
      expect(await chips.count(), "the quick buttons are inside the panel").toBeGreaterThanOrEqual(4);
      await expect(page.locator(".console .console-quick .console-chip-hint").first()).toBeVisible();

      const runs = await textRuns(page, ".console");
      expect(runs.length, "no text in the panel").toBeGreaterThan(10);
      const low = lowContrast(runs);
      expect(low.length ? [...low.slice(0, 8), `${low.length} of ${runs.length} runs`] : low, "text below 4.5:1 in the panel").toEqual([]);

      // what is typed and the hint in the empty prompt: inputs have no text node to measure
      await page.getByRole("textbox", { name: "Command" }).fill("Status 5");
      const [color, fill, panel] = [
        ...(await styleOf(page, ".console-form input[name=command]", ["color", "background-color"])),
        ...(await styleOf(page, ".console", ["background-color"])),
      ];
      const ground = await flatColours(page, [panel, fill]);
      const typed = await flatColours(page, [panel, fill, color]);
      expect(ratio(typed, ground), "typed command on the prompt").toBeGreaterThanOrEqual(4.5);
      const [hint] = await styleOf(page, ".console-form input[name=command]", ["color"], "::placeholder");
      const hintOn = await flatColours(page, [panel, fill, hint]);
      expect(ratio(hintOn, ground), "placeholder on the prompt").toBeGreaterThanOrEqual(4.5);
    });

    // The decision for #1121 puts the focus on the same bar as the text: 4.5:1 against the panel (WCAG 1.4.11 asks 3:1
    // at least). The page's accent ring is 3.03:1 on the light theme's panel and 2.75:1 against the prompt's fill;
    // inside the terminal the ring takes the panel's command colour (about 9:1 in both themes).
    test(`the focus ring of the prompt, Send and a quick button is visible on the panel at ${at}`, async ({ page }) => {
      await openConsole(page, width, scheme);
      const targets = [".console-form input[name=command]", ".console-send", ".console-quick button.console-chip"];
      for (const sel of targets) {
        await page.locator(sel).first().focus();
        // a keyboard moves the focus here: the ring shows for keyboard focus
        await page.keyboard.press("Shift+Tab");
        await page.keyboard.press("Tab");
        const [style, width_, colour, offset] = await styleOf(page, sel, ["outline-style", "outline-width", "outline-color", "outline-offset"]);
        expect(style, `${sel} has a ring`).not.toBe("none");
        expect(parseFloat(width_), `${sel} ring width`).toBeGreaterThanOrEqual(2);
        const [panel] = await styleOf(page, ".console", ["background-color"]);
        const ring = await flatColours(page, [panel, colour]);
        const ground = await flatColours(page, [panel]);
        expect(ratio(ring, ground), `${sel} ring (offset ${offset}) on the panel`).toBeGreaterThanOrEqual(4.5);
      }
    });

    // The panel follows its content: no more than the content needs, never under 320 px, and the lines never scroll
    // inside it (a newest reply hidden below a scroll is the opposite). On main the lines were a fixed 440 px.
    test(`the panel is as tall as its content, at least 320 px, at ${at}`, async ({ page }) => {
      // nothing before the future: an empty console
      await openConsole(page, width, scheme, "?since=" + (Math.floor(Date.now() / 1000) + 3600));
      const measure = () =>
        page.locator(".console").evaluate((el) => {
          const lines = el.querySelector(".console-lines")!;
          const kids = [...el.children] as HTMLElement[];
          const sum = kids.reduce((n, k) => n + k.getBoundingClientRect().height, 0);
          return { panel: el.getBoundingClientRect().height, sum, scroll: lines.scrollHeight - lines.clientHeight };
        });
      const empty = await measure();
      expect(empty.panel, "an empty console").toBeGreaterThanOrEqual(320);
      expect(empty.panel - empty.sum, "no space beyond the content and the 320 px floor").toBeLessThanOrEqual(Math.max(2, 320 - empty.sum + 2));
      expect(empty.scroll).toBeLessThanOrEqual(1);

      await page.locator(".console-quick button[value='Status 11']").click();
      await expect(page.locator(".console-line.is-reply")).toBeVisible();
      const sent = await measure();
      expect(sent.panel).toBeGreaterThan(empty.panel);
      expect(sent.scroll, "the lines do not scroll inside the panel").toBeLessThanOrEqual(1);
      expect(sent.panel - sent.sum, "the panel is its content").toBeLessThanOrEqual(2);
    });
  }
}

// The reply is indented and folds; the quick buttons say what they do and the relay's new state is echoed.
test("a JSON reply folds, a quick button says what it does and Power TOGGLE says the relay's state", async ({ page }) => {
  await openConsole(page, 1280, "light");
  const toggle = page.locator(".console-quick button[value='Power TOGGLE']");
  await expect(toggle).toContainText("switch the relay");
  await toggle.click();
  await expect(page.locator(".console-line.is-reply")).toBeVisible();
  await expect(page.locator(".console-lines")).toContainText(/Relay 1 is now (on|off)/);

  await page.locator(".console-quick button[value='Status 11']").click();
  const reply = page.locator(".console-reply").last();
  await expect(reply).toHaveAttribute("open", "");
  const body = reply.locator(".console-reply-body");
  await expect(body).toBeVisible();
  await reply.locator("summary").click();
  await expect(body).toBeHidden();
  await reply.locator("summary").click();
  await expect(body).toBeVisible();
  expect(await body.innerText()).toContain("\n  ");
});

// Why (#1391): the summary of a folded reply is the only way to fold or open it, and smallTargets above does not see it
// (a bare <summary> has no class the filter matches). 20.6 px high at 375 px is a target a thumb misses; it is 44 px there.
// The console keeps its density with a pointer: no height is asserted at 1280 px.
test("the summary of a folded reply is a 44 px target at 375 px", async ({ page }) => {
  await openConsole(page, 375, "light");
  await page.locator(".console-quick button[value='Status 11']").click();
  const summary = page.locator(".console-reply > summary").last();
  await expect(summary).toBeVisible();
  const box = (await summary.boundingBox())!;
  expect(box.height, "the fold's summary is under 44 px").toBeGreaterThanOrEqual(44);
  const body = page.locator(".console-reply-body").last();
  await expect(body).toBeVisible();
  // a tap in the lower corner of the 44 px box folds it, so the box is the target and not only the line of text
  await page.mouse.click(box.x + box.width / 2, box.y + box.height - 2);
  await expect(body).toBeHidden();
});

// Why (#1391): the 44 px summary pads its text down; the time stamp of the same line must follow, or a reader sees a
// time that belongs to no line (it stood 12 px above the reply's first line).
test("the time stamp of a folded reply stays on the line of the summary's text at 375 px", async ({ page }) => {
  await openConsole(page, 375, "dark");
  await page.locator(".console-quick button[value='Status 11']").click();
  const dy = await page.evaluate(() => {
    const line = [...document.querySelectorAll(".console-line.is-reply")].pop()!;
    const top = (el: Element) => {
      const r = document.createRange();
      r.selectNodeContents(el);
      return r.getBoundingClientRect().top;
    };
    return Math.abs(top(line.querySelector(".console-time")!) - top(line.querySelector(".console-reply > summary")!));
  });
  expect(dy, "the time stamp and the summary's text are on different lines").toBeLessThan(2);
});

// On a phone every button is a 44 px target (design-system.md: chips are 28 px with a pointer and --ctl-sm on phones).
// The quick buttons were 44 px on the page and became 28 px when they moved into the panel; the mobile-density guard
// does not visit the console tab, so this is where it is held. Clear history only shows after a command was sent.
for (const scheme of ["light", "dark"] as const) {
  test(`every button and link of the console is a 44 px target at 375px ${scheme}`, async ({ page }) => {
    await openConsole(page, 375, scheme);
    await page.locator(".console-quick button[value='Status 5']").click();
    await expect(page.locator(".console-line.is-reply")).toBeVisible();
    await expect(page.locator(".console-histlink")).toBeVisible();
    const small = (await smallTargets(page)).filter((t) => /console/.test(t));
    expect(small, "console targets under 44 px").toEqual([]);
  });
}
