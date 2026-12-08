// Ranger Radio — the page. Wails binds the Go App as window.go.main.App, so
// plain JS calls it directly and there is no npm or bundler. Go finds the
// providers on the network, follows each one's state, and pushes one "status"
// event whenever anything changes; render() redraws from it. Buttons only
// send commands; the screen changes when a provider reports the new state, so
// it always shows what the speakers are really doing.

const $ = (id) => document.getElementById(id);
const el = {
    now: $("now"), nowArt: $("nowArt"), nowLabel: $("nowLabel"), nowTitle: $("nowTitle"), nowSong: $("nowSong"),
    playPause: $("playPause"), stop: $("stop"),
    vol: $("vol"), volDown: $("volDown"), volUp: $("volUp"), volValue: $("volValue"),
    notice: $("notice"), stations: $("stations"), stationsEmpty: $("stationsEmpty"),
    conn: $("conn"), dot: $("dot"), connText: $("connText"),
    settingsBtn: $("settingsBtn"), aboutBtn: $("aboutBtn"),
    settingsBack: $("settingsBack"), settingsForm: $("settingsForm"), setProviders: $("setProviders"),
    setSource: $("setSource"), setError: $("setError"), settingsCancel: $("settingsCancel"), settingsSave: $("settingsSave"),
    aboutBack: $("aboutBack"), aboutRows: $("aboutRows"), aboutClose: $("aboutClose"),
    aboutUpdate: $("aboutUpdate"), aboutCheck: $("aboutCheck"),
    update: $("update"), updateText: $("updateText"), updateBtn: $("updateBtn"),
    speakers: $("speakers"),
};

const DEFAULT_MAX_VOLUME = 80;

let status = null;          // the last status push
let stationsKey = "";       // the station list the tiles were built from
let sendError = "";         // the last failed command, shown until the next success

function app() {
    return window.go && window.go.main && window.go.main.App;
}

// Every command goes through here so a failure shows up as a notice instead
// of vanishing into a rejected promise.
async function call(fn) {
    const a = app();
    if (!a) return;
    try {
        await fn(a);
        sendError = "";
    } catch (e) {
        sendError = String((e && e.message) || e);
    }
    render();
}

// --- volume ----------------------------------------------------------------
//
// Throttled: at most one SetVolume in flight, and while it is, only the newest
// value is kept, so a drag across the slider sends a handful of commands and
// always ends on where the finger stopped. Reported volume does not move the
// slider while it is being dragged, or for a moment after, so the thumb does
// not jump back to a stale value that is still making its way round.

let volPending = null;
let volBusy = false;
let volHoldUntil = 0;

function queueVolume(v) {
    v = Math.max(0, Math.min(Number(el.vol.max), Math.round(v)));
    el.vol.value = v;
    el.volValue.textContent = v;
    volHoldUntil = Date.now() + 2500;
    volPending = v;
    pumpVolume();
}

async function pumpVolume() {
    if (volBusy || volPending === null) return;
    const v = volPending;
    volPending = null;
    volBusy = true;
    await call((a) => a.SetVolume(v));
    volBusy = false;
    if (volPending !== null) setTimeout(pumpVolume, 150);
}

// --- stations --------------------------------------------------------------

function stationArt(id) {
    return "img/station-" + encodeURIComponent(id) + ".jpg";
}

// A picture the provider serves (s.image, p.banner), fetched through the
// app's Go side; see images.go.
function providerArt(p, path) {
    return path ? "/provider/" + encodeURIComponent(p.key) + path : "";
}

// Show an image from the first source that loads: the provider's own, then
// the one built into the app, else call onFail.
function loadArt(img, sources, onFail) {
    const list = sources.filter(Boolean);
    const next = () => {
        if (!list.length) { onFail(); return; }
        img.src = list.shift();
    };
    img.addEventListener("error", next);
    next();
}

function fallbackArt(name) {
    const div = document.createElement("div");
    div.className = "station-art fallback";
    div.textContent = (name || "?").trim().charAt(0).toUpperCase();
    return div;
}

