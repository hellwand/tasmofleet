import type { Locator } from "@playwright/test";

/** RELEASE is a release tag of devenv's upstream index (its only one with the default devenv flags), so the Tasmota select offers it. */
export const RELEASE = "v16.1.0";

/**
 * chooseTasmota sets the Tasmota field of a builder profile form (#898). The field is a select of the release tags
 * the firmware index knows plus Development once the index is loaded, and the text input of old before that; a spec
 * does not care which one the page drew.
 */
export async function chooseTasmota(form: Locator, tag: string): Promise<void> {
  const field = form.locator('[name="tasmota"]');
  if ((await field.evaluate((el) => el.tagName)) === "SELECT") {
    await field.selectOption(tag);
  } else {
    await field.fill(tag);
  }
}
