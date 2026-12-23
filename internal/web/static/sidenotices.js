"use strict";

// The sidebar's one list of notices (desktop): order, folding and painting. Each notice module keeps its own model and
// polls and hands a row here; on a phone each paints its old slot and no row is drawn.
//
// A row: { key, tone: "amber"|"red"|"plain", icon, text, tip, live: "status"|"alert"|"off", running, failed, wrap,
// quiet, second: string | () => Node[], action: {label, aria, act, run, disabled} | null,
// menu: [{label, run, href, danger, disabled}], body: () => Node | null }.
// `key` says when the row must be built again. While it stays the same, the nodes stay and only the text, a string
// `second` and the tip change in place: a ticking age must not close a menu, drop the focus or be read out again.
// A row's node is never moved once it is in the list (moving a node drops the focus inside it, and the store row holds
// a passphrase field): the order is fixed, so a new row is only inserted between the ones there.
// Every string goes in as text.

const NOTICE_ORDER = ["system", "flagged", "store", "disk", "config", "vm", "stopped", "upgrade", "image", "camehome"];
const NOTICE_FOLD_AFTER = 4;

const noticeRows = new Map(); // id -> the latest row
const noticeNodes = new Map(); // id -> {el, key, textEl, secondEl, srEl}
let noticeOpen = false; // "N more" was pressed
let noticeFoldBtn = null;
let noticeMenu = null; // {id, el, btn}
let noticeWired = false;

// noticeLayout(rows, open): which rows are drawn. In NOTICE_ORDER; with more than four, the plain ones after the
// fourth that are neither running nor failed go under "N more", when at least two would (one row takes the room of
// the button that would hide it).
function noticeLayout(rows, open) {
  const sorted = rows.slice().sort((a, b) => NOTICE_ORDER.indexOf(a.id) - NOTICE_ORDER.indexOf(b.id));
  let folded = sorted.filter((r, i) => i >= NOTICE_FOLD_AFTER && r.tone === "plain" && !r.running && !r.failed);
  if (folded.length < 2 || open) folded = [];
  return { shown: sorted.filter((r) => !folded.includes(r)), folded };
}

function noticeIsPhone() {
  return typeof mobileActive === "function" && mobileActive(window.innerWidth);
}

function noticeMake(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
}

// Crossing the phone edge: the list goes or comes back. The disk, config, stopped, upgrade and image modules listen
// for themselves; the system, store, VM and flagged rows are asked here.
function noticeCross() {
  noticeMenuClose(false);
  noticePaint();
  if (typeof sysBannerSync === "function") sysBannerSync();
  if (typeof handbackRepaint === "function") handbackRepaint();
}

// noticeWire: the page listeners, once, at the first row (mobileshell.js loads after the notice scripts, so not at load).
function noticeWire(box) {
  if (noticeWired) return;
  if (typeof mobileMediaQuery !== "function" || !window.matchMedia) return;
  noticeWired = true;
  window.matchMedia(mobileMediaQuery()).addEventListener("change", noticeCross);
  if (typeof window.addEventListener === "function") window.addEventListener("resize", () => noticeMenuClose(false));
  if (box && typeof box.addEventListener === "function") box.addEventListener("scroll", () => noticeMenuClose(false));
}

let noticeClickWired = false;
function noticeWireClick() {
  if (noticeClickWired || typeof document.addEventListener !== "function") return;
  noticeClickWired = true;
  document.addEventListener("click", (e) => {
    if (noticeMenu && !noticeMenu.el.contains(e.target) && !noticeMenu.btn.contains(e.target)) noticeMenuClose(false);
  }, true);
}

function noticeMenuClose(refocus) {
  if (!noticeMenu) return;
  const m = noticeMenu;
  noticeMenu = null;
  m.el.remove();
  m.btn.setAttribute("aria-expanded", "false");
  if (refocus) m.btn.focus();
}

// noticeMoreLabel: every row can have a ⋯, so its name says whose it is.
function noticeMoreLabel(row) {
  return "More options: " + row.text;
}

