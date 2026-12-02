// didban status page: polls api/status, api/history and, when they are
// configured, api/tunnel and api/travel, and draws them. On a travel node it
// also saves and joins Wi-Fi networks and opens the portal window.
// No libraries, so the page loads where no CDN is reachable.
"use strict";

const $ = (id) => document.getElementById(id);
const SVG = "http://www.w3.org/2000/svg";

const HARDWARE = [
  ["bmp180", "BMP180", "0x77", "temperature and pressure"],
  ["ds3231", "DS3231", "0x68", "real-time clock"],
  ["pcf8591", "PCF8591", "0x48", "4-channel ADC"],
  ["buzzer", "PCF8574", "0x20", "buzzer (bit 7, active-low)"],
  ["joystick", "Joystick", "0x20 + GPIO 20", "5-way switch: directions on PCF8574 bits 0–3, centre on BCM 20"],
  ["ds18b20", "DS18B20", "1-Wire", "temperature probe (optional)"],
  ["oled", "SSD1306", "SPI0 · DC 16 · RST 19", "128×64 OLED: clock, temperature, tunnel; on a travel node the uplink and the page's address (joystick ◀ ▶ switches)"],
  ["led", "LED1", "GPIO 26", "the tunnel light (see the travel section's light table)"],
  ["led2", "LED2", "0x20 bit 4", "the uplink light on a travel node"],
  ["lcd", "LCD", "", "character display (optional)"],
];

let zone = "Asia/Tehran";
let pollMs = 15000;
let last = null; // last good status
let lastFetch = 0;
let failing = false;

function el(tag, attrs = {}, ...children) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
  for (const c of children) n.append(c);
  return n;
}

function svg(tag, attrs = {}) {
  const n = document.createElementNS(SVG, tag);
  for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
  return n;
}

function fmtTime(d, withSeconds) {
  return new Intl.DateTimeFormat("en-GB", {
    timeZone: zone, hour: "2-digit", minute: "2-digit",
    ...(withSeconds ? { second: "2-digit" } : {}),
  }).format(d);
}

function fmtDate(d) {
  return new Intl.DateTimeFormat("en-CA", { timeZone: zone, year: "numeric", month: "2-digit", day: "2-digit" }).format(d);
}

function fmtDuration(sec) {
  sec = Math.abs(Math.round(sec));
  const d = Math.floor(sec / 86400), h = Math.floor(sec % 86400 / 3600), m = Math.floor(sec % 3600 / 60), s = sec % 60;
  if (d) return `${d} d ${h} h`;
  if (h) return `${h} h ${m} m`;
  if (m) return `${m} m ${s} s`;
  return `${s} s`;
}

function setValue(id, text, unit) {
  const n = $(id);
  n.textContent = text;
  if (unit) n.append(el("small", {}, unit));
}

async function getJSON(path) {
  const res = await fetch(path, { cache: "no-store" });
  if (!res.ok) throw new Error(`${path}: HTTP ${res.status}`);
  return res.json();
}

// shortVersion keeps a tag as is and turns an untagged build's pseudo-version
// into "rev 35bcfdb" (plus "dirty" for a build from a modified tree).
function shortVersion(v) {
  if (!v || !v.startsWith("v0.0.0-")) return v || "";
  const rev = v.match(/rev-([0-9a-f]{7})/);
  return `rev ${rev ? rev[1] : "unknown"}${v.endsWith("dirty") ? " (dirty)" : ""}`;
}

// --- status ---------------------------------------------------------------

