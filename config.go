package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Config is the broker Ranger Radio talks to. Nothing else is configured
// here: the stations come from the relay on vega, over MQTT.
//
// It is looked for in three places, first match wins, then the environment
// overrides any field:
//
//  1. Ranger Radio's own settings file, written by the Settings dialog:
//     <user config dir>/RangerRadio/config.json - ~/.config on Linux,
//     ~/Library/Application Support on macOS, %AppData% on Windows. This is
//     how it is set up on a Mac or a Windows laptop.
//  2. The GlowKitchen glow.conf the workshop Pis already have
//     (~/.config/glowkitchen/glow.conf, or $GLOW_CONF), so a Pi that runs Glow
//     Panel needs no second copy of the broker password.
//  3. Nothing: the app opens on its Settings dialog.
type Config struct {
	Broker   string `json:"broker"`
	Port     string `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`

	// Source says where this came from, for the Settings dialog. Not saved.
	Source string `json:"-"`
}

func settingsPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "rangerradio-config.json"
	}
	return filepath.Join(dir, "RangerRadio", "config.json")
}

func glowConfPath() string {
	if p := os.Getenv("GLOW_CONF"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "glow.conf"
	}
	return filepath.Join(home, ".config", "glowkitchen", "glow.conf")
}

// LoadConfig never fails outright: a missing or incomplete config comes back
// with an error the UI turns into "open Settings", not a dead window.
func LoadConfig() (*Config, error) {
	cfg := &Config{Port: "1883", User: "mqtt"}

	switch raw, err := os.ReadFile(settingsPath()); {
	case err == nil:
		if err := json.Unmarshal(raw, cfg); err != nil {
			return cfg, fmt.Errorf("could not read %s: %w", settingsPath(), err)
		}
		cfg.Source = settingsPath()
	case errors.Is(err, os.ErrNotExist):
		if err := parseGlowConf(glowConfPath(), cfg); err == nil {
			cfg.Source = glowConfPath()
		} else if !errors.Is(err, os.ErrNotExist) {
			return cfg, fmt.Errorf("could not read %s: %w", glowConfPath(), err)
		}
	default:
		return cfg, err
	}

	applyEnv(cfg)
	if cfg.Port == "" {
		cfg.Port = "1883"
	}
	return cfg, cfg.check()
}

func (c *Config) check() error {
	switch {
	case c.Broker == "":
		return errors.New("no broker set - open Settings")
	case c.Password == "":
		return errors.New("no MQTT password set - open Settings")
	}
	return nil
}

// Save writes the Settings dialog's values to Ranger Radio's own file, readable
// only by this user since it holds the broker password.
func (c *Config) Save() error {
	p := settingsPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(c, "", "  ")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		return err
	}
	c.Source = p
	return nil
}

func applyEnv(c *Config) {
	for env, field := range map[string]*string{
		"MQTT_BROKER": &c.Broker, "GLOW_BROKER": &c.Broker,
		"MQTT_PORT": &c.Port, "GLOW_PORT": &c.Port,
		"MQTT_USER": &c.User, "MQTT_PASSWORD": &c.Password,
	} {
		if v := os.Getenv(env); v != "" {
			*field = v
		}
	}
}

var scalarRe = regexp.MustCompile(`^([A-Z_]+)=(.*)$`)

// parseGlowConf reads the four broker settings out of the shell-syntax
// glow.conf and ignores everything else in it.
func parseGlowConf(path string, c *Config) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		m := scalarRe.FindStringSubmatch(strings.TrimSpace(s.Text()))
		if m == nil {
			continue
		}
		v := unquote(m[2])
		switch m[1] {
		case "BROKER":
			c.Broker = v
		case "PORT":
			c.Port = v
		case "MQTT_USER":
			c.User = v
		case "MQTT_PASSWORD":
			c.Password = v
		}
	}
	return s.Err()
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	if i := strings.Index(s, " #"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}
