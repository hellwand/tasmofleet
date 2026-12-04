---
section: Added
user: The firmware builder now comes as an optional container image, with a guide for running it.
---
The optional firmware builder (`tasmofleet-builder`) is published as its own image, `ghcr.io/hellwand/tasmofleet-builder` and `nofuturekid/tasmofleet-builder` (linux/amd64; `:edge` from main, `:X.Y.Z` and `:latest` with every release), built from `Dockerfile.builder` with a pinned PlatformIO on Python 3.13 and run as UID 65532 with the volumes `/cache` and `/work`. The main image is unchanged and a failed builder build never holds back a release. `docs/firmware-builder.md` covers the Compose snippet, the token, the private network, the TLS proxy for a builder on another host, clearing the cache, the first-build download and measured CPU, RAM and disk; there is also an Unraid template and a GPL note in `NOTICE` (#896, thanks @Noschvie)
