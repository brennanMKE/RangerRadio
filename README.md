# Ranger Radio

A Wails desktop app for picking a Bay Area radio station and playing it on
Sequoia Fabrica's Front Speakers. Big station tiles, play/pause/stop and a
volume slider, easy to use with a mouse on the workshop's Pi 3 workstations.

It runs on the Raspberry Pi 3 workstations (Raspberry Pi OS 13 trixie, arm64,
labwc), macOS and Windows. It needs no setup: it finds the stations on the
network by itself.

![Ranger Radio 0.3.0 playing DEF CON Radio, with station tiles from Bellatrix, Rigel and Vega](docs/RangerRadio-0.3.0.png)

**Setting up your own?** Follow [docs/SETUP.md](docs/SETUP.md): a
step-by-step guide to a provider on a Raspberry Pi, with MPD or Volumio.

## How it fits together

![How Ranger Radio works on the network: the app finds the station Pis over mDNS, sends commands over HTTP and gets live state over SSE; the Pis drive Volumio, which fetches the stream and plays it on the Front Speakers](docs/network.svg)

A provider can also reach several sets of speakers, Volumio or a plain Pi
running MPD, and the app then lets you pick one
([Several sets of speakers](#several-sets-of-speakers)):

![Several sets of speakers without Volumio: each station Pi lists the MPD speakers it can reach in speakers.json, and the app shows a picker; the controls name the picked speakers, and stations from a Pi that can't reach them are dimmed](docs/speakers.svg)

- **Providers** (`cmd/ranger-radio-provider`) each offer a few stations and
  are the only things that talk to the speakers (Volumio or MPD). A provider limits the volume
  (`MAX_VOLUME`, default 80), turns the volume down before starting a station
  if someone left it loud, and pushes the speakers' state when it changes. It
  does not stream audio: Volumio fetches each stream itself.
- **The panel** (`main.go`, `app.go`, `providers.go`, `frontend/dist`) finds
  providers over mDNS, shows their stations grouped by provider, and sends
  each command to the right one: Play to the provider that owns the station,
  and Pause, Stop and volume to the provider whose station is playing.
  Music it starts holds a play lease that the panel renews; if the panel
  goes away, the provider fades the music and stops it within 10 minutes
  ([docs/play-lease.md](docs/play-lease.md)).
  Space plays or pauses and the up and down arrows change the volume.
  Resting the pointer on a station shows what it's playing now, without
  playing it (`tracks.go`): SomaFM's song list for its channels, else the
  title the stream itself carries, read from its first few seconds. Some
  stations don't send titles, and the tooltip says so.
- **The contract** (`radio/protocol.go`) is imported by both, so a renamed
  field breaks the build instead of failing silently.

Several providers can drive the same speakers. They all report the same
Volumio state, including the stream that's loaded (`uri`), so every panel
shows which station is playing, whoever offers it. If someone is AirPlaying,
the panel says so, and picking a station takes over.

### Discovery

Each provider Pi advertises `_rangerradio._tcp` on port 8765 with avahi (see
`deploy/ranger-radio.service.xml`). TXT records:

| Key         | Example                                         |
|-------------|-------------------------------------------------|
| `url`       | `http://vega.local:8765`                        |
| `api`       | `1`                                             |
| `name`      | `Vega`                                          |
| `tagline`   | `Hack the Grove`                                 |
| `output`    | `Front Speakers`                                |
| `output_id` | `192.168.88.32`                                 |
| `repo`      | `https://github.com/brennanMKE/RangerRadio`     |
| `releases`  | `https://github.com/brennanMKE/RangerRadio/releases` |

The panel connects to the address mDNS resolves, falling back to `url`. On a
network where multicast doesn't reach (a VPN, say), add a provider's address in
Settings (⚙). `RANGER_RADIO_PROVIDERS=host:port,...` does the same from the
environment, and `RANGER_RADIO_MDNS=off` turns discovery off.

### Provider API

| Request                  | Answer                                              |
|--------------------------|-----------------------------------------------------|
| `GET /api/info`          | `{name, version, repo, output:{name, id}}`          |
| `GET /api/stations`      | this provider's stations                            |
| `GET /api/state`         | the speakers: status, service, station, uri, title, volume… |
| `GET /api/events`        | Server-Sent Events: the state on every change       |
| `POST /api/play`         | `{"station":"bff"}`                                 |
| `POST /api/pause`, `/api/resume`, `/api/stop` |                                |
| `POST /api/volume`       | `{"volume":40}` (0–100, held to `MAX_VOLUME`)       |
| `GET /healthz`           | `ok`                                                |
| `GET /api/images/<file>` | a station picture or the banner; stations and info carry versioned paths |

A POST answers with the new state, or an error status with `{"error": "..."}`.
The API has no authentication. Anyone on the LAN can already control Volumio
directly, so this adds no new exposure.

## Stations

Each provider reads its own `/etc/ranger-radio/stations.json` (the full list
is in `deploy/stations.json`). To add a station, edit a provider's file and
restart it; the panels pick it up without a rebuild. Station ids must be unique
across providers.

A station's picture comes from its provider's `IMAGES_DIR`
(`station-<id>.jpg`, plus `banner.jpg` for the group heading), so a new
station's picture needs no app release either. The app fetches it through its
Go side, since macOS won't let the web view load plain-HTTP images. Failing
that, the app uses its own copy (`frontend/dist/img/station-<id>.jpg`), and
failing that, the station's initial.

## Provider configuration

Environment (on a Pi: `/etc/ranger-radio/provider.env`):

| Variable        | Default                              |
|-----------------|--------------------------------------|
| `LISTEN`        | `:8765`                              |
| `NAME`          | the host name, capitalized: `Vega`   |
| `TAGLINE`       | none; the provider's taste, e.g. `Hack the Grove`, shown as "Vega · Hack the Grove" |
| `OUTPUT_MODE`   | `volumio` (default), or `mpd` for a plain Pi playing through its own sound card |
| `VOLUMIO_URL`   | `http://frontspeakers.local`, for `volumio`. Use the IP: mDNS names don't resolve across the 88/89 subnets for plain HTTP clients |
| `MPD_ADDR`      | `localhost:6600`, for `mpd`: the MPD server's `host:port`, e.g. `speaker.local:6600`. The provider resolves `.local` names over mDNS itself (its static build can't use nss-mdns); give every provider sharing one MPD the same name, since its host is the `output.id` |
| `MPD_PASSWORD`  | none; MPD's `password`, if it has one |
| `OUTPUT_NAME`   | `Front Speakers`                     |
| `STATIONS_FILE` | `/etc/ranger-radio/stations.json`    |
| `IMAGES_DIR`    | `/etc/ranger-radio/images`: `station-<id>.jpg` (300×300) and `banner.jpg` (1200×400) |
| `MAX_VOLUME`    | `80`                                 |
| `SPEAKERS_FILE` | `/etc/ranger-radio/speakers.json`, if it exists: several sets of speakers (below) |

### Several sets of speakers

A provider can reach more than one set of speakers. List them in
`speakers.json`; the first is the default, and the output settings above
are then ignored:

```json
[
  {"name": "Front Speakers", "mode": "volumio", "url": "http://192.168.1.20"},
  {"name": "Back Room", "mode": "mpd", "addr": "backroom.local:6600", "maxVolume": 70}
]
```

`maxVolume` defaults to `MAX_VOLUME`, and an MPD entry may have a
`password`. When the providers on the network reach more than one set between
them, the app shows a speaker picker above the player. The controls act on the
picked set, and a provider that can't reach it shows its stations dimmed. Each
computer remembers its pick. Several providers can list the same speakers,
matched by host. Without a speakers file, a provider has the one set its
environment describes, as before.

Either way the player fetches the stream itself, and the provider reports the
player's host as `output.id`, so providers sharing one Volumio box or one MPD
show as one set of speakers. With `mpd`, Play is `clear`, `add <uri>`, `play`;
Pause is `pause 1`, Resume `play`, Stop `stop`, volume `setvol` (still capped
by `MAX_VOLUME`); the state is `status` plus `currentsong`, polled every 2 s.
MPD needs an audio output that works for its service user (with PipeWire,
an `audio_output` of type `pipewire` or `pulse`, or `alsa` on the USB card).

## Building

Builds use the Go 1.25 toolchain, because Wails 2.13's CLI can't read Go 1.27's
export data. The scripts set `GOTOOLCHAIN=go1.25.5`.

```bash
./build-mac.sh            # build/bin/Ranger Radio.app
./build-mac.sh --run      # ...and launch it
./build-on-pi.sh          # on a Pi: build/bin/rangerradio (needs webkit2gtk-4.1)

# the provider, for a Pi Zero W (armv6)
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=6 go build -trimpath -ldflags "-s -w" \
  -o build/bin/ranger-radio-provider-linux-armv6 ./cmd/ranger-radio-provider

go vet ./... && go test ./...
```

## Updates

The app checks GitHub's latest release at startup and every 6 hours
(`updater.go`). On a Mac, "Install and restart" downloads the DMG, checks it
against `SHA256SUMS`, and installs the new app only if `codesign` says it is
signed by team XV8BAAVZ6V and `spctl` accepts its notarization; then it swaps
the bundle and relaunches. On Windows it checks the setup.exe against
`SHA256SUMS` and runs it (the installer is unsigned, so that proves the
download is intact, not who made it). On Linux it only says an update is out;
pi-fleet installs it. The Mac DMG must be uploaded and added to `SHA256SUMS`
(`release-mac.sh --upload`) before Macs can update.

## Releases

Pushing a tag `vX.Y.Z` that matches `productVersion` in `wails.json` runs
`.github/workflows/release.yml`. It builds the app for Windows (amd64) and
Linux arm64, builds the provider for armv6 and arm64, and publishes them as a
GitHub release with `SHA256SUMS`.

The Mac app is signed with the Developer ID and notarized on a Mac, so the
signing key never leaves the keychain. After the workflow has published:

```bash
./release-mac.sh --upload vX.Y.Z
```

The Windows build isn't signed, so SmartScreen warns the first time it's
opened ("More info" → "Run anyway").

The Pis are deployed from the workshop's pi-fleet Ansible repo.

## License

MIT
