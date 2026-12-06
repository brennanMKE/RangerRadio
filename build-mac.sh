#!/bin/bash
#
# build-mac.sh - build the macOS app bundle as "Ranger Radio.app".
#
# This exists because the bundle has to be called "Ranger Radio.app" and the
# Linux binary has to be called "rangerradio", and Wails takes both from the same
# setting: wails.json's outputfilename. It is "rangerradio" because that is what
# Linux needs - install-desktop.sh installs build/bin/rangerradio to
# /usr/local/bin/rangerradio, and rangerradio.desktop's Exec= line names that path.
# Changing the setting to get a nicely-named .app would break the Pi deploy
# silently, at install time rather than at build time.
#
# `wails build -o "Ranger Radio"` does NOT do it. Wails v2.13 accepts the flag,
# prints it back as "Output File", and still writes build/bin/rangerradio.app,
# because on darwin the bundle directory is named from outputfilename.
#
# So the bundle is renamed afterwards, which is all that was ever needed: macOS
# finds the binary through CFBundleExecutable (still "rangerradio") and shows the
# name from the bundle's own filename, while CFBundleName and
# CFBundleDisplayName already say "Ranger Radio" via info.productName. Renaming
# the directory does not disturb the signature, which covers the contents.
#
# Usage:
#   ./build-mac.sh            Build "build/bin/Ranger Radio.app"
#   ./build-mac.sh --run      ...and launch it

set -euo pipefail

# Wails 2.13's CLI loads the package with a golang.org/x/tools that cannot read
# Go 1.27's export data ("package embed without types"), so builds run on the
# 1.25 toolchain go.mod targets. The go command fetches it on first use.
export GOTOOLCHAIN="${GOTOOLCHAIN:-go1.25.5}"

cd "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

BUILT="build/bin/rangerradio.app"
APP="build/bin/Ranger Radio.app"

echo "==> Building"
wails build

[[ -d "$BUILT" ]] || { echo "Wails did not produce $BUILT"; exit 1; }

rm -rf "$APP"
mv "$BUILT" "$APP"

VERSION=$(/usr/libexec/PlistBuddy -c 'Print CFBundleShortVersionString' "$APP/Contents/Info.plist")
echo "==> Built $APP ($VERSION)"

# The rename is only safe if the signature survived it, so say so rather than
# assuming. An ad-hoc signature covers the contents, not the directory name.
codesign --verify --deep "$APP" 2>/dev/null \
    && echo "==> Signature intact" \
    || echo "==> WARNING: signature did not verify after the rename"

if [[ "${1:-}" == "--run" ]]; then
    open "$APP"
fi
