---
section: Fixed
user: A device updated outside TasmoFleet to another build of the same version shows its new build and variant within minutes of its boot instead of up to an hour later
---
A device moved outside TasmoFleet from a self-built image to the official build of the same version (or back) now reads its identity, variant included, soon after the boot (at most ten minutes after the previous identity read, the bound against forged INFO1) instead of up to an hour later; the Firmware page names a device on a custom or unrecognised build with a plain sentence instead of the internal fwselect error text (#1572)
