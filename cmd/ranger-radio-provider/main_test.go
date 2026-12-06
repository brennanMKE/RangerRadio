package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"rangerradio/radio"
)

// fakeVolumio records the calls made to it and keeps just enough state to
// answer getState like the real thing.
type fakeVolumio struct {
	mu    sync.Mutex
	state volumioState
	calls []string
}

func (f *fakeVolumio) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/api/v1/getState":
		json.NewEncoder(w).Encode(f.state)
		return
	case "/api/v1/commands/":
		cmd := r.URL.Query().Get("cmd")
		f.calls = append(f.calls, cmd+" "+r.URL.Query().Get("volume"))
		switch cmd {
		case "volume":
			f.state.Volume, _ = strconv.Atoi(r.URL.Query().Get("volume"))
		case "stop", "pause":
			f.state.Status = cmd
		case "play":
			f.state.Status = "play"
		}
	case "/api/v1/replaceAndPlay":
		var body struct{ Item map[string]string }
		json.NewDecoder(r.Body).Decode(&body)
		f.calls = append(f.calls, "replaceAndPlay "+body.Item["uri"])
		f.state = volumioState{Status: "play", Service: "webradio", URI: body.Item["uri"], Title: body.Item["title"], Volume: f.state.Volume}
	default:
		http.NotFound(w, r)
		return
	}
	io.WriteString(w, `{"response":"ok"}`)
}

func (f *fakeVolumio) log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

var testStations = []radio.Station{
	{ID: "bff", Name: "BFF.fm", URI: "https://stream.bff.fm/1/mp3.mp3"},
	{ID: "kalx", Name: "KALX 90.7", URI: "https://stream.kalx.berkeley.edu:8443/kalx-128.mp3"},
}

func setup(t *testing.T, start volumioState) (*fakeVolumio, *httptest.Server) {
	t.Helper()
	fv := &fakeVolumio{state: start}
	vs := httptest.NewServer(fv)
	t.Cleanup(vs.Close)
	p := newProvider(config{Name: "Vega", VolumioURL: vs.URL, OutputName: "Front Speakers", MaxVolume: 80, ImagesDir: t.TempDir()}, testStations)
	ps := httptest.NewServer(p.routes())
	t.Cleanup(ps.Close)
	return fv, ps
}

func post(t *testing.T, url, body string) (int, []byte) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func TestPlayLowersVolumeFirst(t *testing.T) {
	fv, ps := setup(t, volumioState{Status: "play", Service: "airplay_emulation", Volume: 95})
	code, raw := post(t, ps.URL+radio.PathPlay, `{"station":"kalx"}`)
	if code != http.StatusOK {
		t.Fatalf("play: %d %s", code, raw)
	}
	var st radio.State
	json.Unmarshal(raw, &st)
	if st.Station != "kalx" || st.URI != testStations[1].URI || st.Volume != 80 || st.Status != "play" {
		t.Errorf("state after play: %+v", st)
	}
	want := []string{"volume 80", "replaceAndPlay " + testStations[1].URI}
	if got := fv.log(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("calls: got %q, want %q", got, want)
	}
}

func TestErrors(t *testing.T) {
	_, ps := setup(t, volumioState{Status: "stop"})
	for path, body := range map[string]string{
		radio.PathPlay:   `{"station":"kcsm"}`, // another provider's
		radio.PathVolume: `{"volume":101}`,
	} {
		if code, raw := post(t, ps.URL+path, body); code != http.StatusBadRequest {
			t.Errorf("%s %s: got %d %s, want 400", path, body, code, raw)
		}
	}
}

func TestVolumeClamped(t *testing.T) {
	fv, ps := setup(t, volumioState{Status: "stop", Volume: 20})
	if code, raw := post(t, ps.URL+radio.PathVolume, `{"volume":100}`); code != http.StatusOK {
		t.Fatalf("volume: %d %s", code, raw)
	}
	if got := fv.log(); len(got) != 1 || got[0] != "volume 80" {
		t.Errorf("calls: %q", got)
	}
}

func TestOtherProvidersStationKeepsURI(t *testing.T) {
	_, ps := setup(t, volumioState{Status: "play", Service: "webradio", URI: "http://ice7.securenetsystems.net/KCSM2"})
	resp, err := http.Get(ps.URL + radio.PathState)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st radio.State
	json.NewDecoder(resp.Body).Decode(&st)
	if st.Station != "" || st.URI == "" || !st.Reachable {
		t.Errorf("state: %+v", st)
	}
}

func TestEventsPushChanges(t *testing.T) {
	_, ps := setup(t, volumioState{Status: "stop", Volume: 30})
	resp, err := http.Get(ps.URL + radio.PathEvents)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	lines := make(chan radio.State, 8)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				var st radio.State
				json.Unmarshal([]byte(data), &st)
				lines <- st
			}
		}
	}()
	next := func() radio.State {
		select {
		case st := <-lines:
			return st
		case <-time.After(3 * time.Second):
			t.Fatal("no event")
		}
		return radio.State{}
	}
	if st := next(); st.Status != "stop" {
		t.Fatalf("first event: %+v", st)
	}
	post(t, ps.URL+radio.PathPlay, `{"station":"bff"}`)
	// The stream may repeat the starting state; what matters is that the
	// change arrives without asking for it.
	for {
		if st := next(); st.Station == "bff" && st.Status == "play" {
			break
		}
	}
}

func TestProperName(t *testing.T) {
	for in, want := range map[string]string{"vega": "Vega", "rigel": "Rigel", "": "Ranger Radio"} {
		if got := properName(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	if got := outputID("http://192.168.88.32"); got != "192.168.88.32" {
		t.Errorf("outputID: %q", got)
	}
}

func TestImages(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "station-bff.jpg"), []byte("jpegdata"), 0o644)
	os.WriteFile(filepath.Join(dir, "banner.png"), []byte("pngdata"), 0o644)
	os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("no"), 0o644)
	p := newProvider(config{Name: "Vega", VolumioURL: "http://127.0.0.1:1", MaxVolume: 80, ImagesDir: dir}, testStations)
	ps := httptest.NewServer(p.routes())
	defer ps.Close()

	var list []radio.Station
	getJSON(t, ps.URL+radio.PathStations, &list)
	if !strings.HasPrefix(list[0].Image, "/api/images/station-bff.jpg?v=") || list[1].Image != "" {
		t.Fatalf("images: %q, %q", list[0].Image, list[1].Image)
	}
	var info radio.Info
	getJSON(t, ps.URL+radio.PathInfo, &info)
	if !strings.HasPrefix(info.Banner, "/api/images/banner.png?v=") {
		t.Fatalf("banner: %q", info.Banner)
	}

	resp, err := http.Get(ps.URL + list[0].Image)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "jpegdata" || resp.Header.Get("Cache-Control") == "" {
		t.Errorf("image: %d %q %q", resp.StatusCode, body, resp.Header.Get("Cache-Control"))
	}
	for _, bad := range []string{"secret.txt", "..%2Fsecret.txt", "station-kalx.jpg"} {
		resp, err := http.Get(ps.URL + radio.PathImages + bad)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: got %d, want 404", bad, resp.StatusCode)
		}
	}
}

func getJSON(t *testing.T, url string, out any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatal(err)
	}
}
