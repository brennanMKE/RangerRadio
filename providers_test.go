package main

import (
	"net"
	"testing"

	"github.com/libp2p/zeroconf/v2"

	"rangerradio/radio"
)

func TestParseProviderList(t *testing.T) {
	got, err := parseProviderList("vega.local, http://rigel.local:9000\n192.168.89.223:8765  vega.local")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"http://vega.local:8765", "http://rigel.local:9000", "http://192.168.89.223:8765"}
	if len(got) != len(want) {
		t.Fatalf("got %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: got %q, want %q", i, got[i], want[i])
		}
	}
	if _, err := parseProviderList("ftp://vega"); err == nil {
		t.Error("ftp should be refused")
	}
	if list, err := parseProviderList("  "); err != nil || len(list) != 0 {
		t.Errorf("blank: %q %v", list, err)
	}
}

func TestEntryBase(t *testing.T) {
	e := &zeroconf.ServiceEntry{Port: 8765, AddrIPv4: []net.IP{net.ParseIP("192.168.89.223")},
		Text: []string{"url=http://vega.local:8765"}}
	if got := entryBase(e); got != "http://192.168.89.223:8765" {
		t.Errorf("resolved address should win: %q", got)
	}
	e.AddrIPv4 = nil
	if got := entryBase(e); got != "http://vega.local:8765" {
		t.Errorf("url TXT fallback: %q", got)
	}
	e.Text = nil
	if got := entryBase(e); got != "" {
		t.Errorf("nothing to go on: %q", got)
	}
}

// Three providers share the speakers. The state comes from whichever reported
// last, the playing station is found by URI across all of them, and pause
// goes to the provider that owns the playing station.
func TestRouting(t *testing.T) {
	kcsm := "http://ice7.securenetsystems.net/KCSM2"
	a := NewApp()
	a.cfg = &Config{}
	a.providers = map[string]*provider{
		"mdns:Vega": {key: "mdns:Vega", up: true,
			stations: []radio.Station{{ID: "bff", URI: "https://bff"}},
			state:    &radio.State{Status: "play", URI: kcsm, Reachable: true, Updated: 20}},
		"mdns:Rigel": {key: "mdns:Rigel", up: true,
			stations: []radio.Station{{ID: "kcsm", URI: kcsm}},
			state:    &radio.State{Status: "play", URI: kcsm, Reachable: true, Updated: 10}},
		"mdns:Bellatrix": {key: "mdns:Bellatrix", up: false,
			stations: []radio.Station{{ID: "fluid", URI: "https://fluid"}},
			state:    &radio.State{Status: "stop", Reachable: true, Updated: 99}},
	}
	s := a.GetStatus()
	if s.State == nil || s.State.Updated != 20 {
		t.Fatalf("freshest up state should win: %+v", s.State)
	}
	if s.Playing != "mdns:Rigel/kcsm" {
		t.Errorf("playing: %q", s.Playing)
	}
	if p, err := a.target(); err != nil || p.key != "mdns:Rigel" {
		t.Errorf("target: %v %v", p, err)
	}

	// With the owner down, any up provider will do.
	a.providers["mdns:Rigel"].up = false
	if p, err := a.target(); err != nil || p.key != "mdns:Vega" {
		t.Errorf("fallback target: %v %v", p, err)
	}

	a.providers["mdns:Vega"].up = false
	if _, err := a.target(); err == nil {
		t.Error("no provider up should be an error")
	}
}

func TestUnescapeDNS(t *testing.T) {
	for in, want := range map[string]string{
		`Ranger\ Radio\ on\ Vega`: "Ranger Radio on Vega",
		`Ranger\032Radio`:         "Ranger Radio",
		`a\.b\\c`:                 `a.b\c`,
		"plain":                   "plain",
	} {
		if got := unescapeDNS(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	p := &provider{key: "mdns:Ranger Radio on Vega"}
	if got := p.label(); got != "Vega" {
		t.Errorf("label: %q", got)
	}
	p.txt = map[string]string{"name": "Vega (TXT)"}
	if got := p.label(); got != "Vega (TXT)" {
		t.Errorf("TXT label: %q", got)
	}
}
