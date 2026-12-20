"use strict";

// ---------- tiny helpers ----------
const $ = (sel) => document.querySelector(sel);

// h("div.card", {onclick: fn}, child, "text") builds DOM without innerHTML,
// so app names and window titles can never inject markup.
function h(tag, attrs, ...kids) {
  const [name, ...classes] = tag.split(".");
  const el = document.createElement(name || "div");
  if (classes.length) el.className = classes.join(" ");
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "dataset") Object.assign(el.dataset, v);
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const kid of kids.flat()) {
    if (kid === null || kid === undefined || kid === false) continue;
    el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return el;
}

function svg(path) {
  const ns = "http://www.w3.org/2000/svg";
  const s = document.createElementNS(ns, "svg");
  s.setAttribute("viewBox", "0 0 24 24");
  s.setAttribute("fill", "none");
  s.setAttribute("stroke", "currentColor");
  s.setAttribute("stroke-width", "2");
  s.setAttribute("stroke-linecap", "round");
  s.setAttribute("stroke-linejoin", "round");
  for (const d of path) {
    const p = document.createElementNS(ns, "path");
    p.setAttribute("d", d);
    s.append(p);
  }
  return s;
}

const SPECIALS = {
  master: { label: "Master output", desc: "Default output device", icon: ["M11 5 6 9H2v6h4l5 4V5z", "M15.5 8.5a5 5 0 0 1 0 7", "M19 5a10 10 0 0 1 0 14"] },
  focused: { label: "Focused window", desc: "Whatever app you're in", icon: ["M3 4h18v12H3z", "M8 20h8", "M12 16v4", "M9 10l2 2 4-4"] },
  games: { label: "Steam games", desc: "Anything Steam launched", icon: ["M6 12h4", "M8 10v4", "M15 11h.01", "M18 13h.01", "M17.3 6H6.7a4 4 0 0 0-4 3.6L2 15.5A2.5 2.5 0 0 0 6.5 17l1.3-2h8.4l1.3 2a2.5 2.5 0 0 0 4.5-1.5l-.7-5.9A4 4 0 0 0 17.3 6z"] },
  rest: { label: "Everything else", desc: "Streams no other slider has", icon: ["M4 6h16", "M4 12h16", "M4 18h10"] },
  mic: { label: "Microphone", desc: "Default input device", icon: ["M12 2a3 3 0 0 0-3 3v7a3 3 0 0 0 6 0V5a3 3 0 0 0-3-3z", "M19 10v2a7 7 0 0 1-14 0v-2", "M12 19v3"] },
};
const PROC_ICON = ["M4 17l6-6-6-6", "M12 19h8"];

const COLORS = ["#e74c3c", "#e67e22", "#f1c40f", "#27ae60", "#16a085", "#2980b9", "#8e44ad", "#c0392b", "#d35400", "#2c3e50"];
function avatar(name) {
  const c = COLORS[[...name].reduce((a, ch) => a + ch.charCodeAt(0), 0) % COLORS.length];
  const el = h("span.avatar", { "aria-hidden": "true" }, (name.trim()[0] || "?").toUpperCase());
  el.style.background = c;
  return el;
}

// ---------- state ----------
let state = null;           // last state from the daemon
let cfg = null;             // config being edited (source of truth for the UI)
let appsAll = [];           // installed apps (all, with .likely)
let appsById = new Map();
let pickerSlider = -1;
let lastLayoutKey = "";
let saving = Promise.resolve();
let lastLocalEdit = 0;

const api = {
  async state() { return (await fetch("/api/state")).json(); },
  async apps() { return (await fetch("/api/apps?all=1")).json(); },
  async save(c) {
    const r = await fetch("/api/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json", "X-Faderd": "1" },
      body: JSON.stringify(c),
    });
    if (!r.ok) throw new Error((await r.text()).trim() || r.statusText);
    return r.json();
  },
  async ports() { return (await fetch("/api/ports")).json(); },
  async rescan() {
    const r = await fetch("/api/rescan", { method: "POST", headers: { "X-Faderd": "1" } });
    if (!r.ok) throw new Error(r.statusText);
  },
};

