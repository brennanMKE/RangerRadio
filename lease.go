package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"time"

	"rangerradio/radio"
)

// Play leases (see package radio). Every Play from this panel asks for one,
// and the panel renews it every radio.LeaseRenewEvery for as long as it runs.
// When the panel quits, the workstation sleeps or the network drops, the
// provider fades the music and stops it within radio.LeaseDuration. Someone
// else taking the music over ends the lease on the provider, which then
// answers 410 and the panel lets it go.

type heldLease struct {
	providerKey string
	base        string // the provider's address when it was granted
	radio.Lease
}

// holdLease keeps the lease a Play was granted, replacing any other: this
// panel only ever holds the music it started last. A provider too old to grant
// leases gives none, and the music plays on as before.
func (a *App) holdLease(p *provider, l *radio.Lease) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if l == nil {
		a.lease = nil
		return
	}
	a.lease = &heldLease{providerKey: p.key, base: p.base, Lease: *l}
}

func (a *App) keepLease(ctx context.Context) {
	tick := time.NewTicker(radio.LeaseRenewEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		a.mu.Lock()
		h := a.lease
		base := ""
		if h != nil {
			base = h.base
			if p := a.providers[h.providerKey]; p != nil && p.base != "" {
				base = p.base
			}
		}
		a.mu.Unlock()
		if h == nil {
			continue
		}
		gone, err := a.renewLease(ctx, base, h.ID)
		switch {
		case gone:
			a.mu.Lock()
			if a.lease == h {
				a.lease = nil
			}
			a.mu.Unlock()
		case err != nil:
			// Keep trying: the lease has minutes left, and the provider fades
			// the music if it runs out.
			log.Printf("could not renew the play lease: %v", err)
		}
	}
}

// renewLease reports gone when the provider says the lease has ended.
func (a *App) renewLease(ctx context.Context, base, id string) (gone bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	raw, _ := json.Marshal(radio.LeaseRequest{ID: id})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+radio.PathLease, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	a.panelHeader(req)
	resp, err := cmdClient.Do(req)
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return false, nil
	case http.StatusGone:
		return true, nil
	default:
		return false, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
}
