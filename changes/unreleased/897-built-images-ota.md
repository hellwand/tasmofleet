---
section: Added
user: The update page lists a device's own built firmware first, and offers custom firmware only to devices with its chip
---
Built images on the update page: an image the firmware builder made is labelled "Built: <profile> (<version>)", and for a selected device that runs a built image the newest build of its profile comes first among the custom firmware (still never preselected). A succeeded update to a built image links the device to its profile, and the device page says "Built with profile <name>" (admins can open the profile); a later update to anything else ends the link. Custom firmware, uploaded or built, can no longer be chosen while a checked device has another chip or an unknown one, and the page says why (#897)
