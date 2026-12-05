---
section: Fixed
user: The firmware builder image on ghcr and Docker Hub no longer piles up old edge builds and old patch versions.
---
Image publishing: the main image and the firmware builder image now take their version and tags from one script (`scripts/image-tags.mjs`) instead of two copies of the same shell. The builder deletes its previous `:edge` on ghcr and Docker Hub after each push to main, like the main image, and `ghcr-cleanup.yml` prunes superseded patch tags of the builder (`X.Y.Z`, keeping the newest patch of each older minor and every patch of the newest minor) on ghcr and Docker Hub by the same rule as for the main image (#1543)
