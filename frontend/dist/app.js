// Ranger Radio — the page. Wails binds the Go App as window.go.main.App, so
// plain JS calls it directly and there is no npm or bundler. Go pushes one
// "status" event whenever anything changes (broker connection, the relay's
// retained state or station list), and render() redraws from it. Buttons only
// send commands; the screen changes when the relay reports the new state, so
// it always shows what the speakers are really doing.

const $ = (id) => document.getElementById(id);
const el = {
    now: $("now"), nowArt: $("nowArt"), nowLabel: $("nowLabel"), nowTitle: $("nowTitle"), nowSong: $("nowSong"),
    playPause: $("playPause"), stop: $("stop"),
    vol: $("vol"), volDown: $("volDown"), volUp: $("volUp"), volValue: $("volValue"),
    notice: $("notice"), stations: $("stations"), stationsEmpty: $("stationsEmpty"),
    conn: $("conn"), dot: $("dot"), connText: $("connText"),
    settingsBtn: $("settingsBtn"), aboutBtn: $("aboutBtn"),
    settingsBack: $("settingsBack"), settingsForm: $("settingsForm"),
    setBroker: $("setBroker"), setPort: $("setPort"), setUser: $("setUser"), setPassword: $("setPassword"),
    setSource: $("setSource"), setError: $("setError"), settingsCancel: $("settingsCancel"), settingsSave: $("settingsSave"),
    aboutBack: $("aboutBack"), aboutRows: $("aboutRows"), aboutClose: $("aboutClose"),
};

const DEFAULT_MAX_VOLUME = 80;

let status = null;          // the last status push
let stationsKey = "";       // the station list the tiles were built from
let sendError = "";         // the last failed command, shown until the next success
let setupShown = false;     // opened Settings for needsSetup once already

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

// --- rendering -------------------------------------------------------------

function stationArt(id) {
    return "img/station-" + encodeURIComponent(id) + ".jpg";
}

function fallbackArt(name) {
    const div = document.createElement("div");
    div.className = "station-art fallback";
    div.textContent = (name || "?").trim().charAt(0).toUpperCase();
    return div;
}

function buildStations(list) {
    const key = JSON.stringify(list.map((s) => [s.id, s.name, s.description]));
    if (key === stationsKey) return;
    stationsKey = key;

    el.stations.querySelectorAll(".station").forEach((n) => n.remove());
    el.stationsEmpty.hidden = list.length > 0;

    for (const s of list) {
        const b = document.createElement("button");
        b.type = "button";
        b.className = "station";
        b.dataset.id = s.id;

        const img = document.createElement("img");
        img.className = "station-art";
        img.alt = "";
        img.src = stationArt(s.id);
        // No tile for a station added on vega after this build: show a letter.
        img.addEventListener("error", () => img.replaceWith(fallbackArt(s.name)), { once: true });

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
        b.addEventListener("click", () => call((a) => a.Play(s.id)));
        el.stations.append(b);
    }
}

