#!/usr/bin/env bash
# Writes the published copy of the Home Assistant app into a checkout of the app repository (#444), the repository a
# person adds in Home Assistant. The source of everything in it is this repository; an edit made there is overwritten.
#   repository.yaml, README.md    from deploy/homeassistant/repository
#   tasmofleet/                   deploy/homeassistant/tasmofleet with the release version in config.yaml, and CHANGELOG.md,
#                                 which Home Assistant shows before an update
# Usage: tools/ha-app-render.sh <X.Y.Z> <directory of the app repository>
set -euo pipefail
version=${1:?usage: ha-app-render.sh <X.Y.Z> <directory>}
dest=${2:?usage: ha-app-render.sh <X.Y.Z> <directory>}
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "'$version' is not X.Y.Z: only releases are published" >&2; exit 1; }
[ -d "$dest" ] || { echo "$dest is not a directory" >&2; exit 1; }
root=$(cd "$(dirname "$0")/.." && pwd)
src=$root/deploy/homeassistant
[ "$(grep -c '^version: "dev"$' "$src/tasmofleet/config.yaml")" = 1 ] || { echo "config.yaml has no line version: \"dev\"" >&2; exit 1; }
grep -q "^## ${version//./\\.}\( \|$\)" "$root/CHANGELOG.md" || { echo "CHANGELOG.md has no section for $version" >&2; exit 1; }
# Running the job of an older release again must not offer everybody a downgrade.
there=$(sed -n 's/^version: "\([0-9.]*\)"$/\1/p' "$dest/tasmofleet/config.yaml" 2>/dev/null || true)
if [ -n "$there" ] && [ "$there" != "$version" ] && [ "$(printf '%s\n' "$there" "$version" | sort -V | tail -n 1)" = "$there" ]; then
  echo "the app repository already has $there, which is newer than $version" >&2
  exit 1
fi

rm -rf "$dest/tasmofleet"
cp -R "$src/tasmofleet" "$dest/tasmofleet"
cp "$src/repository/repository.yaml" "$src/repository/README.md" "$dest/"
# The comments of the source are about this repository.
sed -i -e '/^ *#/d' -e "s/^version: \"dev\"\$/version: \"$version\"/" "$dest/tasmofleet/config.yaml"
# The newest ten releases, without the empty Unreleased section.
awk '/^## /{ on = ($0 !~ /^## Unreleased/); if (on && ++n > 10) exit } on' "$root/CHANGELOG.md" >"$dest/tasmofleet/CHANGELOG.md"