let toastTimer;
function toast(msg, err) {
  const t = $("#toast");
  t.textContent = msg;
  t.className = "toast" + (err ? " err" : "");
  t.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (t.hidden = true), err ? 5000 : 1600);
}

function save(msg) {
  lastLocalEdit = Date.now();
  const snapshot = JSON.parse(JSON.stringify(cfg));
  saving = saving.then(async () => {
    try {
      cfg = await api.save(snapshot);
      if (msg) toast(msg);
    } catch (e) {
      toast("Couldn't save: " + e.message, true);
    }
    render(true);
  });
  render(true);
}

// ---------- labels ----------
function targetInfo(t) {
  if (SPECIALS[t]) return { label: SPECIALS[t].label, kind: "", visual: () => h("span.sym", {}, svg(SPECIALS[t].icon)) };
  if (t.startsWith("app:")) {
    const id = t.slice(4);
    const app = appsById.get(id);
    const name = app ? app.name : id;
    return { label: name, kind: app && app.steam ? "Steam game" : app ? "" : "app not found", visual: () => appVisual(app, name) };
  }
  if (t.startsWith("proc:")) return { label: t.slice(5), kind: "process", visual: () => h("span.sym", {}, svg(PROC_ICON)) };
  return { label: t, kind: "", visual: () => avatar(t) };
}

function appVisual(app, name) {
  if (app && app.icon) {
    const img = h("img.ico", { src: "/api/icon?id=" + encodeURIComponent(app.id), alt: "", loading: "lazy" });
    img.addEventListener("error", () => img.replaceWith(avatar(name)), { once: true });
    return img;
  }
  return avatar(name);
}

function sliderCount() {
  const hw = state && state.serial && state.serial.connected ? state.serial.sliders : 0;
  return Math.max(cfg ? cfg.sliders.length : 0, hw);
}

function ensureSlider(i) {
  while (cfg.sliders.length <= i) cfg.sliders.push({ name: "", targets: [] });
}

// ---------- status bar ----------
function renderStatus() {
  const st = state;
  const box = $("#status");
  box.replaceChildren();
  const pill = (cls, label, value, title) =>
    h("span.pill", { title: title || "" }, h("span.dot." + cls), label, value ? h("b", {}, value) : null);

  const s = st.serial;
  box.append(s.connected
    ? pill("ok", "Mixer", `${s.sliders} sliders`, s.port)
    : pill("bad", "Mixer", s.error || "not connected", s.port));

  const a = st.audio;
  box.append(a.connected ? pill("ok", "Audio", "", a.server) : pill("bad", "Audio", a.error || "offline"));

  const f = st.focus;
  if (f.available && f.window) {
    const w = f.window;
    box.append(pill("ok", "Focus", w.caption || w.class || "—", `${w.class} (pid ${w.pid})`));
  } else if (f.available) {
    box.append(pill("warn", "Focus", "waiting for a window"));
  } else {
    box.append(pill("warn", "Focus", "unavailable", f.error || ""));
  }
}

// ---------- "mixer not connected" notice ----------
let ports = [];
let portsFetched = 0;

async function refreshPorts(force) {
  if (!force && Date.now() - portsFetched < 4000) return;
  portsFetched = Date.now();
  try { ports = await api.ports(); } catch { ports = []; }
  const dl = $("#port-list");
  dl.replaceChildren(...ports.map((p) => h("option", { value: p.path }, p.name)));
  renderNotice();
}

