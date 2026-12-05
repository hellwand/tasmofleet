import { expect, type Page } from "@playwright/test";

/**
 * applyPlan clicks "Apply plan" and waits for the answer of the apply request, then checks the result.
 *
 * The apply is synchronous: the server probes every device of the plan (four at a time, about eight commands each,
 * each after a 200 ms pause that protects the device) before it answers, and a 12-device plan takes about 4.9 s on any
 * machine (the browser's CPU throttle does not slow the server). That is the margin of 0.1 s against the 5 s window of
 * an expect, so "Import finished." within the default window failed on a clock, not on a defect (#1567). The wait is
 * for the answer, not for a time: it ends at the test timeout with a named failure when the server never answers.
 *
 * The answer is 200 also when the import was interrupted (the result then names the error), so the text of the
 * result is still the check that the import went through.
 */
export async function applyPlan(page: Page): Promise<void> {
  const answered = page.waitForResponse((r) => r.request().method() === "POST" && new URL(r.url()).pathname.endsWith("/import/tasmoadmin/apply"));
  await page.getByRole("button", { name: /^Apply plan/ }).click();
  expect((await answered).status(), "the apply request is answered").toBe(200);
  await expect(page.getByText("Import finished.")).toBeVisible();
}
