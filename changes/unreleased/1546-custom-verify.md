---
section: Fixed
user: Updating to your own firmware no longer ends as failed, and a failed update puts the device's OtaUrl back
---
An update to your own firmware (an uploaded image or one the builder made) no longer ends as failed with "unexpected firmware after upgrade" while the device runs the new image: a self-built image reports no build name, so the check now passes when the device reports the image's version and another version, image name or build time than before the update, and it still fails when the device kept its old image. After a failed download update, TasmoFleet now puts the device's own OtaUrl back as well (once the device is back on its own full image); the job stays failed with its reason, followed by "OtaUrl put back" (#1546)
