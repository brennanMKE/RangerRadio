// ranger-radio-provider runs on a workshop Pi (vega, rigel, bellatrix...) and
// offers a few stations to Ranger Radio panels over HTTP. It is the only thing
// that talks to the Volumio box behind Front Speakers on their behalf: it
// turns panel requests into Volumio REST calls, and polls Volumio so its state
// always says what the speakers are actually doing - including when someone
// AirPlays over the radio.
//
// Panels find providers over mDNS as radio.ServiceType. The Pi's avahi service
// file advertises it (see deploy/ranger-radio.service.xml); this binary only
// serves the API in package radio.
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
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"rangerradio/radio"
)

// version is stamped at build time: -ldflags "-X main.version=0.2.0".
var version = "dev"

const (
	repoURL = "https://github.com/brennanMKE/RangerRadio"

	// pollInterval is how often Volumio is asked what it is doing. Its REST
	// API has no push, and a few seconds is the difference between a panel
	// that feels live and one that feels broken. One small GET on the LAN.
	pollInterval = 2 * time.Second

	// settleDelay is the pause after a command before polling again, so the
	// state pushed next already reflects the button that was pressed.
	settleDelay = 700 * time.Millisecond

	// keepalive is how often an idle event stream gets a comment line, so a
	// panel notices a dead provider and proxies do not time the stream out.
	keepalive = 15 * time.Second
)

type config struct {
	Listen       string
	Name         string
	Tagline      string
	OutputMode   string // "volumio" (default) or "mpd"
	VolumioURL   string
	MPDAddr      string // host:port, for OUTPUT_MODE=mpd
	MPDPassword  string
	OutputName   string
	StationsFile string
	ImagesDir    string
	MaxVolume    int
	Speakers     []speakerConfig // from loadSpeakers; empty means the one above
}

func envConfig() (config, error) {
	c := config{
		Listen:       envOr("LISTEN", fmt.Sprintf(":%d", radio.DefaultPort)),
		Name:         os.Getenv("NAME"),
		Tagline:      os.Getenv("TAGLINE"),
		OutputMode:   strings.ToLower(envOr("OUTPUT_MODE", "volumio")),
		VolumioURL:   strings.TrimRight(envOr("VOLUMIO_URL", "http://frontspeakers.local"), "/"),
		MPDAddr:      envOr("MPD_ADDR", "localhost:6600"),
		MPDPassword:  os.Getenv("MPD_PASSWORD"),
		OutputName:   envOr("OUTPUT_NAME", "Front Speakers"),
		StationsFile: envOr("STATIONS_FILE", "/etc/ranger-radio/stations.json"),
		ImagesDir:    envOr("IMAGES_DIR", "/etc/ranger-radio/images"),
		MaxVolume:    80,
	}
	if c.Name == "" {
		c.Name = properName(hostname())
	}
	if v := os.Getenv("MAX_VOLUME"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			return c, fmt.Errorf("MAX_VOLUME must be 1-100, got %q", v)
		}
		c.MaxVolume = n
	}
	switch c.OutputMode {
	case "volumio":
		if _, err := url.Parse(c.VolumioURL); err != nil {
			return c, fmt.Errorf("VOLUMIO_URL: %w", err)
		}
	case "mpd":
		if _, _, err := net.SplitHostPort(c.MPDAddr); err != nil {
			return c, fmt.Errorf("MPD_ADDR must be host:port, got %q", c.MPDAddr)
		}
	default:
		return c, fmt.Errorf("OUTPUT_MODE must be volumio or mpd, got %q", c.OutputMode)
	}
	sp, err := loadSpeakers(c)
	if err != nil {
		return c, err
	}
	c.Speakers = sp
	return c, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func hostname() string {
	h, _ := os.Hostname()
	h, _, _ = strings.Cut(h, ".")
	return h
}

