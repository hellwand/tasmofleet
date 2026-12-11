import { openMenu, gotoNav, signOut, openAccountMenu } from "../support/nav";
import { test, expect } from "../support/fixtures";
import { App, Devenv, freePort, startApp, startDevenv } from "../support/stack";

// OIDC login against the mock IdP with Authentik-style group claims. No local account exists in
// the first tests, so /login goes straight to the IdP (OIDC is the only method).
let app: App;
let env: Devenv;
test.beforeAll(async () => {
  const port = await freePort();
  const publicURL = `http://127.0.0.1:${port}`;
  env = await startDevenv(["-oidc-redirect", `${publicURL}/oidc/callback`]);
  app = await startApp({
    port,
    env: {
      TASMOFLEET_AUTH_MODE: "oidc",
      TASMOFLEET_PUBLIC_URL: publicURL,
      TASMOFLEET_ALLOW_INSECURE_HTTP: "true",
      TASMOFLEET_OIDC_ISSUER: env.vars.DEVENV_OIDC_ISSUER,
      TASMOFLEET_OIDC_CLIENT_ID: env.vars.DEVENV_OIDC_CLIENT_ID,
      TASMOFLEET_OIDC_CLIENT_SECRET: env.vars.DEVENV_OIDC_CLIENT_SECRET,
      TASMOFLEET_OPERATOR_GROUPS: "Tasmofleet Users",
      TASMOFLEET_ADMIN_GROUPS: "Tasmofleet Admins",
    },
  });
});
test.afterAll(async () => {
  await app.stop();
  await env.stop();
});

async function loginAs(who: string) {
  const r = await fetch(`${env.vars.DEVENV_CONTROL_URL}/login-as/${who}`, { method: "POST" });
  expect(r.status).toBe(204);
}

test("admin logs in through the IdP and out again", { tag: "@core" }, async ({ page }) => {
  await loginAs("admin");
  await page.goto(app.url + "/devices");
  await expect(page.getByRole("heading", { name: "Devices", exact: true })).toBeVisible();
  await expect(page.locator("summary.um-btn").getByText("adam")).toBeVisible();
  await openMenu(page, "System");
  await expect(page.locator("nav.sn-in").getByRole("link", { name: "Audit log" })).toBeVisible();
  await signOut(page);
  // after logout the next visit starts a new login; the mock IdP logs in the queued user
  await loginAs("operator");
  await page.goto(app.url + "/");
  await expect(page.locator("summary.um-btn").getByText("olivia")).toBeVisible();
  await expect(page.getByRole("link", { name: "Audit" })).toHaveCount(0);
});

test("a user in no mapped group gets no session", { tag: "@core" }, async ({ page }) => {
  await loginAs("nobody");
  const res = await page.goto(app.url + "/");
  expect(res?.status()).toBe(403);
  await expect(page.getByText("nina")).toHaveCount(0);
});

// One login page for both methods (decision 2026-10-19): no automatic redirect, and the local
// account is the break-glass access while the IdP is configured. Single sign-on is the first
// and only primary action; the local form waits in a fold (#1111) and opens again with the
// answer to a wrong password, so the person sees the error and tries again in place.
test("the login page offers the IdP first and the local form in a fold", async ({ page }) => {
  app.cli(["user", "passwd", "--create", "--role", "admin", "breakglass"], "e2e-fake-password-1\n");
  await page.goto(app.url + "/login");
  const sso = page.getByRole("link", { name: "Sign in with single sign-on" });
  await expect(sso).toBeVisible();
  await expect(sso).toHaveClass(/btn-primary/);
  await expect(page.getByLabel("Username")).toBeHidden();
  await page.getByText("Sign in with a local account").click();
  await page.getByLabel("Username").fill("breakglass");
  await page.getByLabel("Password").fill("wrong-password-xx");
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.locator(".ufield-err")).toContainText("Wrong username or password");
  // by name: the password's label also holds its error text, which says "username"
  await expect(page.locator('input[name="password"]')).toBeVisible();
  await page.locator('input[name="password"]').fill("e2e-fake-password-1");
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  // Signed in. The installation is new (no setup marker, no device), whatever sets its device networks, so an admin
  // lands in the setup (#1693); the setup is left unfinished so the other tests of this app keep their mode.
  await expect(page.getByRole("heading", { name: "Basic settings" })).toBeVisible();
});

// #283: an SSO user chooses how their name shows. The identity provider keeps sending its own name at
// every sign-in; the chosen one must survive that, and clearing it brings the provider name back.
test("an SSO user sets a display name that survives the next sign-in", async ({ page }) => {
  await loginAs("operator");
  await page.goto(app.url + "/login/sso?next=%2Faccount"); // a local account may exist: no automatic redirect to the IdP
  await page.getByLabel("Display name").fill("Olivia Operator");
  await page.getByRole("button", { name: "Save display name" }).click();
  await expect(page.getByText("Profile saved.")).toBeVisible();
  await expect(page.locator("summary.um-btn").getByText("Olivia", { exact: true })).toBeVisible();
  await signOut(page);
  await loginAs("operator");
  await page.goto(app.url + "/login/sso?next=%2Faccount");
  await expect(page.locator("summary.um-btn").getByText("Olivia", { exact: true })).toBeVisible();
  await page.getByLabel("Display name").fill("");
  await page.getByRole("button", { name: "Save display name" }).click();
  await expect(page.locator("summary.um-btn").getByText("olivia", { exact: true })).toBeVisible();
});
