package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rangerradio/radio"
)

// leaseRig is a provider with a fake player and a clock the test moves.
type leaseRig struct {
	t   *testing.T
	fv  *fakeVolumio
	p   *provider
	srv *httptest.Server
	now time.Time
}

func newLeaseRig(t *testing.T, volume int) *leaseRig {
	t.Helper()
	fv := &fakeVolumio{state: playerState{Status: "stop", Volume: volume}}
	vs := httptest.NewServer(fv)
	t.Cleanup(vs.Close)
	r := &leaseRig{t: t, fv: fv, now: time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)}
	r.p = newProvider(config{Name: "Vega", VolumioURL: vs.URL, OutputName: "Front Speakers", MaxVolume: 80, ImagesDir: t.TempDir()}, testStations)
	r.p.now = func() time.Time { return r.now }
	r.srv = httptest.NewServer(r.p.routes())
	t.Cleanup(r.srv.Close)
	return r
}

// at moves the clock to d after the start and runs one poll-and-tend round,
// as the run loop does, plus one more for a call the tend made.
func (r *leaseRig) at(d time.Duration) radio.State {
	r.t.Helper()
	r.now = time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC).Add(d)
	ctx := context.Background()
	sp := r.p.speakers[0]
	r.p.poll(ctx, sp)
	r.p.tend(ctx, sp)
	return r.p.poll(ctx, sp)
}

func (r *leaseRig) play(body string) (int, radio.PlayResponse) {
	r.t.Helper()
	code, raw := post(r.t, r.srv.URL+radio.PathPlay, body)
	var resp radio.PlayResponse
	json.Unmarshal(raw, &resp)
	return code, resp
}

func (r *leaseRig) renew(id string) int {
	r.t.Helper()
	code, _ := post(r.t, r.srv.URL+radio.PathLease, `{"id":"`+id+`"}`)
	return code
}

func (r *leaseRig) volume() int {
	r.fv.mu.Lock()
	defer r.fv.mu.Unlock()
	return r.fv.state.Volume
}

func (r *leaseRig) status() string {
	r.fv.mu.Lock()
	defer r.fv.mu.Unlock()
	return r.fv.state.Status
}

func TestLeaseFadesAndStops(t *testing.T) {
	r := newLeaseRig(t, 50)
	code, resp := r.play(`{"station":"bff","lease":true}`)
	if code != http.StatusOK || resp.Lease == nil || resp.Lease.ID == "" {
		t.Fatalf("play with a lease: %d %+v", code, resp)
	}
	if resp.Status != "play" || resp.LeaseExpires != resp.Lease.Expires {
		t.Fatalf("play answer should carry the state and the lease: %+v", resp)
	}
	r.at(0)

	steps := []struct {
		at     time.Duration
		volume int
		status string
		fading bool
	}{
		{3 * time.Minute, 50, "play", false}, // a renewal missed: nothing yet
		{4*time.Minute + 59*time.Second, 50, "play", false},
		{5 * time.Minute, 50, "play", true}, // 5 minutes left: the fade begins
		{6 * time.Minute, 40, "play", true},
		{7 * time.Minute, 30, "play", true},
		{8 * time.Minute, 20, "play", true},
		{9 * time.Minute, 10, "play", true},
		{9*time.Minute + 30*time.Second, 10, "play", true},
		{10 * time.Minute, 50, "stop", false}, // stopped, volume put back
	}
	for _, s := range steps {
		st := r.at(s.at)
		if v := r.volume(); v != s.volume || r.status() != s.status || st.Fading != s.fading {
			t.Fatalf("at %v: volume %d status %s fading %v, want %d %s %v", s.at, v, r.status(), st.Fading, s.volume, s.status, s.fading)
		}
	}
	if r.renew(resp.Lease.ID) != http.StatusGone {
		t.Fatal("a lease that ran out should answer 410")
	}
}

func TestLeaseRenewalKeepsPlayingAndUndoesTheFade(t *testing.T) {
	r := newLeaseRig(t, 60)
	_, resp := r.play(`{"station":"bff","lease":true}`)
	r.at(0)
	for m := 3; m <= 30; m += 3 {
		r.at(time.Duration(m) * time.Minute)
		if r.renew(resp.Lease.ID) != http.StatusOK {
			t.Fatalf("renewal at %d min refused", m)
		}
		if r.volume() != 60 || r.status() != "play" {
			t.Fatalf("at %d min: volume %d %s, want 60 play", m, r.volume(), r.status())
		}
	}
	// Renewals stop at 30:00; the fade starts at 35:00 and reaches 48 at 36:00.
	r.at(35 * time.Minute)
	r.at(36 * time.Minute)
	if r.volume() != 48 {
		t.Fatalf("at 36 min: volume %d, want 48", r.volume())
	}
	if r.renew(resp.Lease.ID) != http.StatusOK {
		t.Fatal("renewal during the fade refused")
	}
	st := r.at(36*time.Minute + 10*time.Second)
	if r.volume() != 60 || st.Fading || r.status() != "play" {
		t.Fatalf("after a renewal in the fade: volume %d fading %v %s, want 60 false play", r.volume(), st.Fading, r.status())
	}
}