// properName turns a host name into the name shown in the app: "vega" is
// typed on the command line, "Vega" is what people read.
func properName(h string) string {
	if h == "" {
		return "Ranger Radio"
	}
	return strings.ToUpper(h[:1]) + h[1:]
}

// outputID identifies the speakers across providers. Every provider driving
// the same Volumio box reports the same id, so a panel can tell they share
// one set of speakers.
func outputID(volumioURL string) string {
	if u, err := url.Parse(volumioURL); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return volumioURL
}

// --- outputs ----------------------------------------------------------------
//
// An output is what actually plays the stream: a Volumio box (volumio, below)
// or a plain MPD server (mpd.go). Either way the player fetches the stream
// itself; nothing streams through the provider.

type output interface {
	// State reports what the player is doing.
	State(ctx context.Context) (playerState, error)
	// Play replaces whatever is playing with the station's stream.
	Play(ctx context.Context, s radio.Station) error
	Pause(ctx context.Context) error
	Resume(ctx context.Context) error
	Stop(ctx context.Context) error
	// SetVolume sets 0-100; the caller has already applied MAX_VOLUME.
	SetVolume(ctx context.Context, v int) error
	// ID is the same for every provider driving the same player (its host).
	ID() string
	// Where says where it is, for the startup log.
	Where() string
}

// --- Volumio ----------------------------------------------------------------

// volumio is the handful of REST calls the provider needs.
type volumio struct {
	base string
	http *http.Client
}

// playerState is what an output reports. Its fields and JSON names are the
// subset of Volumio's /api/v1/getState used here.
type playerState struct {
	Status  string `json:"status"`
	Service string `json:"service"`
	Title   string `json:"title"`
	Artist  string `json:"artist"`
	URI     string `json:"uri"`
	Volume  int    `json:"volume"`
}

