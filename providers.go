package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/libp2p/zeroconf/v2"

	"rangerradio/radio"
)

// A provider is one ranger-radio-provider the panel knows about, found over
// mDNS or listed in Settings. Each runs its own watch loop: fetch the info and
// stations, then follow the event stream, and start over after a failure.

const (
	browseWindow   = 6 * time.Second  // how long one mDNS browse listens
	browseInterval = 30 * time.Second // how often to browse again
	forgetAfter    = 3 * time.Minute  // drop a found provider unseen and down this long
	retryMin       = 2 * time.Second
	retryMax       = 20 * time.Second
	pollFallback   = 5 * time.Second // between /api/state polls while the stream is down
)

type provider struct {
	key    string // identity: the mDNS instance name, or the URL for a listed one
	source string // "mdns" or "settings"
	cancel context.CancelFunc

	// guarded by App.mu
	base     string // http://host:port
	info     radio.Info
	stations []radio.Station
	states   map[string]*radio.State // by Output.ID
	up       bool
	err      string
	seen     time.Time // last mDNS sighting
	txt      map[string]string
}

// label is the provider's display name: from the provider, else its mDNS
// TXT name, else the instance name ("Ranger Radio on vega"), else its
// address. Caller holds App.mu, or the provider is not yet shared.
func (p *provider) label() string {
	switch {
	case p.info.Name != "":
		return p.info.Name
	case p.txt[radio.TXTName] != "":
		return p.txt[radio.TXTName]
	case strings.HasPrefix(p.key, "mdns:"):
		// "Ranger Radio on Vega" is the avahi file's instance name.
		return strings.TrimPrefix(strings.TrimPrefix(p.key, "mdns:"), "Ranger Radio on ")
	}
	return strings.TrimPrefix(strings.TrimPrefix(p.base, "http://"), "https://")
}

// tagline comes from the provider itself, else from its mDNS TXT record.
// Caller holds App.mu.
func (p *provider) tagline() string {
	if p.info.Tagline != "" {
		return p.info.Tagline
	}
	return p.txt[radio.TXTTagline]
}

// streamClient has no overall timeout, for the event stream; requests are
// bounded by their context. cmdClient is for everything else.
var (
	dialer       = &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	streamClient = &http.Client{Transport: &http.Transport{DialContext: dialer.DialContext, ResponseHeaderTimeout: 10 * time.Second}}
	cmdClient    = &http.Client{Timeout: 12 * time.Second, Transport: &http.Transport{DialContext: dialer.DialContext}}
)

func (a *App) panelHeader(req *http.Request) {
	req.Header.Set("X-Ranger-Radio-Panel", a.from)
}

func (a *App) getJSON(ctx context.Context, base, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	a.panelHeader(req)
	resp, err := cmdClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP %d", path, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// postJSON sends a command and returns the provider's state after it, and
// the play lease when a Play asked for one and the provider granted it.
func (a *App) postJSON(ctx context.Context, base, path string, body any) (*radio.State, *radio.Lease, error) {
	var buf io.Reader = http.NoBody
	if body != nil {
		raw, _ := json.Marshal(body)
		buf = bytes.NewReader(raw)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+path, buf)
	req.Header.Set("Content-Type", "application/json")
	a.panelHeader(req)
	resp, err := cmdClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		var e radio.ErrorBody
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			return nil, nil, errors.New(e.Error)
		}
		return nil, nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var pr radio.PlayResponse
	if err := json.Unmarshal(raw, &pr); err != nil {
		return nil, nil, err
	}
	return &pr.State, pr.Lease, nil
}

// watch runs until ctx is cancelled (the provider was forgotten or the app
// is closing).
func (a *App) watch(ctx context.Context, p *provider) {
	backoff := retryMin
	for ctx.Err() == nil {
		a.mu.Lock()
		base := p.base
		a.mu.Unlock()

		err := a.follow(ctx, p, base)
		if ctx.Err() != nil {
			return
		}
		// Log the first failure and every change in why, not each retry: a
		// provider found over mDNS but unreachable (a guest network that
		// reflects mDNS but does not route) must show up in the log.
		a.mu.Lock()
		wasUp, before := p.up, p.err
		p.up, p.err = false, errText(err)
		a.mu.Unlock()
		if wasUp || before != errText(err) {
			log.Printf("provider %s at %s unreachable: %v", p.label(), base, err)
			a.emit()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, retryMax)
		if err == nil {
			backoff = retryMin
		}
	}
}

// follow fetches a provider's info and stations, then reads its event stream
// until it breaks. While the stream cannot be opened but the API answers, it
// polls instead.
func (a *App) follow(ctx context.Context, p *provider, base string) error {
	var info radio.Info
	if err := a.getJSON(ctx, base, radio.PathInfo, &info); err != nil {
		return err
	}
	var stations []radio.Station
	if err := a.getJSON(ctx, base, radio.PathStations, &stations); err != nil {
		return err
	}
	a.mu.Lock()
	p.info, p.stations, p.up, p.err = info, stations, true, ""
	a.mu.Unlock()
	log.Printf("connected to %s at %s: %d stations", info.Name, base, len(stations))
	a.emit()

	for ctx.Err() == nil {
		err := a.stream(ctx, p, base)
		if ctx.Err() != nil {
			return nil
		}
		// The stream dropped. If the provider still answers, poll until the
		// stream can be reopened; if it does not, let watch back off.
		a.mu.Lock()
		outs := p.info.AllOutputs()
		a.mu.Unlock()
		for i, o := range outs {
			path := radio.PathState
			if i > 0 { // the first is the default; older providers know no other
				path += "?" + radio.QueryOutput + "=" + url.QueryEscape(o.ID)
			}
			var st radio.State
			if perr := a.getJSON(ctx, base, path, &st); perr != nil {
				return fmt.Errorf("event stream: %v; state: %v", err, perr)
			}
			a.setState(p, &st)
		}
		select {
		case <-ctx.Done():
		case <-time.After(pollFallback):
		}
	}
	return nil
}