function renderStatus(s) {
  zone = s.timezone || zone;
  pollMs = Math.max(5, s.poll_seconds || 15) * 1000;
  document.title = `didban · ${s.host}`;
  $("host").textContent = s.host;
  $("today").textContent = `${new Intl.DateTimeFormat("en-GB", { timeZone: zone, weekday: "long", day: "numeric", month: "long" }).format(new Date(s.now))} · readings every ${s.poll_seconds} s from the sensor HAT on ${s.host}.`;

  const r = s.reading || {};

  // A DS18B20 probe is the room; the BMP180 sits over the Pi's CPU and reads
  // the board's heat, so it is the fallback.
  const probe = (r.probes || [])[0];
  if (probe) {
    setValue("temp", probe.celsius.toFixed(1), "°C");
    $("temp-sub").textContent = `DS18B20 probe${r.temperature_c != null ? ` · board ${r.temperature_c.toFixed(1)} °C (BMP180)` : ""}`;
  } else {
    setValue("temp", r.temperature_c != null ? r.temperature_c.toFixed(1) : "–", r.temperature_c != null ? "°C" : "");
    $("temp-sub").textContent = r.rtc_temperature_c != null
      ? `BMP180, board heat · RTC die ${r.rtc_temperature_c.toFixed(2)} °C`
      : "BMP180, board heat";
  }
  renderProbes(r.probes || []);
  if (s.joystick) renderJoystick(s.joystick);
  $("joystick-panel").hidden = !(s.sensors || {}).joystick;
  $("tunnel").hidden = !s.tunnel;
  $("travel").hidden = !s.travel;
  const LED = { "up": ["ok", "LED steady: up"], "busy": ["ok", "LED flickering: data moving"], "fail-open": ["bad", "LED slow blink: fail-open"], "api-down": ["bad", "LED double flash: API down"], "off": ["", "LED off"] };
  const [cls, text] = LED[s.led] || ["", ""];
  $("tun-led").className = `chip ${cls}`;
  $("tun-led").textContent = text;
  $("tun-led").hidden = !s.led;

  if (r.pressure_pa != null) setValue("pressure", (r.pressure_pa / 100).toFixed(1), "hPa");
  else setValue("pressure", "–");

  renderClock(r, s.rtc_drift_seconds);

  setValue("uptime", fmtDuration((new Date(s.now) - new Date(s.started)) / 1000));
  $("uptime-sub").textContent = `up since ${fmtDate(new Date(s.started))} ${fmtTime(new Date(s.started))} · ${shortVersion(s.version)}`;

  renderADC(r.adc || []);
  renderHardware(s.sensors || {});
}

function renderClock(r, drift) {
  const sub = $("clock-sub");
  sub.className = "sub";
  if (!r.rtc_time) {
    setValue("clock", "–");
    sub.textContent = "no RTC reading";
    return;
  }
  const t = new Date(r.rtc_time);
  setValue("clock", fmtTime(t, true));
  if (drift == null) {
    sub.textContent = "real-time clock";
  } else if (Math.abs(drift) < 2) {
    sub.textContent = "in step with the Pi's clock";
    sub.classList.add("green");
  } else {
    const date = fmtDate(t) !== fmtDate(new Date(r.at)) ? ` (holds ${fmtDate(t)})` : "";
    sub.textContent = `${fmtDuration(drift)} ${drift > 0 ? "ahead of" : "behind"} the Pi${date}`;
    sub.classList.add("orange");
  }
}

function renderADC(channels) {
  const ul = $("adc");
  if (!channels.length) {
    ul.replaceChildren(el("li", { class: "empty" }, "No ADC reading."));
    return;
  }
  ul.replaceChildren(...channels.map((c) => {
    const bar = el("span");
    bar.style.width = `${Math.max(1, c.raw / 255 * 100).toFixed(1)}%`;
    return el("li", {},
      el("span", { class: "name" }, c.label || `ain${c.index}`),
      el("span", { class: "bar", role: "meter", "aria-valuemin": "0", "aria-valuemax": "255", "aria-valuenow": String(c.raw) }, bar),
      el("span", { class: "num" }, `${c.volts.toFixed(2)} V `, el("small", {}, `(${c.raw})`)));
  }));
}

function renderProbes(probes) {
  const ul = $("probes");
  if (!probes.length) {
    ul.replaceChildren(el("li", { class: "empty" }, "No DS18B20 on the 1-Wire bus."));
    return;
  }
  ul.replaceChildren(...probes.map((p) => el("li", {},
    el("span", { class: "grow" }, el("span", { class: "name" }, `${p.celsius.toFixed(2)} °C`), el("br"), el("code", {}, p.id)))));
}

