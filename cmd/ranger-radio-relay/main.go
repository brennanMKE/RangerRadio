// ranger-radio-relay runs on vega and is the only thing that talks to the
// Volumio box behind Front Speakers on Ranger Radio's behalf. Panels publish
// commands on radio/cmd; this turns them into Volumio REST calls, and polls
// Volumio so radio/state always says what the speakers are actually doing -
// including when someone AirPlays over the radio.
//
// Pure Go, no cgo: it cross-compiles for the Pi Zero W (linux/arm, GOARM=6)
// from any machine. Configuration is environment only (a systemd
// EnvironmentFile), see envConfig.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"rangerradio/radio"
)

const (
	// pollInterval is how often Volumio is asked what it is doing. Its REST
	// API has no push, and a few seconds is the difference between a panel
	// that feels live and one that feels broken. One small GET on the LAN.
	pollInterval = 2 * time.Second

	// settleDelay is the pause after a command before polling, so the state
	// a panel sees next already reflects the button it pressed.
	settleDelay = 700 * time.Millisecond
)

type config struct {
	Broker, Port, User, Password string
	VolumioURL                   string
	StationsFile                 string
	MaxVolume                    int
}

func envConfig() (config, error) {
	c := config{
		Broker:       os.Getenv("MQTT_BROKER"),
		Port:         envOr("MQTT_PORT", "1883"),
		User:         os.Getenv("MQTT_USER"),
		Password:     os.Getenv("MQTT_PASSWORD"),
		VolumioURL:   envOr("VOLUMIO_URL", "http://frontspeakers.local"),
		StationsFile: envOr("STATIONS_FILE", "/etc/ranger-radio/stations.json"),
		MaxVolume:    80,
	}
	if v := os.Getenv("MAX_VOLUME"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			return c, fmt.Errorf("MAX_VOLUME must be 1-100, got %q", v)
		}
		c.MaxVolume = n
	}
	if c.Broker == "" {
		return c, errors.New("MQTT_BROKER is not set")
	}
	return c, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// volumio is the handful of REST calls the relay needs.
type volumio struct {
	base string
	http *http.Client
}

// volumioState is the subset of /api/v1/getState used here.
type volumioState struct {
	Status  string `json:"status"`
	Service string `json:"service"`
	Title   string `json:"title"`
	Artist  string `json:"artist"`
	URI     string `json:"uri"`
	Volume  int    `json:"volume"`
}

func (v *volumio) getState(ctx context.Context) (volumioState, error) {
	var s volumioState
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, v.base+"/api/v1/getState", nil)
	resp, err := v.http.Do(req)
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return s, fmt.Errorf("getState: HTTP %d", resp.StatusCode)
	}
	return s, json.NewDecoder(resp.Body).Decode(&s)
}

func (v *volumio) command(ctx context.Context, cmd string, extra url.Values) error {
	q := url.Values{"cmd": {cmd}}
	for k, vals := range extra {
		q[k] = vals
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, v.base+"/api/v1/commands/?"+q.Encode(), nil)
	return v.do(req)
}

// replaceAndPlay starts a stream. Volumio plays web radio through MPD, which
// fetches the stream itself: nothing streams through vega.
func (v *volumio) replaceAndPlay(ctx context.Context, s radio.Station) error {
	body, _ := json.Marshal(map[string]any{"item": map[string]string{
		"service": "webradio", "type": "webradio", "title": s.Name, "uri": s.URI,
	}})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, v.base+"/api/v1/replaceAndPlay", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return v.do(req)
}

func (v *volumio) do(req *http.Request) error {
	resp, err := v.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP %d", req.URL.Path, resp.StatusCode)
	}
	return nil
}

type relay struct {
	cfg      config
	vol      *volumio
	stations []radio.Station
	client   mqtt.Client

	mu   sync.Mutex
	last radio.State
	poke chan struct{} // poll now rather than at the next tick
}

func (r *relay) station(id string) (radio.Station, bool) {
	for _, s := range r.stations {
		if s.ID == id {
			return s, true
		}
	}
	return radio.Station{}, false
}

// toState maps Volumio's view onto ours. Station is only set when the loaded
// stream is one of ours, matched on its URI.
func (r *relay) toState(vs volumioState) radio.State {
	st := radio.State{
		Status:    vs.Status,
		Service:   vs.Service,
		Title:     html.UnescapeString(vs.Title),
		Artist:    html.UnescapeString(vs.Artist),
		Volume:    vs.Volume,
		MaxVolume: r.cfg.MaxVolume,
		Reachable: true,
		Updated:   time.Now().Unix(),
	}
	for _, s := range r.stations {
		if vs.URI == s.URI {
			st.Station = s.ID
			// While stopped, Volumio shows the station name as the title;
			// that is not a song.
			if st.Title == s.Name {
				st.Title = ""
			}
			break
		}
	}
	return st
}

func (r *relay) poll(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	vs, err := r.vol.getState(ctx)
	var st radio.State
	if err != nil {
		st = radio.State{Status: "stop", MaxVolume: r.cfg.MaxVolume, Error: "Front Speakers is not answering", Updated: time.Now().Unix()}
	} else {
		st = r.toState(vs)
	}
	r.publishState(st, false)
}

