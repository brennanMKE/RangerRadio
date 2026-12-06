package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"rangerradio/radio"
)

// mpd drives a plain MPD server (OUTPUT_MODE=mpd), for a Pi that plays
// through its own sound card with no Volumio. MPD's protocol is line-based
// text over TCP (https://mpd.readthedocs.io/en/latest/protocol.html): the
// server greets with "OK MPD <version>", and every command answers with
// "key: value" lines ending in "OK", or one "ACK [code@index] {cmd} message"
// line. Each call opens its own short connection: MPD closes idle ones, the
// provider polls only every couple of seconds, and several providers can share
// one MPD this way, as they share one Volumio box.
type mpd struct {
	addr     string // host:port
	password string
	timeout  time.Duration
}

func (m *mpd) ID() string {
	if host, _, err := net.SplitHostPort(m.addr); err == nil {
		return host
	}
	return m.addr
}

func (m *mpd) Where() string { return "MPD at " + m.addr }

func (m *mpd) State(ctx context.Context) (playerState, error) {
	res, err := m.run(ctx, "status", "currentsong")
	if err != nil {
		return playerState{}, err
	}
	st := playerState{Status: res["state"], URI: res["file"]}
	switch st.Status {
	case "play", "pause", "stop":
	default:
		st.Status = "stop"
	}
	// -1 means MPD has no mixer for this output; report 0 rather than a
	// value the panel's slider can't show.
	if v, err := strconv.Atoi(res["volume"]); err == nil && v > 0 {
		st.Volume = v
	}
	if strings.HasPrefix(st.URI, "http://") || strings.HasPrefix(st.URI, "https://") {
		st.Service = "webradio"
	} else if st.URI != "" {
		st.Service = "mpd"
	}
	// A stream's ICY metadata arrives as Title ("Artist - Song") and the
	// station's own name as Name.
	st.Title = res["Title"]
	if st.Title == "" {
		st.Title = res["Name"]
	}
	st.Artist = res["Artist"]
	return st, nil
}

func (m *mpd) Play(ctx context.Context, s radio.Station) error {
	_, err := m.run(ctx, "command_list_begin", "clear", "add "+mpdQuote(s.URI), "play", "command_list_end")
	return err
}

func (m *mpd) Pause(ctx context.Context) error {
	_, err := m.run(ctx, "pause 1")
	return err
}

// Resume uses play, which also starts a stopped queue; "pause 0" would only
// undo a pause.
func (m *mpd) Resume(ctx context.Context) error {
	_, err := m.run(ctx, "play")
	return err
}

func (m *mpd) Stop(ctx context.Context) error {
	_, err := m.run(ctx, "stop")
	return err
}

// SetVolume sets the volume and checks that it stuck. Right after a station
// starts, MPD's pipewire output opens its new stream with the volume it had
// cached and overwrites a setvol sent a moment earlier; so read it back, and
// set it again until it holds or the tries run out.
func (m *mpd) SetVolume(ctx context.Context, v int) error {
	for try := 0; ; try++ {
		if _, err := m.run(ctx, "setvol "+strconv.Itoa(v)); err != nil {
			return err
		}
		if try == volumeTries-1 {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(volumeSettle):
		}
		res, err := m.run(ctx, "status")
		if err != nil {
			return err
		}
		if n, err := strconv.Atoi(res["volume"]); err != nil || n == v || n < 0 {
			return nil // it held, or this output has no mixer to check
		}
	}
}

var (
	volumeTries  = 4
	volumeSettle = 400 * time.Millisecond
)

// run sends commands on a fresh connection, after the password if one is set,
// and returns the "key: value" lines of all their answers (later keys win).
// A command list ("command_list_begin" ... "command_list_end") gets one OK.
func (m *mpd) run(ctx context.Context, cmds ...string) (map[string]string, error) {
	dctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	conn, err := dialContext(dctx, "tcp", m.addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	deadline := time.Now().Add(m.timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	conn.SetDeadline(deadline)

	r := bufio.NewReader(conn)
	greeting, err := r.ReadString('\n')
	if err != nil {
		return nil, fmt.Errorf("MPD greeting: %w", err)
	}
	if !strings.HasPrefix(greeting, "OK MPD ") {
		return nil, fmt.Errorf("%s doesn't look like MPD: %q", m.addr, strings.TrimSpace(greeting))
	}

	// Group a command list into one exchange: MPD answers it with a single OK.
	var exchanges [][]string
	for i := 0; i < len(cmds); i++ {
		if cmds[i] == "command_list_begin" {
			j := i
			for j < len(cmds) && cmds[j] != "command_list_end" {
				j++
			}
			exchanges = append(exchanges, cmds[i:min(j+1, len(cmds))])
			i = j
			continue
		}
		exchanges = append(exchanges, cmds[i:i+1])
	}
	if m.password != "" {
		exchanges = append([][]string{{"password " + mpdQuote(m.password)}}, exchanges...)
	}

	res := map[string]string{}
	for _, ex := range exchanges {
		if _, err := conn.Write([]byte(strings.Join(ex, "\n") + "\n")); err != nil {
			return nil, err
		}
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return nil, fmt.Errorf("MPD: %w", err)
			}
			line = strings.TrimRight(line, "\n")
			if line == "OK" {
				break
			}
			if strings.HasPrefix(line, "ACK ") {
				msg := line
				if i := strings.Index(line, "} "); i >= 0 {
					msg = line[i+2:]
				}
				if strings.HasPrefix(ex[0], "password ") {
					return nil, errors.New("MPD refused MPD_PASSWORD")
				}
				return nil, fmt.Errorf("MPD: %s", msg)
			}
			if k, v, ok := strings.Cut(line, ": "); ok {
				res[k] = v
			}
		}
	}
	return res, nil
}

// mpdQuote makes one MPD argument: double-quoted, with backslashes and quotes
// escaped.
func mpdQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", "", "\r", "").Replace(s) + `"`
}