func (v *volumio) getState(ctx context.Context) (playerState, error) {
	var s playerState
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
// fetches the stream itself: nothing streams through the provider.
func (v *volumio) replaceAndPlay(ctx context.Context, s radio.Station) error {
	body, _ := json.Marshal(map[string]any{"item": map[string]string{
		"service": "webradio", "type": "webradio", "title": s.Name, "uri": s.URI,
	}})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, v.base+"/api/v1/replaceAndPlay", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return v.do(req)
}

func (v *volumio) State(ctx context.Context) (playerState, error)  { return v.getState(ctx) }
func (v *volumio) Play(ctx context.Context, s radio.Station) error { return v.replaceAndPlay(ctx, s) }
func (v *volumio) Pause(ctx context.Context) error                 { return v.command(ctx, "pause", nil) }
func (v *volumio) Resume(ctx context.Context) error                { return v.command(ctx, "play", nil) }
func (v *volumio) Stop(ctx context.Context) error                  { return v.command(ctx, "stop", nil) }
func (v *volumio) SetVolume(ctx context.Context, n int) error {
	return v.command(ctx, "volume", url.Values{"volume": {strconv.Itoa(n)}})
}
func (v *volumio) ID() string    { return outputID(v.base) }
func (v *volumio) Where() string { return "Volumio at " + v.base }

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

// --- provider ---------------------------------------------------------------

// speaker is one set of speakers this provider can play to, with the state
// last read from its player.
type speaker struct {
	name      string
	id        string // radio.Output.ID: the player's host
	maxVolume int
	out       output
	cmdMu     sync.Mutex // one command at a time to this player

	// guarded by provider.mu
	last    radio.State
	hasLast bool
	lastErr string // the last poll error, for the log
	lease   *lease // see lease.go
}

func (sp *speaker) output() radio.Output {
	return radio.Output{Name: sp.name, ID: sp.id, MaxVolume: sp.maxVolume}
}

// subscriber is one event stream. pending holds the newest state of each
// speaker not yet written, so a slow reader skips intermediate states but
// never loses one speaker's latest to another's.
type subscriber struct {
	all     bool // every speaker, or only the default
	pending map[string]radio.State
	order   []string
	notify  chan struct{}
}

type provider struct {
	cfg      config
	speakers []*speaker // [0] is the default
	stations []radio.Station

	mu   sync.Mutex
	subs map[*subscriber]struct{}

	poke chan struct{} // poll now rather than at the next tick
	now  func() time.Time
}

func newProvider(cfg config, stations []radio.Station) *provider {
	p := &provider{
		cfg:      cfg,
		stations: stations,
		subs:     map[*subscriber]struct{}{},
		poke:     make(chan struct{}, 1),
		now:      time.Now,
	}
	list := cfg.Speakers
	if len(list) == 0 {
		list = []speakerConfig{cfg.singleSpeaker()}
	}
	for _, sc := range list {
		out := newOutput(sc)
		p.speakers = append(p.speakers, &speaker{name: sc.Name, id: out.ID(), maxVolume: sc.MaxVolume, out: out})
	}
	return p
}

// station finds an in-season station by id: one out of season can't be played.
func (p *provider) station(id string) (radio.Station, bool) {
	for _, s := range p.stations {
		if s.ID == id && s.InSeason(p.now()) {
			return s, true
		}
	}
	return radio.Station{}, false
}

// speaker finds a set of speakers by Output.ID; "" is the default.
func (p *provider) speaker(id string) (*speaker, error) {
	if id == "" {
		return p.speakers[0], nil
	}
	for _, sp := range p.speakers {
		if sp.id == id {
			return sp, nil
		}
	}
	return nil, errBadRequest{fmt.Sprintf("%s can't reach the speakers %q", p.cfg.Name, id)}
}

// toState maps a player's view onto ours. Station is only set when the loaded
// stream is one of this provider's, matched on its URI; URI is always set so
// a panel can match it against other providers' stations.
func (p *provider) toState(sp *speaker, vs playerState) radio.State {
	st := radio.State{
		Output:    sp.id,
		Status:    vs.Status,
		Service:   vs.Service,
		URI:       vs.URI,
		Title:     html.UnescapeString(vs.Title),
		Artist:    html.UnescapeString(vs.Artist),
		Volume:    vs.Volume,
		MaxVolume: sp.maxVolume,
		Reachable: true,
		Updated:   time.Now().Unix(),
	}
	for _, s := range p.stations {
		if vs.URI == s.URI {
			st.Station = s.ID
			break
		}
	}
	return st
}

// pollAll reads every player at once.
func (p *provider) pollAll(ctx context.Context) {
	var wg sync.WaitGroup
	for _, sp := range p.speakers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.poll(ctx, sp)
		}()
	}
	wg.Wait()
}

func (p *provider) poll(ctx context.Context, sp *speaker) radio.State {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	vs, err := sp.out.State(ctx)
	var st radio.State
	if err != nil {
		st = radio.State{Output: sp.id, Status: "stop", MaxVolume: sp.maxVolume, Error: sp.name + " is not answering", Updated: time.Now().Unix()}
	} else {
		st = p.toState(sp, vs)
	}
	// Log when a player stops or starts answering, with the reason, once.
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	p.mu.Lock()
	logIt := msg != sp.lastErr
	sp.lastErr = msg
	p.mu.Unlock()
	if logIt && msg != "" {
		log.Printf("%s is not answering (%s): %s", sp.name, sp.out.Where(), msg)
	} else if logIt {
		log.Printf("%s is answering again (%s)", sp.name, sp.out.Where())
	}
	return p.setState(sp, st)
}

// setState adds the lease to st, records it and queues it for every event
// stream that wants this speaker, if it changed. It returns st as recorded.
func (p *provider) setState(sp *speaker, st radio.State) radio.State {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.leaseFields(sp, &st)
	if sp.hasLast && st.Same(sp.last) {
		return st
	}
	sp.last, sp.hasLast = st, true
	def := sp == p.speakers[0]
	for s := range p.subs {
		if s.all || def {
			s.queue(st)
		}
	}
	return st
}

