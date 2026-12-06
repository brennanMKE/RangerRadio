#!/bin/bash
#
# release-mac.sh - build "Ranger Radio.app" for Apple silicon and Intel, sign
# it with the Developer ID, notarize and staple it, and zip it for a GitHub
# release, so it opens on any Mac without the "cannot be opened" warning.
#
# This runs on a Mac rather than in GitHub Actions so the Developer ID key and
# the notary credentials never leave the keychain. The release workflow builds
# everything else and leaves the Mac zip to this script.
#
# Usage:
#   ./release-mac.sh                 build, sign, notarize, staple: dist/RangerRadio-<v>-macos-universal.zip
#   ./release-mac.sh --upload v0.2.0 ...and attach it to that GitHub release
#
# Needs: the "Developer ID Application" certificate in the login keychain and a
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
ZIP="dist/RangerRadio-$VERSION-macos-universal.zip"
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

echo "==> Notarizing (a few minutes)"
SUBMIT="dist/notarize-$VERSION.zip"
ditto -c -k --keepParent "$APP" "$SUBMIT"
OUT=$(xcrun notarytool submit "$SUBMIT" --keychain-profile "$NOTARY_PROFILE" --wait 2>&1) || true
echo "$OUT" | grep -E "id:|status:" | sort -u
rm -f "$SUBMIT"
if ! echo "$OUT" | grep -q "status: Accepted"; then
    ID=$(echo "$OUT" | awk '/id:/{print $2; exit}')
    echo "Notarization failed. Log:"
    [[ -n "$ID" ]] && xcrun notarytool log "$ID" --keychain-profile "$NOTARY_PROFILE"
    exit 1
fi

echo "==> Stapling"
xcrun stapler staple "$APP"
xcrun stapler validate "$APP"

# The check that matters: what Gatekeeper says about a downloaded copy.
spctl --assess --type execute --verbose=2 "$APP"

rm -f "$ZIP"
ditto -c -k --keepParent "$APP" "$ZIP"
echo "==> $ZIP"
shasum -a 256 "$ZIP"

if [[ -n "$UPLOAD" ]]; then
    echo "==> Attaching to release $UPLOAD"
    gh release upload "$UPLOAD" "$ZIP" --clobber
fi
