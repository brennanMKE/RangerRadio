package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"rangerradio/radio"
)

func TestStreamTitle(t *testing.T) {
	for in, want := range map[string]string{
		"StreamTitle='Bassnectar - Upside Down';StreamUrl='';\x00\x00": "Bassnectar - Upside Down",
		"StreamTitle='It's Fine';":                                     "It's Fine",
		"StreamTitle='';":                                              "",
		"StreamTitle=' - ';":                                           "",
		"StreamUrl='x';":                                               "",
		"StreamTitle='It&#8217;s a Beautiful Day - White Bird';":       "It’s a Beautiful Day - White Bird",
		"StreamTitle='NTS 1 - Hour (R)';json='{}';":                    "NTS 1 - Hour (R)",
	} {
		if got := streamTitle(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"https://ice6.somafm.com/groovesalad-128-mp3": "groovesalad",
		"https://ice4.somafm.com/sf1033-128-mp3":      "sf1033",
		"https://stream.bff.fm/1/mp3.mp3":             "",
	} {
		if got := somaChannel(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// A stream with titles every 16 bytes, the first block empty, is read up to
// its first title; one without titles says so.
func TestICYTitle(t *testing.T) {
	block := func(meta string) []byte {
		b := bytes.Repeat([]byte{0xff}, 16)
		if meta == "" {
			return append(b, 0)
		}
		n := (len(meta) + 15) / 16
		m := make([]byte, n*16)
		copy(m, meta)
		return append(append(b, byte(n)), m...)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/plain" || r.Header.Get("Icy-MetaData") != "1" {
			w.Write(bytes.Repeat([]byte{0xff}, 1000))
			return
		}
		w.Header().Set("icy-metaint", "16")
		w.Write(block(""))
		w.Write(block("StreamTitle='KALX - Live from Berkeley';"))
		w.Write(block("StreamTitle='Next';"))
	}))
	defer srv.Close()

	ctx := t.Context()
	if got, err := icyTitle(ctx, srv.URL+"/titled"); err != nil || got != "KALX - Live from Berkeley" {
		t.Errorf("titled: %q %v", got, err)
	}
	if _, err := icyTitle(ctx, srv.URL+"/plain"); err != errNoTitles {
		t.Errorf("plain: %v", err)
	}

	a := NewApp()
	a.providers = map[string]*provider{"mdns:Rigel": {key: "mdns:Rigel",
		stations: []radio.Station{{ID: "kalx", URI: srv.URL + "/titled"}}}}
	if got, err := a.Track("mdns:Rigel", "kalx"); err != nil || got != "KALX - Live from Berkeley" {
		t.Errorf("Track: %q %v", got, err)
	}
	if _, err := a.Track("mdns:Rigel", "nope"); err == nil {
		t.Error("unknown station should be an error")
	}
}

// RR_LIVE=1 go test -run TestLiveTracks -v asks every station in
// deploy/stations.json what it is playing.
func TestLiveTracks(t *testing.T) {
	if os.Getenv("RR_LIVE") == "" {
		t.Skip("set RR_LIVE=1 to ask the real stations")
	}
	b, err := os.ReadFile("deploy/stations.json")
	if err != nil {
		t.Fatal(err)
	}
	var stations []radio.Station
	if err := json.Unmarshal(b, &stations); err != nil {
		t.Fatal(err)
	}
	for _, s := range stations {
		start := time.Now()
		got, err := lookupTrack(context.Background(), s.URI)
		t.Logf("%-13s %5.1fs %q %v", s.ID, time.Since(start).Seconds(), got, strings.TrimSpace(func() string {
			if err != nil {
				return err.Error()
			}
			return ""
		}()))
	}
}