func (r *relay) publishState(st radio.State, force bool) {
	r.mu.Lock()
	changed := !st.Same(r.last)
	if changed || force {
		r.last = st
	}
	r.mu.Unlock()
	if !changed && !force {
		return
	}
	raw, _ := json.Marshal(st)
	r.client.Publish(radio.TopicState, 1, true, raw)
}

func (r *relay) onCommand(_ mqtt.Client, msg mqtt.Message) {
	var c radio.Command
	if err := json.Unmarshal(msg.Payload(), &c); err != nil {
		log.Printf("ignoring a command that is not JSON: %v", err)
		return
	}
	if err := c.Validate(); err != nil {
		log.Printf("ignoring command from %q: %v", c.From, err)
		return
	}
	log.Printf("command from %q: %s %s", c.From, c.Action, c.Station)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.apply(ctx, c); err != nil {
		log.Printf("%s failed: %v", c.Action, err)
		r.mu.Lock()
		st := r.last
		r.mu.Unlock()
		st.Error = fmt.Sprintf("%s failed: %v", c.Action, err)
		st.Updated = time.Now().Unix()
		r.publishState(st, true)
	}
	if c.Action == radio.ActionStatus {
		r.mu.Lock()
		st := r.last
		r.mu.Unlock()
		r.publishState(st, true)
	}
	time.AfterFunc(settleDelay, func() {
		select {
		case r.poke <- struct{}{}:
		default:
		}
	})
}

func (r *relay) apply(ctx context.Context, c radio.Command) error {
	switch c.Action {
	case radio.ActionPlay:
		s, ok := r.station(c.Station)
		if !ok {
			return fmt.Errorf("no station %q", c.Station)
		}
		// Whoever used the speakers last may have left them loud (AirPlay
		// sets the volume from the sender). Never start a station above the
		// ceiling.
		if vs, err := r.vol.getState(ctx); err == nil && vs.Volume > r.cfg.MaxVolume {
			if err := r.setVolume(ctx, r.cfg.MaxVolume); err != nil {
				return err
			}
		}
		return r.vol.replaceAndPlay(ctx, s)
	case radio.ActionPause:
		return r.vol.command(ctx, "pause", nil)
	case radio.ActionResume:
		return r.vol.command(ctx, "play", nil)
	case radio.ActionStop:
		return r.vol.command(ctx, "stop", nil)
	case radio.ActionVolume:
		return r.setVolume(ctx, *c.Volume)
	}
	return nil
}

func (r *relay) setVolume(ctx context.Context, v int) error {
	if v > r.cfg.MaxVolume {
		v = r.cfg.MaxVolume
	}
	return r.vol.command(ctx, "volume", url.Values{"volume": {strconv.Itoa(v)}})
}

func main() {
	log.SetFlags(0) // journald stamps the time
	cfg, err := envConfig()
	if err != nil {
		log.Fatal(err)
	}
	raw, err := os.ReadFile(cfg.StationsFile)
	if err != nil {
		log.Fatal(err)
	}
	stations, err := radio.ParseStations(raw)
	if err != nil {
		log.Fatalf("%s: %v", cfg.StationsFile, err)
	}
	stationsJSON, _ := json.Marshal(stations)

	r := &relay{
		cfg:      cfg,
		vol:      &volumio{base: cfg.VolumioURL, http: &http.Client{Timeout: 8 * time.Second}},
		stations: stations,
		poke:     make(chan struct{}, 1),
	}

	host, _ := os.Hostname()
	opts := mqtt.NewClientOptions().
		AddBroker(fmt.Sprintf("tcp://%s:%s", cfg.Broker, cfg.Port)).
		SetClientID("ranger-radio-relay-"+host).
		SetUsername(cfg.User).
		SetPassword(cfg.Password).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(5*time.Second).
		SetWill(radio.TopicRelay, radio.RelayOffline, 1, true)
	opts.OnConnect = func(c mqtt.Client) {
		c.Publish(radio.TopicRelay, 1, true, radio.RelayOnline)
		c.Publish(radio.TopicStations, 1, true, stationsJSON)
		if tok := c.Subscribe(radio.TopicCmd, 1, r.onCommand); tok.Wait() && tok.Error() != nil {
			log.Printf("subscribe %s: %v", radio.TopicCmd, tok.Error())
		}
		select {
		case r.poke <- struct{}{}:
		default:
		}
		log.Printf("connected to %s:%s; %d stations; Volumio at %s; max volume %d",
			cfg.Broker, cfg.Port, len(stations), cfg.VolumioURL, cfg.MaxVolume)
	}
	opts.OnConnectionLost = func(_ mqtt.Client, err error) { log.Printf("mqtt connection lost: %v", err) }
	r.client = mqtt.NewClient(opts)
	r.client.Connect() // retries in the background until the broker answers

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			// A clean stop says so rather than leaving it to the will.
			r.client.Publish(radio.TopicRelay, 1, true, radio.RelayOffline).WaitTimeout(2 * time.Second)
			r.client.Disconnect(250)
			return
		case <-tick.C:
		case <-r.poke:
		}
		if r.client.IsConnected() {
			r.poll(ctx)
		}
	}
}
