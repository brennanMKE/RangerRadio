package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// On Windows the update is the release's installer. It is checked against the
// release's SHA256SUMS, then started through the shell so Windows can show its
// administrator prompt, and the app quits so the installer can replace it.
// The installer is not code-signed, so the checksum shows the download is
// intact, not who made it.

func setupName(version string) string {
	return fmt.Sprintf("RangerRadio-%s-windows-amd64-setup.exe", version)
}

func canInstall(rel ghRelease, version string) (bool, string) {
	if _, ok := rel.asset(setupName(version)); !ok {
		return false, "This release has no Windows installer yet."
	}
	return true, "Downloads the installer, checks it against the release's checksums, and runs it. Windows will ask for permission to install."
}

func installUpdate(a *App, rel ghRelease, version string) error {
	asset, ok := rel.asset(setupName(version))
	if !ok {
		return errors.New("the release has no Windows installer")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	a.setUpdateBusy("downloading", "")
	dir, err := os.MkdirTemp("", "rangerradio-update-")
	if err != nil {
		return err
	}
	setup := filepath.Join(dir, asset.Name)
	if err := downloadVerified(ctx, rel, asset, setup); err != nil {
		return err
	}

	a.setUpdateBusy("installing", "")
	// "start" goes through ShellExecute, which raises the UAC prompt the
	// installer's manifest asks for; a plain CreateProcess would fail.
	cmd := exec.Command("cmd", "/C", "start", "", setup)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("couldn't start the installer: %w", err)
	}
	go cmd.Wait()
	a.restartSoon()
	return nil
}
