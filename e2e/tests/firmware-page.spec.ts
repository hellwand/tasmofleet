import { appendFileSync, mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { pickForUpdate, startUpdate } from "../support/updates";
import { join } from "node:path";
import { test, expect } from "../support/fixtures";
import { designFixturePath, loadDesignFixture } from "../support/seed";
import { App, Devenv, freePort, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// Firmware page against the devenv fleet and its fake upstream: prefetch the
// files the fleet needs, delete cached files, and see a file held by a running
// OTA job refuse deletion.
let app: App;
let env: Devenv;
test.beforeAll(async () => {
  env = await startDevenv();
  const fwPort = await freePort();
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_OPERATOR_GROUPS: "ops",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_MQTT_URL: env.vars.TASMOFLEET_MQTT_URL,
      TASMOFLEET_POLL_INTERVAL: "5s",
      TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE: env.vars.DEVENV_UPSTREAM_URL,
      TASMOFLEET_FIRMWARE_LISTEN: `127.0.0.1:${fwPort}`,
      TASMOFLEET_FIRMWARE_BASE_URL: `http://127.0.0.1:${fwPort}`,
    },
  });
  const dir = writeTasmoAdminDir(env.devices);
  // a device that never answers: its version stays unknown (finding 30)
  appendFileSync(join(dir, "devices.csv"), `99,"silent-unknown",127.0.0.1,,,bulb_1,1,1,0,0,1,1,"silent-unknown",0,silent_unknown,0\n`);
  const out = app.cli(["import", "tasmoadmin", dir]);
  expect(out).toContain("created: lamp-1m");
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

const operator = { "X-authentik-username": "olivia", "X-authentik-groups": "ops" };
const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };

async function openFirmware(page: import("@playwright/test").Page) {
  await page.goto(app.url + "/firmware");
  // the first index refresh runs asynchronously after start
  await expect(async () => {
    await page.reload();
    await expect(page.locator("#release-16\\.1\\.0")).toBeVisible();
  }).toPass({ timeout: 30_000 });
}

test("prefetch for my fleet, then delete a cached file and all unused ones", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setExtraHTTPHeaders(admin);
  await openFirmware(page);
  // the newest release opens selected and is marked Latest
  await expect(page.locator("#release-16\\.1\\.0")).toHaveAttribute("aria-current", "true");
  await expect(page.locator("#release-16\\.1\\.0")).toContainText("Latest");
  // devices without a version are named, not silently left out (finding 30)
  await expect(page.locator("#release .fw-note", { hasText: "No file needed for" })).toContainText("silent-unknown");
  // and the reason is one plain clause, not the wrapped selection error (#1593)
  const note = page.locator("#release .fw-note", { hasText: "No file needed for" });
  await expect(note).toContainText("silent-unknown (Has not been read yet, so TasmoFleet does not know its chip and firmware)");
  await expect(note).not.toContainText(/fwselect|select:|no build can be chosen/i);
  await expect(page.getByText("Nothing cached yet.")).toBeVisible();

  await page.getByRole("button", { name: "Prefetch for my fleet" }).click();
  await expect(page.getByRole("heading", { name: "Prefetch 16.1.0" })).toBeVisible();
  await expect(page.getByText(/State: finished\b/)).toBeVisible({ timeout: 60_000 });

  await page.goto(app.url + "/firmware");
  // every file the fleet needs is cached now: nothing left to prefetch
  await expect(page.locator("#release .fw-file").first()).toBeVisible();
  await expect(page.locator("#release").getByRole("button", { name: /^Prefetch/ })).toHaveCount(0);
  await expect(page.locator("#cache-total")).toContainText("files ·");
  const minimal = page.locator(".fw-crow").filter({ hasText: "tasmota-minimal.bin.gz" });
  await expect(minimal).toContainText("16.1.0");

  // delete one file in its dialog
  await minimal.locator("summary").click(); // Delete is an entry of the file's row menu
  await minimal.getByRole("link", { name: "Delete", exact: true }).click();
  const dlg = page.locator("dialog[open]");
  await expect(dlg.getByRole("heading", { name: "Delete tasmota-minimal.bin.gz (16.1.0) from the cache?" })).toBeVisible();
  await dlg.getByRole("button", { name: "Delete file" }).click();
  await expect(page.locator("#toasts")).toContainText("Deleted 16.1.0/tasmota-minimal.bin.gz");
  await expect(page.locator("#release").getByRole("button", { name: "Prefetch tasmota-minimal.bin.gz" })).toBeVisible();

  // delete everything that is left
  await page.getByRole("button", { name: /Delete \d+ unused/ }).click();
  await page.getByRole("button", { name: /Delete \d+ files/ }).click();
  await expect(page.locator("#toasts")).toContainText(/Deleted \d+ files/);
  await expect(page.getByText("Nothing cached yet.")).toBeVisible();

  // both deletions are in the audit log
  await page.goto(app.url + "/audit");
  await expect(page.locator("table.audittable").getByText("Delete firmware file").first()).toBeVisible();
  await expect(page.locator("table.audittable").getByText("Download firmware").first()).toBeVisible();
});

