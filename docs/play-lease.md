# Play lease: music never plays on unattended

Built in the panel, the provider and the contract (`radio/protocol.go`); the
provider's side is in `cmd/ranger-radio-provider/lease.go`, the panel's in
`lease.go`. Shipped in 0.8.0.

**In the workshop since 2026-12-20:** 0.8.1 runs on all three providers
(vega, rigel and bellatrix, deployed with pi-fleet) and on the greenpi and
rainbowpi panels. A Mac or other workstation gets leases once its app is
updated to 0.8.0 or later; until then its Plays carry no lease. Home
Assistant's evening music doesn't use leases, and it is turned off for now
(see the Workshop repo's `docs/Ranger-Radio-evening-music-disabled.md`).

## Why

Today nothing ends the music if whoever started it goes away. Home
Assistant's 10:45pm wind-down and 11pm stop first ask whether Ranger Radio
owns the music, and when that check can't run they leave it playing. On
2026-12-07 that check failed and DEF CON Radio kept playing at volume 70 in
the closed workshop. This design fails closed: music keeps playing only while
whoever started it keeps saying so.

## The rule

- Whoever last made the speakers **play** holds a **lease** on that music, if
  it asked for one: the panel that pressed Play (it always asks), or Home
  Assistant's evening automation through the provider. A Play that doesn't
  ask, such as from a panel before this update, gets no lease, and its music
  plays until someone stops it, as before. So providers and panels can be
  updated in any order.
- The lease lasts **10 minutes**. The holder renews it **every 3 minutes**,
  and each renewal sets it back to 10 minutes.
- In the **last 5 minutes** of a lease with no renewal (5 minutes after the
  last renewal, so a renewal has already been missed), the provider fades the
  music. It lowers the volume by **20% of the level it had when the fade
  began, once a minute**. At **10 minutes**, it **stops** the music.

From the last renewal at 0:00, if none follows:

| Time | What happens |
|---|---|
| 0:00 | Last renewal. Volume V. |
| 3:00 | Renewal missed. Nothing changes yet. |
| 5:00 | 5 minutes left: the fade begins. |
| 6:00 | 80% of V |
| 7:00 | 60% of V |
| 8:00 | 40% of V |
| 9:00 | 20% of V |
| 10:00 | Stop. Put the volume back to V, so the next play doesn't start silent. |

- **Renewal during the fade:** put the volume back to V and carry on.
- **Someone takes over** (changes the station, stops or pauses, from the
  panel, the Volumio UI or anything else, or sets the volume during the fade):
  the lease ends and the provider never touches that music again. Whoever last
  touched play stays in control. A volume change before the fade doesn't end
  the lease, since the panel holding it changes the volume too. If the music
  is stopped during the fade, the volume is put back.
- **A station that never starts** within 30 seconds of the Play ends its
  lease.
- **Music started outside Ranger Radio** (the Volumio UI, Spotify, AirPlay)
  has no lease and is never faded or stopped.

## Who does what

- **Provider** (`cmd/ranger-radio-provider`): it's the only thing that talks to
  the speakers, so it keeps the lease and runs the fade and stop. It grants a
  lease when it starts a station, remembers the station and the volume when
  it did, and drops the lease when the speakers' state shows someone else
  changed it. It checks after every poll of the player (every 2 seconds), so
  each fade step lands within a couple of seconds of the minute. The lease is
  lost if the provider restarts, so after a restart it can't end music it
  started earlier. Grants, fades, stops and takeovers are logged.
- **Panel** (`lease.go`): every Play asks for a lease, and the panel renews
  the one from its latest Play every 3 minutes for as long as it runs. If the
  panel quits, the workstation sleeps or the network drops, the music fades
  and stops within 10 minutes. When the provider answers 410, the panel lets
  the lease go. While the selected speakers' music is fading, every panel
  shows when it stops.
- **Home Assistant (still to do, in the Workshop repo):** the evening music plays through the provider with a
  lease and renews it every 3 minutes until 11pm. Its last renewal is at
  about 10:57, so the music fades from about 11:02 and stops at about 11:07.
  To end at 11:00 sharp, stop renewing at 10:50 instead. That replaces the
  10:45 wind-down, the 11pm stop and the "does Ranger Radio own the music?"
  check, along with the `configuration.yaml` rest_commands they need.

## Contract

- `POST /api/play` with `"lease": true` answers with a `PlayResponse`: the
  `State` fields plus `lease: {id, output, expires}` (unix seconds). Without
  `"lease"`, it answers the plain `State`, and any lease on those speakers
  ends: that Play took the music over.
- `POST /api/lease` with `{"id": …}` renews it and answers the `Lease` with
  its new `expires`, or 410 Gone if the lease has ended (ran out, someone took
  over, or the provider restarted).
- `State` (and `/api/events`) from the provider holding the lease carries
  `leaseExpires` and `fading`.
- Constants in `radio/protocol.go`: `LeaseDuration = 10m`,
  `LeaseRenewEvery = 3m`, `LeaseFadeWindow = 5m`, `LeaseFadeStepPercent = 20`.

## Several providers

The lease lives on the provider that started the music. A Play through
another provider changes the stream, so the first provider sees its station
gone and drops its lease. A replay of the same station through another
provider, by a panel from before this update, can't be told apart, and the
first provider's lease carries on.

## Still to decide

A person's own Play from a panel holds a lease too, so their music ends about
10 minutes after the panel quits or its workstation sleeps. If that's wrong
for daytime use, the panel could ask for a lease only in the evening.
