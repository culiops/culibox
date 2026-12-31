"use strict";

// Settings > Servers: the person's other CuliBox machines (add one with its link, rename or remove one) and the links that show this machine on
// another. servers.js asks the machines and paints the sidebar, serversmodel.js has the rules; this file is the page.
//
// A link carries a key, and a code that signs one browser in there, once, within ten minutes. They are on the page only while the page
// is shown: serversPageLeave empties it. The code of a pasted link stays in the browser (srvKeepCode): this CuliBox never gets it.
// What another machine says is painted as text only.
//
// Classic script: sp/SP_-prefixed names but loadServersPage, serversPageLeave (shell.js), serversPageAdd (settingshead.js) and
// serversPageTick (servers.js).

const SP_FROM = "v0.86.0"; // the first release that answers another CuliBox
const SP_DOCS = "docs/REMOTE-ACCESS.md#two-machines";
const SP_NOT_LINK = "That is not a server link. Copy it on the other machine: Settings, Servers, Copy link.";
const SP_ADDRESS = "That is the machine's address, not its link. Open CuliBox there, go to Settings, Servers, press Copy link, and paste what it copied.";
const SP_SELF = "That is this machine.";
const SP_DAMAGED = "servers.json is damaged, so the list cannot be shown or changed. Fix or delete it in CuliBox's data folder.";
const SP_NEWER = "servers.json was written by a newer CuliBox. Update CuliBox to change the list.";
const SP_BAD_ADDRESS = "Start the address with https:// (or http:// and an IP address of your private network), then the name and the port, and nothing after them.";

// All of the page's state, gone when it is left. `parts` are the containers that are repainted; the typed fields sit beside them.
let spPage = null;

function spEl(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
}

function spBtn(label, cls, onclick, aria) {
  const b = spEl("button", "btn" + (cls ? " " + cls : ""), label);
  b.type = "button";
  b.onclick = onclick;
  if (aria) b.setAttribute("aria-label", aria);
  return b;
}

function spField(id, cls) {
  const i = spEl("input", "input fld " + cls);
  i.id = id;
  i.type = "text";
  i.spellcheck = false;
  i.autocomplete = "off";
  i.setAttribute("autocapitalize", "off");
  return i;
}

function spAlert(text) {
  const p = spEl("p", "sp-err field-error", text || "");
  p.setAttribute("role", "alert");
  p.hidden = !text;
  return p;
}