// Why (N6, #1136): the release page is where an admin reads a release before updating, and the one place for its notes.
// It is reached from the firmware card, reads only the cached feed, and lists "Changes since" the fleet's oldest
// version (the devenv fleet runs 16.0.0: only 16.1.0 is new to it, 16.0.0 itself is left out). It does not repeat the
// files of the Firmware page: Prefetch lives there.
test("release page from the firmware card: notes, changes since the oldest version", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setExtraHTTPHeaders(admin);
  await openFirmware(page);
  await page.locator("#release").getByRole("link", { name: "Release notes", exact: true }).click();
  await expect(page).toHaveURL(/\/firmware\/releases\/16\.1\.0$/);
  await expect(page.getByRole("heading", { level: 1 })).toContainText("Tasmota 16.1.0");
  await expect(page.locator(".rel-older")).toContainText("16.0.0");
  await expect(page.locator(".rel-files"), "the files are on the Firmware page only").toHaveCount(0);
  await expect(page.getByRole("link", { name: /^Update \d+ devices?…$/ }), "one Update button").toHaveCount(1);

  await page.getByRole("link", { name: "Changes since 16.0.0" }).click();
  await expect(page).toHaveURL(/\?view=since$/);
  await expect(page.locator(".rel-sv")).toHaveText(["16.1.0"]);
  await page.getByRole("link", { name: "Release notes", exact: true }).click();
  await expect(page).toHaveURL(/\/firmware\/releases\/16\.1\.0$/);
});

// Why (#1146): "Update N devices…" is a promise about the picker it opens. The Firmware page counted every device with an
// older version and a build, the picker also left out the offline and the busy ones, so a person saw 14 on one page and 11
// ticked on the next. Both count through one rule now; the picker's own line names the rest.
test("Update N devices on the Firmware page is what the picker preselects", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await expect(async () => {
    await openFirmware(page);
    const link = page.locator("#release").getByRole("link", { name: /^Update \d+ devices?…$/ });
    const n = Number((await link.innerText()).match(/\d+/)![0]);
    await link.click();
    await expect(page).toHaveURL(/\/updates\/new\?release=/);
    await expect(page.locator("label.upd-pick-row input:checked")).toHaveCount(n, { timeout: 1000 });
    await expect(page.locator("[data-select-n]")).toHaveText(`${n} selected`);
  }).toPass({ timeout: 30_000 });
});

