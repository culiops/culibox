"use strict";
// noticepage.js: what a test needs to run a notice module against the real sidebar list (sidenotices.js) over
// fakedom: the container, a <body> for the row menu, and readers of a drawn row.
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");

// noticeDom(doc): give a fake document its body and #side-notices. Returns the container.
function noticeDom(doc) {
  doc.body = doc.body || new Node("body", doc);
  const list = new Node("div", doc);
  list.hidden = true;
  return list;
}

// loadNotices(ctx): kitmenu.js and sidenotices.js in the page's vm context.
function loadNotices(ctx) {
  if (!ctx.uiIcon) Object.assign(ctx, iconStubs(() => ctx.document.createElement("svg")));
  for (const f of ["kitmenu.js", "sidenotices.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
}

// readRow(list, id): what a person sees of one row, or null when it is not drawn.
function readRow(list, id) {
  const el = list.querySelector('[data-notice="' + id + '"]');
  if (!el) return null;
  const q = (s) => el.querySelector(s);
  const second = q(".nsecond");
  return {
    el,
    tone: ["amber", "red", "plain"].find((t) => el.classList.contains("is-" + t)),
    role: el.getAttribute("role"),
    live: el.getAttribute("aria-live"),
    text: q(".ntext").textContent,
    icon: q(".nrow").children[0].getAttribute("data-icon"),
    tip: q(".sr-only") ? q(".sr-only").textContent : "",
    second: second && !second.hidden ? second.textContent : "",
    action: q(".nact"),
    more: q(".nmore"),
    body: q(".nbody"),
  };
}

// openMenu(box, list, id): press the row's ⋯ and return the menu's rows.
function openMenu(doc, list, id) {
  const r = readRow(list, id);
  if (!r || !r.more) return [];
  r.more.click();
  const m = doc.body.querySelector(".notice-menu");
  return m ? m.querySelectorAll(".menu-item") : [];
}

const labels = (items) => items.map((i) => i.textContent);

module.exports = { noticeDom, loadNotices, readRow, openMenu, labels };

// The words and buttons of what a test holds: the phone's banner slot, or the desktop's list with one row in it.
function titleOf(n) {
  return (n.querySelector(".banner-title") || n.querySelector(".ntext")).textContent;
}
// controlsOf(n): the slot's buttons; a row's action, the buttons in its second line, then its menu's rows.
function controlsOf(n) {
  const more = n.querySelector(".nmore");
  const direct = Array.from(n.querySelectorAll("button")).filter((b) => b !== more && !b.classList.contains("nfold"));
  if (!more) return direct;
  if (!n.doc.body.querySelector(".notice-menu")) more.click();
  const items = Array.from(n.doc.body.querySelector(".notice-menu").querySelectorAll(".menu-item"));
  more.click(); // closed again: the rows are off the page but still run
  return direct.concat(items);
}
const labelsOf = (n) => controlsOf(n).map((b) => b.textContent);
const buttonOf = (n, label) => controlsOf(n).find((b) => b.textContent === label);
const secondOf = (n) => { const s = n.querySelector(".nsecond"); return s && !s.hidden ? s.textContent : ""; };

Object.assign(module.exports, { titleOf, controlsOf, labelsOf, buttonOf, secondOf });
// off(b): a button that cannot be used: the attribute on a button, aria-disabled on a menu row.
const off = (b) => !!b.disabled || b.getAttribute("aria-disabled") === "true";
module.exports.off = off;
