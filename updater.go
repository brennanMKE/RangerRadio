package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// In-app updates. The app asks GitHub for the latest release when it starts
// and every few hours after; when one is newer, the page offers it. Installing
// is per platform (updater_darwin.go, updater_windows.go, updater_other.go):
// on a Mac the new app must carry the workshop's Developer ID and Apple's
// notarization before it replaces this one; on Windows the installer's
// checksum must match the release's SHA256SUMS before it runs; on Linux (the
// workstation Pis) pi-fleet installs updates, so the page only says one is out.

const (
	releasesAPI      = "https://api.github.com/repos/brennanMKE/RangerRadio/releases/latest"
	releasesPage     = "https://github.com/brennanMKE/RangerRadio/releases/latest"
	updateFirstCheck = 5 * time.Second
	updateInterval   = 6 * time.Hour
)

// UpdateStatus is what the page shows about updates.
type UpdateStatus struct {
	Current    string `json:"current"`
	Latest     string `json:"latest"`
	Available  bool   `json:"available"`
	CanInstall bool   `json:"canInstall"` // this platform installs in place
	Note       string `json:"note"`       // why not, or how it will go
	URL        string `json:"url"`        // the release page
	Busy       string `json:"busy"`       // "downloading", "verifying", "installing", or ""
	Error      string `json:"error"`
}

type ghRelease struct {
	TagName    string    `json:"tag_name"`
	HTMLURL    string    `json:"html_url"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
	Assets     []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

func (r ghRelease) asset(name string) (ghAsset, bool) {
	for _, a := range r.Assets {
		if a.Name == name {
			return a, true
		}
	}
	return ghAsset{}, false
}

func currentVersion() string { return configuredVersion(wailsConfigJSON) }

// newer reports whether version a is later than b ("0.3.0" > "0.2.10").
// Anything that does not parse is never newer.
func newer(a, b string) bool {
	pa, oka := parseVersion(a)
	pb, okb := parseVersion(b)
	if !oka || !okb {
		return false
	}
	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return false
}

func parseVersion(v string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

var httpUpdate = &http.Client{Timeout: 15 * time.Second}

func fetchLatest(ctx context.Context) (ghRelease, error) {
	var rel ghRelease
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, releasesAPI, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "RangerRadio/"+currentVersion())
	resp, err := httpUpdate.Do(req)
	if err != nil {
		return rel, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return rel, fmt.Errorf("GitHub answered HTTP %d", resp.StatusCode)
	}
	return rel, json.NewDecoder(resp.Body).Decode(&rel)
}

// watchUpdates checks shortly after startup, then every updateInterval.
func (a *App) watchUpdates(ctx context.Context) {
	a.mu.Lock()
	a.update = UpdateStatus{Current: currentVersion(), URL: releasesPage}
	a.mu.Unlock()
	t := time.NewTimer(updateFirstCheck)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		a.CheckForUpdate()
		t.Reset(updateInterval)
	}
}

// CheckForUpdate asks GitHub now. Bound to the page (About's "Check now").
func (a *App) CheckForUpdate() UpdateStatus {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rel, err := fetchLatest(ctx)

	a.mu.Lock()
	u := &a.update
	u.Current = currentVersion()
	if err != nil {
		u.Error = "Couldn't check for updates: " + err.Error()
	} else if rel.Draft || rel.Prerelease {
		u.Error = ""
	} else {
		a.latest = rel
		u.Error = ""
		u.Latest = strings.TrimPrefix(rel.TagName, "v")
		u.URL = rel.HTMLURL
		u.Available = newer(u.Latest, u.Current)
		u.CanInstall, u.Note = canInstall(rel, u.Latest)
	}
	out := *u
	a.mu.Unlock()

	if err != nil {
		log.Printf("update check: %v", err)
	} else if out.Available {
		log.Printf("update available: %s (running %s)", out.Latest, out.Current)
	}
	a.emit()
	return out
}

// InstallUpdate downloads, verifies and installs the latest release, then
// restarts the app. Bound to the page.
func (a *App) InstallUpdate() error {
	a.mu.Lock()
	u := a.update
	rel := a.latest
	a.mu.Unlock()
	if !u.Available || !u.CanInstall {
		return errors.New("no update to install")
	}
	if u.Busy != "" {
		return errors.New("already updating")
	}
	err := installUpdate(a, rel, u.Latest)
	if err != nil {
		log.Printf("update failed: %v", err)
		a.setUpdateBusy("", "The update failed: "+err.Error())
		return err
	}
	return nil
}

// OpenReleasePage opens the release in the browser, for platforms that do
// not install in place.
func (a *App) OpenReleasePage() {
	a.mu.Lock()
	url := a.update.URL
	a.mu.Unlock()
	if url == "" {
		url = releasesPage
	}
	wailsruntime.BrowserOpenURL(a.ctx, url)
}

func (a *App) setUpdateBusy(busy, errMsg string) {
	a.mu.Lock()
	a.update.Busy, a.update.Error = busy, errMsg
	a.mu.Unlock()
	a.emit()
}

// restartSoon quits so the new version can take over. The platform code has
// already arranged for it to start.
func (a *App) restartSoon() {
	if a.ctx == nil { // tests
		return
	}
	time.AfterFunc(500*time.Millisecond, func() { wailsruntime.Quit(a.ctx) })
}

// downloadVerified fetches an asset into dst and checks it against the
// release's SHA256SUMS.
func downloadVerified(ctx context.Context, rel ghRelease, asset ghAsset, dst string) error {
	sums, ok := rel.asset("SHA256SUMS")
	if !ok {
		return errors.New("the release has no SHA256SUMS")
	}
	want, err := expectedSum(ctx, sums.URL, asset.Name)
	if err != nil {
		return err
	}

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	req.Header.Set("User-Agent", "RangerRadio/"+currentVersion())
	resp, err := (&http.Client{}).Do(req) // no overall timeout: ctx bounds it
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 512<<20))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		os.Remove(dst)
		return fmt.Errorf("%s does not match SHA256SUMS", asset.Name)
	}
	return nil
}

func expectedSum(ctx context.Context, url, name string) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := httpUpdate.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("SHA256SUMS: HTTP %d", resp.StatusCode)
	}
	return findSum(resp.Body, name)
}

// findSum reads sha256sum output ("<hex>  <name>") for one file.
func findSum(r io.Reader, name string) (string, error) {
	sc := bufio.NewScanner(io.LimitReader(r, 1<<20))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("SHA256SUMS has no entry for %s", name)
}
