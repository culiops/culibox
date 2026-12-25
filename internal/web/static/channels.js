"use strict";

// Settings > Telegram: connect a bot, pair a phone, choose what each project may send, stop it. The words and the sums are channelsmodel.js's,
// the server's side is internal/channel. The bot token is in one password field and one request, and the field is empty after it.
//
// The page is drawn in parts (chanPart), each only when what it shows has changed: the 2 s reads while a phone pairs, and the slow ones after,
// must not take away a list that is open or a field that is typed in. Everything goes in as text.
//
// Classic script: every top-level name starts with chan/CHAN_, but the two settings hooks loadChannels and channelsLeave (shell.js).

const CHAN_PAIR_MS = 2000; // how often the page asks while it waits for a phone, or for the store (which can be unlocked in the sidebar too)
const CHAN_SLOW_MS = 15000; // and otherwise
const CHAN_WAIT_MS = 45000; // the server gives Telegram 30 s
const CHAN_PATH = "/api/channels";

const chanSt = {
  open: false, timer: 0, view: null, failed: "", readAt: 0, reading: false, seq: 0, busy: false,
  ask: "", // the question that is open: notme | disconnect | host
  note: null, // the last word of a press: { at: "main" | "projects" | "messages", tone: "ok" | "next" | "bad", text }
  code: null, codeBusy: false, codeErr: "", codeOver: false,
  draft: null, // the address as it is typed
  addressSet: false, // this page has filled in the address once
  running: null, // the press under way
  pending: new Set(), // controls whose change is on its way: they are not put back to what the server had
  table: null, // the controls of the project table: { rows, host, next, say }; `say` stands in the row that was changed last
};

// --- nodes --------------------------------------------------------------------------------------------------------------------------------

