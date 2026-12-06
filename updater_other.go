//go:build !darwin && !windows

package main

import "errors"

// On Linux - the workstation Pis - pi-fleet installs updates, so the app only
// says that one is out.

func canInstall(ghRelease, string) (bool, string) {
	return false, "On the workshop Pis, updates are installed by a workshop admin."
}

func installUpdate(*App, ghRelease, string) error {
	return errors.New("updates are installed by a workshop admin on this computer")
}
