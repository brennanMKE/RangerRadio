// Package radio is the contract between Ranger Radio (the panel) and
// ranger-radio-provider (the small HTTP service on a workshop Pi that offers a
// few stations and drives the Volumio box behind Front Speakers). Both sides
// import it, so a field renamed here is renamed on both ends at compile time.
//
// Providers are found over mDNS (DNS-SD) as ServiceType. Each one advertises
// TXT records (see the TXT* keys) and serves this API:
//
//	GET  /api/info      Info
//	GET  /api/stations  []Station, this provider's own stations only
//	GET  /api/state     State, Volumio's view of the speakers
//	GET  /api/events    text/event-stream: "data: <State>" on every change
//	POST /api/play      PlayRequest
//	POST /api/pause, /api/resume, /api/stop
//	POST /api/volume    VolumeRequest
//	GET  /healthz       "ok"
//	GET  /api/images/x  a station picture or the banner (see Station.Image)
//
// A POST answers 200 with the new State, or an error status with ErrorBody.
//
// Several providers may drive the same speakers, each offering different
// stations. They all report the same Volumio state; State.URI lets a panel
// tell which station is playing even when it belongs to another provider.
package radio

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	ServiceType = "_rangerradio._tcp"
	DefaultPort = 8765
	APIVersion  = "1"

	PathInfo     = "/api/info"
	PathStations = "/api/stations"
	PathState    = "/api/state"
	PathEvents   = "/api/events"
	PathPlay     = "/api/play"
	PathPause    = "/api/pause"
	PathResume   = "/api/resume"
	PathStop     = "/api/stop"
	PathVolume   = "/api/volume"
	PathHealth   = "/healthz"
	PathImages   = "/api/images/" // + a file name from the provider's images directory

	// TXT record keys a provider advertises.
	TXTURL      = "url"       // http://vega.local:8765
	TXTAPI      = "api"       // APIVersion
	TXTName     = "name"      // "Vega"
	TXTTagline  = "tagline"   // "Fireside Jazz": the provider's taste
	TXTOutput   = "output"    // "Front Speakers"
	TXTOutputID = "output_id" // the Volumio box's address, groups providers by speakers
	TXTRepo     = "repo"      // https://github.com/brennanMKE/RangerRadio
	TXTReleases = "releases"  // .../releases
)

// Info describes a provider.
type Info struct {
	Name    string `json:"name"`    // "Vega"
	Tagline string `json:"tagline"` // "Fireside Jazz"
	Version string `json:"version"` // the provider's build
	Repo    string `json:"repo"`
	Output  Output `json:"output"`
	Banner  string `json:"banner,omitempty"` // like Station.Image, for the provider's group heading
}

// Output is the speakers a provider plays to.
type Output struct {
	Name string `json:"name"` // "Front Speakers"
	ID   string `json:"id"`   // stable across providers: the Volumio address
}

// Station is one entry in a provider's stations.json.
type Station struct {
	ID          string `json:"id"`   // short, stable and unique across providers; picks the tile image
	Name        string `json:"name"` // "BFF.fm"
	Description string `json:"description"`
	URI         string `json:"uri"` // the stream URL Volumio plays

	// Image is set by the provider, not read from stations.json: the path of
	// this station's picture on the provider, with a version so a changed
	// picture gets a new URL ("/api/images/station-bff.jpg?v=1a2b3c4d").
	// Empty when the provider has none; the panel then uses its own.
	Image string `json:"image,omitempty"`
}

// State is the speakers as a whole, not only the radio: if someone is
// AirPlaying, Service says so and Station is empty.
type State struct {
	Status    string `json:"status"`  // "play", "pause" or "stop"
	Service   string `json:"service"` // Volumio's: "webradio", "airplay_emulation", "mpd"...
	Station   string `json:"station"` // Station.ID when one of this provider's is loaded, else ""
	URI       string `json:"uri"`     // what Volumio has loaded, matched against every provider's stations
	Title     string `json:"title"`   // the stream's current song, when it sends one
	Artist    string `json:"artist"`
	Volume    int    `json:"volume"`
	MaxVolume int    `json:"maxVolume"` // the provider's ceiling; the panel's slider stops here
	Reachable bool   `json:"reachable"` // false when the provider cannot reach Volumio
	Error     string `json:"error,omitempty"`
	Updated   int64  `json:"updated"` // unix seconds
}

// Same reports whether two states would look identical on the panel, ignoring
// the timestamp, so a provider only pushes a real change.
func (s State) Same(o State) bool {
	s.Updated, o.Updated = 0, 0
	return s == o
}

type PlayRequest struct {
	Station string `json:"station"`
}

type VolumeRequest struct {
	Volume int `json:"volume"`
}

func (v VolumeRequest) Validate() error {
	if v.Volume < 0 || v.Volume > 100 {
		return fmt.Errorf("volume %d is outside 0-100", v.Volume)
	}
	return nil
}

type ErrorBody struct {
	Error string `json:"error"`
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

// ParseTXT turns DNS-SD TXT strings ("key=value") into a map. A bare key maps
// to "".
func ParseTXT(txt []string) map[string]string {
	m := make(map[string]string, len(txt))
	for _, kv := range txt {
		k, v, _ := strings.Cut(kv, "=")
		if k != "" {
			m[strings.ToLower(k)] = v
		}
	}
	return m
}
