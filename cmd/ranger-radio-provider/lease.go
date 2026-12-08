package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"time"

	"rangerradio/radio"
)

// Play leases (see package radio): music started with a lease fades and stops
// unless its holder keeps renewing it. The provider keeps at most one lease
// per set of speakers, in memory, and tends it after every poll of the player.

const (
	// leaseConfirmWithin is how long a new lease waits to see its station
	// playing before it gives up: a stream that never starts holds nothing.
	leaseConfirmWithin = 30 * time.Second

	// leaseSettle is how long after the provider sets the volume itself it
	// trusts a poll to show it, before reading a difference as someone else's.
	leaseSettle = 5 * time.Second

	// leaseVolumeSlack absorbs players that round the volume they are given.
	leaseVolumeSlack = 2
)

type lease struct {
	id        string
	uri       string // the stream it was granted for
	granted   time.Time
	expires   time.Time
	confirmed bool // the player has been seen playing uri

	fading   bool
	fadeFrom int       // the volume when the fade began, put back afterwards
	setTo    int       // the volume the fade last set
	setAt    time.Time // when it set it
}

func newLeaseID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// grant gives sp a lease on uri, replacing any it had, or ends the one it had
// when want is false: a Play without a lease takes the music over.
func (p *provider) grant(sp *speaker, uri string, want bool) *radio.Lease {
	p.mu.Lock()
	defer p.mu.Unlock()
	if old := sp.lease; old != nil {
		log.Printf("%s: lease %s replaced by a new play", sp.name, short(old.id))
	}
	sp.lease = nil
	if !want {
		return nil
	}
	now := p.now()
	l := &lease{id: newLeaseID(), uri: uri, granted: now, expires: now.Add(radio.LeaseDuration)}
	sp.lease = l
	log.Printf("%s: lease %s granted until %s", sp.name, short(l.id), l.expires.Format("15:04:05"))
	return &radio.Lease{ID: l.id, Output: sp.id, Expires: l.expires.Unix()}
}

// renew moves a lease LeaseDuration ahead, or reports false when it has ended.
func (p *provider) renew(id string) (*radio.Lease, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, sp := range p.speakers {
		if l := sp.lease; l != nil && l.id == id {
			l.expires = p.now().Add(radio.LeaseDuration)
			return &radio.Lease{ID: l.id, Output: sp.id, Expires: l.expires.Unix()}, true
		}
	}
	return nil, false
}

// leaseFields adds sp's lease to st. Caller holds p.mu.
func (p *provider) leaseFields(sp *speaker, st *radio.State) {
	st.LeaseExpires, st.Fading = 0, false
	if l := sp.lease; l != nil {
		st.LeaseExpires = l.expires.Unix()
		st.Fading = l.fading
	}
}

// fadeTarget is the volume k whole minutes into the fade: LeaseFadeStepPercent
// of from less for each minute, rounded.
func fadeTarget(from int, k int) int {
	pct := 100 - k*radio.LeaseFadeStepPercent
	if pct < 0 {
		pct = 0
	}
	return (from*pct + 50) / 100
}

// tend applies the lease rules to sp's latest state: drop the lease when
// someone took the music over, fade in its last minutes, stop when it runs
// out. Player calls happen outside p.mu, one at a time with other commands.
func (p *provider) tend(ctx context.Context, sp *speaker) {
	p.mu.Lock()
	l, st, ok := sp.lease, sp.last, sp.hasLast
	if l == nil || !ok || !st.Reachable {
		p.mu.Unlock()
		return
	}
	now := p.now()
	playing := st.Status == "play" && st.URI == l.uri

	if !l.confirmed {
		switch {
		case playing:
			l.confirmed = true
		case now.Sub(l.granted) > leaseConfirmWithin:
			sp.lease = nil
			p.mu.Unlock()
			log.Printf("%s: lease %s ended: the station never started", sp.name, short(l.id))
			return
		default:
			p.mu.Unlock()
			return
		}
	}

	// Someone else has the music now: leave it to them.
	why := ""
	switch {
	case !playing:
		why = "the music was stopped or changed"
	case l.fading && now.Sub(l.setAt) > leaseSettle && abs(st.Volume-l.setTo) > leaseVolumeSlack:
		why = "someone set the volume during the fade"
	}
	if why != "" {
		sp.lease = nil
		restore := l.fading && st.Status != "play" && st.URI == l.uri // stopped mid-fade: don't leave it quiet
		p.mu.Unlock()
		log.Printf("%s: lease %s ended: %s", sp.name, short(l.id), why)
		if restore {
			p.leaseCall(ctx, sp, "put the volume back", func(c context.Context) error { return sp.out.SetVolume(c, l.fadeFrom) })
		}
		return
	}

	left := l.expires.Sub(now)
	switch {
	case left <= 0:
		from := st.Volume
		if l.fading {
			from = l.fadeFrom
		}
		p.mu.Unlock()
		ok := p.leaseCall(ctx, sp, "stop", func(c context.Context) error {
			if err := sp.out.Stop(c); err != nil {
				return err
			}
			return sp.out.SetVolume(c, from)
		})
		if ok {
			p.mu.Lock()
			if sp.lease == l {
				sp.lease = nil
			}
			p.mu.Unlock()
			log.Printf("%s: lease %s ran out with no renewal: stopped the music, volume back to %d", sp.name, short(l.id), from)
		}

	case left <= radio.LeaseFadeWindow:
		if !l.fading {
			l.fading, l.fadeFrom, l.setTo, l.setAt = true, st.Volume, st.Volume, now
			log.Printf("%s: lease %s not renewed: fading from %d, stopping at %s", sp.name, short(l.id), st.Volume, l.expires.Format("15:04:05"))
		}
		k := int(now.Sub(l.expires.Add(-radio.LeaseFadeWindow)) / time.Minute)
		target := fadeTarget(l.fadeFrom, k)
		if target >= l.setTo {
			p.mu.Unlock()
			return
		}
		p.mu.Unlock()
		if p.leaseCall(ctx, sp, "fade", func(c context.Context) error { return sp.out.SetVolume(c, target) }) {
			p.mu.Lock()
			if sp.lease == l {
				l.setTo, l.setAt = target, p.now()
			}
			p.mu.Unlock()
		}

	case l.fading: // renewed during the fade
		l.fading = false
		from, cur := l.fadeFrom, st.Volume
		p.mu.Unlock()
		log.Printf("%s: lease %s renewed during the fade: volume back to %d", sp.name, short(l.id), from)
		if cur != from {
			p.leaseCall(ctx, sp, "put the volume back", func(c context.Context) error { return sp.out.SetVolume(c, from) })
		}

	default:
		p.mu.Unlock()
	}
}

// leaseCall runs one player call for a lease, logs a failure, and polls soon
// after so the event streams show the result.
func (p *provider) leaseCall(ctx context.Context, sp *speaker, what string, run func(context.Context) error) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sp.cmdMu.Lock()
	err := run(ctx)
	sp.cmdMu.Unlock()
	p.pokeSoon()
	if err != nil {
		log.Printf("%s: lease: could not %s: %v", sp.name, what, err)
		return false
	}
	return true
}

func short(id string) string {
	if len(id) > 6 {
		return id[:6]
	}
	return id
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