let lastPress = null;

function renderJoystick(js) {
  const held = new Set(js.pressed || []);
  const newest = (js.recent || [])[0];
  const fresh = newest && newest.at !== lastPress;
  document.querySelectorAll(".key").forEach((k) => {
    const key = k.dataset.key;
    k.classList.toggle("held", held.has(key));
    k.querySelector("b").textContent = String((js.counts || {})[key] || 0);
    if (fresh && newest.key === key && !held.has(key)) {
      k.classList.add("flash");
      setTimeout(() => k.classList.remove("flash"), 600);
    }
  });
  if (newest) lastPress = newest.at;
  const recent = js.recent || [];
  $("joy-recent").replaceChildren(...recent.slice(0, 6).map((p) =>
    el("li", {}, el("span", { class: "grow" }, p.key), el("span", { class: "muted" }, `${fmtDate(new Date(p.at))} ${fmtTime(new Date(p.at), true)}`))));
  $("joy-note").textContent = recent.length
    ? "Lit while held; numbers are presses since the daemon started."
    : "Press the joystick on the board: the key lights here and the press is counted.";
}

// The joystick is polled fast, but only while the page is visible.
async function refreshJoystick() {
  if (!document.hidden && last && (last.sensors || {}).joystick) {
    try {
      renderJoystick(await getJSON("api/joystick"));
    } catch {
      // the status banner reports an unreachable daemon.
    }
  }
  setTimeout(refreshJoystick, 400);
}

function renderHardware(found) {
  $("hardware").replaceChildren(...HARDWARE.map(([key, chip, addr, what]) => {
    const ok = !!found[key];
    const optional = { lcd: "off", ds18b20: "not attached" };
    const state = ok
      ? el("span", { class: "chip ok" }, "found")
      : el("span", { class: key in optional ? "chip" : "chip bad" }, optional[key] || "missing");
    return el("li", {},
      el("span", { class: "grow" }, el("span", { class: "name" }, chip), " ", addr ? el("code", {}, addr) : "", el("br"), el("span", { class: "muted small" }, what)),
      state);
  }));
  document.querySelectorAll("[data-beep]").forEach((b) => {
    if (!found.buzzer) b.disabled = true;
  });
}

// --- tunnel ---------------------------------------------------------------

function fmtBytes(b) {
  const units = ["B", "kB", "MB", "GB", "TB"];
  let i = 0;
  while (b >= 1000 && i < units.length - 1) { b /= 1000; i++; }
  return [b.toFixed(b < 10 && i ? 2 : b < 100 && i ? 1 : 0), units[i]];
}

function fmtRate(bps) {
  const [n, u] = fmtBytes(bps || 0);
  return `${n} ${u}/s`;
}

