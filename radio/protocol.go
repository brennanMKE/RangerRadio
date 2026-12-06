// Package radio is the MQTT contract between Ranger Radio (the panel on the
// workstation Pis) and ranger-radio-relay (the service on vega that drives the
// Volumio box behind Front Speakers). Both sides import it, so a field renamed
// here is renamed on both ends at compile time.
//
// Topics:
//
//	radio/cmd       panel -> relay   Command JSON, never retained
//	radio/state     relay -> panels  State JSON, retained
//	radio/stations  relay -> panels  []Station JSON, retained
//	radio/relay     relay -> panels  "online" / "offline", retained (the
//	                                 relay's MQTT will message sets "offline")
//
// The relay owns the station list. Panels show whatever it publishes, so adding
// a station is an edit to vega's stations.json, not a new panel build.
package radio

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	TopicCmd      = "radio/cmd"
	TopicState    = "radio/state"
	TopicStations = "radio/stations"
	TopicRelay    = "radio/relay"

	RelayOnline  = "online"
	RelayOffline = "offline"
)

// Actions a Command can carry.
const (
	ActionPlay   = "play"   // start Station from the top
	ActionPause  = "pause"  // pause whatever is playing
	ActionResume = "resume" // resume after a pause
	ActionStop   = "stop"   // stop whatever is playing
	ActionVolume = "volume" // set Volume, 0-100
	ActionStatus = "status" // ask the relay to republish State; changes nothing
)

// Command is what the panel publishes on radio/cmd.
type Command struct {
	Action  string `json:"action"`
	Station string `json:"station,omitempty"` // Station.ID, for play
	Volume  *int   `json:"volume,omitempty"`  // for volume
	From    string `json:"from,omitempty"`    // which panel sent it, for the relay's log
}

// Validate rejects a command the relay must not act on.
func (c Command) Validate() error {
	switch c.Action {
	case ActionPause, ActionResume, ActionStop, ActionStatus:
		return nil
	case ActionPlay:
		if strings.TrimSpace(c.Station) == "" {
			return fmt.Errorf("play needs a station")
		}
		return nil
	case ActionVolume:
		if c.Volume == nil {
			return fmt.Errorf("volume needs a value")
		}
		if *c.Volume < 0 || *c.Volume > 100 {
			return fmt.Errorf("volume %d is outside 0-100", *c.Volume)
		}
		return nil
	}
	return fmt.Errorf("unknown action %q", c.Action)
}

// Station is one entry in the relay's stations.json.
type Station struct {
	ID          string `json:"id"`   // short and stable: "bff"; also picks the panel's tile image
	Name        string `json:"name"` // "BFF.fm"
	Description string `json:"description"`
	URI         string `json:"uri"` // the stream URL Volumio plays
}

// State is what the relay publishes on radio/state. It describes the Volumio
// box as a whole, not only the radio: if someone is AirPlaying, Service says
// so and Station is empty, and the panel shows that rather than pretending.
type State struct {
	Status    string `json:"status"`  // "play", "pause" or "stop"
	Service   string `json:"service"` // Volumio's: "webradio", "airplay_emulation", "mpd"...
	Station   string `json:"station"` // Station.ID when one of ours is loaded, else ""
	Title     string `json:"title"`   // the stream's current song, when it sends one
	Artist    string `json:"artist"`
	Volume    int    `json:"volume"`
	MaxVolume int    `json:"maxVolume"` // the relay's ceiling; the panel's slider stops here
	Reachable bool   `json:"reachable"` // false when the relay cannot reach Volumio
	Error     string `json:"error,omitempty"`
	Updated   int64  `json:"updated"` // unix seconds
}

// Same reports whether two states would look identical on the panel, ignoring
// the timestamp, so the relay only republishes on a real change.
func (s State) Same(o State) bool {
	s.Updated, o.Updated = 0, 0
	return s == o
}

// ParseStations reads stations.json and rejects duplicates and blanks, which
// would otherwise show up as two tiles that play the same thing.
func ParseStations(raw []byte) ([]Station, error) {
	var list []Station
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i, s := range list {
		if s.ID == "" || s.Name == "" || s.URI == "" {
			return nil, fmt.Errorf("station %d needs id, name and uri", i+1)
		}
		if !strings.HasPrefix(s.URI, "http://") && !strings.HasPrefix(s.URI, "https://") {
			return nil, fmt.Errorf("station %q: uri must be http(s)", s.ID)
		}
		if seen[s.ID] {
			return nil, fmt.Errorf("station id %q is used twice", s.ID)
		}
		seen[s.ID] = true
	}
	return list, nil
}
