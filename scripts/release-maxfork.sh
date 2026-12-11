#!/bin/bash
# Builds a fork release for the panel's «Обновить» button.
#   scripts/release-maxfork.sh v0.8.2-maxfork.6.0
# Writes dist/<tag>/: quasar-bridge-maxfork-linux-arm64.tar.gz, its .sha256 and
# NOTES.md (the tag's section of CHANGELOG.md). Upload all three to the GitHub
# release <tag> of TDPDragon/quasar-bridge, not marked as a pre-release:
# speakers only see the latest full release.
set -euo pipefail
tag=${1:?usage: $0 v0.8.2-maxfork.N[.M]}
[[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+-maxfork\.[0-9]+(\.[0-9]+)?$ ]] || { echo "not a release tag: $tag" >&2; exit 1; }
root=$(cd "$(dirname "$0")/.." && pwd)
out=$root/dist/$tag
work=$out/files
asset=quasar-bridge-maxfork-linux-arm64.tar.gz
rm -rf "$out"; mkdir -p "$work"

# The release notes are the tag's section of CHANGELOG.md.
awk -v tag="$tag" '
  /^## / { if (on) exit; if ($2 == tag) { on = 1; next } }
  on { print }
' "$root/CHANGELOG.md" | sed -e '/./,$!d' > "$work/NOTES.md"
[ -s "$work/NOTES.md" ] || { echo "CHANGELOG.md has no section «## $tag»" >&2; exit 1; }

build() { (cd "$1" && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$2" -o "$3" "$4"); }
build "$root" "-s -w -X quasarbridge/internal/update.Version=$tag" "$work/quasar-bridge" ./cmd/quasar-bridge
build "$root/station-max/led-painter" "-s -w" "$work/led-painter" .
build "$root/station-max/screen-painter" "-s -w" "$work/screen-painter" .
cp "$root/station-max/watchdog.sh" "$work/watchdog.sh"
chmod 755 "$work"/quasar-bridge "$work"/led-painter "$work"/screen-painter
chmod 700 "$work/watchdog.sh"
echo "$tag" > "$work/VERSION"

# No macOS metadata files in the archive: the speaker refuses unknown names.
(cd "$work" && COPYFILE_DISABLE=1 tar --no-mac-metadata -czf "$out/$asset" quasar-bridge led-painter screen-painter watchdog.sh VERSION NOTES.md)
(cd "$out" && shasum -a 256 "$asset" > "$asset.sha256")
cp "$work/NOTES.md" "$out/NOTES.md"
rm -rf "$work"
echo "Release files in $out:"
ls -l "$out"
