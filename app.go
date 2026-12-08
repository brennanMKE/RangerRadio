package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"sync"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"rangerradio/radio"
)

// The panel is event driven. Providers are found over mDNS (and any listed in
// Settings); each one's event stream pushes the speakers' state here, and
// every change becomes one "status" event to the page. Buttons POST to the
// provider that owns the station, or for pause/stop/volume to the provider
// whose station is playing.
type App struct {
	ctx     context.Context
	cancel  context.CancelFunc
	run     context.Context // lives until shutdown; providers and discovery run under it
	from    string          // this panel's name in the providers' logs
	started time.Time

	mu        sync.Mutex
	cfg       *Config
	cfgErr    string
	providers map[string]*provider
	speaker   string // the speakers picked this session (Output.ID)
	browsed   bool   // one mDNS browse has finished
	mdnsErr   string // the last browse failure, if any

	images imageCache // provider pictures, see images.go

	update UpdateStatus // see updater.go
	latest ghRelease

	lease *heldLease // the play lease this panel renews, see lease.go
}

func NewApp() *App {
	host, _ := os.Hostname()
	return &App{from: "Ranger Radio@" + host, providers: map[string]*provider{}}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.started = time.Now()
	cfg, err := LoadConfig()
	a.mu.Lock()
	a.cfg = cfg
	if err != nil {
		a.cfgErr = err.Error()
		log.Printf("config: %v", err)
	}
	a.mu.Unlock()

	var run context.Context
	run, a.cancel = context.WithCancel(context.Background())
	a.addListed(run)
	if mdnsEnabled() {
		go a.discover(run)
	} else {
		a.mu.Lock()
		a.browsed = true
		a.mu.Unlock()
	}
	a.run = run
	go a.watchUpdates(run)
	go a.keepLease(run)
}

func (a *App) shutdown(context.Context) {
	if a.cancel != nil {
		a.cancel()
	}
}

// addListed starts the providers from Settings and the environment.
func (a *App) addListed(ctx context.Context) {
	a.mu.Lock()
	list := append([]string(nil), a.cfg.Providers...)
	a.mu.Unlock()
	for _, base := range append(list, envProviders()...) {
		if n, err := normalizeProvider(base); err == nil {
			a.addProvider(ctx, "url:"+n, "settings", n, nil)
		}
	}
}

func (a *App) emit() {
	if a.ctx != nil {
		wailsruntime.EventsEmit(a.ctx, "status", a.GetStatus())
	}
}

// --- what the page renders --------------------------------------------------

type ProviderView struct {
	Key      string          `json:"key"`
	Name     string          `json:"name"`
	Tagline  string          `json:"tagline"`
	Banner   string          `json:"banner"` // a /provider/... path, or ""
	Output   string          `json:"output"`
	Address  string          `json:"address"`
	Source   string          `json:"source"`
	Version  string          `json:"version"`
	Up       bool            `json:"up"`
	Error    string          `json:"error"`
	Stations []radio.Station `json:"stations"`
	Reaches  bool            `json:"reaches"` // it can play to the selected speakers
}