function chanEl(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function chanBtn(key, label, cls, onclick) {
  const b = chanEl("button", cls ? "btn " + cls : "btn", label);
  b.type = "button";
  b.dataset.chan = key;
  b.onclick = () => onclick(b);
  return b;
}

function chanLink(label, url, cls) {
  const a = chanEl("a", cls || "link", label);
  a.setAttribute("href", url);
  a.setAttribute("target", "_blank");
  a.setAttribute("rel", "noopener noreferrer");
  return a;
}

function chanCard(title, ...nodes) {
  const c = chanEl("section", "chan-card");
  const head = chanEl("div", "chan-head");
  head.append(chanEl("h3", "chan-title", title));
  c.append(head, ...nodes.filter(Boolean));
  return c;
}

function chanActs(...btns) {
  const d = chanEl("div", "chan-acts");
  d.append(...btns.filter(Boolean));
  return d;
}

const CHAN_TONES = { ok: "chan-note is-ok", next: "chan-note is-next", bad: "chan-note is-bad" };

// chanNote: what the last press in this part said, or nothing.
function chanNote(at) {
  const n = chanSt.note;
  if (!n || n.at !== at) return null;
  const p = chanEl("p", CHAN_TONES[n.tone], n.text);
  p.setAttribute("role", n.tone === "bad" ? "alert" : "status");
  return p;
}

// chanCtl: the control with this key. Compared, not put in a selector: a project's name is part of some keys.
const chanCtl = (root, key) => [...root.querySelectorAll("[data-chan]")].find((e) => e.dataset.chan === key) || null;
const chanBody = () => document.getElementById("channels-body");

// chanPart: one part of the page, built again only when `key` is another one. The focus stays on the control that had it; when that one is
// gone, on the part, so a keyboard is not thrown to the top of the page.
function chanPart(name, key, build) {
  const part = [...chanBody().children].find((c) => c.dataset.part === name);
  if (part.dataset.key === key) return;
  const at = document.activeElement;
  const had = at && at !== part && part.contains(at) ? at.dataset.chan || "" : null;
  part.dataset.key = key;
  part.replaceChildren(...build().filter(Boolean));
  if (had === null) return;
  const next = had ? chanCtl(part, had) : null;
  if (next && !next.disabled) next.focus();
  else { part.tabIndex = -1; part.focus({ preventScroll: true }); }
}

// --- the server ---------------------------------------------------------------------------------------------------------------------------

function chanCall(method, path, body) {
  return withDeadline(CHAN_WAIT_MS, (signal) => api(CHAN_PATH + path, {
    method, signal, headers: { "Content-Type": "application/json" }, body: JSON.stringify(body || {}),
  }));
}
const chanDo = (act, body) => chanCall("POST", "/" + CHAN_NAME + "/" + act, body);
const chanSet = (what, body) => chanCall("PUT", "/" + CHAN_NAME + "/" + what, body);

// chanTake: a new view. An older read that is still under way no longer counts.
function chanTake(view) {
  if (!chanIsView(view)) return;
  chanSt.seq++;
  chanSt.view = view;
  chanSt.failed = "";
  chanSt.readAt = Date.now();
  if (chanModel(view).mode !== "unpaired") chanForgetCode();
  chanPaint();
}

function chanForgetCode() {
  Object.assign(chanSt, { code: null, codeErr: "", codeOver: false });
}

async function chanRead() {
  if (chanSt.reading) return;
  const seq = ++chanSt.seq;
  chanSt.reading = true;
  try {
    const view = await withDeadline(CHAN_WAIT_MS, (signal) => api(CHAN_PATH, { signal }));
    if (chanSt.open && seq === chanSt.seq) chanTake(view);
  } catch (e) {
    if (!chanSt.open || seq !== chanSt.seq) return;
    chanSt.readAt = Date.now();
    // A page that shows something keeps it: the banner of the app says that the server is away.
    if (!chanSt.view) chanSt.failed = e.status === 404 ? "This CuliBox has no Telegram." : chanErrText(e);
    chanPaint();
  } finally {
    chanSt.reading = false;
  }
}

// chanPress: one request of one control. It is off and says what it does until the answer is there; a second press meanwhile does nothing.
// `busy` is a button's word meanwhile ("" for a list or a tick), `ok` the line shown after it, `at` the part that shows it.
// `tone` is "next" when that line asks for something.
async function chanPress(ctl, at, busy, run, ok, tone = "ok") {
  if (chanSt.busy) return false;
  const label = busy ? ctl.textContent : null;
  const focused = document.activeElement === ctl; // a control that is off loses the focus
  let done;
  chanSt.running = new Promise((res) => { done = res; });
  chanSt.busy = true;
  chanSt.seq++;
  ctl.disabled = true;
  ctl.setAttribute("aria-busy", "true");
  if (label !== null) ctl.textContent = busy;
  let view = null, err = null;
  try { view = await run(); } catch (e) { err = e; }
  chanSt.busy = false;
  ctl.disabled = false;
  ctl.removeAttribute("aria-busy");
  if (label !== null) ctl.textContent = label;
  if (focused && chanSt.open && (!document.activeElement || document.activeElement === document.body)) ctl.focus();
  done();
  if (!chanSt.open) return !err;
  chanSt.note = err ? { at, tone: "bad", text: chanErrText(err) } : ok ? { at, tone, text: ok } : null;
  if (!err) chanSt.ask = "";
  if (chanIsView(view)) chanTake(view); else chanPaint();
  // Refused because the page is behind (another tab, a store that locked): show how it is now.
  if (err && (err.status === 409 || err.status === 423)) chanRead();
  return !err;
}

// --- the parts ----------------------------------------------------------------------------------------------------------------------------

function chanPaint() {
  const body = chanBody();
  if (!body || !chanSt.open) return undefined;
  if (!body.children.length) {
    for (const name of ["trouble", "main", "projects", "messages", "leaves"]) {
      const d = chanEl("div", "chan-part");
      d.dataset.part = name;
      body.appendChild(d);
    }
  }
  if (!chanSt.view) return chanPaintNoView();
  const m = chanModel(chanSt.view);
  if (m.mode === "unpaired" && !chanSt.code && !chanSt.codeErr && !chanSt.codeBusy) chanNewCode();
  const noteKey = (at) => (chanSt.note && chanSt.note.at === at ? chanSt.note : null);
  chanPart("trouble", JSON.stringify([m.trouble]), () => (m.trouble ? [chanTroubleNode(m.trouble)] : []));
  const code = m.mode === "unpaired" ? [chanSt.code && chanSt.code.link, chanSt.codeOver, chanSt.codeErr, chanSt.codeBusy] : null;
  const ask = chanSt.ask === "host" ? "" : chanSt.ask;
  chanPart("main", JSON.stringify([m.mode, m.bot, m.botURL, m.person, m.stats, ask, code, noteKey("main")]), () => chanMain(m));
  const live = m.mode === "on" || m.mode === "paused";
  chanPaintProjects(m, live, noteKey("projects"));
  chanPart("messages", live ? JSON.stringify([m.address, m.away, noteKey("messages")]) : "", () => (live ? [chanMessages(m)] : []));
  const leaves = m.mode !== "nostore" && m.mode !== "locked" && m.mode !== "store";
  chanPart("leaves", JSON.stringify([leaves, live, m.storeLocks]), () => (leaves ? [chanLeaves(m, live)] : []));
  return undefined;
}

function chanPaintNoView() {
  for (const name of ["trouble", "projects", "messages", "leaves"]) chanPart(name, "", () => []);
  chanPart("main", "none:" + chanSt.failed, () => {
    if (!chanSt.failed) return [chanEl("p", "chan-note", "Loading…")];
    const p = chanEl("p", "chan-note is-bad", chanSt.failed);
    p.setAttribute("role", "alert");
    return [p, chanActs(chanBtn("retry", "Try again", "", () => { chanSt.failed = ""; chanPaint(); chanRead(); }))];
  });
}

function chanTroubleNode(text) {
  const d = chanEl("div", "chan-trouble", text);
  d.setAttribute("role", "status");
  return d;
}

function chanMain(m) {
  switch (m.mode) {
    case "nostore": return [chanNoStore()];
    case "locked": return [chanUnlock("Unlock the encrypted store", "The bot's token is kept in it. Unlock it to connect Telegram.")];
    case "store": return [chanUnlock("Telegram is waiting", chanStatus(m).text)];
    case "unpaired": return [chanPair(m)];
    case "on":
    case "paused": return [chanLive(m)];
    default: return [chanConnect()];
  }
}

function chanNoStore() {
  return chanCard("Set up the encrypted store first",
    chanEl("p", "chan-p", "The bot's token is kept in it. Set it up under Credentials, then come back."),
    chanActs(chanBtn("creds", "Go to Credentials", "btn-primary", () => openSettings("creds"))));
}

// chanUnlock: the store's own passphrase field (store.js). Where the key is not a passphrase (macOS) Credentials says what is wrong.
function chanUnlock(title, text) {
  const slot = chanEl("div", "chan-unlock");
  if (typeof storeState !== "undefined" && storeState && storeState.platform === "darwin") {
    slot.append(chanActs(chanBtn("creds", "Go to Credentials", "btn-primary", () => openSettings("creds"))));
  } else renderUnlockForm(slot, () => chanRead(), { kit: true });
  return chanCard(title, chanEl("p", "chan-p", text), slot);
}

// chanConnect: no bot yet. The field's value goes into the request and nowhere else, and the field is empty after it, whatever the answer.
function chanConnect() {
  const steps = chanEl("ol", "chan-steps");
  const one = chanEl("li");
  one.append("Open ", chanLink("@BotFather", CHAN_BOTFATHER_URL), " in Telegram, send ", chanEl("code", "chan-code", "/newbot"), ", and copy the token it gives you.");
  steps.append(one, chanEl("li", "", "Paste the token here."));
  const label = chanEl("label", "field-label", "Bot token");
  label.setAttribute("for", "chan-token");
  const input = chanEl("input", "input");
  Object.assign(input, { type: "password", id: "chan-token", autocomplete: "off", spellcheck: false });
  input.dataset.chan = "token";
  input.setAttribute("data-1p-ignore", "");
  input.setAttribute("data-lpignore", "true");
  const err = chanEl("p", "field-error");
  err.id = "chan-token-err";
  err.setAttribute("role", "alert");
  err.hidden = true;
  const say = (text) => {
    err.textContent = text;
    err.hidden = text === "";
    input.classList.toggle("is-invalid", text !== "");
    if (text) input.setAttribute("aria-describedby", "chan-token-err"); else input.removeAttribute("aria-describedby");
  };
  const go = chanEl("button", "btn btn-primary", "Connect");
  go.type = "submit";
  go.dataset.chan = "connect";
  const row = chanEl("div", "chan-row");
  row.append(input, go);
  const form = chanEl("form", "chan-form");
  form.append(label, row, err);
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    if (chanSt.busy) return;
    const token = input.value.trim();
    if (token === "") { say("Paste the token first."); input.focus(); return; }
    say("");
    input.readOnly = true;
    const ok = await chanPress(go, "connect", "Connecting…", () => chanDo("connect", { token }));
    input.value = "";
    input.readOnly = false;
    if (ok || !chanSt.open) return;
    say(chanSt.note ? chanSt.note.text : "");
    input.focus();
  });
  return chanCard("Connect your bot", chanEl("p", "chan-p chan-what", CHAN_WHAT), chanNote("main"), steps, form);
}