function renderTunnel(t) {
  const err = $("tunnel-error");
  err.hidden = t.ok;
  if (!t.ok) err.textContent = `No answer from the tunnel's API: ${t.error || "unknown error"}. The router sends the traffic direct while sing-box is down.`;

  const sub = $("tun-exit-sub");
  sub.className = "sub";
  setValue("tun-exit", t.exit || "–");
  $("tun-exit").classList.add("long");
  const active = (t.exits || []).find((e) => e.active);
  if (t.now === "direct") {
    sub.textContent = `${t.selector} → direct: FAIL-OPEN, the exits are down`;
    sub.classList.add("red");
  } else if (t.now && t.now !== t.exit) {
    sub.textContent = `${t.selector} → ${t.now}${active && active.delay_ms ? ` · ${active.delay_ms} ms` : ""}`;
  } else {
    sub.textContent = t.now ? `${t.selector} → ${t.now} (pinned by hand)` : t.selector;
  }

  const [dn, du] = fmtBytes(t.down_bps || 0), [un, uu] = fmtBytes(t.up_bps || 0);
  setValue("tun-down", dn, `${du}/s`);
  setValue("tun-up", un, `${uu}/s`);
  $("tun-down-sub").textContent = `${fmtBytes(t.download_total || 0).join(" ")} since sing-box started`;
  $("tun-up-sub").textContent = `${fmtBytes(t.upload_total || 0).join(" ")} since sing-box started`;

  const flows = t.flows || [];
  const busy = flows.filter((f) => f.down_bps + f.up_bps > 0).length;
  setValue("tun-flows", String(flows.length));
  $("tun-flows-sub").textContent = `${busy} moving data now`;

  $("tun-exits").replaceChildren(...(t.exits || []).map((e) => {
    let chip;
    if (e.type === "Direct") chip = el("span", { class: e.active ? "chip bad" : "chip" }, e.active ? "in use: fail-open" : "fail-open");
    else if (e.delay_ms == null) chip = el("span", { class: "chip" }, "not probed");
    else if (e.delay_ms === 0) chip = el("span", { class: "chip bad" }, "probe failed");
    else chip = el("span", { class: e.active ? "chip ok" : "chip" }, `${e.delay_ms} ms`);
    const when = e.at ? ` · probed ${fmtTime(new Date(e.at), true)}` : "";
    return el("li", {},
      el("span", { class: "grow" }, el("span", { class: "name" }, e.name), e.active ? el("span", { class: "green small" }, "  ● in use") : "", el("br"),
        el("span", { class: "muted small" }, `${e.type}${when}`)),
      chip);
  }));
  if (!(t.exits || []).length) $("tun-exits").replaceChildren(el("li", { class: "empty" }, "No exits reported."));

  const now = new Date(t.at);
  const shown = flows.slice(0, 60);
  $("tun-flows-note").textContent = flows.length > shown.length ? `· busiest ${shown.length} of ${flows.length}` : "";
  const rows = shown.map((f) => {
    const idle = f.down_bps + f.up_bps === 0;
    return el("tr", idle ? { class: "idle" } : {},
      el("td", { class: "host" }, f.host || f.dest, el("small", {}, `${f.network} ${f.dest}`)),
      el("td", {}, el("code", {}, f.exit || "–")),
      el("td", {}, fmtDuration((now - new Date(f.start)) / 1000)),
      el("td", { class: "num" }, idle ? "–" : fmtRate(f.down_bps)),
      el("td", { class: "num" }, idle ? "–" : fmtRate(f.up_bps)),
      el("td", { class: "num" }, fmtBytes(f.download).join(" ")),
      el("td", { class: "num" }, fmtBytes(f.upload).join(" ")));
  });
  $("tun-flow-rows").replaceChildren(...(rows.length ? rows : [el("tr", {}, el("td", { colspan: "7", class: "empty" }, "No flows open right now."))]));
}

// The tunnel is polled every 2 s, but only while the page is visible (and
// once regardless, so a page opened in the background is not empty).
let tunnelDrawn = false;

async function refreshTunnel() {
  if (last && last.tunnel && (!document.hidden || !tunnelDrawn)) {
    tunnelDrawn = true;
    try {
      renderTunnel(await getJSON("api/tunnel"));
    } catch {
      // the status banner reports an unreachable daemon.
    }
  }
  setTimeout(refreshTunnel, 2000);
}

async function refreshTunnelHistory() {
  if (last && last.tunnel) {
    try {
      const points = (await getJSON("api/tunnel/history")).map((p) => ({ t: new Date(p.t).getTime(), v: p.down_bps / 1e6 }));
      drawChart($("chart-tunnel"), points, "MB/s", "green", 2);
    } catch {
      // the status banner reports an unreachable daemon.
    }
  }
  setTimeout(refreshTunnelHistory, 60e3);
}

// --- travel node ----------------------------------------------------------

const MODE = { uplink: ["ok", "on Wi-Fi"], setup: ["warn", "setup Wi-Fi"], searching: ["bad", "searching"] };