func (s *subscriber) queue(st radio.State) { // caller holds provider.mu
	if _, ok := s.pending[st.Output]; !ok {
		s.order = append(s.order, st.Output)
	}
	s.pending[st.Output] = st
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (p *provider) current(ctx context.Context, sp *speaker) radio.State {
	p.mu.Lock()
	st, ok := sp.last, sp.hasLast
	p.mu.Unlock()
	if !ok {
		return p.poll(ctx, sp)
	}
	return st
}

func (p *provider) subscribe(all bool) *subscriber {
	s := &subscriber{all: all, pending: map[string]radio.State{}, notify: make(chan struct{}, 1)}
	p.mu.Lock()
	p.subs[s] = struct{}{}
	p.mu.Unlock()
	return s
}

func (p *provider) unsubscribe(s *subscriber) {
	p.mu.Lock()
	delete(p.subs, s)
	p.mu.Unlock()
}

// take returns the states waiting for s, oldest speaker first.
func (p *provider) take(s *subscriber) []radio.State {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]radio.State, 0, len(s.order))
	for _, id := range s.order {
		out = append(out, s.pending[id])
	}
	s.order, s.pending = s.order[:0], map[string]radio.State{}
	return out
}

func (p *provider) pokeSoon() {
	time.AfterFunc(settleDelay, func() {
		select {
		case p.poke <- struct{}{}:
		default:
		}
	})
}

// errBadRequest marks a request error (4xx) as opposed to a player failure.
type errBadRequest struct{ msg string }

func (e errBadRequest) Error() string { return e.msg }

func (p *provider) play(ctx context.Context, sp *speaker, id string, wantLease bool) (*radio.Lease, error) {
	s, ok := p.station(id)
	if !ok {
		return nil, errBadRequest{fmt.Sprintf("%s has no station %q", p.cfg.Name, id)}
	}
	// Whoever used the speakers last may have left them loud (AirPlay sets
	// the volume from the sender). Never start a station above the ceiling.
	if vs, err := sp.out.State(ctx); err == nil && vs.Volume > sp.maxVolume {
		if err := p.setVolume(ctx, sp, sp.maxVolume); err != nil {
			return nil, err
		}
	}
	if err := sp.out.Play(ctx, s); err != nil {
		return nil, err
	}
	return p.grant(sp, s.URI, wantLease), nil
}

func (p *provider) setVolume(ctx context.Context, sp *speaker, v int) error {
	if v > sp.maxVolume {
		v = sp.maxVolume
	}
	return sp.out.SetVolume(ctx, v)
}

// --- HTTP -------------------------------------------------------------------