// --- pairing ------------------------------------------------------------------------------------------------------------------------------

async function chanNewCode() {
  if (chanSt.codeBusy) return;
  Object.assign(chanSt, { code: null, codeErr: "", codeOver: false, codeBusy: true });
  chanPaint();
  let code = null, text = "";
  try {
    code = chanCode(await chanDo("pair"), Date.now());
    if (!code) text = "There is no code. Try again.";
  } catch (e) { text = chanErrText(e); }
  chanSt.codeBusy = false;
  if (!chanSt.open) return;
  Object.assign(chanSt, { code, codeErr: text });
  chanPaint();
}

function chanPair(m) {
  const phone = typeof mobileActive === "function" && mobileActive(window.innerWidth);
  const code = chanSt.code;
  const text = chanEl("div", "chan-pair-text");
  const box = chanEl("div", "chan-qr");
  const wrap = chanEl("div", "chan-pair");
  if (code && !chanSt.codeOver) {
    text.append(chanEl("p", "chan-p", !code.qr || phone ? "Open the bot in Telegram and press Start. This page goes on by itself."
      : "Scan the code with your phone, then press Start in Telegram. This page goes on by itself."));
    const left = chanEl("p", "chan-left tnum", chanCountdown(chanLeft(code, Date.now())));
    left.dataset.chanLeft = "";
    const open = chanLink("Open in Telegram", code.link, "btn btn-primary");
    open.dataset.chan = "open";
    text.append(chanActs(open), left);
    if (code.qr) box.append(chanQRNode(code.qr)); else box.hidden = true;
  } else if (chanSt.codeErr || chanSt.codeOver) {
    const p = chanEl("p", chanSt.codeErr ? "chan-note is-bad" : "chan-p", chanSt.codeErr || "The code has ended. Get a new one, then scan it.");
    p.setAttribute("role", chanSt.codeErr ? "alert" : "status");
    text.append(p, chanActs(chanBtn("new", "New code", "btn-primary", () => chanNewCode())));
    box.classList.add("is-empty");
    box.append(chanEl("span", "", chanSt.codeErr ? "No code" : "Code ended"));
  } else {
    text.append(chanEl("p", "chan-p", "Making a code…"));
    box.classList.add("is-empty");
    box.append(chanEl("span", "spin"));
  }
  wrap.append(box, text);
  const bot = chanEl("p", "chan-sub");
  if (m.bot) bot.append("Your bot: ", m.botURL ? chanLink(m.bot, m.botURL) : m.bot);
  const foot = chanEl("div", "chan-foot");
  foot.append(bot, chanBtn("disconnect", "Use another bot", "btn-ghost btn-sm", () => chanAsk("disconnect")));
  return chanCard("Connect your phone", wrap, foot, chanAskNode(m), chanNote("main"));
}