// What each light pattern means; the same names as /api/status's led and led2.
const LIGHTS = {
  "up": ["ok", "LED1 steady", "the tunnel is up and idle"],
  "busy": ["ok", "LED1 flicker", "the tunnel is up and data moves; faster with more data"],
  "exits-down": ["bad", "LED1 fast blink", "the tunnel's API answers, but no exit passes its probe"],
  "api-down": ["bad", "LED1 double flash", "the tunnel's API does not answer (Pasadizo is down)"],
  "fail-open": ["bad", "LED1 slow blink", "the selector is on direct"],
  "portal": ["warn", "LED1 triple flash", "the portal window: the LAN goes out without the tunnel"],
  "joined": ["ok", "LED2 steady", "joined a saved network with a good signal"],
  "weak": ["warn", "LED2 slow blink", "joined, but the signal is weak"],
  "setup": ["warn", "LED2 double flash", "the setup network is up: join it and open the page"],
  "searching": ["bad", "LED2 fast blink", "looking for a saved network"],
};
const LIGHT_ORDER = ["up", "busy", "exits-down", "api-down", "portal", "joined", "weak", "setup", "searching"];

function renderLights(led1, led2) {
  for (const [id, name] of [["trv-led1", led1], ["trv-led2", led2]]) {
    const l = LIGHTS[name];
    $(id).hidden = !l;
    if (l) {
      $(id).className = `chip ${l[0]}`;
      $(id).textContent = `${l[1]}: ${l[2]}`;
    }
  }
  $("trv-lights").replaceChildren(...LIGHT_ORDER.map((k) => {
    const [cls, what, means] = LIGHTS[k];
    const now = k === led1 || k === led2;
    return el("li", {}, el("span", { class: `chip ${now ? cls : ""}` }, now ? `${what} · now` : what), el("span", { class: "grow" }, means));
  }));
}

async function send(method, path, body) {
  const res = await fetch(path, { method, headers: { "Content-Type": "application/json" }, body: body === undefined ? undefined : JSON.stringify(body) });
  if (!res.ok) throw new Error((await res.text()).trim() || res.statusText);
  return res.status === 204 ? null : res.json();
}

function renderTravel(t) {
  const [cls, text] = MODE[t.mode] || ["", t.mode];
  $("trv-mode").className = `chip ${cls}`;
  $("trv-mode").textContent = text;
  $("travel-error").hidden = !t.error;
  $("travel-error").textContent = t.error ? `NetworkManager: ${t.error}` : "";

  const up = t.uplink || {};
  $("trv-uplink").textContent = t.mode === "uplink" ? up.connection : (t.mode === "setup" ? "setup network" : "none");
  $("trv-uplink-sub").textContent = t.mode === "uplink"
    ? `${t.signal ? `${t.signal}% signal${t.weak ? " (weak)" : ""} · ` : ""}${(up.addresses || [])[0] || "no address"}${up.gateway ? ` · gateway ${up.gateway}` : ""}`
    : (t.mode === "setup" ? `access point ${t.setup_connection} on ${up.name}` : "no saved network in range yet");
  $("trv-addr").textContent = t.mode === "setup" ? t.setup_address : t.lan_address;
  $("trv-addr-sub").textContent = t.mode === "setup" ? "on the setup network" : `on the LAN (${(t.lan || {}).name || "bridge"})`;

  const clients = t.clients || [];
  const lan = clients.filter((c) => c.network === "lan");
  $("trv-count").textContent = String(lan.length);
  $("trv-count-sub").textContent = `on the LAN${clients.length > lan.length ? ` · ${clients.length - lan.length} on the setup network` : ""}`;
  $("trv-clients").replaceChildren(...(clients.length ? clients.map((c) => el("li", {},
    el("span", { class: "name grow" }, c.name || "unnamed"),
    el("code", {}, c.ip),
    el("code", {}, c.mac),
    el("span", { class: `chip ${c.network === "lan" ? "ok" : "warn"}` }, c.network))) : [el("li", { class: "empty" }, "No device has an address yet.")]));
  if (last) renderLights(last.led, last.led2);

  const until = t.portal_until ? new Date(t.portal_until) : null;
  $("trv-portal").textContent = until ? `until ${fmtTime(until, true)}` : "off";
  $("trv-portal-end").hidden = !until;

  const rows = (t.saved || []).map((n) => {
    const join = el("button", { class: "button small", type: "button" }, n.active ? "joined" : "join");
    join.disabled = n.active;
    join.addEventListener("click", () => act(() => send("POST", `api/travel/networks/${n.uuid}/connect`), `joining ${n.ssid}…`));
    const prio = el("button", { class: "button small", type: "button", title: "Change the priority" }, `prio ${n.priority}`);
    prio.addEventListener("click", () => {
      const v = prompt(`Priority for ${n.ssid} (higher is tried first)`, n.priority);
      if (v !== null && v.trim() !== "") act(() => send("PUT", `api/travel/networks/${n.uuid}/priority`, { priority: Number(v) }), "saved");
    });
    const forget = el("button", { class: "button small", type: "button" }, "forget");
    forget.addEventListener("click", () => { if (confirm(`Forget ${n.ssid}?`)) act(() => send("DELETE", `api/travel/networks/${n.uuid}`), "forgotten"); });
    // A trusted network is the phone's own hotspot: its gateway (the phone)
    // may use this page and the app with the token.
    const trust = el("button", { class: "button small", type: "button", title: "Trust this network's gateway (your phone's hotspot) with the token" }, n.trusted ? "trusted" : "trust");
    trust.addEventListener("click", () => act(() => send("PUT", `api/travel/networks/${n.uuid}/trusted`, { trusted: !n.trusted }), n.trusted ? "no longer trusted" : "trusted"));
    return el("li", {}, el("span", { class: "name grow" }, n.ssid), trust, prio, join, forget);
  });
  $("trv-saved").replaceChildren(...(rows.length ? rows : [el("li", { class: "empty" }, "No saved network. Add your phone's hotspot below.")]));
}

