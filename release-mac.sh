#!/bin/bash
#
# release-mac.sh - build "Ranger Radio.app" for Apple silicon and Intel, sign
# it with the Developer ID, and package it in a notarized, stapled DMG for a
# GitHub release, so it opens on any Mac without the "cannot be opened"
# warning.
#
# This runs on a Mac rather than in GitHub Actions so the Developer ID key and
# the notary credentials never leave the keychain. The release workflow builds
# everything else and leaves the Mac DMG to this script.
#
# Usage:
#   ./release-mac.sh                 build, sign, notarize, staple: dist/RangerRadio-<v>-macos-universal.dmg
#   ./release-mac.sh --upload v0.2.0 ...and attach it to that GitHub release
#
# Needs: create-dmg and fileicon (brew install create-dmg fileicon), the
# "Developer ID Application" certificate in the login keychain and a
# notarytool keychain profile (NOTARY_PROFILE; any profile for the same team
# works - it is the team's App Store Connect key, not per-app).

set -euo pipefail

IDENTITY="${IDENTITY:-Developer ID Application: Brennan Stehling (XV8BAAVZ6V)}"
NOTARY_PROFILE="${NOTARY_PROFILE:-Batty-notary}"

# See build-mac.sh for why the 1.25 toolchain.
export GOTOOLCHAIN="${GOTOOLCHAIN:-go1.25.5}"
export PATH="$PATH:$HOME/go/bin"

cd "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

UPLOAD=""
if [[ "${1:-}" == "--upload" ]]; then
    UPLOAD="${2:?--upload needs a tag, e.g. v0.2.0}"
fi

VERSION=$(/usr/bin/python3 -c 'import json;print(json.load(open("wails.json"))["info"]["productVersion"])')
if [[ -n "$UPLOAD" && "$UPLOAD" != "v$VERSION" ]]; then
    echo "tag $UPLOAD does not match wails.json productVersion $VERSION"; exit 1
fi
if [[ -n "$(git status --porcelain --untracked-files=no)" ]]; then
    echo "the working tree has uncommitted changes; a release must be built from a commit"; exit 1
fi
REV=$(git rev-parse --short HEAD)

APP="build/bin/Ranger Radio.app"
mkdir -p dist

echo "==> Building $VERSION ($REV) for darwin/universal"
rm -rf build/bin/rangerradio.app "$APP"
wails build -clean -platform darwin/universal -ldflags "-X 'main.gitRevision=$REV'" >/dev/null
mv build/bin/rangerradio.app "$APP"   # see build-mac.sh for why the rename

echo "==> Signing with $IDENTITY"
# Hardened runtime is what notarization requires. The app needs no
# entitlements: WKWebView runs out of process, and it is not sandboxed.
codesign --force --options runtime --timestamp --sign "$IDENTITY" "$APP"
codesign --verify --strict --deep --verbose=1 "$APP"

# --- DMG ----------------------------------------------------------------------
#
# Same layout as Batty's: the app beside an Applications link, signed,
# notarized and stapled as a whole (which covers the app inside).
#
# The DMG is built under a name equal to its volume name and renamed only
# after stapling. When the two differ, macOS can rename the file on disk to
# match the volume during the notarization round trip and break the next step
# (seen in Batty's pipeline).
WORK_DMG="dist/Ranger Radio.dmg"
DMG="dist/RangerRadio-$VERSION-macos-universal.dmg"
ICNS="$APP/Contents/Resources/iconfile.icns"
rm -f "$WORK_DMG" "$DMG" dist/rw.*.dmg

echo "==> Creating the DMG"
# create-dmg's Finder AppleScript layout step can fail with "Can't get disk"
# (-1728) when Finder can't see the hidden mount; retry once unstyled.
make_dmg() {
    create-dmg \
        --volname "Ranger Radio" \
        --volicon "$ICNS" \
        --window-pos 200 120 \
        --window-size 600 400 \
        --icon-size 100 \
        --icon "Ranger Radio.app" 175 190 \
        --hide-extension "Ranger Radio.app" \
        --app-drop-link 425 190 \
        --no-internet-enable \
        "$@" \
        "$WORK_DMG" \
        "$APP" >/dev/null
}
if ! make_dmg; then
    echo "warning: styled DMG failed; retrying without the Finder layout"
    rm -f dist/rw.*.dmg "$WORK_DMG"
    make_dmg --skip-jenkins || { rm -f dist/rw.*.dmg "$WORK_DMG"; echo "create-dmg failed twice"; exit 1; }
fi

echo "==> Signing the DMG"
codesign --force --sign "$IDENTITY" --timestamp "$WORK_DMG"

echo "==> Notarizing (a few minutes)"
OUT=$(xcrun notarytool submit "$WORK_DMG" --keychain-profile "$NOTARY_PROFILE" --wait 2>&1) || true
echo "$OUT" | grep -E "id:|status:" | sort -u
if ! echo "$OUT" | grep -q "status: Accepted"; then
    ID=$(echo "$OUT" | awk '/id:/{print $2; exit}')
    echo "Notarization failed. Log:"
    [[ -n "$ID" ]] && xcrun notarytool log "$ID" --keychain-profile "$NOTARY_PROFILE"
    exit 1
fi

echo "==> Stapling"
xcrun stapler staple "$WORK_DMG"
xcrun stapler validate "$WORK_DMG"

# What Gatekeeper says about the downloaded file.
spctl -a -t open --context context:primary-signature -vv "$WORK_DMG"

mv "$WORK_DMG" "$DMG"
# The app icon on the .dmg file itself. fileicon writes only extended
# attributes, so the signature and stapled ticket stay valid.
command -v fileicon >/dev/null && fileicon set "$DMG" build/appicon.png >/dev/null || true

echo "==> $DMG"
shasum -a 256 "$DMG"

if [[ -n "$UPLOAD" ]]; then
    echo "==> Attaching to release $UPLOAD"
    gh release upload "$UPLOAD" "$DMG" --clobber
    # The app's updater checks the DMG against SHA256SUMS, so add (or
    # replace) its line there.
    SUMS_DIR=$(mktemp -d)
    gh release download "$UPLOAD" -p SHA256SUMS -D "$SUMS_DIR"
    NAME=$(basename "$DMG")
    grep -v "  $NAME\$" "$SUMS_DIR/SHA256SUMS" > "$SUMS_DIR/sums.new" || true
    (cd "$(dirname "$DMG")" && shasum -a 256 "$NAME") >> "$SUMS_DIR/sums.new"
    mv "$SUMS_DIR/sums.new" "$SUMS_DIR/SHA256SUMS"
    gh release upload "$UPLOAD" "$SUMS_DIR/SHA256SUMS" --clobber
    rm -rf "$SUMS_DIR"
    echo "==> Added $NAME to SHA256SUMS"
fi