// chanQRNode: the code as an image: black on white whatever the page looks like, each module a whole number of pixels.
function chanQRNode(qr) {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  const px = String(qr.size * Math.max(3, Math.floor(232 / qr.size)));
  for (const [k, v] of [["viewBox", "0 0 " + qr.size + " " + qr.size], ["width", px], ["height", px], ["shape-rendering", "crispEdges"],
    ["role", "img"], ["aria-label", "QR code that opens the bot in Telegram"]]) svg.setAttribute(k, v);
  const white = document.createElementNS(ns, "rect");
  for (const [k, v] of [["width", String(qr.size)], ["height", String(qr.size)], ["fill", "#fff"]]) white.setAttribute(k, v);
  const black = document.createElementNS(ns, "path");
  black.setAttribute("d", qr.d);
  black.setAttribute("fill", "#000");
  svg.append(white, black);
  return svg;
}

// --- connected ----------------------------------------------------------------------------------------------------------------------------

function chanAsk(which) {
  if (chanSt.busy) return;
  chanSt.ask = which;
  chanSt.note = null;
  chanPaint();
  const first = chanCtl(chanBody(), "cancel");
  if (first) first.focus();
}

function chanCancel() {
  if (chanSt.busy) return;
  const from = chanSt.ask;
  chanSt.ask = "";
  chanPaint();
  const back = chanCtl(chanBody(), from);
  if (back) back.focus();
}

