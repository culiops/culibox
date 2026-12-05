"use strict";

// Invisible and direction-changing characters, made visible (#405). A file name or a diff line that came from a box can hold
// characters that draw as nothing or that reorder the text around them, while an agent still reads every one of them (a planted
// instruction in CLAUDE.md that the reviewer cannot see; a path that reads "txt.exe" and ends in ".exe"). The review surfaces
// (the panel's and What came home's paths, the review viewer's header, path and diff lines) show each one as a marker, <U+202E>.
//
// The set is the one terminal-tab.js's OSC52_FORMAT refuses on paste, for the same reason: the Unicode format category (Cf: the zero-width
// characters U+200B-200D and U+2060, the BOM U+FEFF, the bidi embeddings, overrides and isolates U+202A-202E and U+2066-2069, the marks
// U+200E, U+200F and U+061C, the invisible math operators, the soft hyphen, the tag characters) and the line and paragraph separators
// U+2028 and U+2029. The category rather than a list, so a format character added to Unicode later is covered too. The tag block
// U+E0000-E007F is named as well: its unassigned slots are not Cf, and an agent reads all of it.
//
// One place. Classic script, prefix ic. Every box string goes in as text (createElement + textContent), never as markup.

const IC_RE = /[\p{Cf}\u2028\u2029\u{E0000}-\u{E007F}]/u;
const IC_RE_G = /[\p{Cf}\u2028\u2029\u{E0000}-\u{E007F}]/gu;

// icMarker: the visible form of one character, "<U+202E>" (at least four hex digits, upper case).
function icMarker(ch) {
  return "<U+" + ch.codePointAt(0).toString(16).toUpperCase().padStart(4, "0") + ">";
}

// icCount: how many such characters the text holds.
function icCount(text) {
  const m = String(text == null ? "" : text).match(IC_RE_G);
  return m ? m.length : 0;
}

// icText: the text with each such character written as its marker. For the places that take a string (a tab's name).
function icText(text) {
  return String(text == null ? "" : text).replace(IC_RE_G, icMarker);
}

// icParts: the text as runs, [{text, mark}]: mark is true for a marker run. Plain text between markers is one run.
function icParts(text) {
  const s = String(text == null ? "" : text);
  const out = [];
  let plain = "";
  for (const ch of s) {
    if (IC_RE.test(ch)) {
      if (plain) out.push({ text: plain, mark: false });
      plain = "";
      out.push({ text: icMarker(ch), mark: true });
    } else plain += ch;
  }
  if (plain) out.push({ text: plain, mark: false });
  return out;
}

// icSet(el, text): make the text el's content. A text with none of them is el.textContent = text, exactly. Otherwise plain text is a
// text node and each such character is a span.inv-mark whose textContent is its marker (the page styles .inv-mark). Returns el.
function icSet(el, text) {
  const s = String(text == null ? "" : text);
  el.textContent = "";
  if (!IC_RE.test(s)) {
    el.textContent = s;
    return el;
  }
  for (const p of icParts(s)) {
    if (!p.mark) { el.append(document.createTextNode(p.text)); continue; }
    const m = document.createElement("span");
    m.className = "inv-mark";
    m.textContent = p.text;
    el.append(m);
  }
  return el;
}

// icWarning: the one line a file's header shows when its diff holds any, "" when it holds none.
function icWarning(n) {
  if (!(n > 0)) return "";
  return n === 1
    ? "This file has 1 invisible or direction-changing character, shown as <U+…>. Agents still read it."
    : "This file has " + n + " invisible or direction-changing characters, shown as <U+…>. Agents still read them.";
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { icMarker, icCount, icText, icParts, icSet, icWarning };
}