function renderNotice() {
  const box = $("#serial-notice");
  const s = state && state.serial;
  if (!s || s.connected) { box.hidden = true; return; }
  const others = ports.filter((p) => p.path !== s.port && p.device !== s.port);
  box.replaceChildren(
    h("div.notice-text", {},
      h("b", {}, "Mixer not connected"),
      h("span", {}, (s.error || "waiting for the board") + (/[.?!]$/.test(s.error || "") ? " " : ". "),
        others.length ? "Is your board one of these?" : "Plug the board in, or set its port under Hardware & settings."),
    ),
    others.length ? h("div.ports", {}, others.map((p) =>
      h("button", { type: "button", title: p.path, onclick: () => usePort(p) }, "Use " + p.name, h("small", {}, p.device)),
    )) : null,
  );
  box.hidden = false;
}

function usePort(p) {
  cfg.serial.port = p.path;
  fillHardware();
  save("Using " + p.name);
}

// ---------- slider cards ----------
function layoutKey() {
  return JSON.stringify([sliderCount(), cfg.sliders, appsAll.length]);
}

function render(force) {
  if (!state || !cfg) return;
  renderStatus();
  if (!state.serial.connected) refreshPorts(false);
  renderNotice();
  const key = layoutKey();
  const editing = document.activeElement && document.activeElement.classList.contains("name");
  if ((force || key !== lastLayoutKey) && !editing) {
    lastLayoutKey = key;
    buildCards();
  }
  updateLive();
  renderStreams();
  if ($("#picker").open) renderPicker();
}

function buildCards() {
  const box = $("#sliders");
  box.replaceChildren();
  const n = sliderCount();
  if (n === 0) {
    box.append(h("p.empty", {}, "No sliders yet. Plug in the mixer, or check the serial port under Hardware & settings."));
    return;
  }
  for (let i = 0; i < n; i++) {
    const sl = cfg.sliders[i] || { name: "", targets: [] };
    const nameInput = h("input.name", {
      value: sl.name || "", placeholder: `Slider ${i + 1}`, "aria-label": `Name for slider ${i + 1}`, maxlength: "40",
    });
    let nameTimer;
    nameInput.addEventListener("input", () => {
      clearTimeout(nameTimer);
      nameTimer = setTimeout(() => { ensureSlider(i); cfg.sliders[i].name = nameInput.value.trim(); save(); }, 500);
    });
    nameInput.addEventListener("keydown", (e) => { if (e.key === "Enter") nameInput.blur(); });
    nameInput.addEventListener("blur", () => setTimeout(() => render(true), 600));

    const targets = h("ul.targets");
    if (sl.targets.length === 0) targets.append(h("li.empty", {}, "Nothing assigned"));
    for (const t of sl.targets) {
      const info = targetInfo(t);
      targets.append(h("li.chip", {},
        info.visual(),
        h("span.label", { title: t }, info.label),
        info.kind ? h("span.kind", {}, info.kind) : null,
        h("button.remove", {
          type: "button", "aria-label": `Remove ${info.label}`, title: "Remove",
          onclick: () => { cfg.sliders[i].targets = cfg.sliders[i].targets.filter((x) => x !== t); save("Removed " + info.label); },
        }, "✕"),
      ));
    }

    box.append(h("article.card", { dataset: { slider: i } },
      h("div.card-head", {}, h("span.num", {}, i + 1), nameInput),
      h("div.fader", {},
        h("div.track", {}, h("div.fill"), h("div.knob")),
        h("div.fader-info", {},
          h("span.pct"),
          h("div.controls", {}, h("b", {}, "Controlling now"), h("span.now")),
        ),
      ),
      targets,
      h("button.add", { type: "button", onclick: () => openPicker(i) }, "+ Add apps or targets"),
    ));
  }
}

function updateLive() {
  const sliders = state.mixer.sliders;
  document.querySelectorAll(".card").forEach((card) => {
    const i = Number(card.dataset.slider);
    const s = sliders[i];
    const pct = card.querySelector(".pct");
    const fill = card.querySelector(".fill");
    const knob = card.querySelector(".knob");
    const now = card.querySelector(".now");
    if (s && s.known) {
      const v = Math.round(s.value * 100);
      pct.textContent = v + "%";
      pct.classList.remove("unknown");
      fill.style.height = v + "%";
      knob.style.bottom = v + "%";
    } else {
      pct.textContent = "no reading";
      pct.classList.add("unknown");
      fill.style.height = "0%";
      knob.style.bottom = "0%";
    }
    const ctl = s ? [...s.controls] : [];
    const tg = cfg.sliders[i] ? cfg.sliders[i].targets : [];
    if (tg.includes("master")) ctl.unshift("Master output");
    if (tg.includes("mic")) ctl.push("Microphone");
    now.textContent = ctl.length ? ctl.join(", ") : "—";
  });
}