function chanAskBox(label, texts, yes) {
  const d = chanEl("div", "chan-ask");
  d.setAttribute("role", "group");
  d.setAttribute("aria-label", label);
  for (const t of texts) d.append(chanEl("p", "chan-p", t));
  d.append(chanActs(yes, chanBtn("cancel", "Cancel", "btn-ghost", chanCancel)));
  return d;
}

// chanAskNode: the question before Disconnect, in the card. "Not me" is the same act with other words.
function chanAskNode(m) {
  if (chanSt.ask !== "notme" && chanSt.ask !== "disconnect") return null;
  const first = chanSt.ask === "notme" ? "Disconnect? " + (m.person || "That person") + " can then read and answer nothing more."
    : "Disconnect? Nothing more is sent, and CuliBox forgets the bot.";
  return chanAskBox("Disconnect", [first, CHAN_REVOKE], chanBtn("yes", "Disconnect", "btn-danger", async (b) => {
    if (await chanPress(b, "main", "Disconnecting…", () => chanDo("disconnect"), "Disconnected. " + CHAN_REVOKE, "next")) chanForgetCode();
  }));
}

function chanLive(m) {
  const st = chanStatus(m);
  const line = chanEl("div", "chan-status");
  const dot = chanEl("span", "dot " + (st.tone === "ok" ? "dot-run" : "dot-needs"));
  dot.setAttribute("aria-hidden", "true");
  line.append(dot, chanEl("span", "chan-status-text", st.text));
  if (m.mode === "on") line.append(chanBtn("notme", "Not me", "btn-ghost btn-sm", () => chanAsk("notme")));
  const sub = chanEl("p", "chan-sub");
  if (m.bot) sub.append("Bot: ", m.botURL ? chanLink(m.bot, m.botURL) : m.bot);
  const stats = chanStatsLine(m.stats);
  if (stats) sub.append((m.bot ? " · " : "") + stats);
  const c = chanEl("section", "chan-card");
  c.append(line);
  if (m.bot || stats) c.append(sub);
  const acts = m.mode === "on" ? [
    chanBtn("test", "Send a test message", "btn-primary", (b) => chanPress(b, "main", "Sending…", () => chanDo("test"), "Sent. Look in Telegram.")),
    chanBtn("pause", "Pause", "", (b) => chanPress(b, "main", "Pausing…", () => chanDo("pause"))),
  ] : [chanBtn("resume", "Resume", "btn-primary", (b) => chanPress(b, "main", "Resuming…", () => chanDo("resume")))];
  c.append(chanActs(...acts, chanBtn("disconnect", "Disconnect", "btn-ghost", () => chanAsk("disconnect"))));
  const ask = chanAskNode(m);
  if (ask) c.append(ask);
  const note = chanNote("main");
  if (note) c.append(note);
  return c;
}