// noticeMenuItem: a row of the ⋯ menu, from the kit's builder (kitmenu.js); a link for one that opens a page.
function noticeMenuItem(it) {
  let b;
  if (it.href) {
    b = noticeMake("a", "menu-item");
    b.setAttribute("role", "menuitem");
    b.setAttribute("href", it.href);
    b.setAttribute("target", "_blank");
    b.setAttribute("rel", "noopener noreferrer");
    const icon = noticeMake("span", "menu-icon");
    icon.setAttribute("aria-hidden", "true");
    b.append(icon, noticeMake("span", "menu-text", it.label));
    b.onclick = () => noticeMenuClose(true);
  } else {
    b = kitMenuButton(it.label, "", !!it.danger, () => {
      if (it.disabled) return;
      noticeMenuClose(true);
      if (it.run) it.run();
    });
  }
  if (it.disabled) b.setAttribute("aria-disabled", "true");
  return b;
}

// The menu hangs on <body> with a fixed place: the list scrolls, and a menu inside it would be clipped.
function noticeMenuOpen(id, btn) {
  const row = noticeRows.get(id);
  if (!row || !row.menu || !row.menu.length) return;
  noticeWireClick();
  const el = noticeMake("div", "menu notice-menu");
  el.setAttribute("role", "menu");
  el.setAttribute("aria-label", noticeMoreLabel(row));
  for (const it of row.menu) el.appendChild(noticeMenuItem(it));
  el.onkeydown = (e) => {
    if (e.key === "Escape") {
      e.preventDefault(); // pagehost.js closes a page on an Esc nobody took
      e.stopPropagation();
      noticeMenuClose(true);
    } else if (e.key === "Tab") noticeMenuClose(true);
    else kitMenuKeys(el, e);
  };
  document.body.appendChild(el);
  noticeMenu = { id, el, btn };
  btn.setAttribute("aria-expanded", "true");
  const r = btn.getBoundingClientRect();
  const w = el.offsetWidth || 180, h = el.offsetHeight || 0;
  let top = (r.bottom || r.top || 0) + 4;
  if (top + h > window.innerHeight - 8) top = Math.max(8, (r.top || 0) - h - 4);
  el.style.top = top + "px";
  el.style.left = Math.max(8, Math.min((r.right || r.left || 0) - w, window.innerWidth - w - 8)) + "px";
  const first = el.querySelector(".menu-item");
  if (first) first.focus();
}

// noticeBuild: draw a row's content into its node. Handlers read the latest row at press time.
function noticeBuild(id, n, row) {
  const at = document.activeElement;
  let ctl = at && n.el.contains(at) && at.getAttribute ? at.getAttribute("data-ctl") || "action" : null;
  if (noticeMenu && noticeMenu.id === id) {
    if (at && noticeMenu.el.contains(at)) ctl = "more";
    noticeMenuClose(false);
  }
  n.el.className = "notice is-" + row.tone + (row.wrap ? " is-wrap" : "");
  n.el.setAttribute("role", row.live === "alert" ? "alert" : "status");
  n.el.setAttribute("aria-live", row.live === "alert" ? "assertive" : row.live === "off" ? "off" : "polite");
  const line = noticeMake("div", "nrow");
  const icon = uiIcon(row.icon, { size: 14 });
  n.textEl = noticeMake("span", "ntext");
  n.srEl = noticeMake("span", "sr-only");
  n.moreEl = null;
  line.append(icon, n.textEl, n.srEl);
  if (row.action) {
    const b = noticeMake("button", "nact", row.action.label);
    b.type = "button";
    b.dataset.ctl = "action";
    if (row.action.act) b.dataset.act = row.action.act;
    if (row.action.aria) b.setAttribute("aria-label", row.action.aria);
    b.disabled = !!row.action.disabled;
    b.onclick = () => { const cur = noticeRows.get(id); if (cur && cur.action) cur.action.run(); };
    line.appendChild(b);
  }
  if (row.menu && row.menu.length) {
    const b = noticeMake("button", "btn btn-ghost btn-icon btn-sm nmore");
    b.type = "button";
    b.dataset.ctl = "more";
    b.setAttribute("aria-haspopup", "menu");
    b.setAttribute("aria-expanded", "false");
    b.appendChild(uiIcon("ellipsis", { size: 14 }));
    b.onclick = () => {
      if (noticeMenu && noticeMenu.btn === b) { noticeMenuClose(false); return; }
      noticeMenuClose(false);
      noticeMenuOpen(id, b);
    };
    line.appendChild(b);
    n.moreEl = b;
  }
  n.secondEl = noticeMake("div", "nsecond");
  if (row.quiet) n.secondEl.setAttribute("aria-live", "off");
  if (typeof row.second === "function") n.secondEl.append(...row.second());
  const parts = [line, n.secondEl];
  const content = row.body ? row.body() : null;
  if (content) {
    const body = noticeMake("div", "nbody");
    body.appendChild(content);
    parts.push(body);
  }
  n.el.replaceChildren(...parts);
  noticeUpdate(n, row);
  if (ctl) {
    const to = ['[data-ctl="' + ctl + '"]', '[data-ctl="action"]', '[data-ctl="more"]']
      .map((s) => n.el.querySelector(s)).find((x) => x && !x.disabled);
    if (to) to.focus();
  }
}

