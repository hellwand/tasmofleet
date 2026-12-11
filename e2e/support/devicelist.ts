import type { Locator, Page } from "@playwright/test";

// The device list renders every device twice (design v2, F5): as a table row from 45rem and as a
// phone card below it; CSS shows one. These helpers find the one on screen, whatever the width.

/** deviceEntry is the device's table row or phone card, whichever is shown. */
export function deviceEntry(page: Page, name: string | RegExp): Locator {
  return page.locator("table[data-table=devices] tbody tr, li.dcard").filter({ visible: true }).filter({ hasText: name });
}

/** deviceBox is the device's selection box in the row or card on screen. */
export function deviceBox(page: Page, name: string): Locator {
  return page.getByRole("checkbox", { name: `Select ${name}`, exact: true });
}

/** sendCommand is the bulk bar's command button: "Send command" on a wide screen, "Command" on a phone. */
export function sendCommand(page: Page): Locator {
  return page.locator("[data-bulkbar]").getByRole("button", { name: /^(Send command|Command)$/ });
}

/**
 * frameScroll sets the table frame's sideways scroll (when `to` is given) and reads it back, in one page task. A
 * live list reload replaces the frame at any time; Locator.evaluate resolves the element and runs on it in two
 * calls, so a reload between them leaves it on the old, detached frame, which reads scrollLeft 0 and ignores a
 * write (#1656, the rule of #1566 in docs/pitfalls.md). `to` is a position in px, or "half" or "end" of the scroll
 * range measured in the same task.
 */
export async function frameScroll(page: Page, to?: number | "half" | "end", frame = "#devtable .tablescroll"): Promise<number> {
  return page.evaluate(
    ({ to, frame }) => {
      const f = document.querySelector<HTMLElement>(frame);
      if (!f) throw new Error(`no scroll frame at ${frame}`);
      if (to !== undefined) f.scrollLeft = to === "half" ? Math.round((f.scrollWidth - f.clientWidth) / 2) : to === "end" ? f.scrollWidth : to;
      return f.scrollLeft;
    },
    { to, frame },
  );
}