func (p *provider) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+radio.PathHealth, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("GET "+radio.PathInfo, func(w http.ResponseWriter, _ *http.Request) {
		info := radio.Info{
			Name: p.cfg.Name, Tagline: p.cfg.Tagline, Version: version, Repo: repoURL,
			Banner: p.imageURL("banner"),
			Output: p.speakers[0].output(),
		}
		for _, sp := range p.speakers {
			info.Outputs = append(info.Outputs, sp.output())
		}
		writeJSON(w, http.StatusOK, info)
	})
	mux.HandleFunc("GET "+radio.PathStations, func(w http.ResponseWriter, _ *http.Request) {
		list := make([]radio.Station, 0, len(p.stations))
		now := p.now()
		for _, s := range p.stations {
			if !s.InSeason(now) {
				continue // seasonal, and not its season today
			}
			s.Image = p.imageURL("station-" + s.ID)
			list = append(list, s)
		}
		writeJSON(w, http.StatusOK, list)
	})
	mux.HandleFunc("GET "+radio.PathImages+"{name}", p.image)
	mux.HandleFunc("GET "+radio.PathState, func(w http.ResponseWriter, r *http.Request) {
		sp, err := p.speaker(r.URL.Query().Get(radio.QueryOutput))
		if err != nil {
			writeJSON(w, http.StatusNotFound, radio.ErrorBody{Error: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, p.current(r.Context(), sp))
	})
	mux.HandleFunc("GET "+radio.PathEvents, p.events)

	mux.HandleFunc("POST "+radio.PathPlay, p.command("play", func(ctx context.Context, body []byte) (*speaker, *radio.Lease, error) {
		var req radio.PlayRequest
		if err := json.Unmarshal(body, &req); err != nil || strings.TrimSpace(req.Station) == "" {
			return nil, nil, errBadRequest{`play needs {"station":"<id>"}`}
		}
		sp, err := p.speaker(req.Output)
		if err != nil {
			return nil, nil, err
		}
		var l *radio.Lease
		err = p.locked(sp, func() (err error) {
			l, err = p.play(ctx, sp, req.Station, req.Lease)
			return err
		})
		return sp, l, err
	}))
	mux.HandleFunc("POST "+radio.PathLease, func(w http.ResponseWriter, r *http.Request) {
		var req radio.LeaseRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.ID == "" {
			writeJSON(w, http.StatusBadRequest, radio.ErrorBody{Error: `lease needs {"id":"<lease id>"}`})
			return
		}
		l, ok := p.renew(req.ID)
		if !ok {
			log.Printf("lease from %s: %s has ended", clientName(r), short(req.ID))
			writeJSON(w, http.StatusGone, radio.ErrorBody{Error: "that lease has ended"})
			return
		}
		p.pokeSoon()
		writeJSON(w, http.StatusOK, l)
	})
	simple := func(name string, run func(output, context.Context) error) {
		mux.HandleFunc("POST /api/"+name, p.command(name, func(ctx context.Context, body []byte) (*speaker, *radio.Lease, error) {
			var req radio.OutputRequest
			if len(strings.TrimSpace(string(body))) > 0 {
				if err := json.Unmarshal(body, &req); err != nil {
					return nil, nil, errBadRequest{name + ` takes an optional {"output":"<id>"}`}
				}
			}
			sp, err := p.speaker(req.Output)
			if err != nil {
				return nil, nil, err
			}
			return sp, nil, p.locked(sp, func() error { return run(sp.out, ctx) })
		}))
	}
	simple("pause", output.Pause)
	simple("resume", output.Resume)
	simple("stop", output.Stop)
	mux.HandleFunc("POST "+radio.PathVolume, p.command("volume", func(ctx context.Context, body []byte) (*speaker, *radio.Lease, error) {
		var req radio.VolumeRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return nil, nil, errBadRequest{`volume needs {"volume":<0-100>}`}
		}
		if err := req.Validate(); err != nil {
			return nil, nil, errBadRequest{err.Error()}
		}
		sp, err := p.speaker(req.Output)
		if err != nil {
			return nil, nil, err
		}
		return sp, nil, p.locked(sp, func() error { return p.setVolume(ctx, sp, req.Volume) })
	}))
	return mux
}

func (p *provider) locked(sp *speaker, run func() error) error {
	sp.cmdMu.Lock()
	defer sp.cmdMu.Unlock()
	return run()
}

// command wraps one action: run it against a player, then answer with the
// state that follows it, and poll again shortly so the event streams catch
// what the player settles on. A Play that granted a lease answers with a
// radio.PlayResponse, which reads as the State to a panel that didn't ask.
func (p *provider) command(name string, run func(context.Context, []byte) (*speaker, *radio.Lease, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()

		sp, l, err := run(ctx, body)

		log.Printf("%s from %s: %s%s", name, clientName(r), strings.TrimSpace(string(body)), errSuffix(err))
		var bad errBadRequest
		switch {
		case errors.As(err, &bad):
			writeJSON(w, http.StatusBadRequest, radio.ErrorBody{Error: bad.msg})
			return
		case err != nil:
			writeJSON(w, http.StatusBadGateway, radio.ErrorBody{Error: fmt.Sprintf("%s failed: %v", name, err)})
			p.pokeSoon()
			return
		}
		st := p.poll(ctx, sp)
		p.pokeSoon()
		if l != nil {
			writeJSON(w, http.StatusOK, radio.PlayResponse{State: st, Lease: l})
			return
		}
		writeJSON(w, http.StatusOK, st)
	}
}