// ---------- streams table ----------
function renderStreams() {
  const streams = state.mixer.streams;
  $("#stream-count").textContent = `(${streams.length})`;
  if (!$("#streams-panel").open) return;
  const body = $("#streams");
  body.replaceChildren();
  if (streams.length === 0) {
    body.append(h("tr", {}, h("td", { colspan: "6" }, h("span.empty", {}, "Nothing is playing"))));
    return;
  }
  for (const s of streams) {
    const sliders = s.sliders.length
      ? s.sliders.map((n) => h("span.tag", {}, n + 1))
      : [h("span.empty", {}, "none")];
    body.append(h("tr", {},
      h("td", {}, s.name, s.media && s.media !== s.name ? h("span.kind", {}, " — " + s.media) : null),
      h("td", { title: s.exe || "" }, s.binary || "—"),
      h("td", {}, s.pid || "—"),
      h("td", {}, s.steam || "—"),
      h("td.unit", { title: s.unit || "" }, s.unit || "—"),
      h("td", {}, sliders, s.focused ? h("span.tag.focus", {}, "focused") : null),
    ));
  }
}

// ---------- picker ----------
function openPicker(i) {
  ensureSlider(i);
  pickerSlider = i;
  $("#app-search").value = "";
  $("#proc-name").value = "";
  renderPicker();
  $("#picker").showModal();
  $("#app-search").focus();
}

function sliderLabel(i) {
  const n = cfg.sliders[i] && cfg.sliders[i].name;
  return n ? `${i + 1} · ${n}` : `Slider ${i + 1}`;
}

function toggleTarget(t, label) {
  const list = cfg.sliders[pickerSlider].targets;
  if (list.includes(t)) {
    cfg.sliders[pickerSlider].targets = list.filter((x) => x !== t);
    save("Removed " + label);
  } else {
    list.push(t);
    save("Added " + label);
  }
}

function elsewhere(t) {
  const out = [];
  cfg.sliders.forEach((s, i) => { if (i !== pickerSlider && s.targets.includes(t)) out.push(i + 1); });
  return out;
}

function renderPicker() {
  const i = pickerSlider;
  if (i < 0) return;
  $("#picker-title").textContent = "Assign to " + sliderLabel(i);
  const mine = cfg.sliders[i].targets;

  const sp = $("#specials");
  sp.replaceChildren();
  for (const [t, info] of Object.entries(SPECIALS)) {
    const other = elsewhere(t);
    sp.append(h("button.opt" + (mine.includes(t) ? ".on" : ""), { type: "button", onclick: () => toggleTarget(t, info.label) },
      h("span.sym", {}, svg(info.icon)),
      h("span.txt", {}, h("span.t", {}, info.label), h("span.d", {}, other.length ? `Also on slider ${other.join(", ")}` : info.desc)),
      h("span.tick", { "aria-hidden": "true" }, "✓"),
    ));
  }

  const q = $("#app-search").value.trim().toLowerCase();
  const all = $("#show-all").checked;
  const grid = $("#app-grid");
  grid.replaceChildren();
  const list = appsAll.filter((a) =>
    (all || a.likely || mine.includes("app:" + a.id)) &&
    (!q || a.name.toLowerCase().includes(q) || a.id.toLowerCase().includes(q)));
  if (list.length === 0) {
    grid.append(h("p.none", {}, q ? "No apps match." : "No apps found. Try “Show all apps”."));
  }
  for (const a of list) {
    const t = "app:" + a.id;
    const other = elsewhere(t);
    const desc = other.length ? `On slider ${other.join(", ")}`
      : a.steam ? "Steam game"
      : a.id === "steam" || a.flatpak === "com.valvesoftware.Steam" ? "The client only; for games use Steam games"
      : a.flatpak ? "Flatpak" : "";
    grid.append(h("button.opt" + (mine.includes(t) ? ".on" : ""), { type: "button", title: a.id, onclick: () => toggleTarget(t, a.name) },
      appVisual(a, a.name),
      h("span.txt", {}, h("span.t", {}, a.name), desc ? h("span.d", {}, desc) : null),
      h("span.tick", { "aria-hidden": "true" }, "✓"),
    ));
  }
}

