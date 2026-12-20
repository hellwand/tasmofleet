import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { test, expect } from "../support/fixtures";
import { expectNoOverflow } from "../support/layout";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// #1725: the Result column of the Activity history was narrower than its longest badge, "Completed with warnings" (a
// scheduled backup run that skipped devices), so the badge ran into "Started by". The seeded fleet has no such run.
// UX_SHOTS=<dir> keeps screenshots.
const shots = process.env.UX_SHOTS;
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
  const { DatabaseSync } = await import("node:sqlite");
  const db = new DatabaseSync(join(app.dataDir, "tasmofleet.db"));
  try {
    db.exec("PRAGMA busy_timeout=5000");
    const run = db.prepare("INSERT INTO backup_runs (id, trigger, started_at, finished_at, completed, tried, ok, failed, skipped) VALUES (?, 'scheduled', ?, ?, ?, ?, ?, ?, ?)");
    const at = Date.now() - 86_400_000;
    run.run(12, at, at + 95_000, 1, 42, 42, 0, 12);
    run.run(13, at + 1000, at + 96_000, 1, 54, 42, 12, 0);
    run.run(14, at + 2000, at + 97_000, 0, 3, 3, 0, 0);
    run.run(15, at + 3000, at + 98_000, 1, 54, 54, 0, 0);
  } finally {
    db.close();
  }
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

for (const width of [375, 720, 768, 1024, 1280]) {
  test(`every result badge of the Activity history stays inside its column at ${width}px`, async ({ page }) => {
    await page.setExtraHTTPHeaders(adam);
    await page.setViewportSize({ width, height: 900 });
    await page.goto(app.url + "/transactions");
    const rows = page.locator(".upd-htab tbody tr");
    await expect(rows).toHaveCount(4);
    await expect(rows.filter({ hasText: "RUN-0012" })).toContainText("Completed with warnings");
    const out = await page.locator(".upd-htab td.upd-hst").evaluateAll((cells) =>
      cells.flatMap((c) => {
        const b = c.querySelector(".bdg")!;
        const [cr, br] = [c.getBoundingClientRect(), b.getBoundingClientRect()];
        const lines = new Set([...(() => { const r = document.createRange(); r.selectNodeContents(b); return r.getClientRects(); })()].map((r) => Math.round(r.top))).size;
        return br.right > cr.right + 0.5 || br.left < cr.left - 0.5 || lines > 1 ? [`${b.textContent!.trim()}: badge ${br.left}-${br.right}, cell ${cr.left}-${cr.right}, ${lines} lines`] : [];
      }),
    );
    expect(out, "a badge wider than its cell covers the next column").toEqual([]);
    await expectNoOverflow(page, `Activity at ${width}px`);
    if (!shots) return;
    mkdirSync(shots, { recursive: true });
    await page.screenshot({ path: `${shots}/activity-${width}.png` });
  });
}