func TestLeaseEndsWhenSomeoneTakesOver(t *testing.T) {
	t.Run("another station", func(t *testing.T) {
		r := newLeaseRig(t, 50)
		_, resp := r.play(`{"station":"bff","lease":true}`)
		r.at(0)
		r.fv.mu.Lock()
		r.fv.state.URI = "https://example.com/someone-elses"
		r.fv.mu.Unlock()
		r.at(time.Minute)
		if r.renew(resp.Lease.ID) != http.StatusGone {
			t.Fatal("lease should end when the music changes")
		}
		r.at(11 * time.Minute)
		if r.status() != "play" || r.volume() != 50 {
			t.Fatal("someone else's music must be left alone")
		}
	})
	t.Run("volume during the fade", func(t *testing.T) {
		r := newLeaseRig(t, 50)
		r.play(`{"station":"bff","lease":true}`)
		r.at(0)
		r.at(5 * time.Minute)
		r.at(6 * time.Minute) // 40
		r.fv.mu.Lock()
		r.fv.state.Volume = 45 // someone turned it up
		r.fv.mu.Unlock()
		r.at(6*time.Minute + 20*time.Second)
		r.at(11 * time.Minute)
		if r.status() != "play" || r.volume() != 45 {
			t.Fatalf("after a person set the volume: %s %d, want play 45", r.status(), r.volume())
		}
	})
	t.Run("stop during the fade puts the volume back", func(t *testing.T) {
		r := newLeaseRig(t, 50)
		r.play(`{"station":"bff","lease":true}`)
		r.at(0)
		r.at(5 * time.Minute)
		r.at(7 * time.Minute) // 30
		post(t, r.srv.URL+radio.PathStop, "")
		r.at(7*time.Minute + 10*time.Second)
		if r.status() != "stop" || r.volume() != 50 {
			t.Fatalf("stopped mid-fade: %s %d, want stop 50", r.status(), r.volume())
		}
	})
	t.Run("a play without a lease", func(t *testing.T) {
		r := newLeaseRig(t, 50)
		_, resp := r.play(`{"station":"bff","lease":true}`)
		r.at(0)
		if code, _ := r.play(`{"station":"kalx"}`); code != http.StatusOK {
			t.Fatal(code)
		}
		if r.renew(resp.Lease.ID) != http.StatusGone {
			t.Fatal("a play without a lease should end the old one")
		}
	})
}

func TestPlayWithoutLeaseIsUnchanged(t *testing.T) {
	r := newLeaseRig(t, 50)
	code, raw := post(t, r.srv.URL+radio.PathPlay, `{"station":"bff"}`)
	if code != http.StatusOK || strings.Contains(string(raw), "lease") {
		t.Fatalf("play without a lease: %d %s", code, raw)
	}
	r.at(0)
	if st := r.at(time.Hour); st.Status != "play" || st.LeaseExpires != 0 || r.volume() != 50 {
		t.Fatalf("music without a lease must play on: %+v", st)
	}
	if r.renew("nope") != http.StatusGone {
		t.Fatal("unknown lease should answer 410")
	}
}

func TestLeaseNeverConfirmed(t *testing.T) {
	r := newLeaseRig(t, 50)
	_, resp := r.play(`{"station":"bff","lease":true}`)
	r.fv.mu.Lock()
	r.fv.state.Status = "stop" // the stream never started
	r.fv.mu.Unlock()
	r.at(10 * time.Second)
	if r.renew(resp.Lease.ID) != http.StatusOK {
		t.Fatal("too early to give up")
	}
	r.at(31 * time.Second)
	if r.renew(resp.Lease.ID) != http.StatusGone {
		t.Fatal("a station that never started should end the lease")
	}
}

func TestFadeTarget(t *testing.T) {
	for k, want := range []int{70, 56, 42, 28, 14, 0, 0} {
		if got := fadeTarget(70, k); got != want {
			t.Errorf("fadeTarget(70, %d) = %d, want %d", k, got, want)
		}
	}
}