async function act(fn, done) {
  const state = $("trv-act-state");
  state.textContent = "…";
  try {
    await fn();
    state.textContent = done;
  } catch (e) {
    state.textContent = e.message;
  }
  refreshTravelNow();
  setTimeout(() => { state.textContent = ""; }, 5000);
}

async function scan() {
  $("trv-scan").replaceChildren(el("li", { class: "empty" }, "Scanning…"));
  try {
    const seen = await getJSON("api/travel/scan");
    const form = $("trv-add");
    const rows = seen.map((n) => {
      const pick = el("button", { class: "button small", type: "button" }, "use");
      pick.addEventListener("click", () => { form.ssid.value = n.ssid; form.psk.focus(); });
      return el("li", {}, el("span", { class: "name grow" }, `${n.in_use ? "● " : ""}${n.ssid}`), el("code", {}, `${n.signal}% ${n.security || "open"}`), pick);
    });
    $("trv-scan").replaceChildren(...(rows.length ? rows : [el("li", { class: "empty" }, "Nothing in range. On the setup network the radio sees little.")]));
  } catch (e) {
    $("trv-scan").replaceChildren(el("li", { class: "empty" }, e.message));
  }
}

let travelTimer = 0;

async function refreshTravelNow() {
  clearTimeout(travelTimer);
  if (last && last.travel) {
    try {
      renderTravel(await getJSON("api/travel"));
    } catch {
      // the status banner reports an unreachable daemon.
    }
  }
  travelTimer = setTimeout(refreshTravelNow, 4000);
}

function setupTravel() {
  $("trv-scan-btn").addEventListener("click", scan);
  $("trv-portal-btn").addEventListener("click", () => act(() => send("POST", "api/travel/portal", { minutes: 5 }), "portal open: log in now"));
  $("trv-portal-end").addEventListener("click", () => act(() => send("DELETE", "api/travel/portal"), "portal closed"));
  $("trv-add").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const f = ev.target;
    const state = $("trv-add-state");
    state.textContent = `saving ${f.ssid.value} and joining it… the page may drop for a moment`;
    try {
      await send("POST", "api/travel/networks", { ssid: f.ssid.value, psk: f.psk.value, priority: Number(f.priority.value) });
      state.textContent = "joined";
      f.reset();
    } catch (e) {
      state.textContent = e.message;
    }
    refreshTravelNow();
  });
}

