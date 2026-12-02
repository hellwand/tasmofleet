---
section: Fixed
---
A bulk command or an update no longer leaves a device out because a background read was running: the background read of a device's broker host and identity used to keep the device busy for about five seconds, longer than a command waits for it, and a command that arrived early in that read was refused for the device with "Another operation on this device is running (broker read)". The read now lets go of the device between its two parts, so a command gets the device as soon as the first part is over, typically within a couple of seconds (a slow device can take longer) (#1441)
