---
section: Security
user: Inside Home Assistant, TasmoFleet now checks the Supervisor's version and lets nobody in through the sidebar until it is 2026.10.4 or later.
---

Home Assistant app: the ingress listener asks the Supervisor for its version and answers every user with a page that says what to do while it is older than 2026.10.4 or does not answer. An older Supervisor forwards group headers a client made up, so a user could claim to be an administrator (#444)