func (a *App) stream(ctx context.Context, p *provider, base string) error {
	// Every speaker's state. A provider from before 0.5.0 ignores the query
	// and sends its only one.
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+radio.PathEvents+"?"+radio.QueryOutputs+"=all", nil)
	req.Header.Set("Accept", "text/event-stream")
	a.panelHeader(req)
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	// The provider writes a keepalive every 15s; a silent minute means the
	// connection is gone even if TCP has not noticed.
	idle := time.AfterFunc(time.Minute, func() { resp.Body.Close() })
	defer idle.Stop()

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		idle.Reset(time.Minute)
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		var st radio.State
		if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &st); err != nil {
			continue
		}
		a.setState(p, &st)
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

func (a *App) setState(p *provider, st *radio.State) {
	a.mu.Lock()
	if st.Output == "" { // an older provider: its only speakers
		st.Output = p.info.Output.ID
	}
	if p.states == nil {
		p.states = map[string]*radio.State{}
	}
	p.states[st.Output] = st
	p.up, p.err = true, ""
	a.mu.Unlock()
	a.emit()
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// --- discovery ----------------------------------------------------------------

// discover browses for providers now and every browseInterval after.
func (a *App) discover(ctx context.Context) {
	for {
		a.browseOnce(ctx)
		a.forgetStale()
		a.mu.Lock()
		a.browsed = true
		a.mu.Unlock()
		a.emit()
		select {
		case <-ctx.Done():
			return
		case <-time.After(browseInterval):
		}
	}
}

func (a *App) browseOnce(ctx context.Context) {
	bctx, cancel := context.WithTimeout(ctx, browseWindow)
	defer cancel()
	entries := make(chan *zeroconf.ServiceEntry, 16)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for e := range entries {
			a.found(ctx, e)
		}
	}()
	if err := zeroconf.Browse(bctx, radio.ServiceType, "local.", entries); err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		log.Printf("mdns browse: %v", err)
		a.mu.Lock()
		a.mdnsErr = err.Error()
		a.mu.Unlock()
	}
	<-done
}

// entryBase picks where to reach a found provider: the address mDNS resolved
// (IPv4 first; .local names do not always resolve outside mDNS-aware
// resolvers), else the url TXT record.
func entryBase(e *zeroconf.ServiceEntry) string {
	if e.Port > 0 {
		for _, ip := range e.AddrIPv4 {
			if !ip.IsUnspecified() {
				return "http://" + net.JoinHostPort(ip.String(), strconv.Itoa(e.Port))
			}
		}
	}
	if u := radio.ParseTXT(e.Text)[radio.TXTURL]; u != "" {
		if n, err := normalizeProvider(u); err == nil {
			return n
		}
	}
	if e.Port > 0 {
		for _, ip := range e.AddrIPv6 {
			if ip.IsGlobalUnicast() {
				return "http://" + net.JoinHostPort(ip.String(), strconv.Itoa(e.Port))
			}
		}
	}
	return ""
}

// unescapeDNS undoes DNS-SD's escaping of instance names ("Ranger\ Radio",
// "\032" for a space).
func unescapeDNS(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		if i+3 < len(s) && isDigit(s[i+1]) && isDigit(s[i+2]) && isDigit(s[i+3]) {
			if n, err := strconv.Atoi(s[i+1 : i+4]); err == nil && n < 256 {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i+1])
		i++
	}
	return b.String()
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func (a *App) found(ctx context.Context, e *zeroconf.ServiceEntry) {
	base := entryBase(e)
	if base == "" || e.Instance == "" {
		return
	}
	instance := unescapeDNS(e.Instance)
	if v := radio.ParseTXT(e.Text)[radio.TXTAPI]; v != "" && v != radio.APIVersion {
		log.Printf("ignoring %s: api %s, this panel speaks %s", instance, v, radio.APIVersion)
		return
	}
	key := "mdns:" + instance
	txt := radio.ParseTXT(e.Text)
	a.mu.Lock()
	p, ok := a.providers[key]
	if ok {
		p.seen = time.Now()
		p.txt = txt
		moved := p.base != base
		p.base = base
		a.mu.Unlock()
		if moved {
			log.Printf("provider %s moved to %s", instance, base)
		}
		return
	}
	a.mu.Unlock()
	log.Printf("found %s on the network at %s", instance, base)
	a.addProvider(ctx, key, "mdns", base, txt)
}

func (a *App) addProvider(ctx context.Context, key, source, base string, txt map[string]string) {
	pctx, cancel := context.WithCancel(ctx)
	p := &provider{key: key, source: source, base: base, txt: txt, cancel: cancel, seen: time.Now()}
	a.mu.Lock()
	if _, dup := a.providers[key]; dup {
		a.mu.Unlock()
		cancel()
		return
	}
	// A provider listed in Settings that mDNS also finds would show its
	// stations twice; the listed one wins.
	for _, q := range a.providers {
		if q.base == base {
			a.mu.Unlock()
			cancel()
			return
		}
	}
	a.providers[key] = p
	a.mu.Unlock()
	go a.watch(pctx, p)
}

func (a *App) forgetStale() {
	a.mu.Lock()
	var gone []string
	for k, p := range a.providers {
		if p.source == "mdns" && !p.up && time.Since(p.seen) > forgetAfter {
			p.cancel()
			delete(a.providers, k)
			gone = append(gone, k)
		}
	}
	a.mu.Unlock()
	for _, k := range gone {
		log.Printf("forgot provider %s", k)
	}
}
