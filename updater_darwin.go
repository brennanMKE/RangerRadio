package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// On a Mac the update is the release's notarized DMG. The new app is copied
// out of it next to the running one and must pass three checks before it
// replaces it: a valid signature, signed by the workshop's Developer ID team
// (so the update is ours, not merely intact), and Gatekeeper's notarization
// check. Then the two bundles are swapped and the new one is launched.

const developerTeam = "XV8BAAVZ6V"

func dmgName(version string) string {
	return fmt.Sprintf("RangerRadio-%s-macos-universal.dmg", version)
}

// bundlePath is the .app this process runs from.
func bundlePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe, _ = filepath.EvalSymlinks(exe)
	app := filepath.Dir(filepath.Dir(filepath.Dir(exe))) // .../X.app/Contents/MacOS/x
	if !strings.HasSuffix(app, ".app") {
		return "", errors.New("not running from an app bundle")
	}
	return app, nil
}

func canInstall(rel ghRelease, version string) (bool, string) {
	if _, ok := rel.asset(dmgName(version)); !ok {
		return false, "This release has no Mac download yet."
	}
	app, err := bundlePath()
	if err != nil {
		return false, "Download the new version from the release page."
	}
	// Gatekeeper runs a downloaded app from a read-only copy until it is
	// moved; there is nothing to replace in place.
	if strings.Contains(app, "/AppTranslocation/") {
		return false, "Move Ranger Radio to your Applications folder first, then update."
	}
	if !writable(filepath.Dir(app)) {
		return false, "Ranger Radio can't replace itself in " + filepath.Dir(app) + ". Download the new version from the release page."
	}
	return true, "Downloads the new version, checks it's signed by Sequoia Fabrica's Developer ID and notarized by Apple, and restarts."
}

func writable(dir string) bool {
	f, err := os.CreateTemp(dir, ".rangerradio-write-test-")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return true
}

func installUpdate(a *App, rel ghRelease, version string) error {
	app, err := bundlePath()
	if err != nil {
		return err
	}
	return replaceApp(a, rel, version, app)
}

// replaceApp installs the release over the app bundle at app and launches it.
func replaceApp(a *App, rel ghRelease, version, app string) error {
	asset, ok := rel.asset(dmgName(version))
	if !ok {
		return errors.New("the release has no Mac download")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	tmp, err := os.MkdirTemp("", "rangerradio-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	a.setUpdateBusy("downloading", "")
	dmg := filepath.Join(tmp, asset.Name)
	if err := downloadVerified(ctx, rel, asset, dmg); err != nil {
		return err
	}

	a.setUpdateBusy("verifying", "")
	mnt := filepath.Join(tmp, "mnt")
	if out, err := exec.CommandContext(ctx, "hdiutil", "attach", "-nobrowse", "-readonly", "-noautoopen",
		"-mountpoint", mnt, dmg).CombinedOutput(); err != nil {
		return fmt.Errorf("couldn't open the download: %s", strings.TrimSpace(string(out)))
	}
	detach := func() { exec.Command("hdiutil", "detach", "-quiet", "-force", mnt).Run() }
	defer detach()

	found, _ := filepath.Glob(filepath.Join(mnt, "*.app"))
	if len(found) != 1 {
		return errors.New("the download doesn't contain the app")
	}
	// Staged next to the running app, so the swap is a rename on one volume.
	staged := filepath.Join(filepath.Dir(app), ".Ranger Radio.app.update")
	os.RemoveAll(staged)
	if out, err := exec.CommandContext(ctx, "ditto", found[0], staged).CombinedOutput(); err != nil {
		return fmt.Errorf("couldn't copy the new app: %s", strings.TrimSpace(string(out)))
	}
	detach()
	if err := verifyApp(ctx, staged, version); err != nil {
		os.RemoveAll(staged)
		return err
	}

	a.setUpdateBusy("installing", "")
	old := filepath.Join(filepath.Dir(app), ".Ranger Radio.app.old")
	os.RemoveAll(old)
	if err := os.Rename(app, old); err != nil {
		os.RemoveAll(staged)
		return fmt.Errorf("couldn't move the old app aside: %w", err)
	}
	if err := os.Rename(staged, app); err != nil {
		os.Rename(old, app) // put it back
		return fmt.Errorf("couldn't put the new app in place: %w", err)
	}
	os.RemoveAll(old) // the running process keeps its open files

	// Start the new copy once this one has gone.
	cmd := exec.Command("/bin/sh", "-c", `sleep 1; /usr/bin/open -n "$0"`, app)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("installed, but couldn't restart: %w", err)
	}
	go cmd.Wait()
	a.restartSoon()
	return nil
}

// verifyApp is the gate: signed, by our team, notarized, and the version we
// expected.
func verifyApp(ctx context.Context, app, version string) error {
	run := func(name string, args ...string) error {
		out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s", strings.TrimSpace(string(out)))
		}
		return nil
	}
	if err := run("codesign", "--verify", "--deep", "--strict", app); err != nil {
		return fmt.Errorf("the new app's signature is invalid: %v", err)
	}
	req := fmt.Sprintf(`=anchor apple generic and certificate leaf[subject.OU] = "%s"`, developerTeam)
	if err := run("codesign", "--verify", "-R", req, app); err != nil {
		return errors.New("the new app isn't signed by Sequoia Fabrica's Developer ID")
	}
	if err := run("spctl", "--assess", "--type", "execute", app); err != nil {
		return fmt.Errorf("Gatekeeper rejected the new app: %v", err)
	}
	out, err := exec.CommandContext(ctx, "/usr/libexec/PlistBuddy", "-c",
		"Print CFBundleShortVersionString", filepath.Join(app, "Contents", "Info.plist")).Output()
	if err != nil || strings.TrimSpace(string(out)) != version {
		return fmt.Errorf("the download is version %q, expected %s", strings.TrimSpace(string(out)), version)
	}
	return nil
}
