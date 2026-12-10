"use strict";

// The config banner (#389): #config-banner-slot under the low-disk banner's, on every page. It polls GET /api/config-state
// every 60 s while the browser tab is visible (and once at once when the tab comes back). The server compares config.json on
// disk with what the running serve loaded and answers {changed: [names], error?, restart?}: a key that changed waits for a
// restart, an unreadable or invalid file is an error (CuliBox would not start with it). This file names the settings and
// shows the command to restart; it never restarts anything (founder rule: no restart button). Every string from the server
// reaches the page as text. A fetch that never succeeded (404 when the server has no hook) shows no banner; one that fails after a banner was shown keeps
// that banner, as the low-disk banner keeps its last report.
//
// On the phone it is the same banner in the same slot as one row (the title as a disclosure button); the body and the restart
// line sit in .banner-more. No poll of its own: crossing the phone edge repaints from the last answer.

const CONFIG_BANNER_POLL_MS = 60000;
const CONFIG_BANNER_NAMES = 8;
const CONFIG_BANNER_BODY = "These settings apply after a restart. Agent sessions keep running across it.";
const CONFIG_BANNER_HAND = "Stop the running culibox serve and start it again.";
const CONFIG_BANNER_RESTART_LABEL = "Restart: ";

let configBannerTimer = null;
let configBannerState = null;
let configBannerKey = null;
// The phone's one-row build is open (its paragraph shown): kept across repaints while the banner shows, closed again when it goes away.
let configBannerOpen = false;

// configBannerModel(state): null (nothing to say) or {kind: "changed" | "error", title, body, restart}. An error wins over
// changed names. `restart` is the command to copy ("" for a hand-run serve and for an error).
function configBannerModel(state) {
  if (!state || typeof state !== "object") return null;
  const err = typeof state.error === "string" ? state.error.trim() : "";
  if (err) {
    return {
      kind: "error",
      title: "config.json has an error",
      body: err.replace(/[.\s]+$/, "") + ". CuliBox would not start with it; fix the file before a restart.",
      restart: "",
    };
  }
  const names = Array.isArray(state.changed) ? state.changed.filter((k) => typeof k === "string" && k !== "") : [];
  if (!names.length) return null;
  names.sort();
  let list = names.slice(0, CONFIG_BANNER_NAMES).join(", ");
  if (names.length > CONFIG_BANNER_NAMES) list += ", and " + (names.length - CONFIG_BANNER_NAMES) + " more";
  return {
    kind: "changed",
    title: "config.json changed: " + list,
    body: CONFIG_BANNER_BODY,
    restart: typeof state.restart === "string" ? state.restart : "",
  };
}

// configBannerRestartLine(model): the "Restart: <command>" line (a hand-run serve: the sentence), or null for an error.
function configBannerRestartLine(model) {
  if (model.kind !== "changed") return null;
  const line = document.createElement("div");
  line.className = "cfg-restart t-sm";
  if (model.restart) {
    const cmd = document.createElement("code");
    cmd.className = "cfg-cmd";
    cmd.textContent = model.restart;
    line.append(document.createTextNode(CONFIG_BANNER_RESTART_LABEL), cmd);
  } else {
    line.textContent = CONFIG_BANNER_HAND;
  }
  return line;
}

// configBannerRestartText(restart): the same line as one string, for a place that shows the words and not the banner (a refused
// start that needs a restart, #425): "Restart: <command>", or the hand-run sentence when there is no command.
function configBannerRestartText(restart) {
  return typeof restart === "string" && restart !== "" ? CONFIG_BANNER_RESTART_LABEL + restart : CONFIG_BANNER_HAND;
}

// configBannerCopy(model): the Copy button for the restart command, or null when there is none to copy.
function configBannerCopy(model) {
  if (model.kind !== "changed" || !model.restart) return null;
  const b = document.createElement("button");
  b.type = "button";
  b.className = "btn btn-sm";
  b.textContent = "Copy";
  b.onclick = () => copyText(model.restart, (ok) => showToast(ok ? "Command copied" : "Could not copy. Select the command and copy it.", { error: !ok }));
  return b;
}

function configBannerRoot(model) {
  const root = document.createElement("div");
  const err = model.kind === "error";
  root.className = "banner is-needs" + (err ? " hl-crit" : "");
  root.setAttribute("role", err ? "alert" : "status");
  return root;
}

