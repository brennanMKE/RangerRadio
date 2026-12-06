# Ranger Radio

A Wails desktop app for picking a Bay Area radio station and playing it on
Sequoia Fabrica's Front Speakers. Big station tiles, play/pause/stop and a
volume slider, made for the workstation Pis' touch displays.

It runs on Raspberry Pi 3B (Raspberry Pi OS 13 trixie, arm64, labwc). It also
runs on macOS as a native `.app`, and Windows builds are planned.

## How it fits together

```
 Ranger Radio panels                 vega (Pi Zero W)             Front Speakers
 (greenpi, rainbowpi, Macs)  MQTT    ranger-radio-relay    HTTP    Volumio 3
 ───────────────────────── ───────▶ ──────────────────── ───────▶ (192.168.88.32)
        radio/cmd                    owns stations.json            fetches the
   ◀─── radio/state, radio/stations, radio/relay (retained)        stream itself
```

- **The panel** (`main.go`, `app.go`, `frontend/dist`) only talks MQTT. It
  publishes commands and draws whatever the relay reports, so it always shows
  what the speakers are really doing. That includes someone else's AirPlay.
- **The relay** (`cmd/ranger-radio-relay`) is the only thing that talks to
  Volumio. It holds the station list, limits the volume (`MAX_VOLUME`, default
  80) and republishes the speakers' state when it changes. It does not stream
  audio itself: Volumio fetches the stream directly.
- **The contract** (`radio/protocol.go`) is imported by both, so a renamed
  field breaks the build instead of failing silently.

| Topic            | Direction       | Payload                                      | Retained |
|------------------|-----------------|----------------------------------------------|----------|
| `radio/cmd`      | panel → relay   | `{"action":"play","station":"bff"}` etc.     | never    |
| `radio/state`    | relay → panels  | status, service, station, title, volume…     | yes      |
| `radio/stations` | relay → panels  | `[{"id","name","description","uri"}]`        | yes      |
| `radio/relay`    | relay → panels  | `online` / `offline` (also the relay's LWT)  | yes      |

Actions: `play {station}`, `pause`, `resume`, `stop`, `volume {0-100}`, `status`.

## Stations

The station list lives on vega, in `/etc/ranger-radio/stations.json` (source:
`deploy/stations.json`). To add a station, edit that file and restart the
relay. The panels don't need a rebuild. A tile image is
`frontend/dist/img/station-<id>.jpg`. A station without one shows its initial.

## Panel configuration

The panel looks for the broker in these places, in order:

1. `<UserConfigDir>/RangerRadio/config.json`, which the Settings dialog writes
   (mode 0600). On macOS that is `~/Library/Application Support/RangerRadio/`.
2. `~/.config/glowkitchen/glow.conf` (`BROKER`, `PORT`, `MQTT_USER`,
   `MQTT_PASSWORD`), which already exists on the Pis for Glow Panel.
3. Environment overrides: `MQTT_BROKER`, `MQTT_PORT`, `MQTT_USER`, `MQTT_PASSWORD`.

With no broker set, the app opens Settings when it starts.

## Relay configuration

Environment (on vega: `/etc/ranger-radio/relay.env`, mode 0600):
`MQTT_BROKER`, `MQTT_PORT`, `MQTT_USER`, `MQTT_PASSWORD`, `VOLUMIO_URL` (use
the IP: mDNS doesn't cross the 88/89 subnets), `STATIONS_FILE`, `MAX_VOLUME`.

## Building

Builds use the Go 1.25 toolchain, because Wails 2.13's CLI can't read Go 1.27's
export data. The scripts set `GOTOOLCHAIN=go1.25.5`.

```bash
./build-mac.sh            # build/bin/Ranger Radio.app
./build-mac.sh --run      # ...and launch it
./build-on-pi.sh          # on a Pi: build/bin/rangerradio (needs webkit2gtk-4.1)

# the relay, for vega (Pi Zero W, armv6)
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=6 go build -trimpath -ldflags "-s -w" \
  -o build/bin/ranger-radio-relay-linux-armv6 ./cmd/ranger-radio-relay

go vet ./... && go test ./...
```

The Pis are deployed from the workshop's pi-fleet Ansible repo: the `apps`
role builds and installs the panel on greenpi and rainbowpi, and installs the
relay on vega.

## License

MIT
