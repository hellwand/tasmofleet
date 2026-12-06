# Local accounts: lifecycle, authority and revocation

Scope: local accounts (`AUTH_MODE=local`, or `LOCAL_LOGIN=true` next to OIDC or
header mode), their sessions and device cookies, the admin web UI and the host
CLI. Code: `internal/auth/{accounts,accountweb,local,session,service,stepup,bootstrap}.go`,
`internal/store/auth.go`, `cmd/tasmofleet/users.go`. Login rate limiting is
specified separately in `login-rate-limiting.md`.

Setting names are given without the `TASMOFLEET_` prefix, which the environment requires (the env file accepts both; see [configuration](../configuration.md)).

Review findings are judged against this document. Every claim (L1 to L17) has
a test.

## Model

- **Account**: username (lower case), PBKDF2 hash, role (`operator` or `admin`,
  nothing else), `disabled`, `must_change_password`, `updated_at` (last password
  change) and **`password_gen`**.
- **Password generation** (`password_gen`): starts at 1, incremented **in the
  same SQL statement** by every password change (own, admin reset, CLI) and by
  disabling the account. Role changes and enabling do not touch it.
- **Session** (local): carries the generation its login **verified**. **Device
  cookie row**: carries the same.
- **Actor**: the signed-in admin on whose authority a web mutation runs
  (username + the generation of its session). The host CLI is a trusted caller
  without an actor.

## Invariants

