package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Speakers. A provider plays to one or more sets of speakers. With no
// speakers file, it has one, set by OUTPUT_MODE, VOLUMIO_URL or MPD_ADDR,
// OUTPUT_NAME and MAX_VOLUME, as before 0.5.0. A speakers file lists several:
//
//	[
//	  {"name": "Front Speakers", "mode": "volumio", "url": "http://192.168.1.20"},
//	  {"name": "Back Room", "mode": "mpd", "addr": "backroom.local:6600", "maxVolume": 70}
//	]
//
// The first is the default, for panels and requests that don't pick one. A
// panel shows a speaker picker when the providers it finds reach more than
// one set between them.

type speakerConfig struct {
	Name      string `json:"name"`
	Mode      string `json:"mode"`               // "volumio" (default) or "mpd"
	URL       string `json:"url,omitempty"`      // Volumio's base URL
	Addr      string `json:"addr,omitempty"`     // MPD's host:port
	Password  string `json:"password,omitempty"` // MPD's password, if any
	MaxVolume int    `json:"maxVolume,omitempty"`
}

const defaultSpeakersFile = "/etc/ranger-radio/speakers.json"

// loadSpeakers reads SPEAKERS_FILE (or the default path, if it exists), or
// else makes the one speaker the environment describes.
func loadSpeakers(c config) ([]speakerConfig, error) {
	path := os.Getenv("SPEAKERS_FILE")
	explicit := path != ""
	if !explicit {
		path = defaultSpeakersFile
	}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && !explicit:
		return checkSpeakers([]speakerConfig{c.singleSpeaker()})
	case err != nil:
		return nil, err
	}
	var list []speakerConfig
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for i := range list {
		if list[i].MaxVolume == 0 {
			list[i].MaxVolume = c.MaxVolume
		}
	}
	list, err = checkSpeakers(list)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return list, nil
}

// singleSpeaker is the speaker the environment describes.
func (c config) singleSpeaker() speakerConfig {
	return speakerConfig{Name: c.OutputName, Mode: c.OutputMode, URL: c.VolumioURL, Addr: c.MPDAddr,
		Password: c.MPDPassword, MaxVolume: c.MaxVolume}
}

func checkSpeakers(list []speakerConfig) ([]speakerConfig, error) {
	if len(list) == 0 {
		return nil, errors.New("no speakers listed")
	}
	ids := map[string]string{}
	for i := range list {
		sc := &list[i]
		sc.Mode = strings.ToLower(sc.Mode)
		if sc.Mode == "" {
			sc.Mode = "volumio"
		}
		if strings.TrimSpace(sc.Name) == "" {
			return nil, fmt.Errorf("speaker %d needs a name", i+1)
		}
		switch sc.Mode {
		case "volumio":
			sc.URL = strings.TrimRight(sc.URL, "/")
			if u, err := url.Parse(sc.URL); err != nil || u.Host == "" {
				return nil, fmt.Errorf("%s: url must be Volumio's address, like http://192.168.1.20", sc.Name)
			}
		case "mpd":
			if _, _, err := net.SplitHostPort(sc.Addr); err != nil {
				return nil, fmt.Errorf("%s: addr must be MPD's host:port, got %q", sc.Name, sc.Addr)
			}
		default:
			return nil, fmt.Errorf("%s: mode must be volumio or mpd, got %q", sc.Name, sc.Mode)
		}
		if sc.MaxVolume < 1 || sc.MaxVolume > 100 {
			return nil, fmt.Errorf("%s: maxVolume must be 1-100", sc.Name)
		}
		id := newOutput(*sc).ID()
		if other, dup := ids[id]; dup {
			return nil, fmt.Errorf("%s and %s are both %s", other, sc.Name, id)
		}
		ids[id] = sc.Name
	}
	return list, nil
}

func newOutput(sc speakerConfig) output {
	if sc.Mode == "mpd" {
		return &mpd{addr: sc.Addr, password: sc.Password, timeout: 5 * time.Second}
	}
	return &volumio{base: sc.URL, http: &http.Client{Timeout: 8 * time.Second,
		Transport: &http.Transport{DialContext: dialContext}}}
}
