package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// The provider is built without cgo, so Go's own resolver handles host names,
// and it can't do mDNS: a ".local" name such as speaker.local never resolves
// for it, even where the system resolver (nss-mdns) resolves it fine. So
// ".local" names are looked up here with a one-shot mDNS query (RFC 6762
// section 5.1: sent from an ordinary port to 224.0.0.251:5353, and the
// responder answers straight back to that port), falling back to the system
// resolver. Answers are kept for a while, since the output is polled every
// couple of seconds; a failed dial forgets them.

const (
	mdnsWait  = 1500 * time.Millisecond
	mdnsTTL   = 2 * time.Minute
	mdnsGroup = "224.0.0.251:5353"
)

type cachedAddrs struct {
	ips  []string
	when time.Time
}

var (
	resolveMu    sync.Mutex
	resolveCache = map[string]cachedAddrs{}
)

// dialContext is net.Dialer.DialContext with ".local" names resolved over
// mDNS. Both outputs use it: MPD directly, Volumio through its HTTP client.
func dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || net.ParseIP(host) != nil || !isLocalName(host) {
		return d.DialContext(ctx, network, addr)
	}
	ips, err := lookupLocal(ctx, host)
	if err != nil {
		return nil, err
	}
	var last error
	for _, ip := range ips {
		c, err := d.DialContext(ctx, network, net.JoinHostPort(ip, port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	forget(host) // it may have moved
	return nil, fmt.Errorf("%s (%s): %w", host, strings.Join(ips, ", "), last)
}

func isLocalName(host string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSuffix(host, ".")), ".local")
}

func forget(host string) {
	resolveMu.Lock()
	delete(resolveCache, strings.ToLower(host))
	resolveMu.Unlock()
}

// lookupLocal resolves a ".local" name: cached, else mDNS, else the system
// resolver.
func lookupLocal(ctx context.Context, host string) ([]string, error) {
	key := strings.ToLower(host)
	resolveMu.Lock()
	c, ok := resolveCache[key]
	resolveMu.Unlock()
	if ok && time.Since(c.when) < mdnsTTL {
		return c.ips, nil
	}
	ips, mdnsErr := mdnsLookup(ctx, host)
	if len(ips) == 0 {
		sys, err := net.DefaultResolver.LookupHost(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("can't resolve %s: mDNS: %v; system resolver: %v", host, mdnsErr, err)
		}
		ips = sys
	}
	resolveMu.Lock()
	resolveCache[key] = cachedAddrs{ips: ips, when: time.Now()}
	resolveMu.Unlock()
	return ips, nil
}

// mdnsLookup asks the local network for host's IPv4 addresses.
func mdnsLookup(ctx context.Context, host string) ([]string, error) {
	name, err := dnsmessage.NewName(strings.TrimSuffix(host, ".") + ".")
	if err != nil {
		return nil, err
	}
	id := uint16(rand.N(1 << 16))
	msg := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: id},
		Questions: []dnsmessage.Question{{Name: name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
	}
	query, err := msg.Pack()
	if err != nil {
		return nil, err
	}
	group, _ := net.ResolveUDPAddr("udp4", mdnsGroup)
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	deadline := time.Now().Add(mdnsWait)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	conn.SetDeadline(deadline)
	if _, err := conn.WriteToUDP(query, group); err != nil {
		return nil, err
	}

	buf := make([]byte, 9000)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return nil, errors.New("no mDNS answer")
			}
			return nil, err
		}
		var resp dnsmessage.Message
		if err := resp.Unpack(buf[:n]); err != nil || !resp.Header.Response {
			continue
		}
		var ips []string
		for _, rr := range append(resp.Answers, resp.Additionals...) {
			a, ok := rr.Body.(*dnsmessage.AResource)
			if ok && strings.EqualFold(rr.Header.Name.String(), name.String()) {
				ips = append(ips, net.IP(a.A[:]).String())
			}
		}
		if len(ips) > 0 {
			return ips, nil
		}
	}
}
