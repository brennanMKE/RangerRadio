package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"rangerradio/radio"
)

// Config is the little Ranger Radio needs: nothing, usually. Providers are
// found over mDNS. Providers listed here are used as well, for a network
// where multicast does not get through (a VPN, a guest Wi-Fi).
//
// It lives in <user config dir>/RangerRadio/config.json - ~/.config on Linux,
// ~/Library/Application Support on macOS, %AppData% on Windows - and is
// written by the Settings dialog. RANGER_RADIO_PROVIDERS (comma separated)
// adds to it, and RANGER_RADIO_MDNS=off turns discovery off, for testing.
type Config struct {
	Providers []string `json:"providers"`

	// Speaker is the Output.ID last picked in the speaker picker, so a Pi in
	// the back room keeps playing to the back room.
	Speaker string `json:"speaker,omitempty"`
}

func settingsPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "rangerradio-config.json"
	}
	return filepath.Join(dir, "RangerRadio", "config.json")
}

// LoadConfig returns an empty config when there is no file: that is the
// normal case, not an error.
func LoadConfig() (*Config, error) {
	cfg := &Config{}
	raw, err := os.ReadFile(settingsPath())
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return cfg, err
	default:
		if err := json.Unmarshal(raw, cfg); err != nil {
			return cfg, fmt.Errorf("could not read %s: %w", settingsPath(), err)
		}
	}
	return cfg, nil
}

func (c *Config) Save() error {
	p := settingsPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(p, raw, 0o600)
}

// envProviders is RANGER_RADIO_PROVIDERS, already normalized.
func envProviders() []string {
	list, _ := parseProviderList(os.Getenv("RANGER_RADIO_PROVIDERS"))
	return list
}

func mdnsEnabled() bool {
	return !strings.EqualFold(os.Getenv("RANGER_RADIO_MDNS"), "off")
}

// parseProviderList reads what someone typed into Settings: addresses
// separated by commas, spaces or new lines, each a URL or a bare host
// ("vega.local", "192.168.89.223:8765").
func parseProviderList(s string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' }) {
		u, err := normalizeProvider(f)
		if err != nil {
			return nil, err
		}
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out, nil
}

func normalizeProvider(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("%q is not a provider address", s)
	}
	if u.Port() == "" {
		u.Host = fmt.Sprintf("%s:%d", u.Hostname(), radio.DefaultPort)
	}
	return u.Scheme + "://" + u.Host, nil
}