// noticeUpdate: what changes without a rebuild.
function noticeUpdate(n, row) {
  if (n.textEl.textContent !== row.text) n.textEl.textContent = row.text;
  if (n.moreEl && n.moreEl.getAttribute("aria-label") !== noticeMoreLabel(row)) n.moreEl.setAttribute("aria-label", noticeMoreLabel(row));
  const tip = row.tip || "";
  const title = tip ? row.text + "\n" + tip : row.text;
  if (n.textEl.title !== title) n.textEl.title = title;
  if (n.srEl.textContent !== tip) n.srEl.textContent = tip;
  if (typeof row.second === "function") { n.secondEl.hidden = false; return; }
  const second = row.second || "";
  if (n.secondEl.textContent !== second) n.secondEl.textContent = second;
  n.secondEl.hidden = second === "";
}

function noticePaint() {
  const box = document.getElementById("side-notices");
  if (!box) return;
  noticeWire(box);
  const drawn = noticeIsPhone() ? [] : [...noticeRows].map(([id, r]) => ({ id, tone: r.tone, running: r.running, failed: r.failed }));
  const { shown, folded } = noticeLayout(drawn, noticeOpen);
  const all = noticeLayout(drawn, true).shown;
  for (const [id, n] of noticeNodes) {
    if (all.some((r) => r.id === id)) continue;
    if (noticeMenu && noticeMenu.id === id) noticeMenuClose(false);
    n.el.remove();
    noticeNodes.delete(id);
  }
  all.forEach((r, i) => {
    const row = noticeRows.get(r.id);
    let n = noticeNodes.get(r.id);
    if (!n) {
      n = { el: noticeMake("div", "notice"), key: null };
      n.el.dataset.notice = r.id;
      noticeNodes.set(r.id, n);
    }
    if (n.key !== row.key) { n.key = row.key; noticeBuild(r.id, n, row); } else noticeUpdate(n, row);
    if (box.children[i] !== n.el) box.insertBefore(n.el, box.children[i] || null);
    const hide = !shown.some((s) => s.id === r.id);
    n.el.hidden = hide;
    if (hide && noticeMenu && noticeMenu.id === r.id) noticeMenuClose(false);
  });
  const foldable = noticeLayout(drawn, false).folded.length;
  if (foldable) {
    if (!noticeFoldBtn) {
      noticeFoldBtn = noticeMake("button", "nfold");
      noticeFoldBtn.type = "button";
      noticeFoldBtn.onclick = () => { noticeOpen = !noticeOpen; noticePaint(); };
    }
    noticeFoldBtn.textContent = folded.length ? folded.length + " more" : "Show less";
    noticeFoldBtn.setAttribute("aria-expanded", folded.length ? "false" : "true");
    if (noticeFoldBtn.parentNode !== box) box.appendChild(noticeFoldBtn);
  } else {
    noticeOpen = false;
    if (noticeFoldBtn) noticeFoldBtn.remove();
  }
  box.hidden = all.length === 0;
}

// noticeSet(id, row): the module's row as it is now; null removes it.
function noticeSet(id, row) {
  if (!NOTICE_ORDER.includes(id)) return;
  if (row) noticeRows.set(id, row);
  else noticeRows.delete(id);
  noticePaint();
}

// noticeEl(id): the row's node, or null when it is not drawn.
function noticeEl(id) {
  const n = noticeNodes.get(id);
  return n ? n.el : null;
}

// noticeReveal(id): unfold the list if the row is under "N more", and scroll to it.
function noticeReveal(id) {
  const el = noticeEl(id);
  if (!el) return;
  if (el.hidden) { noticeOpen = true; noticePaint(); }
  if (typeof el.scrollIntoView === "function") el.scrollIntoView({ block: "nearest" });
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { NOTICE_ORDER, noticeLayout, noticeSet, noticeEl, noticeReveal };
}
