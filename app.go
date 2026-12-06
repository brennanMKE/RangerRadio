package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"rangerradio/radio"
)

// The panel is event driven. The relay on vega publishes the station list and
// the speakers' state (both retained, so a panel that starts up sees them at
// once), the broker pushes them here, and this pushes one "status" event to
// the page. Buttons publish a Command on radio/cmd. There is no polling.
type App struct {
	ctx  context.Context
	from string // this panel's name in the relay's log

	mu       sync.Mutex
	cfg      *Config
	cfgErr   string
	client   mqtt.Client
	stations []radio.Station
	state    *radio.State
	relay    string // radio.RelayOnline / RelayOffline / "" (never heard)
}

func NewApp() *App {
	host, _ := os.Hostname()
	return &App{from: "ranger-radio@" + host}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	cfg, err := LoadConfig()
	a.mu.Lock()
	a.cfg = cfg
	if err != nil {
		a.cfgErr = err.Error()
		log.Printf("config: %v", err)
	}
	a.mu.Unlock()
	if err == nil {
		a.connect(cfg)
	}
}

func (a *App) shutdown(context.Context) {
	a.mu.Lock()
	c := a.client
	a.mu.Unlock()
	if c != nil && c.IsConnected() {
		c.Disconnect(250)
	}
}

// connect replaces any existing connection, so saving new settings takes
// effect without a restart.
func (a *App) connect(cfg *Config) {
	a.mu.Lock()
	old := a.client
	a.client = nil
	a.mu.Unlock()
	if old != nil {
		old.Disconnect(100)
	}

	opts := mqtt.NewClientOptions().
		AddBroker(fmt.Sprintf("tcp://%s:%s", cfg.Broker, cfg.Port)).
		SetClientID(fmt.Sprintf("rangerradio-%d", time.Now().UnixNano())).
		SetUsername(cfg.User).
		SetPassword(cfg.Password).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(5 * time.Second).
		SetConnectTimeout(10 * time.Second)

	// Re-subscribe on every reconnect: the retained messages are replayed on
	// each subscribe, which is what refreshes a panel after a broker restart.
	opts.OnConnect = func(c mqtt.Client) {
		for topic, h := range map[string]mqtt.MessageHandler{
			radio.TopicStations: a.onStations,
			radio.TopicState:    a.onState,
			radio.TopicRelay:    a.onRelay,
		} {
			if tok := c.Subscribe(topic, 1, h); tok.Wait() && tok.Error() != nil {
				log.Printf("subscribe %s: %v", topic, tok.Error())
			}
		}
		a.emit()
	}
	opts.OnConnectionLost = func(_ mqtt.Client, err error) {
		log.Printf("mqtt connection lost: %v", err)
		a.emit()
	}

	c := mqtt.NewClient(opts)
	a.mu.Lock()
	a.client = c
	a.mu.Unlock()
	c.Connect() // paho keeps retrying in the background; the dot shows progress
}

func (a *App) onStations(_ mqtt.Client, m mqtt.Message) {
	list, err := radio.ParseStations(m.Payload())
	if err != nil {
		log.Printf("bad station list from the relay: %v", err)
		return
	}
	a.mu.Lock()
	a.stations = list
	a.mu.Unlock()
	a.emit()
}

func (a *App) onState(_ mqtt.Client, m mqtt.Message) {
	var st radio.State
	if err := json.Unmarshal(m.Payload(), &st); err != nil {
		return
	}
	a.mu.Lock()
	a.state = &st
	a.mu.Unlock()
	a.emit()
}

func (a *App) onRelay(_ mqtt.Client, m mqtt.Message) {
	a.mu.Lock()
	a.relay = string(m.Payload())
	a.mu.Unlock()
	a.emit()
}

func (a *App) emit() {
	if a.ctx != nil {
		wailsruntime.EventsEmit(a.ctx, "status", a.GetStatus())
	}
}

// --- bound to the frontend ---------------------------------------------------

// Status is everything the page renders.
type Status struct {
	Connected  bool            `json:"connected"`  // to the MQTT broker
	RelayKnown bool            `json:"relayKnown"` // heard from vega at all
	RelayUp    bool            `json:"relayUp"`
	NeedsSetup bool            `json:"needsSetup"`
	Error      string          `json:"error"`
	Stations   []radio.Station `json:"stations"`
	State      *radio.State    `json:"state"`
}

func (a *App) GetStatus() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := Status{
		Connected:  a.client != nil && a.client.IsConnected(),
		RelayKnown: a.relay != "",
		RelayUp:    a.relay == radio.RelayOnline,
		Error:      a.cfgErr,
		NeedsSetup: a.cfgErr != "",
		Stations:   a.stations,
		State:      a.state,
	}
	return s
}

func (a *App) send(c radio.Command) error {
	c.From = a.from
	if err := c.Validate(); err != nil {
		return err
	}
	a.mu.Lock()
	cl := a.client
	a.mu.Unlock()
	if cl == nil || !cl.IsConnected() {
		return errors.New("not connected to the broker")
	}
	raw, _ := json.Marshal(c)
	// Never retained: a command left on the broker would replay the next time
	// the relay reconnects, hours later.
	tok := cl.Publish(radio.TopicCmd, 1, false, raw)
	if !tok.WaitTimeout(5 * time.Second) {
		return errors.New("timed out sending to the broker")
	}
	return tok.Error()
}

func (a *App) Play(station string) error { return a.send(radio.Command{Action: radio.ActionPlay, Station: station}) }
func (a *App) Pause() error              { return a.send(radio.Command{Action: radio.ActionPause}) }
func (a *App) Resume() error             { return a.send(radio.Command{Action: radio.ActionResume}) }
func (a *App) Stop() error               { return a.send(radio.Command{Action: radio.ActionStop}) }
func (a *App) Refresh() error            { return a.send(radio.Command{Action: radio.ActionStatus}) }

func (a *App) SetVolume(v int) error {
	return a.send(radio.Command{Action: radio.ActionVolume, Volume: &v})
}

// Settings is what the Settings dialog shows. The password is never sent back
// to the page; HasPassword says whether one is set.
type Settings struct {
	Broker      string `json:"broker"`
	Port        string `json:"port"`
	User        string `json:"user"`
	HasPassword bool   `json:"hasPassword"`
	Source      string `json:"source"`
}

func (a *App) GetSettings() Settings {
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.cfg
	if c == nil {
		return Settings{Port: "1883"}
	}
	return Settings{Broker: c.Broker, Port: c.Port, User: c.User, HasPassword: c.Password != "", Source: c.Source}
}

// SaveSettings stores the broker details and reconnects. An empty password
// keeps the current one, so the dialog can be saved without retyping it.
func (a *App) SaveSettings(broker, port, user, password string) error {
	a.mu.Lock()
	next := Config{Broker: broker, Port: port, User: user, Password: password}
	if next.Password == "" && a.cfg != nil {
		next.Password = a.cfg.Password
	}
	a.mu.Unlock()
	if next.Port == "" {
		next.Port = "1883"
	}
	if err := next.check(); err != nil {
		return err
	}
	if err := next.Save(); err != nil {
		return fmt.Errorf("could not save: %w", err)
	}
	a.mu.Lock()
	a.cfg, a.cfgErr = &next, ""
	a.stations, a.state, a.relay = nil, nil, ""
	a.mu.Unlock()
	a.connect(&next)
	a.emit()
	return nil
}
