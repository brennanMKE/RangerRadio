package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestVerifyReleaseDMG runs the Mac update's checks on a real release DMG:
//
//	RANGER_RADIO_TEST_DMG=dist/RangerRadio-0.2.2-macos-universal.dmg RANGER_RADIO_TEST_VERSION=0.2.2 go test -run VerifyReleaseDMG .
func TestVerifyReleaseDMG(t *testing.T) {
	dmg, version := os.Getenv("RANGER_RADIO_TEST_DMG"), os.Getenv("RANGER_RADIO_TEST_VERSION")
	if dmg == "" {
		t.Skip("set RANGER_RADIO_TEST_DMG and RANGER_RADIO_TEST_VERSION")
	}
	tmp := t.TempDir()
	mnt := filepath.Join(tmp, "mnt")
	if out, err := exec.Command("hdiutil", "attach", "-nobrowse", "-readonly", "-noautoopen", "-mountpoint", mnt, dmg).CombinedOutput(); err != nil {
		t.Fatalf("attach: %s", out)
	}
	defer exec.Command("hdiutil", "detach", "-quiet", "-force", mnt).Run()
	app := filepath.Join(tmp, "Ranger Radio.app")
	if out, err := exec.Command("ditto", filepath.Join(mnt, "Ranger Radio.app"), app).CombinedOutput(); err != nil {
		t.Fatalf("ditto: %s", out)
	}
	ctx := context.Background()
	if err := verifyApp(ctx, app, version); err != nil {
		t.Fatalf("a genuine release should pass: %v", err)
	}
	if err := verifyApp(ctx, app, "9.9.9"); err == nil {
		t.Error("a wrong version should fail")
	}
	// Tampering breaks the signature.
	os.WriteFile(filepath.Join(app, "Contents", "Resources", "extra.txt"), []byte("x"), 0o644)
	if err := verifyApp(ctx, app, version); err == nil {
		t.Error("a modified app should fail")
	}
	// Re-signed by someone else (ad hoc here) fails the team check.
	os.Remove(filepath.Join(app, "Contents", "Resources", "extra.txt"))
	exec.Command("codesign", "--force", "--deep", "--sign", "-", app).Run()
	if err := verifyApp(ctx, app, version); err == nil {
		t.Error("an app not signed by our team should fail")
	}
}

// TestReplaceApp updates a throwaway copy of the app from a real GitHub
// release, then launches it:
//
//	RANGER_RADIO_TEST_APP=/tmp/x/Ranger\ Radio.app go test -run ReplaceApp .
func TestReplaceApp(t *testing.T) {
	app := os.Getenv("RANGER_RADIO_TEST_APP")
	if app == "" {
		t.Skip("set RANGER_RADIO_TEST_APP to a copy of the app to replace")
	}
	rel, err := fetchLatest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	version := strings.TrimPrefix(rel.TagName, "v")
	if err := replaceApp(&App{}, rel, version, app); err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("/usr/libexec/PlistBuddy", "-c", "Print CFBundleShortVersionString",
		filepath.Join(app, "Contents", "Info.plist")).Output()
	if got := strings.TrimSpace(string(out)); got != version {
		t.Fatalf("installed %q, want %s", got, version)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(app), ".Ranger Radio.app.*")); len(leftovers) > 0 {
		t.Errorf("left behind: %v", leftovers)
	}
}