function stationById(id) {
    return ((status && status.stations) || []).find((s) => s.id === id);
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
    const st = s.state || null;
    const relayUp = !!s.relayUp;
    const reachable = !!(st && st.reachable);
    const live = !!s.connected && relayUp && reachable;

    // Connection dot: broker, then relay, then speakers.
    if (s.needsSetup) setConn("bad", "not set up", s.error);
    else if (!s.connected) setConn("bad", "no broker", "Not connected to the MQTT broker");
    else if (!relayUp) setConn("warn", s.relayKnown ? "vega offline" : "waiting for vega");
    else if (st && !reachable) setConn("warn", "speakers offline", st.error);
    else setConn("ok", "connected");

    buildStations(s.stations || []);
    if (!(s.stations || []).length) {
        el.stationsEmpty.textContent = s.connected
            ? "Waiting for the station list from vega…"
            : "Connect to the broker to see the stations.";
    }

    // Now playing.
    const ours = st && st.service === "webradio" && st.station ? stationById(st.station) : null;
    const playing = st && st.status === "play";
    const paused = st && st.status === "pause";
    if (!st) {
        el.nowTitle.textContent = "—";
        el.nowSong.textContent = "";
        el.nowArt.src = "img/icon.png";
    } else if (ours) {
        el.nowTitle.textContent = ours.name;
        // Volumio reports a web stream's station name as its artist; drop it
        // rather than show "BFF.fm" twice.
        const artist = st.artist && st.artist !== ours.name ? st.artist : "";
        el.nowSong.textContent = [artist, st.title].filter(Boolean).join(" — ") || ours.description || "";
        el.nowArt.src = stationArt(ours.id);
    } else if (st.status === "stop") {
        el.nowTitle.textContent = "Stopped";
        el.nowSong.textContent = "Pick a station below.";
        el.nowArt.src = "img/icon.png";
    } else {
        el.nowTitle.textContent = st.service === "webradio" ? (st.title || "Web radio") : serviceName(st.service);
        el.nowSong.textContent = st.service === "webradio" ? (st.artist || "") : [st.artist, st.title].filter(Boolean).join(" — ");
        el.nowArt.src = "img/icon.png";
    }
    el.nowLabel.textContent = "Front Speakers" + (playing ? " · playing" : paused ? " · paused" : "");

    el.stations.querySelectorAll(".station").forEach((b) => {
        b.classList.toggle("playing", !!(ours && playing && b.dataset.id === ours.id));
        b.disabled = !live;
    });

    // Transport acts on the speakers whatever is playing. From stop, Play
    // restarts the last station of ours, since Volumio cannot resume a stream.
    if (playing) {
        el.playPause.textContent = "❚❚ Pause";
        el.playPause.disabled = !live;
    } else if (paused) {
        el.playPause.textContent = "▶ Play";
        el.playPause.disabled = !live;
    } else {
        el.playPause.textContent = "▶ Play";
        el.playPause.disabled = !live || !ours;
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

    renderNotice(s, st);
}

function renderNotice(s, st) {
    let msg = "", bad = false;
    if (s.needsSetup) {
        msg = "Ranger Radio needs the workshop's MQTT broker. Open Settings (⚙) to set it up.";
        bad = true;
    } else if (sendError) {
        msg = "Could not send that: " + sendError;
        bad = true;
    } else if (!s.connected) {
        msg = "Can't reach the MQTT broker. It will keep trying.";
        bad = true;
    } else if (s.relayKnown && !s.relayUp) {
        msg = "vega, which talks to the Front Speakers, is offline. The buttons will work again when it's back.";
    } else if (!s.relayKnown) {
        msg = "Waiting to hear from vega, which talks to the Front Speakers…";
    } else if (st && !st.reachable) {
        msg = "vega can't reach the Front Speakers" + (st.error ? " (" + st.error + ")" : "") + ".";
    } else if (st && st.status !== "stop" && st.service && st.service !== "webradio") {
        msg = "Someone is playing " + serviceName(st.service) + " on the Front Speakers. Picking a station takes over.";
    }
    el.notice.textContent = msg;
    el.notice.hidden = !msg;
    el.notice.classList.toggle("bad", bad);
}

function applyStatus(s) {
    status = s;
    render();
    if (s && s.needsSetup && !setupShown) {
        setupShown = true;
        openSettings();
    }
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
    if (st.station) return call((a) => a.Play(st.station));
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
    el.setBroker.value = cfg.broker || "";
    el.setPort.value = cfg.port || "1883";
    el.setUser.value = cfg.user || "";
    el.setPassword.value = "";
    el.setPassword.placeholder = cfg.hasPassword ? "unchanged" : "";
    el.setSource.textContent = cfg.source ? "Currently from " + cfg.source + "." : "";
    showSetError(status && status.needsSetup ? status.error : "");
    el.settingsBack.hidden = false;
    el.setBroker.focus();
}

function closeSettings() {
    el.settingsBack.hidden = true;
    el.setPassword.value = "";
}

async function saveSettings(e) {
    e.preventDefault();
    const a = app();
    if (!a) return;
    el.settingsSave.disabled = true;
    try {
        await a.SaveSettings(el.setBroker.value.trim(), el.setPort.value.trim(), el.setUser.value.trim(), el.setPassword.value);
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
el.aboutBack.addEventListener("click", (e) => { if (e.target === el.aboutBack) hideAbout(); });

document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape") return;
    hideAbout();
    closeSettings();
});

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

    // Ask the relay for a fresh state when someone comes back to the panel.
    const wake = () => { if (!document.hidden && status && status.connected) a.Refresh().catch(() => {}); };
    document.addEventListener("visibilitychange", wake);
    window.addEventListener("focus", wake);
})();