async function loadApps() {
  try {
    appsAll = await api.apps();
  } catch {
    appsAll = [];
  }
  appsById = new Map(appsAll.map((a) => [a.id, a]));
}

function wirePicker() {
  $("#app-search").addEventListener("input", renderPicker);
  $("#show-all").addEventListener("change", renderPicker);
  $("#rescan").addEventListener("click", async () => {
    try {
      await api.rescan();
      await loadApps();
      render(true);
      toast(`Found ${appsAll.length} apps`);
    } catch (e) {
      toast("Rescan failed: " + e.message, true);
    }
  });
  const addProc = () => {
    const v = $("#proc-name").value.trim().toLowerCase().replace(/\.exe$/, "");
    if (!v) return;
    const t = "proc:" + v;
    if (!cfg.sliders[pickerSlider].targets.includes(t)) toggleTarget(t, v);
    $("#proc-name").value = "";
  };
  $("#proc-add").addEventListener("click", addProc);
  $("#proc-name").addEventListener("keydown", (e) => { if (e.key === "Enter") { e.preventDefault(); addProc(); } });
  $("#picker").addEventListener("close", () => { pickerSlider = -1; render(true); });
}

// ---------- hardware form ----------
function fillHardware() {
  const f = $("#hw");
  f.port.value = cfg.serial.port;
  f.baud.value = String(cfg.serial.baud);
  f.adc_max.value = cfg.serial.adc_max;
  f.noise.value = cfg.noise_reduction;
  f.invert.checked = cfg.invert;
  f.browser.value = cfg.ui.browser || "";
}

function wireHardware() {
  $("#hw").addEventListener("submit", (e) => {
    e.preventDefault();
    const f = e.target;
    cfg.serial.port = f.port.value.trim();
    cfg.serial.baud = Number(f.baud.value);
    cfg.serial.adc_max = Number(f.adc_max.value) || 1023;
    cfg.noise_reduction = f.noise.value;
    cfg.invert = f.invert.checked;
    cfg.ui.browser = f.browser.value.trim();
    save("Settings saved");
  });
}

// ---------- live updates ----------
function connect() {
  const es = new EventSource("/api/events");
  es.onmessage = (ev) => {
    $("#offline").hidden = true;
    state = JSON.parse(ev.data);
    // adopt config changes made elsewhere (hand edits), unless we just edited
    const incoming = JSON.stringify(state.config);
    if (!cfg || (Date.now() - lastLocalEdit > 2000 && incoming !== JSON.stringify(cfg))) {
      const first = !cfg;
      cfg = state.config;
      if (first || !$("#hw-panel").contains(document.activeElement)) fillHardware();
    }
    render(false);
  };
  es.onerror = () => { $("#offline").hidden = false; };
}

async function main() {
  wirePicker();
  wireHardware();
  $("#streams-panel").addEventListener("toggle", () => { if (state) renderStreams(); });
  $("#hw-panel").addEventListener("toggle", () => { if ($("#hw-panel").open) refreshPorts(true); });
  await loadApps();
  try {
    state = await api.state();
    cfg = state.config;
    fillHardware();
    render(true);
  } catch {
    $("#offline").hidden = false;
  }
  connect();
}

main();
