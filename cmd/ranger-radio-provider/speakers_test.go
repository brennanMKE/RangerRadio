package main

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rangerradio/radio"
)

// twoSpeakers is a provider with a Volumio box (the default) and an MPD.
func twoSpeakers(t *testing.T) (*fakeVolumio, *fakeMPD, *httptest.Server) {
	t.Helper()
	fv := &fakeVolumio{state: playerState{Status: "stop", Volume: 30}}
	vs := httptest.NewServer(fv)
	t.Cleanup(vs.Close)
	fm := startMPD(t, "", 40)
	p := newProvider(config{Name: "Grove", ImagesDir: t.TempDir(), Speakers: []speakerConfig{
		{Name: "Front Speakers", Mode: "volumio", URL: strings.Replace(vs.URL, "127.0.0.1", "localhost", 1), MaxVolume: 80},
		{Name: "Back Room", Mode: "mpd", Addr: fm.addr(), MaxVolume: 60},
	}}, testStations)
	ps := httptest.NewServer(p.routes())
	t.Cleanup(ps.Close)
	return fv, fm, ps
}

func TestInfoListsSpeakers(t *testing.T) {
	_, _, ps := twoSpeakers(t)
	var info radio.Info
	getJSON(t, ps.URL+radio.PathInfo, &info)
	if len(info.Outputs) != 2 || info.Output.Name != "Front Speakers" ||
		info.Outputs[1].Name != "Back Room" || info.Outputs[1].ID != "127.0.0.1" || info.Outputs[1].MaxVolume != 60 {
		t.Fatalf("info: %+v", info)
	}
}

func TestCommandsGoToTheNamedSpeakers(t *testing.T) {
	fv, fm, ps := twoSpeakers(t)
	var info radio.Info
	getJSON(t, ps.URL+radio.PathInfo, &info)
	back := info.Outputs[1].ID

	code, raw := post(t, ps.URL+radio.PathPlay, `{"station":"kalx","output":"`+back+`"}`)
	if code != http.StatusOK {
		t.Fatalf("play: %d %s", code, raw)
	}
	var st radio.State
	json.Unmarshal(raw, &st)
	if st.Output != back || st.Station != "kalx" || st.MaxVolume != 60 {
		t.Errorf("state: %+v", st)
	}
	post(t, ps.URL+radio.PathVolume, `{"volume":100,"output":"`+back+`"}`) // capped at the Back Room's 60
	post(t, ps.URL+radio.PathStop, ``)                                     // no output: the default
	if got := strings.Join(fm.log(), "|"); got != "clear|add "+testStations[1].URI+"|play|setvol 60" {
		t.Errorf("MPD calls: %s", got)
	}
	if got := fv.log(); len(got) != 1 || !strings.HasPrefix(got[0], "stop") {
		t.Errorf("Volumio calls: %q", got)
	}
	if code, _ := post(t, ps.URL+radio.PathPause, `{"output":"elsewhere"}`); code != http.StatusBadRequest {
		t.Errorf("unknown speakers: got %d, want 400", code)
	}
}

func TestEventsCarryEverySpeakerWhenAsked(t *testing.T) {
	_, _, ps := twoSpeakers(t)
	read := func(query string, n int) []radio.State {
		resp, err := http.Get(ps.URL + radio.PathEvents + query)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out []radio.State
		sc := bufio.NewScanner(resp.Body)
		done := time.AfterFunc(3*time.Second, func() { resp.Body.Close() })
		defer done.Stop()
		for len(out) < n && sc.Scan() {
			if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				var st radio.State
				json.Unmarshal([]byte(data), &st)
				out = append(out, st)
			}
		}
		return out
	}
	all := read("?outputs=all", 2)
	if len(all) != 2 || all[0].Output == all[1].Output {
		t.Errorf("all: %+v", all)
	}
	def := read("", 1)
	if len(def) != 1 || def[0].MaxVolume != 80 {
		t.Errorf("default only: %+v", def)
	}
}

func TestSpeakersFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "speakers.json")
	os.WriteFile(path, []byte(`[
		{"name": "Front Speakers", "url": "http://192.168.1.20"},
		{"name": "Back Room", "mode": "mpd", "addr": "backroom.local:6600", "maxVolume": 70}
	]`), 0o644)
	t.Setenv("SPEAKERS_FILE", path)
	list, err := loadSpeakers(config{MaxVolume: 80})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Mode != "volumio" || list[0].MaxVolume != 80 || list[1].MaxVolume != 70 {
		t.Errorf("speakers: %+v", list)
	}

	for _, bad := range []string{
		`[]`,
		`[{"name": "A", "mode": "mpd", "addr": "nope"}]`,
		`[{"name": "A", "mode": "sonos", "url": "http://x"}]`,
		`[{"name": "A", "url": "http://x"}, {"name": "B", "url": "http://x"}]`,
	} {
		os.WriteFile(path, []byte(bad), 0o644)
		if _, err := loadSpeakers(config{MaxVolume: 80}); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}

	t.Setenv("SPEAKERS_FILE", filepath.Join(dir, "missing.json"))
	if _, err := loadSpeakers(config{MaxVolume: 80}); err == nil {
		t.Error("a named speakers file that is missing should be an error")
	}
}
