---
section: Added
user: The firmware builder can build Tasmota's development branch and says which source each build used.
---
Firmware builder: a build request may name `development` instead of a release tag; the builder then clones the current head of Tasmota's development branch afresh for that build (never from or into its tag cache) and removes it with the build. Every succeeded build reports the Tasmota commit it built and the version the firmware will report (the tag for a release, the decoded `TASMOTA_VERSION` such as 16.0.0.1 for development), and the builder's health lists the `development` feature (#898)