// SpeakerView is one set of speakers in the picker.
type SpeakerView struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`  // "play", "pause", "stop", or "" when unknown
	Station string `json:"station"` // the station playing there, by name, when one is
}

type Status struct {
	Searching bool           `json:"searching"` // no providers yet and the first browse is still running
	Providers []ProviderView `json:"providers"`
	Speakers  []SpeakerView  `json:"speakers"` // every set any provider reaches; a picker when more than one
	Speaker   string         `json:"speaker"`  // the selected one's ID
	State     *radio.State   `json:"state"`    // the selected speakers, from the freshest provider
	Playing   string         `json:"playing"`  // provider key + "/" + station id, when one of ours is loaded
	Output    string         `json:"output"`   // the selected speakers' name: "Front Speakers"
	Error     string         `json:"error"`
	MDNSError string         `json:"mdnsError"`
	StopsAt   int64          `json:"stopsAt"` // unix seconds: the selected speakers' music is fading and stops then, 0 if not
	Update    UpdateStatus   `json:"update"`
}

func (a *App) GetStatus() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := Status{Error: a.cfgErr, MDNSError: a.mdnsErr, Update: a.update}
	s.Searching = !a.browsed && len(a.providers) == 0

	speakers := a.speakers()
	sel := a.selected(speakers)
	s.Speaker = sel.ID
	s.Output = sel.Name
	for _, sp := range speakers {
		v := SpeakerView{ID: sp.ID, Name: sp.Name}
		if p := a.freshest(sp.ID); p != nil {
			st := p.states[sp.ID]
			v.Status = st.Status
			if o, id := a.owner(st.URI); o != nil && st.Status != "stop" {
				for _, x := range o.stations {
					if x.ID == id {
						v.Station = x.Name
					}
				}
			}
		}
		s.Speakers = append(s.Speakers, v)
	}

	for _, p := range a.providers {
		s.Providers = append(s.Providers, ProviderView{
			Key: p.key, Name: p.label(), Tagline: p.tagline(), Banner: p.info.Banner, Output: p.info.Output.Name, Address: p.base, Source: p.source,
			Version: p.info.Version, Up: p.up, Error: p.err, Stations: p.stations, Reaches: p.reaches(sel.ID),
		})
	}
	sort.Slice(s.Providers, func(i, j int) bool { return s.Providers[i].Name < s.Providers[j].Name })

	// Only the provider holding a lease reports it, and it may not be the
	// freshest, so look at them all.
	for _, p := range a.providers {
		if st := p.states[sel.ID]; st != nil && st.Fading && st.LeaseExpires > s.StopsAt {
			s.StopsAt = st.LeaseExpires
		}
	}

	if p := a.freshest(sel.ID); p != nil {
		st := *p.states[sel.ID]
		s.State = &st
		if owner, id := a.owner(st.URI); owner != nil {
			s.Playing = owner.key + "/" + id
		}
	}
	return s
}

// reaches reports whether p lists the speakers id. A provider not yet
// connected lists none. Caller holds App.mu.
func (p *provider) reaches(id string) bool {
	for _, o := range p.info.AllOutputs() {
		if o.ID == id {
			return true
		}
	}
	return false
}

// speakers is every set of speakers the providers reach, named by the first
// provider (alphabetically) that lists it, sorted by name. Caller holds a.mu.
func (a *App) speakers() []radio.Output {
	keys := make([]string, 0, len(a.providers))
	for k := range a.providers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	seen := map[string]bool{}
	var out []radio.Output
	for _, k := range keys {
		for _, o := range a.providers[k].info.AllOutputs() {
			if o.ID != "" && !seen[o.ID] {
				seen[o.ID] = true
				out = append(out, o)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// selected is the speakers the controls act on: the one picked, if a
// provider still reaches it, else the one saved in Settings, else the
// default of the first provider. Caller holds a.mu.
func (a *App) selected(speakers []radio.Output) radio.Output {
	find := func(id string) (radio.Output, bool) {
		for _, o := range speakers {
			if id != "" && o.ID == id {
				return o, true
			}
		}
		return radio.Output{}, false
	}
	if o, ok := find(a.speaker); ok {
		return o
	}
	if a.cfg != nil {
		if o, ok := find(a.cfg.Speaker); ok {
			return o
		}
	}
	keys := make([]string, 0, len(a.providers))
	for k := range a.providers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if o, ok := find(a.providers[k].info.Output.ID); ok {
			return o
		}
	}
	if len(speakers) > 0 {
		return speakers[0]
	}
	return radio.Output{}
}

// freshest is the up provider with the newest state for the speakers id; one
// that can reach them beats one that cannot. Caller holds a.mu.
func (a *App) freshest(id string) *provider {
	var best *provider
	for _, p := range a.providers {
		st := p.states[id]
		if !p.up || st == nil {
			continue
		}
		b := (*radio.State)(nil)
		if best != nil {
			b = best.states[id]
		}
		if b == nil || (st.Reachable && !b.Reachable) || (st.Reachable == b.Reachable && st.Updated > b.Updated) {
			best = p
		}
	}
	return best
}

// owner finds the provider and station whose stream is loaded. Caller holds a.mu.
func (a *App) owner(uri string) (*provider, string) {
	if uri == "" {
		return nil, ""
	}
	for _, p := range a.providers {
		for _, s := range p.stations {
			if s.URI == uri {
				return p, s.ID
			}
		}
	}
	return nil, ""
}

// --- bound to the frontend ---------------------------------------------------

// command posts to a provider and applies the state it answers with, so the
// page updates without waiting for the event stream.
func (a *App) command(p *provider, path string, body any) error {
	a.mu.Lock()
	base := p.base
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	st, l, err := a.postJSON(ctx, base, path, body)
	if err != nil {
		return err
	}
	if path == radio.PathPlay {
		a.holdLease(p, l)
	}
	a.setState(p, st)
	return nil
}

// SelectSpeaker picks the speakers the controls and tiles act on, and
// remembers the choice.
func (a *App) SelectSpeaker(id string) error {
	a.mu.Lock()
	if _, ok := func() (radio.Output, bool) {
		for _, o := range a.speakers() {
			if o.ID == id {
				return o, true
			}
		}
		return radio.Output{}, false
	}(); !ok {
		a.mu.Unlock()
		return errors.New("those speakers aren't available")
	}
	a.speaker = id
	next := *a.cfg
	next.Speaker = id
	a.cfg = &next
	a.mu.Unlock()
	if err := next.Save(); err != nil {
		log.Printf("could not save the speaker choice: %v", err)
	}
	a.emit()
	return nil
}

// Play starts a station on the selected speakers, through the provider that
// offers it.
func (a *App) Play(providerKey, station string) error {
	a.mu.Lock()
	p := a.providers[providerKey]
	sel := a.selected(a.speakers())
	ok := p != nil && p.reaches(sel.ID)
	a.mu.Unlock()
	if p == nil {
		return errors.New("that provider has gone away")
	}
	if !ok {
		return fmt.Errorf("%s can't play to %s", p.label(), sel.Name)
	}
	return a.command(p, radio.PathPlay, radio.PlayRequest{Station: station, Output: sel.ID, Lease: true})
}

// target picks the provider for pause, stop and volume on the selected
// speakers: the one whose station is playing there if it is up and reaches
// them, else the one with the freshest state for them, else any that reaches
// them.
func (a *App) target() (*provider, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	id := a.selected(a.speakers()).ID
	if f := a.freshest(id); f != nil {
		if o, _ := a.owner(f.states[id].URI); o != nil && o.up && o.reaches(id) {
			return o, id, nil
		}
		return f, id, nil
	}
	for _, p := range a.providers {
		if p.up && p.reaches(id) {
			return p, id, nil
		}
	}
	return nil, "", errors.New("no Ranger Radio provider can reach these speakers")
}

func (a *App) simple(path string) error {
	p, id, err := a.target()
	if err != nil {
		return err
	}
	return a.command(p, path, radio.OutputRequest{Output: id})
}

func (a *App) Pause() error  { return a.simple(radio.PathPause) }
func (a *App) Resume() error { return a.simple(radio.PathResume) }
func (a *App) Stop() error   { return a.simple(radio.PathStop) }

func (a *App) SetVolume(v int) error {
	p, id, err := a.target()
	if err != nil {
		return err
	}
	return a.command(p, radio.PathVolume, radio.VolumeRequest{Volume: v, Output: id})
}

// Refresh browses for providers again now, rather than at the next interval.
func (a *App) Refresh() {
	if a.run != nil && mdnsEnabled() {
		go func() {
			a.browseOnce(a.run)
			a.emit()
		}()
	}
}

// Settings is what the Settings dialog shows.
type Settings struct {
	Providers string `json:"providers"` // one per line
	Path      string `json:"path"`
}

func (a *App) GetSettings() Settings {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := Settings{Path: settingsPath()}
	for i, p := range a.cfg.Providers {
		if i > 0 {
			s.Providers += "\n"
		}
		s.Providers += p
	}
	return s
}

// SaveSettings stores the listed providers and starts watching them; ones
// removed from the list are dropped.
func (a *App) SaveSettings(providers string) error {
	list, err := parseProviderList(providers)
	if err != nil {
		return err
	}
	a.mu.Lock()
	next := &Config{Providers: list, Speaker: a.cfg.Speaker}
	a.mu.Unlock()
	if err := next.Save(); err != nil {
		return fmt.Errorf("could not save: %w", err)
	}
	keep := map[string]bool{}
	for _, b := range append(list, envProviders()...) {
		keep["url:"+b] = true
	}
	a.mu.Lock()
	a.cfg, a.cfgErr = next, ""
	for k, p := range a.providers {
		if p.source == "settings" && !keep[k] {
			p.cancel()
			delete(a.providers, k)
		}
	}
	a.mu.Unlock()
	a.addListed(a.run)
	a.emit()
	return nil
}