// --- the projects -------------------------------------------------------------------------------------------------------------------------

// chanPaintProjects: the table is built when its projects or apps change. A level, a tick and what the last press said only move what is
// there: the next list may be open already.
function chanPaintProjects(m, live, note) {
  const ask = chanSt.ask === "host";
  chanPart("projects", live ? JSON.stringify([chanShape(m.projects), chanHostShown(m), ask]) : "", () => {
    chanSt.table = null;
    return live ? [chanProjects(m, ask)] : [];
  });
  const t = chanSt.table;
  if (!live || !t) return;
  for (const p of m.projects) {
    const r = t.rows.get(p.name);
    if (!r) continue;
    if (!chanSt.pending.has(r.level)) r.level.value = p.level;
    for (const a of p.apps) {
      const box = r.apps.get(a.name);
      if (!box || chanSt.pending.has(box)) continue;
      box.checked = a.on;
      box.disabled = p.level === "off";
      box.parentNode.classList.toggle("is-off", box.disabled);
    }
  }
  if (t.host && !chanSt.pending.has(t.host)) t.host.checked = m.hostOK;
  t.next.hidden = !m.projects.some((p) => p.known) || !chanAllOff(m.projects);
  t.say.textContent = note ? note.text : "";
  t.say.className = CHAN_TONES[note ? note.tone : "ok"];
  t.say.setAttribute("role", note && note.tone === "bad" ? "alert" : "status");
}

function chanSelect(key, label, options, value) {
  const s = chanEl("select", "input chan-select");
  s.dataset.chan = key;
  s.setAttribute("aria-label", label);
  for (const o of options) {
    const op = chanEl("option", "", o.label);
    op.value = String(o.value);
    s.append(op);
  }
  s.value = String(value);
  return s;
}

function chanTick(key, label, on, onchange) {
  const l = chanEl("label", "check chan-check");
  const b = chanEl("input", "check-box");
  b.type = "checkbox";
  b.dataset.chan = key;
  b.checked = on;
  b.addEventListener("change", () => onchange(b));
  l.append(b, chanEl("span", "", label));
  return l;
}

// chanChange: a list or a tick of the table was changed. It waits for the one before; a refused one goes back to what the server has.
// The answer is said at `place`, the row it is about: the list can be longer than the screen.
async function chanChange(place, ctl, run) {
  chanSt.pending.add(ctl);
  while (chanSt.busy) await chanSt.running;
  if (chanSt.table) { chanSt.table.say.textContent = ""; place.append(chanSt.table.say); }
  await chanPress(ctl, "projects", "", run, "Saved.");
  chanSt.pending.delete(ctl);
  chanPaint();
}

function chanProjects(m, ask) {
  const help = chanEl("p", "chan-p chan-levels");
  CHAN_LEVELS.filter((l) => l.help).forEach((l, i) => {
    help.append(i ? " " : "", chanEl("b", "", l.label + ":"), " " + l.help + ".");
  });
  const top = chanEl("div", "chan-top");
  top.append(help);
  const card = chanCard("What each project may send", top);
  const known = m.projects.filter((p) => p.known);
  if (known.length > 1) {
    const all = chanSelect("all", "Set all projects to", [{ value: "", label: "Set all to…" }, ...CHAN_LEVELS], "");
    all.addEventListener("change", () => {
      const levels = chanSetAll(chanModel(chanSt.view).projects, all.value);
      all.value = "";
      if (levels) chanChange(top, all, () => chanSet("levels", { levels }));
    });
    card.children[0].append(all);
  }
  const t = { rows: new Map(), host: null, next: chanEl("p", "chan-next", "Nothing is sent yet. Choose a level for a project."), say: chanEl("p", "chan-note") };
  chanSt.table = t;
  if (!m.projects.length) card.append(chanEl("p", "chan-p", "There is no project yet. Make one, then choose here what it may send."));
  top.append(t.next, t.say);
  const list = chanEl("ul", "chan-projects");
  for (const p of m.projects) list.append(chanProject(p));
  if (m.projects.length) card.append(list);
  if (chanHostShown(m)) card.append(chanHost(m, ask));
  return card;
}