// Why (#1136): a row of "Changes since" had a 68 px label column that cut "Changelog" to "Changel..." and left an empty
// gap in the rows without a label. The chip now stands in front of the text in the row's own line: no chip is cut, and
// every row starts at one x. The release notes come from the GitHub-style feed of the devenv (the default upstream above
// has none); its notes sit under the heading "Changelog <version>", a label as long as the one that was cut.
test.describe("release page, changes since", () => {
  let ghApp: App;
  test.beforeAll(async () => {
    test.setTimeout(120_000);
    const ghPort = await freePort();
    ghApp = await startApp({
      env: {
        TASMOFLEET_FIRMWARE_LISTEN: `127.0.0.1:${ghPort}`,
        TASMOFLEET_FIRMWARE_BASE_URL: `http://127.0.0.1:${ghPort}`,
        TASMOFLEET_AUTH_MODE: "header",
        TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
        TASMOFLEET_ADMIN_GROUPS: "adm",
        TASMOFLEET_MQTT_URL: env.vars.TASMOFLEET_MQTT_URL,
        TASMOFLEET_POLL_INTERVAL: "5s",
        TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE: env.vars.DEVENV_UPSTREAM_GITHUB_URL,
      },
    });
    expect(ghApp.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)])).toContain("created: lamp-1m");
  });
  test.afterAll(async () => {
    await ghApp?.stop();
  });

  for (const width of [1280, 375] as const) {
    test(`at ${width} px every row starts at one x and no chip is cut`, async ({ page }) => {
      test.setTimeout(120_000);
      await page.setExtraHTTPHeaders(admin);
      await page.setViewportSize({ width, height: 900 });
      const rows = page.locator(".rel-srow");
      await expect(async () => {
        await page.goto(ghApp.url + "/firmware/releases/16.1.0?view=since"); // the first check of the feed runs after start
        await expect(rows.first()).toBeVisible({ timeout: 2_000 });
      }).toPass({ timeout: 60_000 });
      expect(await rows.count(), "rows").toBeGreaterThanOrEqual(3);
      // the left edge of the first line of every row, chip or text
      const starts = await page.locator(".rel-stxt").evaluateAll((els) =>
        els.map((e) => {
          const r = document.createRange();
          r.selectNodeContents(e);
          return r.getClientRects()[0].left;
        }),
      );
      expect(Math.max(...starts) - Math.min(...starts), `rows start at ${starts.map(Math.round).join(", ")}`).toBeLessThanOrEqual(1);
      const chips = page.locator(".rel-stxt .bdg");
      await expect(chips.first()).toHaveText("Changelog 16.1.0");
      const cut = await chips.evaluateAll((els) => els.filter((e) => e.scrollWidth > e.clientWidth + 1).map((e) => e.textContent));
      expect(cut, "chips whose text is cut").toEqual([]);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1), "no sideways scroll").toBe(true);
    });
  }
});

test("operators see the page without management actions", async ({ page }) => {
  await page.setExtraHTTPHeaders(operator);
  await openFirmware(page);
  await expect(page.getByRole("button", { name: "Prefetch for my fleet" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Check for new releases now" })).toHaveCount(0);
  await expect(page.getByRole("link", { name: /^Delete/ })).toHaveCount(0);
  // the whole notes have one place, the release page: "Release notes" is a link to it, not a dialog (#1136)
  await expect(page.locator("dialog[open]")).toHaveCount(0);
  await page.locator("#release").getByRole("link", { name: "Release notes", exact: true }).click();
  await expect(page).toHaveURL(/\/firmware\/releases\/16\.1\.0$/);
  await expect(page.locator("dialog[open]")).toHaveCount(0);
});

test("a file held by a running update cannot be deleted", async ({ page }) => {
  test.setTimeout(240_000);
  await page.setExtraHTTPHeaders(operator);
  await pickForUpdate(page, app.url, ["lamp-1m"]);
  await page.locator(".upd-rel label.rcard", { hasText: "Tasmota 16.1.0" }).click();
  await startUpdate(page);

  // While the job runs, the cached files say which transaction needs a file and offer no
  // Delete for it.
  await page.setExtraHTTPHeaders(admin);
  await expect(async () => {
    await page.goto(app.url + "/firmware");
    await expect(page.locator(".fw-crow a.fw-needed[href*='/transactions/']").first()).toBeVisible();
  }).toPass({ timeout: 60_000 });
  const held = page.locator(".fw-crow").filter({ has: page.locator("a.fw-needed") }).first();
  await expect(held.getByRole("link", { name: /^Delete/ })).toHaveCount(0);
  const heldFile = (await held.locator(".fw-c-f").innerText()).trim();

  // the confirmation page of that file refuses as well (find it by its id)
  let refused = "";
  for (let id = 1; id <= 12 && !refused; id++) {
    await page.goto(app.url + `/firmware/artifacts/${id}/delete`);
    const text = await page.locator("main").innerText();
    if (text.includes(heldFile) && text.includes("needed by job")) refused = text;
  }
  expect(refused).toContain("cannot be deleted");
  await expect(page.getByRole("button", { name: "Delete file" })).toHaveCount(0);

  // the batch still finishes: nothing was pulled away from the device
  await expect(async () => {
    await page.goto(app.url + "/transactions");
    await expect(page.locator("section.upd-hist tbody tr").first()).toContainText("Succeeded", { timeout: 2_000 });
  }).toPass({ timeout: 200_000 });
});

// Why: the page is column stacks on a desktop and one column on a phone; the release cards, the selected
// release and the cached files never reach past the screen, at either width.
for (const [name, width] of [["desktop", 1280], ["phone", 375]] as const) {
  test(`${name}: the firmware page fits the screen`, async ({ page }) => {
    await page.setExtraHTTPHeaders(admin);
    await page.setViewportSize({ width, height: 900 });
    await openFirmware(page);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1), "no sideways scroll").toBe(true);
    const rel = (await page.locator(".fw-relcard").boundingBox())!;
    const main = (await page.locator("#release").boundingBox())!;
    if (width >= 720) expect(main.x, "the selected release sits right of the list").toBeGreaterThan(rel.x + rel.width - 1);
    else expect(main.y, "on a phone the selected release follows the list").toBeGreaterThan(rel.y + rel.height - 1);
  });
}

// QA v0.9.0: the page after a check is a POST answer; it must be the same page (the selected release, its links).
test("after a check the page is whole", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await openFirmware(page);
  await page.getByRole("button", { name: "Check for new releases now" }).click();
  await expect(page.locator("#toasts")).toContainText(/No release newer than 16\.1\.0|New release/);
  await expect(page.locator("#release")).toContainText("Tasmota 16.1.0");
  await expect(page.locator("#release").getByRole("link", { name: "Release notes", exact: true })).toBeVisible();
});