function configBannerIcon(model) {
  return uiIcon(model.kind === "error" ? "circle-alert" : "refresh-cw", { size: 14 });
}

// paintConfigBanner(slot, model, phone): the banner for a configBannerModel result, or an empty hidden slot for null.
function paintConfigBanner(slot, model, phone) {
  if (!slot) return;
  if (!model) { configBannerOpen = false; slot.replaceChildren(); slot.hidden = true; return; }
  if (phone) { paintConfigBannerRow(slot, model); return; }
  const root = configBannerRoot(model);
  const title = document.createElement("div");
  title.className = "banner-title";
  title.append(configBannerIcon(model), document.createTextNode(model.title));
  const body = document.createElement("p");
  body.className = "t-sm";
  body.textContent = model.body;
  root.append(title, body);
  const line = configBannerRestartLine(model);
  if (line) root.appendChild(line);
  const copy = configBannerCopy(model);
  if (copy) {
    const acts = document.createElement("div");
    acts.className = "banner-acts";
    acts.appendChild(copy);
    root.appendChild(acts);
  }
  slot.replaceChildren(root);
  slot.hidden = false;
}

// paintConfigBannerRow(slot, model): the phone's build, as paintDiskBannerRow: one row, the title a disclosure button; the
// paragraph, the restart line and Copy are in .banner-more, shown while the banner has .open.
function paintConfigBannerRow(slot, model) {
  const root = configBannerRoot(model);
  const row = document.createElement("div");
  row.className = "banner-row";
  const tog = document.createElement("button");
  tog.type = "button";
  tog.className = "banner-title banner-tog";
  tog.setAttribute("aria-controls", "config-banner-more");
  tog.append(configBannerIcon(model), document.createTextNode(model.title));
  const sync = () => {
    root.classList.toggle("open", configBannerOpen);
    tog.setAttribute("aria-expanded", configBannerOpen ? "true" : "false");
  };
  tog.onclick = () => { configBannerOpen = !configBannerOpen; sync(); };
  sync();
  row.appendChild(tog);
  const more = document.createElement("div");
  more.className = "banner-more";
  more.setAttribute("id", "config-banner-more");
  const body = document.createElement("p");
  body.className = "t-sm";
  body.textContent = model.body;
  more.appendChild(body);
  const line = configBannerRestartLine(model);
  if (line) more.appendChild(line);
  const copy = configBannerCopy(model);
  if (copy) {
    const acts = document.createElement("div");
    acts.className = "banner-acts";
    acts.appendChild(copy);
    more.appendChild(acts);
  }
  root.append(row, more);
  slot.replaceChildren(root);
  slot.hidden = false;
}

// configBannerSync: repaint from the last answer. The banner is rebuilt only when what it says changes, so a screen reader
// hears it once, not every minute.
function configBannerSync() {
  const slot = document.getElementById("config-banner-slot");
  const phone = typeof mobileActive === "function" && mobileActive(window.innerWidth);
  const model = configBannerModel(configBannerState);
  // The width side is part of the key: crossing the phone edge repaints (the build differs).
  const key = model ? (phone ? "p|" : "d|") + [model.kind, model.title, model.body, model.restart].join("|") : null;
  if (key === configBannerKey) return;
  configBannerKey = key;
  paintConfigBanner(slot, model, phone);
}

function configBannerTick() {
  if (document.hidden) return;
  api("/api/config-state").then((r) => {
    configBannerState = r;
    configBannerSync();
  }).catch(() => { /* keep what the banner said; never loaded (404 with no hook) stays no banner; the system banner tells about a lost server */ });
}

// configBannerStart: once, from app start-up. A second call is a no-op.
function configBannerStart() {
  if (configBannerTimer !== null) return;
  configBannerTick();
  configBannerTimer = setInterval(configBannerTick, CONFIG_BANNER_POLL_MS);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) configBannerTick(); });
  if (typeof mobileMediaQuery === "function" && window.matchMedia) {
    window.matchMedia(mobileMediaQuery()).addEventListener("change", configBannerSync);
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { configBannerModel, configBannerRestartText, paintConfigBanner, configBannerStart };
}