function chanProject(p) {
  const li = chanEl("li", "chan-project");
  const row = chanEl("div", "chan-project-row");
  row.append(chanEl("span", "chan-project-name", p.name));
  li.append(row);
  if (!p.known) {
    row.append(chanEl("span", "chan-sub", "Not available for this agent"));
    return li;
  }
  const level = chanSelect("level:" + p.name, "What " + p.name + " may send", CHAN_LEVELS, p.level);
  level.addEventListener("change", () => {
    const levels = { [p.name]: level.value };
    chanChange(li, level, () => chanSet("levels", { levels }));
  });
  row.append(level);
  const apps = new Map();
  if (p.apps.length) {
    const d = chanEl("div", "chan-apps");
    d.setAttribute("role", "group");
    d.setAttribute("aria-label", "Apps of " + p.name);
    d.append(chanEl("span", "chan-sub", "Also from its apps:"));
    for (const a of p.apps) {
      const l = chanTick("app:" + p.name + ":" + a.name, a.title, a.on, (b) => {
        const on = b.checked;
        chanChange(li, b, () => chanSet("switch", { project: p.name, app: a.name, on }));
      });
      apps.set(a.name, l.children[0]);
      d.append(l);
    }
    li.append(d);
  }
  chanSt.table.rows.set(p.name, { level, apps });
  return li;
}

// chanHost: the switch for sessions with no box around them. On asks first, in its place; off does not.
function chanHost(m, ask) {
  const d = chanEl("div", "chan-host");
  const l = chanTick("host", "Answer Host sessions too", m.hostOK, (b) => {
    if (!b.checked) { chanChange(d, b, () => chanSet("host", { on: false })); return; }
    b.checked = false;
    chanAsk("host");
  });
  chanSt.table.host = l.children[0];
  d.append(l, chanEl("p", "chan-sub chan-under", "A Host session has no box around it. When this is off you can read it in Telegram, but not answer it."));
  if (ask) {
    d.append(chanAskBox("Answer Host sessions too", [CHAN_HOST_ASK],
      chanBtn("yes", "Turn on", "btn-danger", (b) => {
        d.append(chanSt.table.say);
        return chanPress(b, "projects", "Turning on…", () => chanSet("host", { on: true }));
      })));
  }
  return d;
}

// --- the messages -------------------------------------------------------------------------------------------------------------------------

