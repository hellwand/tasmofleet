---
section: Added
user: Shared parts for the firmware builder.
---
Firmware builder: a shared part holds what many devices share (MQTT host, port, user and password, Wi-Fi name and password, and common `user_config_override.h` and `platformio_tasmota_cenv.ini` lines), and a generated profile builds on one with lines of its own; TasmoFleet writes the build files from both. The passwords are write-only, a build made before its profile or shared part changed is marked outdated, and a shared part that a profile uses cannot be deleted (#1049)