func clientName(r *http.Request) string {
	if ua := r.Header.Get("X-Ranger-Radio-Panel"); ua != "" {
		return ua
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return host
}

func errSuffix(err error) string {
	if err == nil {
		return ""
	}
	return " -> " + err.Error()
}

// events is a Server-Sent Events stream: the current state at once, then each
// change, with a comment line as a keepalive. It carries the default
// speakers only, unless ?outputs=all asks for every set.
func (p *provider) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")

	all := r.URL.Query().Get(radio.QueryOutputs) == "all"
	s := p.subscribe(all)
	defer p.unsubscribe(s)

	send := func(st radio.State) error {
		raw, _ := json.Marshal(st)
		if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
			return err
		}
		fl.Flush()
		return nil
	}
	first := p.speakers[:1]
	if all {
		first = p.speakers
	}
	for _, sp := range first {
		if send(p.current(r.Context(), sp)) != nil {
			return
		}
	}
	tick := time.NewTicker(keepalive)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.notify:
			for _, st := range p.take(s) {
				if send(st) != nil {
					return
				}
			}
		case <-tick.C:
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return
			}
			fl.Flush()
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// --- images -----------------------------------------------------------------
//
// Pictures live in IMAGES_DIR as station-<id>.jpg (or .png) and banner.jpg.
// They are looked up per request rather than at startup, so dropping a file
// in place is enough: the next panel to connect shows it.

var imageName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*\.(jpg|png)$`)

// findImage returns the file for a base name ("station-bff"), trying .jpg
// then .png.
func (p *provider) findImage(base string) (string, os.FileInfo) {
	for _, ext := range []string{".jpg", ".png"} {
		path := filepath.Join(p.cfg.ImagesDir, base+ext)
		if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
			return path, fi
		}
	}
	return "", nil
}

// imageURL is the versioned URL of a picture, or "" when there is none. The
// version is the file's size and time, which changes whenever it is replaced.
func (p *provider) imageURL(base string) string {
	path, fi := p.findImage(base)
	if path == "" {
		return ""
	}
	v := strconv.FormatInt(fi.ModTime().Unix()^fi.Size(), 36)
	return radio.PathImages + filepath.Base(path) + "?v=" + v
}

func (p *provider) image(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !imageName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(p.cfg.ImagesDir, name)
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	// The URL carries the version, so a copy can be kept for a long time.
	if r.URL.Query().Get("v") != "" {
		w.Header().Set("Cache-Control", "public, max-age=604800, immutable")
	}
	http.ServeFile(w, r, path)
}

// --- main -------------------------------------------------------------------

func (p *provider) run(ctx context.Context) {
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	p.pollAll(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-p.poke:
		}
		p.pollAll(ctx)
		for _, sp := range p.speakers {
			p.tend(ctx, sp)
		}
	}
}

func main() {
	log.SetFlags(0) // journald stamps the time
	if len(os.Args) > 1 && (os.Args[1] == "-version" || os.Args[1] == "--version") {
		fmt.Println(version)
		return
	}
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

	p := newProvider(cfg, stations)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go p.run(ctx)

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           p.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		srv.Shutdown(shut)
	}()
	var where []string
	for _, sp := range p.speakers {
		where = append(where, fmt.Sprintf("%s through %s (max %d)", sp.name, sp.out.Where(), sp.maxVolume))
	}
	log.Printf("%s %s: %d stations on %s; %s; images from %s",
		cfg.Name, version, len(stations), cfg.Listen, strings.Join(where, "; "), cfg.ImagesDir)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
