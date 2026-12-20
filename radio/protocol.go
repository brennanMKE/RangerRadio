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
//	POST /api/lease     LeaseRequest, renews a play lease (see below)
//	GET  /healthz       "ok"
//	GET  /api/images/x  a station picture or the banner (see Station.Image)
//
// A POST answers 200 with the new State, or an error status with ErrorBody.
//
// Several providers may drive the same speakers, each offering different
// stations. They all report the same Volumio state; State.URI lets a panel
// tell which station is playing even when it belongs to another provider.
//
// Speakers. A provider can reach one or more sets of speakers (Info.Outputs;
// Info.Output is the first, its default). Every State says which one it is
// about (State.Output, an Output.ID), and requests may name one (Output in
// PlayRequest, OutputRequest, VolumeRequest); a request that names none acts
// on the default. GET /api/state takes ?output=<id>, and GET /api/events
// sends only the default speakers' state unless asked for ?outputs=all, so a
// panel from before speakers sees what it always did.
//
// Play leases. A Play may ask for a lease (PlayRequest.Lease), so music never
// plays on after whoever started it has gone: a panel that quit, a
// workstation asleep, Home Assistant down. The answer to that Play is a
// PlayResponse carrying the Lease. The holder renews it with POST /api/lease
// every LeaseRenewEvery; each renewal sets it LeaseDuration ahead. In the last
// LeaseFadeWindow with no renewal, the provider lowers the volume once a
// minute by LeaseFadeStepPercent of the level it had when the fade began, and
// when the lease runs out it stops the music and puts that level back. A
// renewal during the fade puts the volume back and carries on.
//
// Whoever touches the music next takes it over and the lease ends: another
// station, a stop or pause, or a volume change during the fade. Renewing an
// ended lease answers 410 Gone. A Play without Lease gets no lease, so music
// plays until someone stops it, as before. Leases live in the provider's
// memory and end if it restarts.
package radio

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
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
	PathLease    = "/api/lease"
	PathHealth   = "/healthz"
	PathImages   = "/api/images/" // + a file name from the provider's images directory

	// TXT record keys a provider advertises.
	TXTURL      = "url"       // http://vega.local:8765
	TXTAPI      = "api"       // APIVersion
	TXTName     = "name"      // "Vega"
	TXTTagline  = "tagline"   // "Fireside Jazz": the provider's taste
	TXTOutput   = "output"    // "Front Speakers"
	TXTOutputID = "output_id" // the default speakers' Output.ID, groups providers by speakers

	// QueryOutput names the speakers for GET /api/state; QueryOutputs=all
	// asks GET /api/events for every set's state.
	QueryOutput  = "output"
	QueryOutputs = "outputs"
	TXTRepo      = "repo"     // https://github.com/brennanMKE/RangerRadio
	TXTReleases  = "releases" // .../releases
)

// Play lease timing, see the package comment.
const (
	LeaseDuration        = 10 * time.Minute
	LeaseRenewEvery      = 3 * time.Minute
	LeaseFadeWindow      = 5 * time.Minute
	LeaseFadeStepPercent = 20
)

// Info describes a provider.
type Info struct {
	Name    string `json:"name"`    // "Vega"
	Tagline string `json:"tagline"` // "Fireside Jazz"
	Version string `json:"version"` // the provider's build
	Repo    string `json:"repo"`
	Output  Output `json:"output"`           // the default speakers, Outputs[0]
	Banner  string `json:"banner,omitempty"` // like Station.Image, for the provider's group heading

	// Outputs is every set of speakers this provider can play to. Empty from
	// providers before 0.5.0: then Output is the only one.
	Outputs []Output `json:"outputs,omitempty"`
}

// AllOutputs is Outputs, or just Output from an older provider.
func (i Info) AllOutputs() []Output {
	if len(i.Outputs) > 0 {
		return i.Outputs
	}
	if i.Output.ID == "" && i.Output.Name == "" {
		return nil
	}
	return []Output{i.Output}
}