// Why (#1094): a file row's state (Cached, Prefetch, Download failed with Retry) has a different width, and the rows
// were flex lines, so the chip, the devices and the size moved with it (the chip started at 910, 895 or 801 px in one
// list). The rows are a grid with a fixed state column: whatever a row says, its cells start where the others do.
// The failed download needs the devenv's control server, which only the design fixture has, so this block runs its own
// stack: the fleet of the file above has no way to make a download fail.
test.describe("file rows keep their columns", () => {
  test.describe.configure({ mode: "serial" });
  let fxApp: App;
  let fxEnv: Devenv;
  test.beforeAll(async () => {
    test.setTimeout(180_000);
    fxEnv = await startDevenv(["-design-fixture", designFixturePath]);
    const fwPort = await freePort();
    fxApp = await startApp({
      env: {
        TASMOFLEET_AUTH_MODE: "header",
        TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
        TASMOFLEET_ADMIN_GROUPS: "adm",
        TASMOFLEET_MQTT_URL: fxEnv.vars.TASMOFLEET_MQTT_URL,
        TASMOFLEET_POLL_INTERVAL: "5s",
        TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE: fxEnv.vars.DEVENV_UPSTREAM_GITHUB_URL,
        TASMOFLEET_FIRMWARE_LISTEN: `127.0.0.1:${fwPort}`,
        TASMOFLEET_FIRMWARE_BASE_URL: `http://127.0.0.1:${fwPort}`,
      },
    });
    // one ESP32-C3, two ESP32 and two ESP8266: four files for the newest release
    const fx = loadDesignFixture();
    const online = (chip: string, n: number) => fx.devices.filter((d) => d.chip === chip && d.status === "online").slice(0, n);
    const rows = [...online("ESP32-C3", 1), ...online("ESP32", 2), ...online("ESP8266", 2)].map((d, i) => {
      const [host, port] = fxEnv.devices[d.name].addr.split(":");
      return `${i + 1},"${d.name}",${host},,,bulb_1,1,1,0,0,1,${port},"${d.name}",0,${fxEnv.devices[d.name].topic},0`;
    });
    const dir = mkdtempSync(join(tmpdir(), "tasmofleet-fwrows-"));
    writeFileSync(join(dir, "devices.csv"), rows.join("\n") + "\n");
    expect(fxApp.cli(["import", "tasmoadmin", dir])).toContain("created:");
  });
  test.afterAll(async () => {
    await fxApp?.stop();
    await fxEnv?.stop();
  });

  async function feed(state: "dl-down" | "slow" | "up") {
    const r = await fetch(`${fxEnv.vars.DEVENV_CONTROL_URL}/fixture/feed/${state}`, { method: "POST" });
    expect(r.status).toBe(204);
  }
  /** left edges (px) of every element the locator matches. */
  const lefts = (loc: import("@playwright/test").Locator) => loc.evaluateAll((els) => els.map((e) => e.getBoundingClientRect().left));
  async function expectOneColumn(loc: import("@playwright/test").Locator, what: string) {
    const xs = await lefts(loc);
    expect(xs.length, `${what}: rows`).toBeGreaterThanOrEqual(3);
    expect(Math.max(...xs) - Math.min(...xs), `${what} start at ${xs.map(Math.round).join(", ")}`).toBeLessThanOrEqual(1);
  }

  test("Firmware page: the chip and the state start at one x whether a file is cached, failed or to prefetch", async ({ page }) => {
    test.setTimeout(120_000);
    await page.setExtraHTTPHeaders(admin);
    await page.setViewportSize({ width: 1280, height: 900 });
    await page.goto(fxApp.url + "/firmware");
    const rows = page.locator("#release .fw-file");
    await expect(rows).toHaveCount(4, { timeout: 60_000 });
    await rows.nth(0).getByRole("button", { name: /^Prefetch / }).click();
    await expect(rows.nth(0).locator(".bdg", { hasText: "Cached" })).toBeVisible();
    await feed("dl-down");
    try {
      await rows.nth(1).getByRole("button", { name: /^Prefetch / }).click();
      await expect(rows.nth(1).locator(".bdg", { hasText: "Download failed" })).toBeVisible();
      await expect(rows.nth(2).getByRole("button", { name: /^Prefetch / })).toBeVisible();
    } finally {
      await feed("up");
    }
    await expectOneColumn(page.locator("#release .fw-file-c"), "the chips");
    await expectOneColumn(page.locator("#release .fw-file-d"), "the device counts");
    await expectOneColumn(page.locator("#release .fw-file-st > *"), "the states");
  });

  test("prefetch run page: the size and the state start at one x whether a file was cached or failed", async ({ page }) => {
    test.setTimeout(120_000);
    await page.setExtraHTTPHeaders(admin);
    await page.setViewportSize({ width: 1280, height: 900 });
    await page.goto(fxApp.url + "/firmware");
    await feed("dl-down");
    try {
      await page.getByRole("button", { name: "Prefetch for my fleet" }).click();
      await expect(page.getByText(/State: finished with errors\b/)).toBeVisible({ timeout: 60_000 });
    } finally {
      await feed("up");
    }
    const rows = page.locator("#prefetch .fw-file");
    await expect(rows.locator(".bdg", { hasText: "Already cached" })).toHaveCount(1);
    await expect(rows.locator(".bdg", { hasText: /^Download failed$/ })).toHaveCount(3);
    // the bar is a named progressbar with its counts as text (#1136)
    const bar = page.getByRole("progressbar", { name: "Download progress" });
    await expect(bar).toHaveAttribute("aria-valuenow", "100");
    await expect(bar).toHaveAttribute("aria-valuetext", /^1 of 4 files cached, 3 failed$/);
    // the reason of each failure is a line of its row, in words
    await expect(rows.locator(".fw-file-why")).toHaveCount(3);
    await expectOneColumn(page.locator("#prefetch .fw-file-st > *"), "the states");
    const sizes = await lefts(page.locator("#prefetch .fw-file-s"));
    expect(Math.max(...sizes) - Math.min(...sizes), "the sizes").toBeLessThanOrEqual(1);
  });

  // #1540: the running card held both the connection and the swap of every message, so htmx closed the stream with
  // each message and the new card opened another one: 234 connections in 5 s, each taking a stream slot and
  // re-rendering the card under the user's click. One connection must carry the whole run. It stays the last test of
  // this describe: "up" does not wake downloads that are already held, and the files it caches change what the tests
  // before it expect.
  test("prefetch run page: one event stream carries the whole run", async ({ page }) => {
    test.setTimeout(120_000);
    await page.setExtraHTTPHeaders(admin);
    await page.setViewportSize({ width: 1280, height: 900 });
    let streams = 0;
    page.on("request", (req) => {
      if (/\/firmware\/prefetch\/[^/]+\/stream$/.test(new URL(req.url()).pathname)) streams++;
    });
    await page.goto(fxApp.url + "/firmware");
    await feed("slow");
    try {
      await page.getByRole("button", { name: "Prefetch for my fleet" }).click();
      await expect(page.getByText(/State: running\b/)).toBeVisible();
      await page.waitForTimeout(5_000);
      // the window above proves something only while the run is still going
      await expect(page.getByText(/State: running\b/)).toBeVisible();
      expect(streams, "event streams opened in 5 s of a running prefetch").toBe(1);
      // the last event replaces the card: the way back appears and no stream is left to reconnect
      await expect(page.getByText(/State: finished\b/)).toBeVisible({ timeout: 60_000 });
      await expect(page.getByRole("link", { name: "Back to firmware" })).toBeVisible();
    } finally {
      await feed("up");
    }
    const after = streams;
    // longer than the EventSource retry delay (about 3 s), so a stream that was left open would have reconnected
    await page.waitForTimeout(4_000);
    expect(streams, "event streams opened after the run ended").toBe(after);
  });
});
