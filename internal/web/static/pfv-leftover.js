"use strict";
// pfv-leftover.js: the lines under a Host project's tokens that say where else their variables are set (design 2026-12-30, Part 3): an old
// copy of a key in a shell startup file, a .env, or CuliBox's own environment, to be deleted by the person: CuliBox edits no such file
// (#360 D2). The answer is GET /api/profiles/{name}/leftovers: names, files and line numbers, never a value. Classic script: every
// top-level name starts with lo / LO_. api, copyPath (filetree.js), pfvState, pfvMk and pfvDrawLink (profilepage.js) are read at call time.

const LO_CAPPED = "There is more in your shell files than CuliBox reads, so a copy can be in a place it did not look at.";
const LO_FAILED = "Could not check your shell files for copies of these keys.";

// loLines: the answer as lines, [{text, copy}], in the order found, server, unread, capped; copy is "" where there is nothing to copy.
// null: no answer came.
function loLines(result) {
  if (!result) return [{ text: LO_FAILED, copy: "" }];
  const list = (v) => (Array.isArray(v) ? v : []);
  const plain = (text) => ({ text, copy: "" });
  const out = list(result.found).map((f) => ({ text: f.name + " is also set in " + f.file + ":" + f.line + ". Delete that line to use only this one.", copy: f.path + ":" + f.line }));
  out.push(...list(result.server).map((n) => plain(n + " is also set in CuliBox's own environment. Remove it where CuliBox is started, then restart CuliBox.")));
  out.push(...list(result.unread).map((f) => plain(f + " could not be read, so a copy there would not show here.")));
  if (result.capped === true) out.push(plain(LO_CAPPED));
  return out;
}

// The one answer held, that of the project on screen: {name, key, lines, seq, node}. key: what was asked about (loKey); seq: the newest
// request; node: the last one drawn, which the answer is painted into, so that no redraw of the page takes the focus. null: none.
let loHeld = null;

// loKey: what the answer depends on of the stored project: its tokens and its folder. "" for one that is not asked about: only a project
// saved as Host with tokens is.
function loKey(doc) {
  if (!doc || doc.runtime !== "host" || !Array.isArray(doc.tokens) || doc.tokens.length === 0) return "";
  return JSON.stringify([doc.tokens, doc.default_cwd || ""]);
}

// loNodes: what the Access block draws after the token row: [] for a project that is not asked about, else one node, empty until there
// is an answer. The first draw of a project asks; a repaint draws what is held. doc: the stored project.
function loNodes(name, doc) {
  const key = loKey(doc);
  if (!key) {
    if (loHeld && loHeld.name === name) loHeld = null;
    return [];
  }
  const ask = !loHeld || loHeld.name !== name || loHeld.key !== key;
  if (ask) loHeld = { name, key, lines: [], seq: 0, node: null };
  const node = loHeld.node = pfvMk("div", "pfv-leftover");
  loPaint(loHeld);
  if (ask) loLoad(name);
  return [node];
}

// loShown: the project page was opened on `name`. What is held for another project goes. For this one it is asked again, as the files may
// have changed: the lines stand until the answer. With other tokens or another folder the next draw asks.
function loShown(name, doc) {
  if (!loHeld) return;
  if (loHeld.name === name && loHeld.key === loKey(doc)) loLoad(name);
  else loHeld = null;
}

// loLoad: ask, and keep the answer only while `name` is still the project on screen and no newer request is out. The lines on screen
// already are left alone: a Copy that has the focus keeps it.
async function loLoad(name) {
  const held = loHeld;
  if (!held || held.name !== name) return;
  const seq = ++held.seq;
  let result = null;
  try { result = await api("/api/profiles/" + encodeURIComponent(name) + "/leftovers"); } catch (_) { /* loLines says so */ }
  if (loHeld !== held || seq !== held.seq || pfvState.name !== name) return;
  const lines = loLines(result);
  if (JSON.stringify(lines) === JSON.stringify(held.lines)) return;
  held.lines = lines;
  loPaint(held);
}

// loPaint: the held lines into the held node, as text: a file name is whatever the disk says.
function loPaint(held) {
  held.node.replaceChildren(...held.lines.map((l) => {
    const p = pfvMk("p", "pfv-hint", l.text);
    if (l.copy) {
      const copy = pfvDrawLink("Copy", "pfv-lo-copy", "Copy " + l.copy);
      copy.onclick = () => copyPath(l.copy, () => copy.focus());
      p.append(copy);
    }
    return p;
  }));
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { loLines };
}