function chanMessages(m) {
  const input = chanEl("input", "input");
  Object.assign(input, { type: "url", id: "chan-address", autocomplete: "off", spellcheck: false, maxLength: 200, placeholder: "https://culibox.example" });
  input.dataset.chan = "address";
  input.value = chanSt.draft === null ? m.address : chanSt.draft;
  const save = chanEl("button", "btn", "Save");
  save.type = "submit";
  save.dataset.chan = "save";
  const note = chanEl("p", "field-help chan-warn");
  const sync = () => {
    const v = input.value.trim();
    save.hidden = v === m.address || v === "";
    note.textContent = chanAddressNote(v);
    note.hidden = note.textContent === "";
  };
  input.addEventListener("input", () => { chanSt.draft = input.value; sync(); });
  sync();
  const label = chanEl("label", "field-label", "Address of CuliBox");
  label.setAttribute("for", "chan-address");
  const row = chanEl("div", "chan-row");
  row.append(input, save);
  const form = chanEl("form", "chan-form");
  form.append(label, row, chanEl("p", "field-help", "The Open CuliBox button of a message goes here."), note);
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const address = input.value.trim();
    if (address === "" || address === m.address) return;
    await chanPress(save, "messages", "Saving…", async () => {
      const v = await chanSet("address", { address });
      chanSt.draft = null;
      return v;
    }, "Saved.");
  });
  const away = chanSelect("away", "Send when I am away for", chanAwayOptions(m.away), m.away);
  away.id = "chan-away";
  away.addEventListener("change", async () => {
    if (chanSt.busy || !await chanPress(away, "messages", "", () => chanCall("PUT", "/away", { minutes: Number(away.value) }), "Saved.")) {
      away.value = String(chanModel(chanSt.view).away);
    }
  });
  const awayLabel = chanEl("label", "field-label", "Send when I am away for");
  awayLabel.setAttribute("for", "chan-away");
  const awayBox = chanEl("div", "chan-form");
  awayBox.append(awayLabel, away, chanEl("p", "field-help", "While you type or click in CuliBox, nothing is sent."));
  return chanCard("Messages", form, awayBox, chanNote("messages"));
}

function chanLeaves(m, live) {
  const two = chanEl("p", "chan-p", CHAN_TWOSTEP + " ");
  two.append(chanLink("How to turn it on", CHAN_TWOSTEP_URL));
  return chanCard("What leaves this machine", chanEl("p", "chan-p", CHAN_LEAVES), two,
    live ? chanEl("p", "chan-p", m.storeLocks ? "To stop it at once: Pause above, or lock the encrypted store." : "To stop it at once: Pause above.") : null);
}

// chanFirstAddress: right after the first pairing the address is the one this page was opened with. One that only means this machine is no
// use on a phone, so it is not saved and the field asks for another.
async function chanFirstAddress() {
  if (chanSt.addressSet || !chanSt.view || chanSt.busy) return;
  const m = chanModel(chanSt.view);
  if (m.mode !== "on" || m.address !== "" || chanSt.draft !== null) return;
  chanSt.addressSet = true;
  const address = String(location.origin || "");
  if (!/^https?:\/\//.test(address) || chanOnlyHere(address)) return;
  try {
    const view = await chanSet("address", { address });
    if (chanSt.open && !chanSt.busy) chanTake(view);
  } catch (_) { /* the field is empty and says what to do */ }
}

// --- the settings page's hooks ------------------------------------------------------------------------------------------------------------

function chanClock() {
  if (document.hidden) return;
  if (chanSt.code && !chanSt.codeOver) {
    const left = chanLeft(chanSt.code, Date.now());
    if (left === 0) { chanSt.codeOver = true; chanPaint(); } else {
      const n = chanBody().querySelector("[data-chan-left]");
      if (n) n.textContent = chanCountdown(left);
    }
  }
  chanFirstAddress();
  const every = chanSt.view && ["unpaired", "locked", "store"].includes(chanModel(chanSt.view).mode) ? CHAN_PAIR_MS : CHAN_SLOW_MS;
  if (chanSt.view && !chanSt.busy && Date.now() - chanSt.readAt >= every) chanRead();
}

// loadChannels: the tab was selected.
function loadChannels() {
  if (!chanSt.open) {
    Object.assign(chanSt, { open: true, ask: "", note: null, draft: null, failed: "" });
    chanSt.timer = setInterval(chanClock, 1000);
  }
  chanPaint();
  return chanRead();
}

// channelsLeave: another tab, or Settings closed. No clock runs, no code and no token stays on the page.
function channelsLeave() {
  if (!chanSt.open) return;
  clearInterval(chanSt.timer);
  Object.assign(chanSt, { open: false, timer: 0, ask: "", note: null, draft: null, view: null, table: null });
  chanForgetCode();
  const body = chanBody();
  if (!body) return;
  const token = chanCtl(body, "token");
  if (token) token.value = "";
  body.replaceChildren();
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { loadChannels, channelsLeave };
}