function stationTile(p, s) {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "station";
    b.dataset.key = p.key + "/" + s.id;
    b.dataset.provider = p.key;

    const img = document.createElement("img");
    img.className = "station-art";
    img.alt = "";
    // The provider's picture, else the one in this build, else a letter.
    loadArt(img, [providerArt(p, s.image), stationArt(s.id)], () => img.replaceWith(fallbackArt(s.name)));

    const text = document.createElement("div");
    text.className = "station-text";
    const name = document.createElement("div");
    name.className = "station-name";
    name.textContent = s.name;
    const desc = document.createElement("div");
    desc.className = "station-desc";
    desc.textContent = s.description || "";
    text.append(name, desc);

    b.append(img, text);
    b.addEventListener("click", () => call((a) => a.Play(p.key, s.id)));
    b.addEventListener("mouseenter", () => showTrack(b, p.key, s.id));
    b.addEventListener("mouseleave", hideTrack);
    return b;
}

// --- what's on: a tooltip over a station tile -------------------------------

// Resting the pointer on a tile asks what that station is playing now, so you
// can decide before you switch. The app asks the station, not the speakers,
// so nothing plays.
const tip = document.createElement("div");
tip.className = "track-tip";
tip.setAttribute("role", "tooltip");
tip.hidden = true;
document.body.append(tip);
let tipFor = null, tipTimer = 0;

function showTrack(tile, providerKey, stationID) {
    hideTrack();
    tipFor = tile;
    tipTimer = setTimeout(async () => {
        placeTip(tile, "Checking what's on…", true);
        let text, quiet = false;
        try {
            const t = await window.go.main.App.Track(providerKey, stationID);
            text = t ? "♪ " + t : "Nothing listed right now";
            quiet = !t;
        } catch (e) {
            text = "This station doesn't say what's on";
            quiet = true;
        }
        if (tipFor === tile) placeTip(tile, text, quiet);
    }, 350);
}

function hideTrack() {
    clearTimeout(tipTimer);
    tipFor = null;
    tip.hidden = true;
}

function placeTip(tile, text, quiet) {
    tip.textContent = text;
    tip.classList.toggle("quiet", quiet);
    tip.hidden = false;
    const r = tile.getBoundingClientRect(), w = tip.offsetWidth, h = tip.offsetHeight;
    const left = Math.min(Math.max(8, r.left + r.width / 2 - w / 2), window.innerWidth - w - 8);
    const top = r.top - h - 8 >= 8 ? r.top - h - 8 : r.bottom + 8;
    tip.style.left = left + "px";
    tip.style.top = top + "px";
}
window.addEventListener("scroll", hideTrack, true);

// One group per provider, named after it ("Vega"), each with its own grid.
// Rebuilt only when the providers or their stations change, not on every
// state push, so tiles do not flicker or lose a press.
// A provider found over mDNS that cannot be reached (a guest network that
// passes mDNS but not traffic, say) still gets a group, saying so, rather
// than vanishing.
function unreachable(p) {
    return !p.up && !(p.stations || []).length && !!p.error;
}

