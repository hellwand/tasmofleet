---
section: Added
user: Docker and Unraid now show whether the firmware builder is healthy.
---
Firmware builder image: a `HEALTHCHECK` that runs `tasmofleet-builder-probe` every 30 s against the new `GET /v1/live`, the only route without the token (204, no body, no detail). Healthy means only that the builder process answers on its port. The probe never reads the token, and it is installed setuid to a user of its own (65533), so build code, which runs as 65532, cannot read the token from the check's `/proc` entry; under `no-new-privileges` the probe refuses and the container stays unhealthy with that reason. If you run the container with `--security-opt no-new-privileges`, also add `--no-healthcheck`: under that option the check cannot switch users, stays unhealthy, and for the moment it runs build code could read the token from it (#1563)
