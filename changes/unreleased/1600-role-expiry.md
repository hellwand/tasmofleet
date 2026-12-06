---
section: Security
user: Jobs of single sign-on, proxy and Home Assistant users now need a role confirmed within the session limit
---
A command, template or backup job of a single sign-on, header-proxy or Home Assistant user no longer runs with the role stored at that user's last sign-in for ever: the role is valid for `SESSION_MAX` (default 12 hours) after TasmoFleet last confirmed it, and after that the job stops with "sign in again" before anything reaches the device. A sign-in, every request through the proxy, Home Assistant admission and now every successful OIDC re-check confirm the role, and an OIDC re-check or sign-in whose groups map to no role clears it, so a demotion at the identity provider reaches jobs and Web Push at once. Webhook, e-mail and Web Push notifications are not affected by the age and keep working without a visit; a failed re-check (identity provider unreachable, invalid token) changes nothing (#1600)