function buildStations(providers) {
    const withStations = providers.filter((p) => (p.stations || []).length || unreachable(p));
    const key = JSON.stringify(withStations.map((p) => [p.key, p.name, p.tagline, p.banner, unreachable(p), (p.stations || []).map((s) => [s.id, s.name, s.description, s.image])]));
    if (key === stationsKey) return;
    stationsKey = key;

    el.stations.querySelectorAll(".provider").forEach((n) => n.remove());
    el.stationsEmpty.hidden = withStations.length > 0;

    for (const p of withStations) {
        const group = document.createElement("section");
        group.className = "provider";
        group.dataset.provider = p.key;
        const h = document.createElement("h3");
        h.className = "provider-name";
        const name = document.createElement("span");
        name.textContent = p.tagline ? p.name + " · " + p.tagline : p.name;
        const state = document.createElement("span");
        state.className = "provider-state";
        h.append(name, state);
        const grid = document.createElement("div");
        grid.className = "station-grid";
        for (const s of (p.stations || [])) grid.append(stationTile(p, s));
        // The provider's banner (img/provider-vega.jpg) sits behind its
        // heading as a short strip, so it sets the tone without pushing the
        // tiles down a small screen. No banner in this build: a plain heading.
        const probe = new Image();
        probe.onload = () => {
            h.style.backgroundImage = "linear-gradient(90deg, rgba(14,20,17,0.88) 0%, rgba(14,20,17,0.45) 55%, rgba(14,20,17,0.15) 100%), url(\"" + probe.src + "\")";
            h.classList.add("has-banner");
        };
        loadArt(probe, [providerArt(p, p.banner), "img/provider-" + encodeURIComponent(p.name.toLowerCase()) + ".jpg"], () => {});
        group.append(h, grid);
        if (unreachable(p)) {
            const why = document.createElement("p");
            why.className = "provider-why";
            why.textContent = "Found " + p.name + " on the network, but can't connect to it at " +
                p.address.replace(/^https?:\/\//, "") + ". This network may keep devices apart (a guest Wi-Fi does).";
            group.append(why);
        }
        el.stations.append(group);
    }
}

function stationByKey(key) {
    if (!key || !status) return null;
    const i = key.lastIndexOf("/");
    const pkey = key.slice(0, i), id = key.slice(i + 1);
    const p = (status.providers || []).find((x) => x.key === pkey);
    const s = p && (p.stations || []).find((x) => x.id === id);
    return s ? { provider: p, station: s } : null;
}

// --- rendering -------------------------------------------------------------

// The speaker picker: one button per set of speakers, saying what plays
// there. Hidden when there is only one, which is the usual case.
let speakersKey = "";
function renderSpeakers(s) {
    const list = s.speakers || [];
    el.speakers.hidden = list.length < 2;
    if (list.length < 2) return;
    const key = JSON.stringify([s.speaker, list]);
    if (key === speakersKey) return;
    speakersKey = key;
    el.speakers.replaceChildren(...list.map((sp) => {
        const b = document.createElement("button");
        b.type = "button";
        b.className = "speaker" + (sp.id === s.speaker ? " selected" : "") + (sp.status === "play" ? " playing" : "");
        b.setAttribute("aria-pressed", sp.id === s.speaker ? "true" : "false");
        const what = sp.status === "play" ? (sp.station || "playing") : sp.status === "pause" ? "paused" : "stopped";
        b.append(sp.name, Object.assign(document.createElement("small"), { textContent: what }));
        b.addEventListener("click", () => call((a) => a.SelectSpeaker(sp.id)));
        return b;
    }));
}

// The now-playing picture: the first of sources that loads, else the app
// icon. Only touches the image when the choice changes, so a state push
// does not reload it.
let nowArtKey = null;
let nowArtQueue = [];
el.nowArt.addEventListener("error", () => {
    el.nowArt.src = nowArtQueue.length ? nowArtQueue.shift() : "img/icon.png";
});
function setNowArt(sources) {
    const list = sources.filter(Boolean);
    const key = list.join("|");
    if (key === nowArtKey) return;
    nowArtKey = key;
    nowArtQueue = list.slice(1);
    el.nowArt.src = list[0] || "img/icon.png";
}

function serviceName(svc) {
    switch (svc) {
        case "airplay_emulation":
        case "airplay": return "AirPlay";
        case "spop": return "Spotify";
        case "upnp": return "a UPnP app";
        case "mpd": return "Volumio's library";
        case "": case undefined: return "something else";
        default: return svc;
    }
}

function setConn(cls, text, title) {
    el.dot.className = "dot " + cls;
    el.connText.textContent = text;
    el.conn.title = title || text;
}

function render() {
    const s = status || {};
    const providers = s.providers || [];
    const up = providers.filter((p) => p.up);
    const st = s.state || null;
    const reachable = !!(st && st.reachable);
    const live = up.length > 0 && reachable;
    const output = s.output || "Front Speakers";

    if (s.searching) setConn("warn", "searching…", "Looking for Ranger Radio providers on the network");
    else if (!providers.length) setConn("bad", "no providers");
    else if (!up.length) setConn("bad", providers.every(unreachable) ? "can't connect" : "providers offline");
    else if (st && !reachable) setConn("warn", "speakers offline", st.error);
    else setConn("ok", up.length === 1 ? up[0].name : up.length + " providers",
        up.map((p) => p.name + " · " + p.address).join("\n"));

    buildStations(providers);
    if (el.stationsEmpty.hidden === false) {
        el.stationsEmpty.textContent = s.searching
            ? "Looking for Ranger Radio stations on the network…"
            : "No stations found. Ranger Radio looks for providers on the workshop network; you can also add one in Settings (⚙).";
    }

    // Now playing.
    const playingKey = st && st.service === "webradio" ? s.playing : "";
    const ours = stationByKey(playingKey);
    const playing = st && st.status === "play";
    const paused = st && st.status === "pause";
    if (!st) {
        el.nowTitle.textContent = "—";
        el.nowSong.textContent = "";
        setNowArt([]);
    } else if (ours) {
        const name = ours.station.name;
        el.nowTitle.textContent = name;
        // Volumio reports a web stream's station name as its artist; drop it
        // rather than show it twice. While stopped, the title is the name too.
        const artist = st.artist && st.artist !== name ? st.artist : "";
        const title = st.title && st.title !== name ? st.title : "";
        el.nowSong.textContent = [artist, title].filter(Boolean).join(" — ") || ours.station.description || "";
        setNowArt([providerArt(ours.provider, ours.station.image), stationArt(ours.station.id)]);
    } else if (st.status === "stop") {
        el.nowTitle.textContent = "Stopped";
        el.nowSong.textContent = "Pick a station below.";
        setNowArt([]);
    } else {
        el.nowTitle.textContent = st.service === "webradio" ? (st.title || "Web radio") : serviceName(st.service);
        el.nowSong.textContent = st.service === "webradio" ? (st.artist || "") : [st.artist, st.title].filter(Boolean).join(" — ");
        setNowArt([]);
    }
    el.nowLabel.textContent = output + (playing ? " · playing" : paused ? " · paused" : "");

    // With several sets of speakers, a provider that can't reach the picked
    // one shows its tiles dimmed and says so.
    renderSpeakers(s);
    const several = (s.speakers || []).length > 1;
    const upKeys = new Set(up.filter((p) => p.reaches || !several).map((p) => p.key));
    el.stations.querySelectorAll(".station").forEach((b) => {
        b.classList.toggle("playing", !!(ours && playing && b.dataset.key === playingKey));
        b.disabled = !reachable || !upKeys.has(b.dataset.provider);
    });
    el.stations.querySelectorAll(".provider").forEach((g) => {
        const p = providers.find((x) => x.key === g.dataset.provider);
        const elsewhere = !!p && p.up && several && !p.reaches;
        g.classList.toggle("down", !!p && !p.up);
        g.classList.toggle("elsewhere", elsewhere);
        g.querySelector(".provider-state").textContent = p && !p.up ? "offline" : elsewhere ? "can't play to " + output : "";
    });

    // Transport acts on the speakers whatever is playing. From stop, Play
    // restarts the station that was loaded, since a stream cannot resume.
    if (playing) {
        el.playPause.textContent = "❚❚ Pause";
        el.playPause.disabled = !live;
    } else if (paused) {
        el.playPause.textContent = "▶ Play";
        el.playPause.disabled = !live;
    } else {
        el.playPause.textContent = "▶ Play";
        el.playPause.disabled = !live || !ours || !upKeys.has(ours.provider.key);
    }
    el.stop.disabled = !live || !st || st.status === "stop";

    // Volume.
    const max = (st && st.maxVolume) || DEFAULT_MAX_VOLUME;
    el.vol.max = max;
    el.vol.disabled = el.volDown.disabled = el.volUp.disabled = !live;
    if (st && Date.now() > volHoldUntil && volPending === null && !volBusy) {
        el.vol.value = Math.min(st.volume, max);
        el.volValue.textContent = st.volume;
    } else if (!st) {
        el.volValue.textContent = "–";
    }

    renderNotice(s, st, providers, up, output);
}

function renderNotice(s, st, providers, up, output) {
    let msg = "", bad = false;
    if (s.error) {
        msg = "Settings could not be read: " + s.error;
        bad = true;
    } else if (sendError) {
        msg = "That didn't work: " + sendError;
        bad = true;
    } else if (s.searching) {
        msg = "";
    } else if (!providers.length) {
        msg = "No Ranger Radio providers found. Are you on the workshop network?" +
            (s.mdnsError ? " (mDNS: " + s.mdnsError + ")" : "");
        bad = true;
    } else if (!up.length && providers.every(unreachable)) {
        msg = "Found " + providers.map((p) => p.name).join(", ") + " on the network, but can't connect to " +
            (providers.length === 1 ? "it" : "them") + ". This network may keep devices apart, like a guest Wi-Fi. " +
            "Connect to the workshop's main network.";
        bad = true;
    } else if (!up.length) {
        msg = "The Ranger Radio providers (" + providers.map((p) => p.name).join(", ") + ") aren't answering. They'll reconnect when they're back.";
        bad = true;
    } else if (st && !st.reachable) {
        msg = up.map((p) => p.name).join(", ") + " can't reach the " + output + (st.error ? " (" + st.error + ")" : "") + ".";
    } else if (s.stopsAt && st && st.status === "play") {
        const at = new Date(s.stopsAt * 1000).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
        msg = "Whatever started this music has stopped checking in, so it's fading and stops at " + at + ". Pick a station to keep music playing.";
    } else if (st && st.status !== "stop" && st.service && st.service !== "webradio") {
        msg = "Someone is playing " + serviceName(st.service) + " on the " + output + ". Picking a station takes over.";
    }
    el.notice.textContent = msg;
    el.notice.hidden = !msg;
    el.notice.classList.toggle("bad", bad);
    renderUpdate();
}

// --- updates (see updater.go) ----------------------------------------------

const BUSY_TEXT = { downloading: "Downloading", verifying: "Checking", installing: "Installing" };

function renderUpdate() {
    const u = (status && status.update) || {};
    const show = !!(u.available || u.busy || (u.error && u.latest));
    el.update.hidden = !show;
    if (show) {
        if (u.busy) {
            el.updateText.textContent = BUSY_TEXT[u.busy] + " Ranger Radio " + u.latest + "…";
            el.updateBtn.hidden = true;
        } else {
            el.updateText.textContent = u.error && u.available ? u.error
                : "Ranger Radio " + u.latest + " is available (you have " + u.current + ")." + (u.canInstall ? "" : " " + u.note);
            el.updateBtn.hidden = false;
            el.updateBtn.textContent = u.canInstall ? "Install and restart" : "Release page";
        }
    }
    let about = "";
    if (u.busy) about = BUSY_TEXT[u.busy] + " " + u.latest + "…";
    else if (u.available) about = "Version " + u.latest + " is available. " + (u.note || "");
    else if (u.error) about = u.error;
    else if (u.latest) about = "Ranger Radio is up to date.";
    el.aboutUpdate.textContent = about;
    el.aboutUpdate.hidden = !about;
}

function updateAction() {
    const u = (status && status.update) || {};
    const a = app();
    if (!a) return;
    // A failure arrives in status.update.error, shown in the update banner.
    if (u.canInstall) a.InstallUpdate().catch(() => {});
    else a.OpenReleasePage();
}

async function checkNow() {
    const a = app();
    if (!a) return;
    el.aboutCheck.disabled = true;
    el.aboutUpdate.hidden = false;
    el.aboutUpdate.textContent = "Checking…";
    try { await a.CheckForUpdate(); } catch (e) { /* the status push carries the error */ }
    el.aboutCheck.disabled = false;
    renderUpdate();
}

function applyStatus(s) {
    status = s;
    render();
}

async function fetchStatus() {
    const a = app();
    if (!a) return;
    try {
        applyStatus(await a.GetStatus());
    } catch (e) { /* the next push covers it */ }
}

// --- transport -------------------------------------------------------------

function playPause() {
    const st = status && status.state;
    if (!st) return;
    if (st.status === "play") return call((a) => a.Pause());
    if (st.status === "pause") return call((a) => a.Resume());
    const ours = stationByKey(status.playing);
    if (ours) return call((a) => a.Play(ours.provider.key, ours.station.id));
}

// --- settings --------------------------------------------------------------

function showSetError(msg) {
    el.setError.textContent = msg || "";
    el.setError.hidden = !msg;
}

async function openSettings() {
    const a = app();
    if (!a) return;
    let cfg = {};
    try { cfg = await a.GetSettings(); } catch (e) { /* show blanks */ }
    el.setProviders.value = cfg.providers || "";
    const found = ((status && status.providers) || []).filter((p) => p.source === "mdns");
    el.setSource.textContent = found.length
        ? "Found on the network: " + found.map((p) => p.name + " (" + p.address.replace(/^https?:\/\//, "") + ")").join(", ") + "."
        : "";
    showSetError("");
    el.settingsBack.hidden = false;
    el.setProviders.focus();
}

function closeSettings() {
    el.settingsBack.hidden = true;
}

async function saveSettings(e) {
    e.preventDefault();
    const a = app();
    if (!a) return;
    el.settingsSave.disabled = true;
    try {
        await a.SaveSettings(el.setProviders.value);
        closeSettings();
        fetchStatus();
    } catch (err) {
        showSetError(String((err && err.message) || err));
    } finally {
        el.settingsSave.disabled = false;
    }
}

// --- about -----------------------------------------------------------------

async function showAbout() {
    const a = app();
    if (!a) return;
    let rows = [];
    try { rows = await a.GetAbout(); } catch (e) { rows = [{ label: "Version", value: "unavailable" }]; }
    for (const p of ((status && status.providers) || [])) {
        rows.push({ label: p.name, value: (p.up ? "" : "offline · ") + p.address.replace(/^https?:\/\//, "") + (p.version ? " · " + p.version : "") });
    }
    el.aboutRows.innerHTML = "";
    for (const row of rows) {
        const dt = document.createElement("dt");
        dt.textContent = row.label;
        const dd = document.createElement("dd");
        dd.textContent = row.value;
        el.aboutRows.append(dt, dd);
    }
    el.aboutBack.hidden = false;
    el.aboutClose.focus();
}

function hideAbout() { el.aboutBack.hidden = true; }

// --- wiring ----------------------------------------------------------------

el.playPause.addEventListener("click", playPause);
el.stop.addEventListener("click", () => call((a) => a.Stop()));
el.vol.addEventListener("input", (e) => queueVolume(Number(e.target.value)));
el.volDown.addEventListener("click", () => queueVolume(Number(el.vol.value) - 5));
el.volUp.addEventListener("click", () => queueVolume(Number(el.vol.value) + 5));

el.settingsBtn.addEventListener("click", openSettings);
el.settingsCancel.addEventListener("click", closeSettings);
el.settingsForm.addEventListener("submit", saveSettings);
el.settingsBack.addEventListener("click", (e) => { if (e.target === el.settingsBack) closeSettings(); });

el.aboutBtn.addEventListener("click", showAbout);
el.aboutClose.addEventListener("click", hideAbout);
el.aboutCheck.addEventListener("click", checkNow);
el.updateBtn.addEventListener("click", updateAction);
el.aboutBack.addEventListener("click", (e) => { if (e.target === el.aboutBack) hideAbout(); });

// Keyboard: Space plays or pauses, the up and down arrows change the volume,
// and Escape closes a dialog. Space works wherever focus is (Enter still
// clicks a focused button), but not while typing or with a dialog open; the
// arrows leave a focused volume slider to do its own thing.
document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
        hideAbout();
        closeSettings();
        return;
    }
    if (e.metaKey || e.ctrlKey || e.altKey) return;
    const t = e.target;
    const typing = t instanceof HTMLElement && (t.isContentEditable || t.tagName === "TEXTAREA" ||
        (t.tagName === "INPUT" && t.type !== "range" && t.type !== "button"));
    if (typing || !el.settingsBack.hidden || !el.aboutBack.hidden) return;

    if (e.key === " " || e.code === "Space") {
        e.preventDefault();
        if (!e.repeat && !el.playPause.disabled) {
            flash(el.playPause);
            playPause();
        }
    } else if ((e.key === "ArrowUp" || e.key === "ArrowDown") && t !== el.vol) {
        e.preventDefault();
        if (el.vol.disabled) return;
        const up = e.key === "ArrowUp";
        flash(up ? el.volUp : el.volDown);
        queueVolume(Number(el.vol.value) + (up ? 5 : -5));
    }
});

// flash shows which control a key pressed.
function flash(b) {
    b.classList.remove("keyed");
    void b.offsetWidth;
    b.classList.add("keyed");
}

// Wails injects its bindings after the page loads, so wait for them.
(async function start() {
    for (let i = 0; i < 100 && !app(); i++) {
        await new Promise((r) => setTimeout(r, 50));
    }
    const a = app();
    if (!a) {
        el.notice.textContent = "Could not reach the Go backend.";
        el.notice.hidden = false;
        el.notice.classList.add("bad");
        return;
    }

    if (window.runtime && window.runtime.EventsOn) {
        window.runtime.EventsOn("status", applyStatus);
    } else {
        setInterval(fetchStatus, 30000);
    }
    await fetchStatus();

    // Look for providers again when someone comes back to a panel that has
    // none, rather than waiting for the next scheduled browse.
    const wake = () => {
        if (!document.hidden && status && !(status.providers || []).some((p) => p.up)) a.Refresh();
    };
    document.addEventListener("visibilitychange", wake);
    window.addEventListener("focus", wake);
})();
