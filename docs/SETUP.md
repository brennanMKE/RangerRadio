# Set up your own Ranger Radio provider

A **provider** is a small program on a Raspberry Pi that offers a few radio
stations and plays them on your speakers. The Ranger Radio app finds it on
your network by itself. This guide takes you from a bare Pi to music in
about half an hour.

Ranger Radio is built around the Raspberry Pi, and this guide assumes one.
Another computer works too: an old laptop or mini PC running Linux follows
the same steps, and a Mac can run one. See
[not a Raspberry Pi?](#not-a-raspberry-pi).

You'll need:

- A Raspberry Pi with power and an SD card, on the same network as the
  computers that run the app (Wi-Fi or Ethernet).
- Speakers: powered speakers on the Pi's headphone jack, a USB sound card
  or a DAC HAT, or a Pi that already runs Volumio.
- A computer to set up the SD card and `ssh` into the Pi.

## 1. Choose: MPD or Volumio

The provider doesn't play audio itself. It tells a **player** what to play,
and the player fetches the stream from the internet and sends it to the
speakers. There are two kinds of player:

|                         | **MPD** (recommended)                       | **Volumio**                                   |
|-------------------------|---------------------------------------------|-----------------------------------------------|
| What it is              | A small music player program on Raspberry Pi OS | A whole music system with its own OS        |
| Pis you need            | **One**: it plays and runs the provider    | **Two**: Volumio, plus one for the provider (a Pi Zero W is fine) |
| Setup                   | A few commands over `ssh`                   | Flash an image, then a web setup wizard      |
| Also does               | Nothing else: it's quiet and simple         | AirPlay, Spotify Connect, a phone/web player, local music |
| Best if                 | You want Ranger Radio and nothing more      | You already have Volumio, or want its extras |

**Not sure? Choose MPD.** It needs one Pi and the fewest moving parts.
You can switch later, or have both: see
[several sets of speakers](#7-more-than-one-set-of-speakers).

Then follow **2A** (MPD) or **2B** (Volumio), and carry on from step 3.

## 2A. MPD: one Pi with speakers

1. **Flash the SD card.** In [Raspberry Pi Imager](https://www.raspberrypi.com/software/)
   choose **Raspberry Pi OS Lite** (64-bit if your Pi supports it, 32-bit for a
   Pi Zero W or Pi 1). Under *Edit settings*, set a host name (say `juniper`),
   a user and password, your Wi-Fi, and turn on SSH. Boot the Pi and connect:

   ```sh
   ssh you@juniper.local
   sudo apt update && sudo apt full-upgrade -y
   ```

2. **Install MPD** and its small command-line client:

   ```sh
   sudo apt install -y mpd mpc
   ```

3. **Find the sound card.** Plug the speakers in, then:

   ```sh
   aplay -l
   ```

   Note the card name for your output: `Headphones` for the Pi's jack, or the
   USB card's name, such as `Device`.

4. **Point MPD at it.** Edit `/etc/mpd.conf` (`sudo nano /etc/mpd.conf`).
   Find the existing `audio_output` section and replace it with this, using
   your card's name:

   ```
   audio_output {
       type        "alsa"
       name        "Speakers"
       device      "hw:CARD=Headphones"
       mixer_type  "software"
   }
   ```

   `mixer_type "software"` lets the app control the volume on any sound card.
   If another Pi will run the provider, also change `bind_to_address` to
   `"any"`. Otherwise leave it as it is.

5. **Restart MPD and test it.** You should hear SomaFM's Groove Salad:

   ```sh
   sudo systemctl restart mpd
   mpc add https://ice6.somafm.com/groovesalad-128-mp3
   mpc volume 30
   mpc play
   ```

   Stop it with `mpc stop`. No sound? See [troubleshooting](#troubleshooting).

The provider will run on this same Pi. Go to step 3.

## 2B. Volumio: a Volumio Pi and a provider Pi

1. **Set up Volumio** if it isn't already: flash the image from
   [volumio.com](https://volumio.com/get-started/), boot it, and finish the setup
   wizard at `http://volumio.local`. Choose your output device there and check
   that music plays.

2. **Give Volumio a fixed address.** In your router, reserve its IP address
   (often under *DHCP reservations*), so it doesn't change. Then check its API
   from your computer:

   ```sh
   curl http://192.168.1.20/api/v1/getState
   ```

   That should print a line of JSON. The provider talks to Volumio by IP
   address, because `volumio.local` doesn't always resolve across networks.

3. **Set up the provider Pi** with Raspberry Pi OS Lite, as in
   [2A step 1](#2a-mpd-one-pi-with-speakers). A Pi Zero W is plenty. You could
   also use any other always-on Linux box on the network.

## 3. Install the provider

On the Pi that will run the provider, find its architecture:

```sh
uname -m
```

`aarch64` means **arm64**. `armv6l` or `armv7l` means **armv6**. `x86_64`, on a
PC rather than a Pi, means **amd64**. Download that
build of the latest release and install it:

```sh
ARCH=arm64   # or armv6, or amd64
REL=https://github.com/brennanMKE/RangerRadio/releases/latest/download
curl -fL -o ranger-radio-provider "$REL/ranger-radio-provider-linux-$ARCH"
sudo install -m 755 ranger-radio-provider /usr/local/bin/
ranger-radio-provider --version
```

## 4. Configure it

Get the example settings and the station list:

```sh
sudo mkdir -p /etc/ranger-radio/images
sudo curl -fL -o /etc/ranger-radio/provider.env  "$REL/provider.example.env"
sudo curl -fL -o /etc/ranger-radio/stations.json "$REL/stations.example.json"
sudo chmod 600 /etc/ranger-radio/provider.env
```

Edit `/etc/ranger-radio/provider.env` (`sudo nano /etc/ranger-radio/provider.env`):

- `NAME`: what the app calls this provider, like `Juniper`.
- `TAGLINE`: a word on its taste in music, like `Morning Coffee`. The app shows
  "Juniper · Morning Coffee" above its stations.
- `OUTPUT_NAME`: what to call the speakers, like `Kitchen`.
- `MAX_VOLUME`: the loudest anyone can set from the app. The default is 80.
- **MPD:** keep `OUTPUT_MODE=mpd` and `MPD_ADDR=localhost:6600`. If MPD
  runs on another Pi, use `MPD_ADDR=thatpi.local:6600` instead.
- **Volumio:** comment out the MPD lines, then uncomment `OUTPUT_MODE=volumio`
  and set `VOLUMIO_URL` to the address from 2B.

Then **choose your stations.** `/etc/ranger-radio/stations.json` holds all of
the workshop's 30 stations. Keep the ones you want, about 6 to 12 works well,
or add your own:

```json
[
  {"id": "groovesalad", "name": "Groove Salad", "description": "SomaFM: ambient beats and grooves",
   "uri": "https://ice6.somafm.com/groovesalad-128-mp3"}
]
```

Each `id` must be unique across every provider on your network. If two
providers offer the same station, give one of them a different id.

**Seasonal stations (optional, 0.8.1 and later).** Add `"from"` and `"until"`,
both `MM-DD` and inclusive, and the provider offers that station only on those
days in its local time: `"from": "12-01", "until": "12-31"` for December. If
`from` comes after `until`, the season runs across the new year.

**Pictures (optional).** Put a 300×300 `station-<id>.jpg` for each station, and
a 1200×400 `banner.jpg` for the provider's heading, in `/etc/ranger-radio/images`.
Without them, the app uses its own pictures for the stations it knows, and the
station's first letter for the rest.

## 5. Start it, and let the app find it

Install the service that starts the provider at boot, and the avahi file that
announces it on the network:

```sh
sudo curl -fL -o /etc/systemd/system/ranger-radio-provider.service "$REL/ranger-radio-provider.service"
sudo apt install -y avahi-daemon   # already there on Raspberry Pi OS
sudo curl -fL -o /etc/avahi/services/ranger-radio.service "$REL/ranger-radio.service.xml"
sudo systemctl daemon-reload
sudo systemctl enable --now ranger-radio-provider
```

## 6. Check it

On the Pi:

```sh
curl http://localhost:8765/api/info     # its name, stations and speakers
curl http://localhost:8765/api/state    # what the speakers are doing
journalctl -u ranger-radio-provider -f  # its log; Ctrl-C to stop
```

`/api/state` should say `"reachable":true`. Now open **Ranger Radio** on a
computer on the same network ([download it here](https://github.com/brennanMKE/RangerRadio/releases/latest)).
Within a few seconds your provider appears with its stations. Click one, and
it plays.

If the app is on another network, or on a VPN where mDNS doesn't reach, open
Settings (⚙) in the app and add `juniper.local:8765` or the Pi's IP address.

## 7. More than one set of speakers

One provider can play to several sets of speakers, Volumio and MPD mixed. List
them in `/etc/ranger-radio/speakers.json` and restart the provider. The first
one listed is its default:

```json
[
  {"name": "Kitchen",   "mode": "mpd",     "addr": "localhost:6600"},
  {"name": "Back Room", "mode": "mpd",     "addr": "backroom.local:6600", "maxVolume": 70},
  {"name": "Living Room", "mode": "volumio", "url": "http://192.168.1.20"}
]
```

For an MPD on another Pi, set `bind_to_address "any"` in that Pi's
`/etc/mpd.conf`, as in 2A step 4. When there's more than one set of speakers,
the app shows a speaker picker above the player. See
[the diagram](speakers.svg).

## Not a Raspberry Pi?

The Pi is the easy, cheap, quiet choice, but the provider and MPD run on
almost anything.

**Another Linux computer** (an old laptop, a mini PC, a home server): follow
this guide as written. On Debian or Ubuntu every command is the same. Use the
**amd64** build in step 3, and in 2A step 3 pick the computer's own sound card
from `aplay -l`. On a desktop Linux where you're logged in, PipeWire may hold
the sound card. Then use `type "pipewire"` in `mpd.conf` instead of `alsa`, or
play through a USB sound card that nothing else uses.

**A Mac** can run a provider while it's awake. MPD is in Homebrew, and the
provider builds from source with Go:

```sh
brew install mpd go
git clone https://github.com/brennanMKE/RangerRadio && cd RangerRadio
go build -o ranger-radio-provider ./cmd/ranger-radio-provider
# MPD needs a config with an "osx" audio_output; then, in two terminals:
OUTPUT_MODE=mpd STATIONS_FILE=deploy/stations.json NAME=Studio ./ranger-radio-provider
dns-sd -R "Ranger Radio on Studio" _rangerradio._tcp local 8765 api=1
```

The `dns-sd` line announces it, which is the job avahi does on a Pi. A
Mac that sleeps takes its provider with it, so a Pi is better for a
provider that's always on.

**Windows** isn't covered here. The provider builds there with Go, but MPD and
mDNS announcements take more work. Run the app on Windows, and the provider
on a Pi.

**The speakers** don't have to be on the provider's computer. A provider can
drive MPD or Volumio anywhere on the network: see
[several sets of speakers](#7-more-than-one-set-of-speakers).

## Updating

The app offers its own updates. For the provider, repeat
[step 3](#3-install-the-provider) to get the new build, then:

```sh
sudo systemctl restart ranger-radio-provider
```

Your settings, stations and pictures stay as they are.

## Troubleshooting

**The app doesn't list my provider.**
- Run `systemctl status ranger-radio-provider` and check that it's running.
- Run `curl http://juniper.local:8765/api/info` from the computer with the app.
  If that fails, the network is blocking it. Guest Wi-Fi networks often keep
  devices apart.
- Run `avahi-browse -rt _rangerradio._tcp` on the Pi and check that it's
  announced. If it isn't, check `/etc/avahi/services/ranger-radio.service`.
- As a fallback, add its address in the app's Settings (⚙).

**The app says the speakers are offline.**
- MPD: run `systemctl status mpd`, then `mpc status` on the MPD Pi. If the
  provider is on another Pi, check `bind_to_address "any"` and that
  `MPD_ADDR` is right.
- Volumio: run `curl http://<its IP>/api/v1/getState` from the provider Pi. If
  the IP changed, reserve it in your router and update `VOLUMIO_URL`.
- Read the provider's log with `journalctl -u ranger-radio-provider -n 50`.

**MPD plays but there's no sound.**
- Run `aplay -l` again and check the `device` line in `/etc/mpd.conf`.
- Turn the card up in `alsamixer` (F6 picks the card) and check it isn't muted.
- Try `speaker-test -D hw:CARD=Headphones -c 2` (with your card name). If that's
  silent too, the problem is the cable or the speakers, not Ranger Radio.

**A station won't play.** Its stream URL may have moved. Open the `uri` in a
browser; if it doesn't play there either, find the station's current stream
link on its website and update `stations.json`.

**The volume won't go above a point.** That's `MAX_VOLUME`, or the
`maxVolume` in `speakers.json`.
