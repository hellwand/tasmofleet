---
section: Changed
user: A built firmware image appears in custom firmware only after its checks, and every build end is in the audit log.
---
Firmware builder: a built image is added to custom firmware only after its size, SHA-256 and chip family passed, so an image that fails a check is never listed, not even for a moment. Every build now leaves a "Firmware build ended" row in the audit log, by the person who started it, naming the image or the reason it failed (also after a cancel, a stop or a restart), and a refused profile or shared part save is recorded with its reason, as a refused firmware upload is (#1550)