function spSend(url, method, body) {
  return api(url, { method, timeoutMs: ACTION_TIMEOUT_MS, headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
}

// spFocusOn: focus on el, unless the person types in another field of the page by now: an answer can come late.
function spFocusOn(el) {
  const at = document.activeElement;
  if (el && !(at && at !== el && at.classList.contains("fld"))) el.focus();
}

// spFail: an error line under a field: the words, and the field marked for a screen reader. "" clears both.
function spFail(line, field, text) {
  line.textContent = text;
  line.hidden = !text;
  if (text) field.setAttribute("aria-invalid", "true"); else field.removeAttribute("aria-invalid");
  if (text) spFocusOn(field);
}

// ---- the list ----

// spRow: name and words on the left, Remove on the right. Remove asks inside the row, one row at a time (page.armed), as Trusted
// hosts does.
function spRow(page, o) {
  const li = spEl("li", "sp-row " + o.cls);
  if (page.armed === o.id) {
    li.className += " is-arm";
    const ask = spEl("span", "sp-ask", o.ask);
    ask.id = "sp-ask";
    const no = spBtn("Cancel", "btn-sm", () => { page.armed = ""; page.focus = o.id; o.paint(page); }, "Cancel removing " + o.what);
    const yes = spBtn("Remove", "btn-sm btn-danger", () => o.remove(yes), "Remove " + o.what);
    for (const b of [no, yes]) b.setAttribute("aria-describedby", ask.id);
    li.append(ask, no, yes);
    if (page.focus === o.id) { page.focus = ""; page.focusEl = no; }
    return li;
  }
  const arm = spBtn("Remove", "", () => {
    page.armed = page.focus = o.id;
    page.edit = null;
    spPaintList(page);
    spPaintLinks(page);
  }, "Remove " + o.what);
  li.append(...o.parts, arm);
  if (page.focus === o.id) { page.focus = ""; page.focusEl = arm; }
  return li;
}

// spFocus: focus follows the button that was pressed, once its row is on the page again; or it goes back to the name being typed.
function spFocus(page, typing) {
  const el = typing ? page.edit.input : page.focusEl;
  page.focusEl = null;
  spFocusOn(el);
}

function spNext(list, id) {
  const i = list.findIndex((x) => x.id === id);
  const near = list[i + 1] || list[i - 1];
  return near ? near.id : "";
}

function spServerRow(page, s) {
  if (page.edit && page.edit.id === s.id) return page.edit.li;
  const signs = srvSigns(false, "sp-state"), name = spEl("span", "sp-name");
  const text = spEl("div", "sp-text");
  text.append(name, spEl("span", "sp-url", s.url));
  const rename = spBtn("Rename", "sp-ren", () => {
    page.armed = "";
    page.edit = spEditRow(page, s);
    spPaintList(page);
    spPaintLinks(page);
    page.edit.input.focus();
    page.edit.input.select();
  }, "Rename " + srvLook(s).name);
  if (page.renamed === s.id) { page.renamed = ""; page.focusEl = rename; }
  const row = spRow(page, {
    id: s.id, cls: "sp-srv", what: srvLook(s).name, parts: [signs.mach, text, signs.state, rename], paint: spPaintList,
    ask: "Remove " + srvLook(s).name + " from this list?", remove: (b) => spRemoveServer(page, s, b),
  });
  page.rows.push({ s, row, name, signs });
  return row;
}

// spEditRow: a server's row while its name is typed. One element for as long as it is open (page.edit), so a repaint of the list
// keeps the text and the error.
function spEditRow(page, s) {
  const look = srvLook(s), li = spEl("li", "sp-row sp-srv is-edit"), form = spEl("form", "sp-rename"), line = spEl("div", "sp-line");
  const input = spField("sp-rename-in", "sp-rename-in"), err = spAlert("");
  const help = spEl("p", "sp-help", "Only this CuliBox shows this name. Leave it empty for the name that machine gives: " + look.own + ".");
  const edit = { id: s.id, own: look.own, li, input, err, busy: false };
  const cancel = () => {
    if (edit.busy) return; // the name may be saved already
    page.edit = null;
    page.renamed = s.id;
    spPaintList(page);
  };
  err.id = "sp-rename-err";
  help.id = "sp-rename-help";
  input.value = look.name;
  input.placeholder = look.own;
  input.maxLength = 40;
  input.setAttribute("aria-label", "Name for " + look.own);
  input.setAttribute("aria-describedby", err.id + " " + help.id);
  input.onkeydown = (e) => {
    if (e.key !== "Escape") return;
    e.preventDefault();
    e.stopPropagation(); // not Settings' own Escape
    cancel();
  };
  edit.save = spBtn("Save", "pri", () => spRename(page, s, edit));
  edit.cancel = spBtn("Cancel", "", cancel);
  line.append(input, edit.save, edit.cancel);
  form.append(line, err, help);
  form.onsubmit = (e) => { e.preventDefault(); spRename(page, s, edit); };
  li.append(form);
  return edit;
}

async function spRename(page, s, edit) {
  if (edit.busy) return;
  const wait = (on) => { edit.busy = edit.save.disabled = edit.cancel.disabled = edit.input.readOnly = on; };
  const text = edit.input.value.trim(), next = spNext(page.servers, s.id);
  wait(true);
  page.listErr = "";
  spFail(edit.err, edit.input, "");
  let why = "", gone = false;
  try {
    // The name that machine gives is no name of the person's own: the row goes on following it.
    spTake(page, await spSend("/api/servers", "PATCH", { id: s.id, label: text === edit.own ? "" : text }));
    srvReload();
  } catch (e) {
    why = e.message;
    gone = e.code === "not_found";
    if (gone) spForget(page, s);
  }
  wait(false);
  if (spPage !== page) return;
  const open = page.edit === edit; // else another row was opened meanwhile
  if (why && open && !gone) { spFail(edit.err, edit.input, why); return; }
  page.listErr = why && !gone ? "Could not rename " + srvLook(s).name + ": " + why : why;
  if (open) {
    page.edit = null;
    if (!gone) page.renamed = s.id;
    else if (next) page.focus = next;
    else page.focusEl = spAddButton(page);
  }
  spPaintList(page);
}

// spForget: another tab removed this server.
function spForget(page, s) {
  page.servers = page.servers.filter((x) => x.id !== s.id);
  srvReload();
}

function spPaintList(page) {
  const box = page.parts.list, kids = [], typing = !!page.edit && document.activeElement === page.edit.input;
  if (page.edit && page.focus === page.edit.id) page.focus = ""; // that row has no Remove now
  if (page.armed && !page.focus && box.contains(document.activeElement)) page.focus = page.armed; // it is asking: back to its Cancel
  page.rows = [];
  if (page.listErr) kids.push(spAlert(page.listErr));
  if (page.unusable) {
    const box = spEl("div", "sp-trouble");
    box.append(spEl("p", "", page.unusable));
    if (page.unusable !== SP_DAMAGED && page.unusable !== SP_NEWER) box.append(spBtn("Retry", "btn-sm", loadServersPage));
    kids.push(box);
  } else if (page.servers.length) {
    const ul = spEl("ul", "sp-list");
    ul.append(...page.servers.map((s) => spServerRow(page, s)));
    kids.push(ul);
  } else if (!page.form) {
    kids.push(spEl("p", "sp-head", "No other server yet"),
      spEl("p", "sp-help", "Open CuliBox on your other machine, go to Settings, Servers and press Copy link. Then press Add server here and paste it."));
  }
  box.replaceChildren(...kids);
  spPaintOpen(page);
  serversPageTick();
  spFocus(page, typing);
}

// serversPageTick: a server answered. The rows' words change in place, so a button keeps its focus.
function serversPageTick() {
  for (const r of spPage ? spPage.rows : []) {
    const look = srvLook(r.s);
    if (r.name.textContent !== look.name) r.name.textContent = look.name;
    srvPaintSigns(r.signs, look);
    r.row.classList.toggle("is-waiting", look.amber);
  }
  if (spPage) spPaintOpen(spPage);
}

function spTake(page, answer) {
  page.servers = (answer && answer.servers) || [];
  page.unusable = answer && answer.newer ? SP_NEWER : answer && answer.corrupt ? SP_DAMAGED : "";
}

async function spRemoveServer(page, s, button) {
  button.disabled = true;
  page.listErr = "";
  const next = spNext(page.servers, s.id);
  try {
    spTake(page, await spSend("/api/servers", "DELETE", { id: s.id }));
    page.focus = next;
    srvReload();
  } catch (e) {
    page.listErr = e.message;
    page.focus = s.id;
    if (e.code === "not_found") {
      page.listErr = "";
      page.focus = next;
      spForget(page, s);
    }
  }
  page.armed = "";
  if (spPage !== page) return;
  if (!page.focus) page.focusEl = spAddButton(page);
  spPaintList(page);
}

// ---- Add server ----

// spAddButton: the page head's on the desktop, the page's own on the phone.
function spAddButton(page) {
  return document.getElementById("set-act-servers-page") || page.parts.add;
}

function serversPageAdd() {
  const page = spPage;
  if (!page) return;
  if (!page.parts.form) { page.wantForm = true; return; } // still loading: the form opens once the page is there
  if (!page.form) {
    page.parts.note.replaceChildren();
    page.opens = null;
    spOpenForm(page);
    spPaintList(page);
  }
  page.form.input.focus();
}

function spOpenForm(page) {
  const el = spEl("form", "sp-form"), label = spEl("label", "field-label", "Link from the other CuliBox"), line = spEl("div", "sp-line");
  const input = spField("sp-link", "sp-link"), err = spAlert(""), help = spEl("p", "sp-help", "Make it on the other machine: Settings, Servers, Copy link.");
  label.htmlFor = input.id;
  err.id = "sp-link-err";
  input.setAttribute("aria-describedby", err.id);
  const form = page.form = { el, input, err, busy: false };
  // type=button on both: Enter still submits a form with one field, and a click is one press, not a press and a submit.
  form.add = spBtn("Add", "pri", () => spAdd(page, form));
  line.append(input, form.add, spBtn("Cancel", "", () => { spCloseForm(page); spAddButton(page).focus(); }));
  el.append(label, line, err, help);
  el.onsubmit = (e) => { e.preventDefault(); spAdd(page, form); };
  page.parts.form.replaceChildren(el);
  page.parts.add.hidden = true;
}

function spCloseForm(page) {
  page.form = null;
  page.parts.form.replaceChildren();
  page.parts.add.hidden = false;
  if (spPage === page) spPaintList(page);
}

async function spAdd(page, form) {
  if (form.busy) return;
  form.busy = form.add.disabled = true;
  form.add.textContent = "Adding…";
  spFail(form.err, form.input, "");
  const gone = () => spPage !== page || page.form !== form; // Cancel, or the page was left
  const why = await spTryAdd(page, form.input.value, gone);
  form.busy = form.add.disabled = false;
  form.add.textContent = "Add";
  if (gone()) return;
  if (why) { spFail(form.err, form.input, why); return; }
  spCloseForm(page);
  spFocusOn(spAddButton(page));
}

// spTryAdd: read the link, ask that machine once, save it. "" is done, else the sentence for the field.
async function spTryAdd(page, text, gone) {
  const link = srvParseLink(text);
  if (!link) return srvIsAddress(text) ? SP_ADDRESS : SP_NOT_LINK;
  if (link.url === location.origin) return SP_SELF;
  const at = new URL(link.url);
  let status = { name: at.host, color: "" };
  // A page on https may not ask an http address: it is saved unasked, and its row says so.
  if (!srvMixed(location.protocol, link.url)) {
    const r = await srvAsk(link.url, link.key);
    if (r.code === 401) return "That link was removed on the other machine. Make a new one there.";
    if (!r.ok) return "No answer from " + at.host + ". Check that CuliBox " + SP_FROM + " or later runs there and that this device can reach it.";
    status = r.status;
  }
  if (gone()) return "";
  try {
    spTake(page, await spSend("/api/servers", "POST", { url: link.url, key: link.key, name: status.name, color: status.color }));
    spOpenNote(page, link, "is added");
  } catch (e) {
    if (e.code !== "duplicate") return e.message;
    const old = page.servers.find((s) => s.url === link.url), state = old && srvStateOf(old.id), dead = state && state.code === 401;
    if (!old || dead || !link.code) return at.host + " is already in the list." + (dead ? " Remove its row first, then add it with the new link." : "");
    spOpenNote(page, link, "is already in the list");
  }
  srvReload();
  // The sign-in cookie belongs to a host name, whatever the port.
  if (at.hostname === location.hostname) {
    page.parts.note.append(spEl("p", "sp-note", at.hostname + " and this page share one address name, so signing in there signs you out here."));
  }
  return "";
}

// spOpenNote: the link that was pasted signs this browser in there, once. The sidebar's row does the same.
function spOpenNote(page, link, what) {
  const s = link.code && page.servers.find((x) => x.url === link.url);
  if (!s) return;
  srvKeepCode(s.id, link.code);
  const line = spEl("div", "sp-opens"), said = spEl("p", "sp-said"), open = spEl("a", "btn pri sp-open");
  srvAim(open, s.id, s.url);
  line.append(said, open);
  page.parts.note.replaceChildren(line);
  page.opens = { id: s.id, what, line, said, open };
  spPaintOpen(page);
  setTimeout(() => { if (spPage === page) spPaintOpen(page); }, SRV_CODE_MS + 500);
}

// spPaintOpen: the note follows the list: the name the server has now, and nothing once it was removed or the code is too old.
function spPaintOpen(page) {
  const o = page.opens, s = o && srvLiveCode(o.id) && page.servers.find((x) => x.id === o.id);
  if (o && !s) { o.line.remove(); page.opens = null; }
  if (!s) return;
  o.said.textContent = srvLook(s).name + " " + o.what + ". Within 10 minutes of Copy link, your first click opens it signed in.";
  o.open.textContent = "Open " + srvLook(s).name;
}

// ---- Show this machine on another CuliBox ----

function spOwn(page) {
  const box = page.parts.own, kids = [];
  if (page.address) {
    const input = page.addr = spField("sp-addr", "sp-addr"), err = page.addrErr = spAlert(""), line = spEl("div", "sp-line");
    input.value = page.address;
    err.id = "sp-addr-err";
    input.setAttribute("aria-label", "Address of this machine");
    input.setAttribute("aria-describedby", err.id);
    line.append(input, spBtn("Copy link", "sp-copy", () => spCopy(page)));
    kids.push(line, err, page.parts.said);
  } else {
    const how = spEl("a", "btn sp-how", "How to do that");
    how.setAttribute("data-docs-path", SP_DOCS); // docsPaint follows the version once it is known
    how.href = docsUrl(SP_DOCS, docsVersion);
    how.target = "_blank";
    how.rel = "noopener noreferrer";
    const p = spEl("p", "sp-help", "Other machines cannot reach this CuliBox yet: it answers only on this computer. Give it an address on your private network first, then come back for the link.");
    kids.push(p, how);
  }
  box.replaceChildren(...kids);
}

// spKey: this visit's key. It is made once, however often Copy link is pressed.
function spKey(page) {
  if (!page.made) {
    page.made = api("/api/status-links", { method: "POST" }).then((r) => {
      page.links = [...page.links, r.info];
      if (spPage === page) spPaintLinks(page);
      return { key: r.key, id: r.info.id };
    });
    page.made.catch(() => { page.made = null; });
  }
  return page.made;
}

async function spCopy(page) {
  const address = srvCleanURL(page.addr.value);
  spFail(page.addrErr, page.addr, address ? "" : SP_BAD_ADDRESS);
  if (!address || page.copying) return; // a second code would end the one that is on its way to the clipboard
  page.copying = true;
  let made, code;
  try {
    made = await spKey(page);
    code = (await api("/api/login-codes", { method: "POST", timeoutMs: ACTION_TIMEOUT_MS })).code;
  } catch (e) {
    if (spPage === page) spFail(page.addrErr, page.addr, e.message);
    return;
  } finally { page.copying = false; }
  if (spPage !== page) return;
  const link = page.copied = srvMakeLink(address, made.key, code);
  copyText(link, (ok) => { if (spPage === page) spSaid(page, link, ok); });
}

// spSaid: what Copy link did. A browser that refuses the clipboard gets the link in a field, selected.
function spSaid(page, link, ok) {
  const secret = spEl("p", "sp-said sp-secret", "For 10 minutes it also signs in one browser here, so don't share it.");
  if (ok) {
    page.parts.said.replaceChildren(spEl("p", "sp-said", "Copied. Paste it on the other machine, under Add server."), secret);
    return;
  }
  const hand = spField("sp-hand", "sp-hand"), label = spEl("label", "sp-said", "Copy this link by hand.");
  hand.readOnly = true;
  hand.value = link;
  label.htmlFor = hand.id;
  page.parts.said.replaceChildren(label, hand, secret);
  hand.focus();
  hand.select();
}

function spLinkRow(page, l) {
  const text = spEl("div", "sp-text"), made = "Link made " + ltDate(l.created_at * 1000);
  text.append(spEl("span", "sp-name", made), spEl("span", "sp-used", l.last_used_at ? "Last used " + relTime(l.last_used_at * 1000, Date.now()) : "Never used"));
  return spRow(page, {
    id: l.id, cls: "sp-made", what: "the link made " + ltDate(l.created_at * 1000), parts: [text], paint: spPaintLinks,
    ask: 'The other CuliBox will say "link removed".', remove: (b) => spRemoveLink(page, l, b),
  });
}

function spPaintLinks(page) {
  const kids = page.linkErr ? [spAlert(page.linkErr)] : [];
  if (page.linksFailed && !page.linksOff) kids.push(spBtn("Retry", "btn-sm", loadServersPage));
  if (page.links.length) {
    const ul = spEl("ul", "sp-list");
    ul.append(...page.links.map((l) => spLinkRow(page, l)));
    kids.push(ul);
  }
  page.parts.links.replaceChildren(...kids);
  spFocus(page);
}

async function spRemoveLink(page, l, button) {
  button.disabled = true;
  page.linkErr = "";
  const next = spNext(page.links, l.id);
  let gone = true;
  try { await api("/api/status-links/" + encodeURIComponent(l.id), { method: "DELETE" }); } catch (e) {
    gone = e.code === "not_found"; // another tab removed it
    if (!gone) page.linkErr = e.message;
  }
  page.parts.said.replaceChildren(); // whichever link it was, the sign-in code of the copied one ended with it
  page.armed = "";
  page.focus = l.id;
  if (gone) {
    page.links = page.links.filter((x) => x.id !== l.id);
    page.focus = next;
    // A key whose link is gone is not copied again.
    const made = page.made && await page.made.catch(() => null);
    if (made && made.id === l.id) page.made = null;
  }
  if (spPage !== page) return;
  if (!page.focus) page.focusEl = page.addr;
  spPaintLinks(page);
}

// ---- the tab ----

// loadServersPage: the tab was selected, or Retry.
async function loadServersPage() {
  serversPageLeave();
  const body = document.getElementById("srv-body");
  if (!body) return;
  const page = spPage = { servers: [], links: [], rows: [], armed: "", edit: null, renamed: "", focus: "", focusEl: null, form: null, made: null, copying: false, copied: "", opens: null, address: "", unusable: "", listErr: "", linkErr: "", parts: {} };
  body.replaceChildren(spEl("p", "sp-help", "Loading…"));
  const [list, links] = await Promise.allSettled([api("/api/servers"), api("/api/status-links")]);
  if (spPage !== page) return;
  if (list.status === "fulfilled") spTake(page, list.value); else page.unusable = "Could not load your servers. Try again.";
  page.linksFailed = links.status !== "fulfilled";
  page.linksOff = page.linksFailed && links.reason.code === "links_unreadable"; // Retry cannot help: the file must be mended
  if (page.linksFailed) page.linkErr = page.linksOff ? links.reason.message : "Could not load the links to this machine. Try again.";
  else page.links = links.value.links || [];
  // The address this page was opened at is one that works, unless it is this computer's own. A name over http works too, but no link
  // takes it (srvCleanURL), so the server's answer comes first there.
  if (!page.linksFailed) {
    const own = location.origin, other = links.value.address || "";
    page.address = srvLoopback(location.hostname) ? other : srvCleanURL(own) || other || own;
  }

  const parts = page.parts;
  for (const k of ["list", "form", "note", "said", "links", "own"]) parts[k] = spEl("div", "sp-" + k + "-box");
  parts.note.setAttribute("role", "status");
  parts.said.setAttribute("role", "status");
  parts.add = spBtn("Add server", "sp-add", serversPageAdd);
  const own = spEl("section", "sp-own");
  own.append(spEl("h2", "sp-head", "Show this machine on another CuliBox"));
  if (page.address) own.append(spEl("p", "sp-help", "Paste this link there, under Add server. That machine then sees this one's name and how many agents are working, waiting or finished. It cannot open a session, read one or type in one. For 10 minutes after Copy link, the link also signs in one browser here, once."));
  if (!page.linksFailed) spOwn(page);
  own.append(parts.own, parts.links);
  spPaintList(page);
  spPaintLinks(page);
  body.replaceChildren(parts.list, parts.form, parts.note, parts.add, own);
  if (page.wantForm) serversPageAdd();
}

// serversPageLeave: another tab, or Settings closed. No typed link and no key stays on the page.
function serversPageLeave() {
  if (!spPage) return;
  if (spPage.copied && window.__lastCopied === spPage.copied) window.__lastCopied = ""; // copyText's hook
  spPage = null;
  const body = document.getElementById("srv-body");
  if (body) body.replaceChildren();
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { loadServersPage, serversPageLeave, serversPageAdd, serversPageTick };
}
