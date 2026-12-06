package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// What a station is playing right now, for the tooltip on its tile, found
// without playing it. SomaFM publishes each channel's recent songs, so ask it;
// for any other station, open the stream asking for its in-band titles (ICY
// metadata: "StreamTitle='Artist - Title';" after every icy-metaint bytes of
// audio), read up to the first title, and hang up. That costs a few seconds
// of audio download and nothing plays. Answers are kept briefly, since a
// pointer moving across the tiles asks again and again.

const (
	trackTTL     = 30 * time.Second
	trackTimeout = 8 * time.Second
	icyMaxBlock  = 64 << 10 // larger metaint values are not real ones
)

var (
	errNoTitles  = errors.New("this station doesn't say")
	httpTracks   = &http.Client{Timeout: trackTimeout}
	trackMu      sync.Mutex
	trackCache   = map[string]cachedTrack{}
	trackFetches = map[string]*trackFetch{}
)

type cachedTrack struct {
	title string
	err   error
	when  time.Time
}

type trackFetch struct {
	done  chan struct{}
	title string
	err   error
}

// Track is what the station is playing now, as "Artist - Title", or an error
// saying why that isn't known.
func (a *App) Track(providerKey, stationID string) (string, error) {
	a.mu.Lock()
	var uri string
	if p := a.providers[providerKey]; p != nil {
		for _, s := range p.stations {
			if s.ID == stationID {
				uri = s.URI
			}
		}
	}
	a.mu.Unlock()
	if uri == "" {
		return "", errors.New("that station has gone away")
	}
	return currentTrack(context.Background(), uri)
}

// currentTrack looks the title up, once at a time for each stream, keeping the
// answer (or the failure) for trackTTL.
func currentTrack(ctx context.Context, uri string) (string, error) {
	trackMu.Lock()
	if c, ok := trackCache[uri]; ok && time.Since(c.when) < trackTTL {
		trackMu.Unlock()
		return c.title, c.err
	}
	f, running := trackFetches[uri]
	if !running {
		f = &trackFetch{done: make(chan struct{})}
		trackFetches[uri] = f
	}
	trackMu.Unlock()

	if !running {
		ctx, cancel := context.WithTimeout(context.Background(), trackTimeout)
		f.title, f.err = lookupTrack(ctx, uri)
		cancel()
		trackMu.Lock()
		trackCache[uri] = cachedTrack{title: f.title, err: f.err, when: time.Now()}
		delete(trackFetches, uri)
		trackMu.Unlock()
		close(f.done)
	}
	select {
	case <-f.done:
		return f.title, f.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func lookupTrack(ctx context.Context, uri string) (string, error) {
	if ch := somaChannel(uri); ch != "" {
		if t, err := somaTrack(ctx, ch); err == nil && t != "" {
			return t, nil
		}
	}
	return icyTitle(ctx, uri)
}

// somaChannel is the SomaFM channel a stream URL plays, or "":
// https://ice6.somafm.com/groovesalad-128-mp3 is "groovesalad".
func somaChannel(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || !strings.HasSuffix(strings.ToLower(u.Hostname()), "somafm.com") {
		return ""
	}
	name := strings.Trim(u.Path, "/")
	if i := strings.IndexAny(name, "-./"); i >= 0 {
		name = name[:i]
	}
	return name
}

func somaTrack(ctx context.Context, channel string) (string, error) {
	var body struct {
		Songs []struct {
			Title  string `json:"title"`
			Artist string `json:"artist"`
		} `json:"songs"`
	}
	if err := getJSON(ctx, "https://somafm.com/songs/"+url.PathEscape(channel)+".json", &body); err != nil {
		return "", err
	}
	if len(body.Songs) == 0 {
		return "", errNoTitles
	}
	return html.UnescapeString(joinTrack(body.Songs[0].Artist, body.Songs[0].Title)), nil
}

func getJSON(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "RangerRadio/"+currentVersion())
	resp, err := httpTracks.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", u, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}

// icyTitle opens the stream and reads its first in-band title.
func icyTitle(ctx context.Context, uri string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Icy-MetaData", "1")
	req.Header.Set("User-Agent", "RangerRadio/"+currentVersion())
	resp, err := httpTracks.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("stream: %s", resp.Status)
	}
	every, _ := strconv.Atoi(resp.Header.Get("icy-metaint"))
	if every <= 0 || every > icyMaxBlock {
		return "", errNoTitles
	}
	r := bufio.NewReader(resp.Body)
	// The first block is sometimes empty, or only says the stream's name;
	// look a couple further.
	for range 3 {
		t, err := readICY(r, every)
		if err != nil {
			return "", err
		}
		if t != "" {
			return t, nil
		}
	}
	return "", errNoTitles
}

// readICY skips a block of audio and reads the metadata after it: "" when
// it is empty.
func readICY(r *bufio.Reader, every int) (string, error) {
	if _, err := r.Discard(every); err != nil {
		return "", err
	}
	n, err := r.ReadByte()
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", nil
	}
	meta := make([]byte, int(n)*16)
	if _, err := io.ReadFull(r, meta); err != nil {
		return "", err
	}
	return streamTitle(string(meta)), nil
}

// nextField is the start of the field after StreamTitle: "';StreamUrl='".
var nextField = regexp.MustCompile(`';\s*[A-Za-z_]+='`)

// streamTitle pulls the title out of metadata such as
// StreamTitle='A - B';StreamUrl='https://example.com';
// A title may itself hold "';", so it ends where the next field begins, or
// at the last "';" when none does. Some stations send HTML entities.
func streamTitle(meta string) string {
	meta = strings.TrimRight(meta, "\x00")
	const key = "StreamTitle='"
	i := strings.Index(meta, key)
	if i < 0 {
		return ""
	}
	rest := meta[i+len(key):]
	end := -1
	if loc := nextField.FindStringIndex(rest); loc != nil {
		end = loc[0]
	}
	if end < 0 {
		end = strings.LastIndex(rest, "';")
	}
	if end < 0 {
		end = len(rest)
	}
	t := strings.TrimSpace(html.UnescapeString(rest[:end]))
	if t == "-" {
		return ""
	}
	return t
}

func joinTrack(artist, title string) string {
	artist, title = strings.TrimSpace(artist), strings.TrimSpace(title)
	switch {
	case artist == "":
		return title
	case title == "":
		return artist
	}
	return artist + " - " + title
}
