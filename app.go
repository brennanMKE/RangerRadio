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
	browsed   bool   // one mDNS browse has finished
	mdnsErr   string // the last browse failure, if any

	images imageCache // provider pictures, see images.go

	update UpdateStatus // see updater.go
	latest ghRelease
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
}

type Status struct {
	Searching bool           `json:"searching"` // no providers yet and the first browse is still running
	Providers []ProviderView `json:"providers"`
	State     *radio.State   `json:"state"`   // the speakers, from the freshest provider
	Playing   string         `json:"playing"` // provider key + "/" + station id, when one of ours is loaded
	Output    string         `json:"output"`  // "Front Speakers"
	Error     string         `json:"error"`
	MDNSError string         `json:"mdnsError"`
	Update    UpdateStatus   `json:"update"`
}

func (a *App) GetStatus() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := Status{Error: a.cfgErr, MDNSError: a.mdnsErr, Update: a.update}
	s.Searching = !a.browsed && len(a.providers) == 0

	for _, p := range a.providers {
		name := p.label()
		s.Providers = append(s.Providers, ProviderView{
			Key: p.key, Name: name, Tagline: p.tagline(), Banner: p.info.Banner, Output: p.info.Output.Name, Address: p.base, Source: p.source,
			Version: p.info.Version, Up: p.up, Error: p.err, Stations: p.stations,
		})
	}
	sort.Slice(s.Providers, func(i, j int) bool { return s.Providers[i].Name < s.Providers[j].Name })

	if p := a.freshest(); p != nil {
		st := *p.state
		s.State = &st
		s.Output = p.info.Output.Name
		if owner, id := a.owner(st.URI); owner != nil {
			s.Playing = owner.key + "/" + id
		}
	}
	return s
}

// freshest is the up provider with the newest state; a provider that can
// reach the speakers beats one that cannot. Caller holds a.mu.
func (a *App) freshest() *provider {
	var best *provider
	for _, p := range a.providers {
		if !p.up || p.state == nil {
			continue
		}
		if best == nil ||
			(p.state.Reachable && !best.state.Reachable) ||
			(p.state.Reachable == best.state.Reachable && p.state.Updated > best.state.Updated) {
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
	st, err := a.postJSON(ctx, base, path, body)
	if err != nil {
		return err
	}
	a.setState(p, st)
	return nil
}

// Play starts a station on the provider that offers it.
func (a *App) Play(providerKey, station string) error {
	a.mu.Lock()
	p := a.providers[providerKey]
	a.mu.Unlock()
	if p == nil {
		return errors.New("that provider has gone away")
	}
	return a.command(p, radio.PathPlay, radio.PlayRequest{Station: station})
}

// target picks the provider for pause, stop and volume: the one whose station
// is playing if it is up, else any provider that is up.
func (a *App) target() (*provider, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if f := a.freshest(); f != nil {
		if o, _ := a.owner(f.state.URI); o != nil && o.up {
			return o, nil
		}
		return f, nil
	}
	for _, p := range a.providers {
		if p.up {
			return p, nil
		}
	}
	return nil, errors.New("no Ranger Radio provider is reachable")
}

func (a *App) simple(path string) error {
	p, err := a.target()
	if err != nil {
		return err
	}
	return a.command(p, path, nil)
}

func (a *App) Pause() error  { return a.simple(radio.PathPause) }
func (a *App) Resume() error { return a.simple(radio.PathResume) }
func (a *App) Stop() error   { return a.simple(radio.PathStop) }

func (a *App) SetVolume(v int) error {
	p, err := a.target()
	if err != nil {
		return err
	}
	return a.command(p, radio.PathVolume, radio.VolumeRequest{Volume: v})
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
	next := &Config{Providers: list}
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