| ID  | Invariant                                                                                                                                                                                                                                              |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| L1  | A local session is valid on **every request** only while its account exists, is enabled and `password_gen` equals the session's generation. Deleting session rows is cleanup, not the revocation mechanism.                                           |
| L2  | A local session or device cookie row is **stored** only if, in the same SQL statement, the account is enabled and still at the generation the login verified. A login that raced a password change or disable cannot create either.                   |
| L3  | The generation a login stores is the one read **before** the password hash was verified, never one read afterwards.                                                                                                                                  |
| L4  | A device cookie counts as "recognised" only with a valid MAC, a row, the current generation, an age under 180 days and an issue time not before the last password change.                                                                             |
| L5  | Roles are read from the account on every request; a role change applies at once without ending sessions. Only `operator` and `admin` exist; a zero or unknown role is refused by the store.                                                           |
| L6  | Every web mutation of an account (create, role, disable, enable, password reset, delete, end all sessions of a local or an SSO user, or one session of a local user) is applied only if, **in the same SQL statement**, the actor is still an enabled admin at the generation of its session (`ErrStaleActor` otherwise).      |
| L7  | The owner's own password change is a compare-and-set on the generation its session was validated against and on `disabled = 0`. A concurrent reset or change by someone else wins; the stale one is refused (409).                                     |
| L8  | The last enabled admin cannot be demoted, disabled or deleted, from the web or the CLI, even by two writers at the same moment (one conditional statement). A disabled admin does not count.                                                          |
| L9  | `Add` is a plain `INSERT`: an existing account (role, password) is never overwritten, however many writers race.                                                                                                                                     |
| L10 | A password change or disable also deletes the user's sessions and device cookie rows. This is cleanup and immediate feedback; L1 and L2 make correctness independent of it.                                                                          |
| L11 | A step-up (current password re-entered, 5 min) is bound to the session id **and** its generation, lives in memory, and is dropped by the user's own password change. It does not carry over to another session or a later generation.                  |
| L12 | Only admins reach `/users`. Viewing needs no step-up; every change needs one (local password, or the IdP re-authentication for OIDC admins); header principals and Home Assistant admins (ingress) have none and cannot change anything. Only SSO and header users may use `POST /account/name`, so a Home Assistant user's name stays the one Home Assistant sends (#1605). Every account change refused to a Home Assistant user (own name, password and profile, and every `/users` change and step-up) answers with one sentence that names Home Assistant, under Settings › People, as the source of name, role and sign-in, instead of the identity-provider, header-proxy or local-account text. An OIDC admin acts without the per-actor check a local admin gets, so the last-admin guard (store) is what protects against lock-out. An operator reaches only its own account page (`GET /account`) and `POST /account/password` for its own local account; that form reads only `current`, `new`, `confirm`.        |
| L13 | A user with `must_change_password` reaches nothing but `/account` (the forced change), `POST /account/password` and `/logout` until the password is changed.                                                                                                                              |
| L14 | The generated initial admin password is never logged. It is written once to `<DATA_DIR>/initial-admin-password` (0600, `O_EXCL`) and removed after the first change (and at start when the account no longer needs it).                                |
| L15 | _Removed 2026-10-19 with the direct admin listener (sessions no longer record a listener)._ |
| L16 | Only an admin, after a step-up, ends all sessions of another local user (`POST /users/sessions`, subject `local:<name>`; never the own account, never a header principal) or of an SSO user (same route, the subject of a known SSO principal) or one of its sessions (same route with a `session` field; never the own session). These are account mutations: ending all of a local user runs through `Accounts.As(actor)`, ending all of an SSO user through `DeleteUserSessionsAs(…, actingActor(ci))`, ending one through `DeleteSubjectSession(…, actor)`, and each applies only if, **in the same SQL statement**, the actor is still an enabled admin at its generation (L6). It deletes session rows only: no `password_gen` bump and the device cookie rows stay, so the user signs in again at once with the same password. Deactivate and a password change remain the revocation (L10). |
| L17 | An open event stream re-checks its principal every `SSERecheck` (20 s). A local or OIDC session is resolved again from its stored session (L1, L5 and the IdP re-check apply) and its stream stays open while it is valid. A header principal (`TRUSTED_PROXIES`) and a Home Assistant user (ingress) have no stored session, and the headers of an open stream never change, so their stream ends at every re-check (`ErrHeaderRecheck`, #1599; `ErrIngressRecheck`, #1598) and the browser reconnects through the proxy or the Supervisor, which checks the user again. Such a planned end asks for a reconnect after 250 ms instead of the usual 4 s; a browser notice published in that short window between two streams is not replayed and is lost to the tab (Web Push, webhook and e-mail are unaffected). |
| L18 | A command, template or backup job runs in its creator's name only while the creator is an active admin now, checked when each step is sent and when a retry is submitted (the retry runs as the retrying user). A local creator is read from the account (L1, L5). For a single sign-on, header or Home Assistant creator it is the role in their principal record, valid for `SESSION_MAX` after it was last confirmed: at sign-in, at every successful OIDC re-check, by a header request (written at most every 10 minutes) and at Home Assistant admission. After that the step refuses with "sign in again", nothing reaches the device and the refusal is audited (#1600). A successful OIDC re-check records the confirmed role and time; a successful refresh whose groups map to no role records the cleared role, like a refused sign-in; a failed refresh (IdP unreachable, no or invalid ID token, another subject) and a request that ended write nothing. Browser push, the webhook and e-mail do not use this age rule ([web-push](web-push.md) W6). Update and Make compliant jobs do not check their creator. |

## Mechanism

**Login** (`localSubmit`): rate limit (see the other document) -> read the
account (this read fixes the generation, L3) -> verify the hash -> create the
session and the device cookie row **conditioned on that generation** (L2). If
the condition fails the answer is the generic 401 and the audit line
`denied: account changed during login`.

**Every request** (`revalidate`): re-read the account; reject on missing,
disabled, generation mismatch, a `updated_at` newer than the session (covers
out-of-band edits) or a role other than operator/admin (L1, L5).

**Web mutations**: the handler gets the actor from the validated session and
calls `Accounts.As(actor)`; the store appends the actor condition to the
statement (L6). Without `As` a call runs with CLI authority, so `acting()` is
the only constructor the handlers use.

**Own password change**: current password verified (rate limited in the
separate `pw:<user>` scope) -> `ChangeOwnPassword(expectGen)` (L7) -> all
sessions and cookie rows of the user deleted (L10) -> this browser gets a new
session and cookie bound to the new generation.

**Migration 0003** (admin listener, removed 2026-10-19; the column stays unused) adds `sessions.listener` (default `main`), so sessions that
exist at the upgrade stay on the main listener only.

**Migration 0002** gives existing break-glass accounts the role `admin`,
generation 1, and existing sessions generation 0, so sessions created before
the upgrade end at the upgrade.

## Attackers

| ID  | Attacker                                                              | Goal                                               |
| --- | --------------------------------------------------------------------- | -------------------------------------------------- |
| B1  | knows an old password, logs in while the victim changes it            | keep a session after the change                    |
| B2  | holds a stolen session or device cookie                               | keep using it after revocation                     |
| B3  | admin whose rights are being withdrawn, requests in flight            | finish one more privileged change                  |
| B4  | operator                                                              | create or raise accounts, reset someone's password |
| B5  | two honest writers (web admin, CLI, second container) at once         | zero admins, overwritten account                   |
| B6  | holder of the database file                                           | read refresh tokens, replay sessions               |

## Claims and tests

| Claim | Test                                                                                                                                                                      |
| ----- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| L1    | `TestStaleGenerationSessionIsRejectedOnEveryRequest`, `TestAdminManagesAccounts` (disable ends the running session)                                                       |
| L2    | `store.TestSessionAndDeviceCookieAreBoundToTheGeneration`, `TestLoginInFlightDuringPasswordChangeIsDead` (password change and disable)                                   |
| L3    | `TestLoginInFlightDuringPasswordChangeIsDead`                                                                                                                             |
| L4    | `TestDeviceCookieCannotBeForgedOrReused`, `TestDeviceCookiesAreRecordedReusedAndRevocableIndividually`                                                                   |
| L5    | `TestAdminManagesAccounts` (promotion applies to a running session), `store.TestSetLocalUserRejectsRolesOtherThanOperatorAndAdmin`, `TestLoginUsesTheAccountsRole`      |
| L6    | `store.TestActorMustStillBeAnEnabledAdminAtWriteTime` (7 mutations, ending one and all sessions among them), `store.TestDeleteSubjectSessionAsActor`, `TestAdminActionIsRefusedWhenTheActorChangedMidRequest` (3 ruins x 5 actions), `TestEndLocalSessionsRefusedWhenActorChangedMidRequest`, `TestEndOneSessionRefusedWhenActorChangedMidRequest`, `TestEndSSOSessionsRefusedWhenActorChangedMidRequest`                                     |
| L7    | `store.TestChangeOwnPasswordIsCompareAndSet`, `TestOwnPasswordChangeLosesAgainstAConcurrentReset`                                                                        |
| L8    | `store.TestLastAdminRule`, `store.TestConcurrentAdminRemovalLeavesOneAdmin`, `TestLastAdminIsProtected`, `TestCLIProtectsTheLastAdmin`, `TestConcurrentWritersKeepAccountInvariants` |
| L9    | `store.TestAddLocalUserNeverOverwrites`, `TestConcurrentWritersKeepAccountInvariants`                                                                                    |
| L10   | `TestSetPasswordRevokesSessionsAndDeviceCookies`, `TestDisableRevokesAndEnableDoesNotResurrect`, `TestUserPasswdKeepsStateAndRevokesSessions`                            |
| L11   | `TestStepUpIsBoundToSessionAndGeneration`, `TestAdminStepUp`                                                                                                              |
| L12   | `TestOperatorCannotManageAccounts`, `TestEveryChangeNeedsStepUp`, `TestHeaderAdminIsViewOnly`, `TestOIDCAdminStepUpAllowsLocalAccountChanges`, `TestExternalAdminsHaveNoPasswordForm`, `TestOwnPasswordChange`, `TestOnlyAccountRoutesChangeCredentials`, `TestIngressAdminCannotChangeAccounts`, `TestAccountRefusalsOfOtherMethodsKeepTheirTexts`, `TestAccountNameRefusesUnknownSignInMethods` |
| L13   | `TestStandaloneFirstRun`, `TestStandaloneEndToEnd`                                                                                                                        |
| L14   | `TestStandaloneFirstRun`, `TestInitialPasswordFileRemovedAtStartupWhenSpent`                                                                                             |
| L15   | _removed_ |
| L16   | `TestEndSessionsEndsExactlyOneLocalUser`, `TestEndLocalSessionsRefusedWhenActorChangedMidRequest`, `TestEndOneSessionRefusedWhenActorChangedMidRequest`, `TestEndOneSessionByAValidActorStillWorks`, `TestEndSSOSessionsRefusedWhenActorChangedMidRequest`, `TestLocalAdminEndsAllSessionsOfAnSSOUser`, `TestEndSessionsHitsExactlyOneSubject` (OIDC admin, zero Actor), `TestOIDCAdminEndsOneSessionOfAnSSOUser`, `TestEndSingleSession`, `TestEndLocalSessionsGuards`, `TestEndLocalSessionsStoreFailureIsAnErrorNotASuccess`, `store.TestDeleteUserSessionsAsDeletesForAValidActor`, `store.TestDeleteSubjectSessionAsActor` |
| L17   | `TestRecheckEndsHeaderStreamsKeepsSessions`, `TestRecheckEndsHomeAssistantStreamsKeepsSessions`, e2e `auth-header.spec.ts` (a header stream ends at its re-check and reconnects through the proxy), `TestPlannedStreamEndsAskForAQuickReconnect`, `TestAdminStreamsEndForAHeaderAdmin`, `TestScanStreamResumesForAHeaderAdmin` |
| L18   | `app.TestResolverRoleExpiresForJobsAfterSessionMax`, `app.TestResolverAgeRuleFailsClosedAndSparesLocalAccounts`, `app.TestJobsOfACreatorWhoseRoleWasConfirmedLongAgoRefuse`, `TestRecheckRecordsTheRoleTheIdPConfirmed`, `TestRefusedOIDCSignInClearsTheRecordedRole`, `TestFailedRecheckLeavesThePrincipalRecordAlone`, `app.TestPushOwnerCheckIgnoresTheAgeOfTheRole`, `app.TestNotificationsReachEveryChannelWhenTheCreatorsRoleExpired` |
| B6    | `store.TestSessionRefreshTokenIsSealedAtRest`, `store.TestMigration0002KeepsExistingData`                                                                                |

## Accepted residual risks

| ID  | Risk                                                                                                                                              | Why accepted                                                                                                                       |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------- |
| A1  | Step-up state is in memory: a restart makes admins re-enter the password.                                                                        | Fails closed; one prompt.                                                                                                          |
| A2  | A request that was already past `revalidate` when a password changed can still **read** a page; it cannot mutate accounts (L6) or start a new session (L2). | Reads are bounded by the request duration; no state change.                                                                        |
| A3  | The host CLI acts without an actor. Anyone with shell access to the data directory can also read the database.                                   | Host access is the trust boundary; the CLI is the break-glass path (`user passwd --create --role admin`).                                          |
| A4  | A session created by a login that verified generation N is valid until generation N+1 appears; besides the generation, sessions end when their rows are deleted (web, L16; CLI `tasmofleet sessions revoke --user`); that does not revoke device cookies or the password, which only a password change or disable does (L10). | `tasmofleet sessions revoke --user` deletes the rows; password change or disable bumps the generation.                              |
| A5  | Disabling an account then enabling it does not restore old sessions (generation was bumped).                                                      | Intended.                                                                                                                          |
| A6  | One process-wide mutex serialises OIDC re-checks.                                                                                                 | Availability only, with a 10 s timeout.                                                                                            |
