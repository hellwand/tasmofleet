import { test, expect } from "../support/fixtures";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// #1744: while the device head is stuck, every live refresh measures it again (tabs.js fit), and the browser's scroll
// anchoring then moved the page by the height the head lost (147 px on a phone), although nothing had changed. A finger
// already on its way to "Refresh identity" pressed another row, and the request was never sent.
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

for (const width of [375, 1280]) {
  test(`a live refresh leaves the page where the person scrolled it at ${width}px`, async ({ page }) => {
    test.setTimeout(120_000);
    await page.setExtraHTTPHeaders(adam);
    await page.setViewportSize({ width, height: width === 375 ? 667 : 500 });
    await page.goto(app.url + "/devices/3");
    const button = page.locator("#identity").getByRole("button", { name: "Refresh identity" });
    await expect(button).toBeVisible();
    const moved: string[] = [];
    // several places on the page: which part the browser anchors to depends on what is at the top of the window
    for (const top of [40, 160, 280, 400, 520, 600]) {
      for (let i = 0; i < 3; i++) {
        const [before, after] = await button.evaluate(async (b, top) => {
          window.scrollTo(0, window.scrollY + b.getBoundingClientRect().top - top);
          const frame = () => new Promise((r) => requestAnimationFrame(() => r(null)));
          await frame();
          await frame();
          const at = () => Math.round(b.getBoundingClientRect().top);
          const before = at();
          const settled = new Promise<void>((r) => {
            const on = (e: Event) => {
              if ((e.target as Element).id !== "devlive") return;
              document.removeEventListener("htmx:afterSettle", on);
              r();
            };
            document.addEventListener("htmx:afterSettle", on);
          });
          (window as unknown as { htmx: { trigger(s: string, n: string): void } }).htmx.trigger("#devlive", "sse:resync");
          await settled;
          for (let f = 0; f < 4; f++) await frame();
          return [before, at()];
        }, top);
        if (Math.abs(after - before) > 1) moved.push(`button at ${before} px moved to ${after} px`);
      }
    }
    expect(moved, "the refresh changed nothing on the page, so nothing may move").toEqual([]);
  });
}