// --- liveness -------------------------------------------------------------

function renderLive() {
  const live = $("live");
  live.classList.remove("ok", "stale", "down");
  if (failing || !last) {
    live.classList.add("down");
    $("age").textContent = last ? "daemon not answering" : "connecting";
    return;
  }
  const at = last.reading ? new Date(last.reading.at) : null;
  if (!at) {
    live.classList.add("stale");
    $("age").textContent = "no reading yet";
    return;
  }
  // Age by the server's clock, plus the time since we asked it.
  const age = (new Date(last.now) - at) / 1000 + (Date.now() - lastFetch) / 1000;
  live.classList.add(age < pollMs / 1000 * 3 ? "ok" : "stale");
  $("age").textContent = `read ${fmtDuration(age)} ago`;
}

async function refreshStatus() {
  try {
    last = await getJSON("api/status");
    lastFetch = Date.now();
    failing = false;
    $("error").hidden = true;
    renderStatus(last);
  } catch (e) {
    failing = true;
    $("error").textContent = `Cannot reach the didban daemon: ${e.message}. The numbers below are the last ones it sent.`;
    $("error").hidden = false;
  }
  renderLive();
  setTimeout(refreshStatus, pollMs);
}

// --- history charts -------------------------------------------------------

function drawChart(fig, points, unit, color, digits) {
  if (points.length < 2) {
    fig.replaceChildren(el("p", { class: "empty" }, "Collecting… one point a minute."));
    return;
  }
  const W = 600, H = 190, L = 46, R = 10, T = 10, B = 24;
  const x0 = points[0].t, x1 = points[points.length - 1].t;
  let y0 = Math.min(...points.map((p) => p.v)), y1 = Math.max(...points.map((p) => p.v));
  const pad = Math.max((y1 - y0) * 0.15, digits ? 0.3 : 0.5);
  y0 -= pad; y1 += pad;
  const sx = (t) => L + (t - x0) / Math.max(1, x1 - x0) * (W - L - R);
  const sy = (v) => T + (1 - (v - y0) / (y1 - y0)) * (H - T - B);

  const root = svg("svg", { viewBox: `0 0 ${W} ${H}`, role: "img", "aria-label": `${unit} over the last ${fmtDuration((x1 - x0) / 1000)}` });
  for (let i = 0; i <= 3; i++) {
    const v = y0 + (y1 - y0) * i / 3, y = sy(v);
    root.append(svg("line", { class: "grid", x1: L, x2: W - R, y1: y, y2: y }));
    const label = svg("text", { class: "axis", x: L - 6, y: y + 4, "text-anchor": "end" });
    label.textContent = v.toFixed(digits);
    root.append(label);
  }
  [[x0, "start"], [(x0 + x1) / 2, "middle"], [x1, "end"]].forEach(([t, anchor]) => {
    const label = svg("text", { class: "axis", x: sx(t), y: H - 6, "text-anchor": anchor });
    label.textContent = fmtTime(new Date(t));
    root.append(label);
  });

  const line = points.map((p) => `${sx(p.t).toFixed(1)},${sy(p.v).toFixed(1)}`).join(" ");
  root.append(svg("polygon", { class: `area ${color}`, points: `${sx(x0)},${H - B} ${line} ${sx(x1)},${H - B}` }));
  root.append(svg("polyline", { class: `line ${color}`, points: line }));
  const cursor = svg("line", { class: "cursor", y1: T, y2: H - B, visibility: "hidden" });
  const dot = svg("circle", { class: `dot ${color}`, r: 4.5, visibility: "hidden" });
  root.append(cursor, dot);

  const min = points.reduce((a, p) => (p.v < a.v ? p : a)), max = points.reduce((a, p) => (p.v > a.v ? p : a));
  const left = el("span"), right = el("span");
  const idle = () => {
    left.replaceChildren(`min `, el("b", {}, `${min.v.toFixed(digits)} ${unit}`), ` at ${fmtTime(new Date(min.t))}`);
    right.replaceChildren(`max `, el("b", {}, `${max.v.toFixed(digits)} ${unit}`), ` at ${fmtTime(new Date(max.t))}`);
    cursor.setAttribute("visibility", "hidden");
    dot.setAttribute("visibility", "hidden");
  };
  root.addEventListener("pointermove", (ev) => {
    const box = root.getBoundingClientRect();
    const t = x0 + ((ev.clientX - box.left) / box.width * W - L) / (W - L - R) * (x1 - x0);
    const p = points.reduce((a, q) => (Math.abs(q.t - t) < Math.abs(a.t - t) ? q : a));
    cursor.setAttribute("x1", sx(p.t)); cursor.setAttribute("x2", sx(p.t));
    dot.setAttribute("cx", sx(p.t)); dot.setAttribute("cy", sy(p.v));
    cursor.setAttribute("visibility", "visible"); dot.setAttribute("visibility", "visible");
    left.replaceChildren(el("b", {}, `${p.v.toFixed(digits)} ${unit}`), ` at ${fmtTime(new Date(p.t))}`);
    right.replaceChildren("");
  });
  root.addEventListener("pointerleave", idle);
  idle();
  fig.replaceChildren(root, el("figcaption", {}, left, right));
}