// Output is a set of speakers a provider plays to.
type Output struct {
	Name      string `json:"name"`                // "Front Speakers"
	ID        string `json:"id"`                  // stable across providers: the player's host
	MaxVolume int    `json:"maxVolume,omitempty"` // this provider's ceiling for it
}

// Station is one entry in a provider's stations.json.
type Station struct {
	ID          string `json:"id"`   // short, stable and unique across providers; picks the tile image
	Name        string `json:"name"` // "BFF.fm"
	Description string `json:"description"`
	URI         string `json:"uri"` // the stream URL Volumio plays

	// From and Until, both "MM-DD" and inclusive, make a seasonal station: the
	// provider offers it only on days from From through Until, in its local
	// time ("12-01" and "12-31" for December). From after Until wraps the new
	// year ("12-15" to "01-06"). Leave both empty to offer it all year.
	From  string `json:"from,omitempty"`
	Until string `json:"until,omitempty"`

	// Image is set by the provider, not read from stations.json: the path of
	// this station's picture on the provider, with a version so a changed
	// picture gets a new URL ("/api/images/station-bff.jpg?v=1a2b3c4d").
	// Empty when the provider has none; the panel then uses its own.
	Image string `json:"image,omitempty"`
}

// State is the speakers as a whole, not only the radio: if someone is
// AirPlaying, Service says so and Station is empty.
type State struct {
	Output string `json:"output,omitempty"` // which speakers (Output.ID); empty from older providers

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

	// LeaseExpires is when this provider stops the music unless its play
	// lease is renewed (unix seconds), and Fading says the volume is coming
	// down for that. Zero and false when it holds no lease on these speakers.
	LeaseExpires int64 `json:"leaseExpires,omitempty"`
	Fading       bool  `json:"fading,omitempty"`
}

// Same reports whether two states would look identical on the panel, ignoring
// the timestamp, so a provider only pushes a real change.
func (s State) Same(o State) bool {
	s.Updated, o.Updated = 0, 0
	return s == o
}

type PlayRequest struct {
	Station string `json:"station"`
	Output  string `json:"output,omitempty"` // Output.ID; empty means the default
	Lease   bool   `json:"lease,omitempty"`  // ask for a play lease
}

// PlayResponse is the answer to a Play: the new State, plus the Lease when one
// was asked for. A panel that knows nothing of leases reads it as a State.
type PlayResponse struct {
	State
	Lease *Lease `json:"lease,omitempty"`
}

// Lease is a play lease: renew it by ID before Expires (unix seconds).
type Lease struct {
	ID      string `json:"id"`
	Output  string `json:"output"` // Output.ID
	Expires int64  `json:"expires"`
}

// LeaseRequest renews a lease. The answer is the Lease with its new Expires,
// or 410 Gone when it has ended.
type LeaseRequest struct {
	ID string `json:"id"`
}

// OutputRequest is the optional body of pause, resume and stop.
type OutputRequest struct {
	Output string `json:"output,omitempty"`
}

type VolumeRequest struct {
	Volume int    `json:"volume"`
	Output string `json:"output,omitempty"`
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
		if (s.From == "") != (s.Until == "") {
			return nil, fmt.Errorf("station %q: from and until go together", s.ID)
		}
		if s.From != "" {
			if _, err := time.Parse("01-02", s.From); err != nil {
				return nil, fmt.Errorf("station %q: from %q is not MM-DD", s.ID, s.From)
			}
			if _, err := time.Parse("01-02", s.Until); err != nil {
				return nil, fmt.Errorf("station %q: until %q is not MM-DD", s.ID, s.Until)
			}
		}
		if seen[s.ID] {
			return nil, fmt.Errorf("station id %q is used twice", s.ID)
		}
		seen[s.ID] = true
	}
	return list, nil
}

// InSeason reports whether s is offered on the day of t (t's own location).
// A station with no From/Until is always in season.
func (s Station) InSeason(t time.Time) bool {
	if s.From == "" || s.Until == "" {
		return true
	}
	day := t.Format("01-02") // "MM-DD" compares in calendar order
	if s.From <= s.Until {
		return day >= s.From && day <= s.Until
	}
	return day >= s.From || day <= s.Until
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
