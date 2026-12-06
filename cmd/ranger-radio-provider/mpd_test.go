package main

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"rangerradio/radio"
)

// fakeMPD speaks enough of MPD's protocol to stand in for the real thing: the
// greeting, password, command lists, and the handful of commands used.
type fakeMPD struct {
	ln       net.Listener
	password string

	mu     sync.Mutex
	state  string // play, pause, stop
	volume int
	queue  []string
	resets int // how many setvols to undo, like pipewire's cached volume
	cached int
	calls  []string
}

func startMPD(t *testing.T, password string, volume int) *fakeMPD {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeMPD{ln: ln, password: password, state: "stop", volume: volume}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeMPD) addr() string { return f.ln.Addr().String() }

func (f *fakeMPD) log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeMPD) serve(c net.Conn) {
	defer c.Close()
	c.Write([]byte("OK MPD 0.23.5\n"))
	r := bufio.NewScanner(c)
	authed := f.password == ""
	inList := false
	for r.Scan() {
		line := r.Text()
		cmd, arg, _ := strings.Cut(line, " ")
		arg = strings.Trim(arg, `"`)
		if cmd == "password" {
			if arg != f.password {
				c.Write([]byte("ACK [3@0] {password} incorrect password\n"))
				return
			}
			authed = true
			c.Write([]byte("OK\n"))
			continue
		}
		if !authed {
			c.Write([]byte("ACK [4@0] {" + cmd + "} you don't have permission for \"" + cmd + "\"\n"))
			return
		}
		switch cmd {
		case "command_list_begin":
			inList = true
			continue
		case "command_list_end":
			inList = false
			c.Write([]byte("OK\n"))
			continue
		}
		out := f.do(cmd, arg)
		if !inList {
			c.Write([]byte(out + "OK\n"))
		}
	}
}

func (f *fakeMPD) do(cmd, arg string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch cmd {
	case "status":
		if f.resets > 0 {
			f.resets--
			f.volume = f.cached
		}
		return "volume: " + strconv.Itoa(f.volume) + "\nstate: " + f.state + "\n"
	case "currentsong":
		if len(f.queue) == 0 {
			return ""
		}
		return "file: " + f.queue[0] + "\nName: Some Station\nTitle: Artist - Song\n"
	}
	f.calls = append(f.calls, strings.TrimSpace(cmd+" "+arg))
	switch cmd {
	case "clear":
		f.queue, f.state = nil, "stop"
	case "add":
		f.queue = append(f.queue, arg)
	case "play":
		f.state = "play"
	case "pause":
		if arg == "1" {
			f.state = "pause"
		}
	case "stop":
		f.state = "stop"
	case "setvol":
		f.volume, _ = strconv.Atoi(arg)
	}
	return ""
}

func setupMPD(t *testing.T, password string, volume int) (*fakeMPD, *httptest.Server) {
	t.Helper()
	fm := startMPD(t, password, volume)
	p := newProvider(config{Name: "Speaker", OutputMode: "mpd", MPDAddr: fm.addr(), MPDPassword: password,
		OutputName: "Living Room", MaxVolume: 80, ImagesDir: t.TempDir()}, testStations)
	ps := httptest.NewServer(p.routes())
	t.Cleanup(ps.Close)
	return fm, ps
}

func TestMPDPlayPauseResumeStop(t *testing.T) {
	fm, ps := setupMPD(t, "", 95)
	code, raw := post(t, ps.URL+radio.PathPlay, `{"station":"kalx"}`)
	if code != http.StatusOK {
		t.Fatalf("play: %d %s", code, raw)
	}
	var st radio.State
	json.Unmarshal(raw, &st)
	if st.Station != "kalx" || st.Status != "play" || st.Volume != 80 || st.Service != "webradio" || st.Title != "Artist - Song" {
		t.Errorf("state after play: %+v", st)
	}
	for _, path := range []string{radio.PathPause, radio.PathResume, radio.PathStop} {
		if code, raw := post(t, ps.URL+path, ``); code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, code, raw)
		}
	}
	want := []string{"setvol 80", "clear", "add " + testStations[1].URI, "play", "pause 1", "play", "stop"}
	if got := fm.log(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("calls:\n got %q\nwant %q", got, want)
	}
}

func TestMPDVolumeClampedAndOutputID(t *testing.T) {
	fm, ps := setupMPD(t, "", 20)
	if code, raw := post(t, ps.URL+radio.PathVolume, `{"volume":100}`); code != http.StatusOK {
		t.Fatalf("volume: %d %s", code, raw)
	}
	if got := fm.log(); len(got) != 1 || got[0] != "setvol 80" {
		t.Errorf("calls: %q", got)
	}
	var info radio.Info
	getJSON(t, ps.URL+radio.PathInfo, &info)
	if info.Output.ID != "127.0.0.1" || info.Output.Name != "Living Room" {
		t.Errorf("output: %+v", info.Output)
	}
}

func TestMPDPassword(t *testing.T) {
	fm, ps := setupMPD(t, "s3cret", 30)
	if code, raw := post(t, ps.URL+radio.PathStop, ``); code != http.StatusOK {
		t.Fatalf("stop with the right password: %d %s", code, raw)
	}
	if got := fm.log(); len(got) != 1 || got[0] != "stop" {
		t.Errorf("calls: %q", got)
	}

	wrong := &mpd{addr: fm.addr(), password: "nope", timeout: 2e9}
	if err := wrong.Stop(t.Context()); err == nil || !strings.Contains(err.Error(), "MPD_PASSWORD") {
		t.Errorf("wrong password: %v", err)
	}
}

func TestMPDUnreachable(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	p := newProvider(config{Name: "Speaker", OutputMode: "mpd", MPDAddr: addr, OutputName: "Living Room", MaxVolume: 80, ImagesDir: t.TempDir()}, testStations)
	st := p.poll(t.Context(), p.speakers[0])
	if st.Reachable || st.Error == "" {
		t.Errorf("state with MPD down: %+v", st)
	}
}

func TestMPDQuote(t *testing.T) {
	if got := mpdQuote("a \"b\" \\c\nstop"); got != `"a \"b\" \\cstop"` {
		t.Errorf("mpdQuote: %s", got)
	}
}

func TestMPDVolumeRetriedWhenOverwritten(t *testing.T) {
	volumeSettle = 10e6
	fm := startMPD(t, "", 80)
	fm.resets, fm.cached = 2, 80 // the new stream puts 80 back twice
	m := &mpd{addr: fm.addr(), timeout: 2e9}
	if err := m.SetVolume(t.Context(), 60); err != nil {
		t.Fatal(err)
	}
	if fm.volume != 60 {
		t.Errorf("volume %d, want 60", fm.volume)
	}
	if got := fm.log(); len(got) != 3 {
		t.Errorf("setvol calls: %q, want 3", got)
	}
}

func TestIsLocalName(t *testing.T) {
	for host, want := range map[string]bool{"speaker.local": true, "Speaker.LOCAL.": true, "speaker": false, "example.com": false, "10.0.0.5": false} {
		if got := isLocalName(host); got != want {
			t.Errorf("isLocalName(%q) = %v", host, got)
		}
	}
}