function renderTrend(points) {
  const sub = $("pressure-sub");
  sub.className = "sub";
  if (points.length < 2 || points[points.length - 1].t - points[0].t < 3600e3) {
    sub.textContent = "trend after an hour of data";
    return;
  }
  const now = points[points.length - 1];
  const target = now.t - 3 * 3600e3;
  const then = points.reduce((a, p) => (Math.abs(p.t - target) < Math.abs(a.t - target) ? p : a));
  const delta = now.v - then.v;
  const span = fmtDuration((now.t - then.t) / 1000);
  if (Math.abs(delta) < 0.5) {
    sub.textContent = `steady over ${span}`;
  } else {
    sub.textContent = `${delta > 0 ? "▲ rising" : "▼ falling"} ${Math.abs(delta).toFixed(1)} hPa in ${span}`;
    sub.classList.add(delta > 0 ? "green" : "orange");
  }
}

async function refreshHistory() {
  try {
    const samples = await getJSON("api/history");
    const series = (key, scale) => samples
      .filter((s) => s[key] != null)
      .map((s) => ({ t: new Date(s.t).getTime(), v: s[key] * scale }));
    drawChart($("chart-temp"), series("temperature_c", 1), "°C", "pink", 1);
    const pressure = series("pressure_pa", 0.01);
    drawChart($("chart-pressure"), pressure, "hPa", "aqua", 1);
    renderTrend(pressure);
  } catch {
    // the status banner already says the daemon is unreachable.
  }
  setTimeout(refreshHistory, 60e3);
}

// --- buzzer ---------------------------------------------------------------

async function beep(count, buttons) {
  buttons.forEach((b) => { b.disabled = true; });
  const state = $("beep-state");
  state.textContent = "beeping…";
  try {
    const res = await fetch("api/beep", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ count }) });
    state.textContent = res.ok ? "done" : (await res.text()).trim();
  } catch (e) {
    state.textContent = e.message;
  }
  buttons.forEach((b) => { b.disabled = false; });
  setTimeout(() => { state.textContent = ""; }, 3000);
}

document.addEventListener("DOMContentLoaded", () => {
  const buttons = [...document.querySelectorAll("[data-beep]")];
  buttons.forEach((b) => b.addEventListener("click", () => beep(Number(b.dataset.beep), buttons)));
  refreshStatus();
  refreshHistory();
  refreshJoystick();
  refreshTunnel();
  setupTravel();
  setTimeout(refreshTravelNow, 500);
  setTimeout(refreshTunnelHistory, 1500);
  setInterval(renderLive, 1000);
});
