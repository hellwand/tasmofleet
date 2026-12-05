---
section: Fixed
user: The update preview no longer calls a device on a newer version "Already at target"
---
The update preview no longer says "Skip · Already at target" for a device that runs a newer version than the release (for example a development build 16.0.0.7 against the release 16.0.0): the row names both versions, says that installing the release would be a downgrade, and points to the Advanced choice "Also devices on a newer version (downgrade)" that allows it; a device really on the release keeps its short line (#1586)
