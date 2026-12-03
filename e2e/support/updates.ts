import { expect, type Page } from "@playwright/test";

// The new update and transaction pages (design v2, WP P4) as the specs drive them.

/** pickForUpdate opens the new update with exactly these devices ticked (the page starts with every outdated one). */
export async function pickForUpdate(page: Page, base: string, names: string[]): Promise<void> {
  await page.goto(base + "/updates/new");
  await quickPick(page, "None");
  for (const n of names) await page.getByLabel(`Select ${n}`, { exact: true }).check();
}

/** startUpdate reviews the picked update and starts it; it ends on the new transaction's page. */
export async function startUpdate(page: Page): Promise<void> {
  await page.getByRole("button", { name: "Review update" }).click();
  await page.getByRole("button", { name: "Start update", exact: true }).click();
  await expect(page).toHaveURL(/\/transactions\/\d+$/);
}

/** txnState is the state badge of the open transaction: Running, Succeeded, Cancelled, "1 succeeded · 1 failed", ... */
export const txnState = (page: Page) => page.locator("#txn-state");

/** quickPick chooses an entry of the new update's Quick select menu ("Devices that can be updated", "None", ...). */
export async function quickPick(page: Page, item: string | RegExp): Promise<void> {
  await page.locator("details.upd-quick > summary").click();
  await page.getByRole("link", { name: item, exact: typeof item === "string" }).click();
}

/** openAdvanced opens the Advanced fold of the new update's options (Which devices, How devices get the file, Build override). */
export async function openAdvanced(page: Page): Promise<void> {
  const fold = page.locator("details.upd-adv");
  if ((await fold.getAttribute("open")) === null) await fold.locator("> summary").click();
}

/** sendToDevices sends a command to the named devices (of the device list, with the admin headers of the page) and opens
 *  the page of the transaction once it has ended in `ended`. */
export async function sendToDevices(page: Page, base: string, names: string[], ended: string | RegExp = "Succeeded"): Promise<void> {
  await page.goto(base + "/devices");
  for (const name of names) {
    const row = page.getByRole("row").filter({ hasText: new RegExp(`${name}(\\s|$)`) });
    await expect(row.getByText("Online", { exact: true })).toBeVisible({ timeout: 30_000 });
    await row.getByRole("checkbox").check();
  }
  await page.locator("[data-bulkbar]").getByRole("button", { name: /Send command/ }).click();
  await page.getByRole("textbox", { name: "Command" }).fill("Status 2");
  await page.getByRole("button", { name: `Send to ${names.length} devices` }).click();
  await expect(page.getByRole("heading", { name: `Send Status 2 to ${names.length} devices?` })).toBeVisible();
  await page.getByRole("button", { name: `Send to ${names.length} devices` }).click();
  await expect(page).toHaveURL(/\/devices\/bulk\/result\/\d+/);
  await page.goto(page.url().replace(/\/devices\/bulk\/result\/(\d+).*$/, "/transactions/$1")); // the transaction page keeps the logs
  await expect(txnState(page)).toHaveText(ended, { timeout: 60_000 });
}
