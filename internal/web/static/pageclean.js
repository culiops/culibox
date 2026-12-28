"use strict";

// The cleaning of an HTML page an agent wrote (spec "Agent pages", section 6), before the Page view (pageview.js) draws it.
//
// The page is drawn in an iframe by srcdoc, sandboxed with allow-same-origin and nothing else. No script can run in it, so sharing
// CuliBox's origin gives the page nothing, and it lets CuliBox see clicks and draw the picked state. NEVER add allow-scripts: with
// both, the page would be CuliBox. What a page without scripts can still do is make the browser ask for things (an image, a style
// sheet, a preconnect) or move its own frame (a meta refresh), and the browser has no website list: that would go round the box's.
// So the text is cleaned first, and the frame has a policy (PAGE_CSP) that lets nothing load but what is in the text itself.
//
// pageClean, in order:
//   1. take the text of every <style> out (pageCssOut). DOMPurify 3.1.6 drops a whole style block that holds "<" and a letter, as an
//      inline SVG background or a comment does (its SAFE_FOR_XML check, which stays on);
//   2. DOMPurify on the rest, the whole document, with PAGE_PURIFY;
//   3. parse the result in an inert document and walk it (pageWalk): links lose their address, images of the folder are set aside for
//      PageView to fetch, every other address goes, the options are read;
//   4. put the CSS back with nothing in it that HTML could read as a tag (pageCssIn), the policy first in the head;
//   5. parse the finished text once more, as the frame will, and refuse it if anything forbidden came back (pageStillClean).
//
// The decisions are functions of strings (pageAttr, pageCssOut, pageCssIn, pageName, pageLeftOutLine), so node tests reach them.

const PAGE_FRAME_SANDBOX = "allow-same-origin";
const PAGE_CSP = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; form-action 'none'; base-uri 'none'";
// SANITIZE_DOM off: it takes away every id and name that is also a property of a document or a form (before, title, links), and CSS-only
// tabs hang on those. It guards scripts that read document.<name>. No script runs in the frame, and CuliBox, which does read its document,
// is safe because nothing whose name lands there is left: form, embed, object and iframe go here, an image's name in pageAttr.
const PAGE_PURIFY = Object.freeze({
  WHOLE_DOCUMENT: true,
  SANITIZE_DOM: false,
  ADD_TAGS: Object.freeze(["style", "use"]), // <use>: an icon drawn once and used again; pageAttr leaves it only an address inside the page
  ADD_ATTR: Object.freeze(["data-cb-css"]),
  FORBID_TAGS: Object.freeze(["script", "noscript", "link", "meta", "base", "iframe", "frame", "object", "embed", "form", "template"]),
});
const PAGE_NAME_MAX = 80;     // characters of an option's name or a question
const PAGE_USE_COPIES = 1 << 20; // characters of the page all its <use> may draw again, together
const PAGE_OPTIONS_MAX = 60;  // options one page may offer: the bar lists each as a button

// Styles of CuliBox's own in the page. PAGE_BASE_CSS comes before the page's and weighs nothing (:where), so any rule of the page
// wins: a link has no address in the frame, so the browser would draw it as plain text. PAGE_PLAIN_CSS is for a page with no CSS at
// all. PAGE_OWN_CSS comes last: an option can be pressed, and a picked one looks picked.
const PAGE_BASE_CSS = ":where([data-cb-link]){color:#1a56c4;text-decoration:underline;cursor:pointer}";
const PAGE_PLAIN_CSS = ":where(body){margin:20px 24px;font:15px/1.5 system-ui,sans-serif;color:#1c2430}";
// overflow-anchor: an image that arrives above the place must not move it; PageView would keep the moved place.
const PAGE_OWN_CSS = "html{overflow-anchor:none!important}[data-cb-opt]{cursor:pointer!important}:where([data-cb-on]){position:relative}" +
  "[data-cb-on]{outline:3px solid #2f6fed!important;outline-offset:4px!important}" +
  "[data-cb-on]::after{content:'\\2713  Picked'!important;display:block!important;position:absolute!important;inset:0 0 auto auto!important;width:max-content!important;" +
  "margin:0!important;padding:2px 10px!important;border-radius:99px!important;background:#2f6fed!important;color:#fff!important;font:600 12px/18px system-ui,sans-serif!important}[data-cb-on=small]::after{content:none!important}";

// --- CSS out and in ---------------------------------------------------------------------------------------------------------------

// The places where "<style" is not a style tag: a comment and the elements whose content is text.
const PC_TEXT_TAGS = { "!--": "-->", script: "</script", textarea: "</textarea", title: "</title" };

// pageCssOut takes the content of each <style> out of the text and leaves an empty <style data-cb-css="n"> in its place. One pass
// with indexOf and no backtracking, so a hostile file cannot make it slow. A style that never closes runs to the end of the text, as
// a browser reads it. When it reads the text differently from a browser the page looks wrong and nothing worse: all of it is cleaned after.
function pageCssOut(text) {
  const src = String(text);
  const low = src.replace(/[^\x00-\x7f]/g, " ").toLowerCase(); // ASCII only: "\u0130" gets longer in lower case, and every place after it would be off
  const css = [];
  const open = /<(!--|script|style|textarea|title)(?![a-z0-9-])|<!--/g;
  let out = "";
  let at = 0;
  let m;
  while ((m = open.exec(low))) {
    const tag = m[1] || "!--";
    const closer = tag === "style" ? "</style" : PC_TEXT_TAGS[tag];
    if (tag !== "style") {
      const end = low.indexOf(closer, open.lastIndex);
      if (end < 0) break; // it runs to the end of the text
      open.lastIndex = end + closer.length;
      continue;
    }
    const gt = low.indexOf(">", open.lastIndex);
    if (gt < 0) break; // the tag never ends
    let end = low.indexOf(closer, gt + 1);
    let next = src.length;
    if (end < 0) end = src.length;
    else { const g = low.indexOf(">", end); next = g < 0 ? src.length : g + 1; }
    const attrs = src.slice(m.index + 6, gt).trimEnd().replace(/\/$/, "").trimEnd();
    out += src.slice(at, m.index) + '<style data-cb-css="' + css.length + '"' + attrs + "></style>"; // first: of two of one name a browser keeps the first
    css.push(src.slice(gt + 1, end));
    at = open.lastIndex = next;
  }
  return { text: out + src.slice(at), css };
}

// pageCssIn: CSS in which no "<" can start a tag, for the place it came from. "</" becomes "<\/" and "<" before a letter, "!" or "?"
// becomes its CSS escape: both read as the same character inside a string, which is where honest CSS has them. "<" before anything
// else (a range in a media query) stays. "<!--" at the start, the old way to hide CSS from browsers, would swallow the first rule once escaped.
function pageCssIn(css) {
  return String(css).replace(/^(\s*)<!--/, "$1").replace(/<(?=\/)/g, "<\\").replace(/<(?=[a-z!?])/gi, "\\3c ");
}

// pageCssBack puts the CSS back into its <style> tags, each piece once: a page that writes the number of a long one on many tags would
// make more text of it than the tab can hold. A style of the page's own that was not taken out is empty after the cleaning or was written
// to look like one of ours: its text goes.
function pageCssBack(doc, css) {
  const rest = new Map(css.map((c, i) => [String(i), c]));
  for (const s of doc.querySelectorAll("style")) {
    const n = s.getAttribute("data-cb-css");
    s.removeAttribute("data-cb-css");
    s.textContent = rest.has(n) ? pageCssIn(rest.get(n)) : "";
    rest.delete(n);
  }
}

// pageCssLeft counts what the CSS asks for from outside the text: {sheets, other}. The policy refuses each; this is for the line that says so.
function pageCssLeft(css) {
  const s = String(css);
  const imports = (s.match(/@import\b/gi) || []).length;
  const rest = s.replace(/@import\b[^;]*/gi, "");
  let other = 0;
  for (const m of rest.matchAll(/url\(\s{0,20}["']?\s{0,20}(.{0,5})/gi)) if (m[1] && !m[1].startsWith("#") && !/^data:/i.test(m[1])) other++;
  return { sheets: imports, other };
}

// --- names and the line -------------------------------------------------------------------------------------------------------------

// pageName: an option's name or a question as one printable line. White space of any kind is one space; control and format
// characters (a right-to-left override, a zero-width space) go; '"' is written ' because names stand in double quotes in the message.
function pageName(s) {
  const one = String(s === null || s === undefined ? "" : s).replace(/\s+/g, " ").replace(/[\p{Cc}\p{Cf}\p{Cs}\u2028\u2029]/gu, "").replace(/ {2,}/g, " ").replace(/"/g, "'").trim();
  return [...one].slice(0, PAGE_NAME_MAX).join("").trim();
}

function pageLeftOutLine(left) {
  const n = (v) => (Number.isFinite(v) && v > 0 ? v : 0);
  const count = (v, one) => (n(v) ? [n(v) + " " + one + (n(v) === 1 ? "" : "s")] : []);
  const l = left || {};
  const parts = [...(n(l.scripts) ? ["Scripts"] : []), ...count(l.images, "remote image"), ...count(l.sheets, "style sheet"), ...count(l.other, "other file")];
  if (!parts.length) return "";
  const list = parts.length === 1 ? parts[0] : parts.slice(0, -1).join(", ") + " and " + parts[parts.length - 1];
  const one = parts.length === 1 && !n(l.scripts) && n(l.images) + n(l.sheets) + n(l.other) === 1;
  return list + (one ? " was" : " were") + " left out.";
}

// --- the walk -------------------------------------------------------------------------------------------------------------------------

const PC_DROP = new Set(["srcset", "imagesrcset", "ping", "background", "poster", "action", "formaction", "data", "codebase", "classid", "longdesc", "manifest",
  "autofocus", "target", "nonce", "data-cb-link", "data-cb-img", "data-cb-opt", "data-cb-on"]);

// pcNormalize: an address as a browser reads it (mdsafe.js).
function pcNormalize(url) {
  return (typeof msNormalize === "function" ? msNormalize : require("./mdsafe.js").msNormalize)(url);
}

function pcRelative(url) {
  return (typeof mdIsRelative === "function" ? mdIsRelative : require("./mdsafe.js").mdIsRelative)(url);
}

// pageAttr decides about one attribute of one element (both names in lower case): {act: "keep" | "drop" | "link" | "image", left}.
//   link   a link: CuliBox keeps the address and opens it through its own question;
//   image  an image beside the page: CuliBox reads it and hands it over as data:;
//   left   what the reader misses by the drop: "images" or "other".
function pageAttr(tag, attr, value) {
  if (attr.startsWith("on") || PC_DROP.has(attr) || (attr === "name" && tag === "img")) return { act: "drop" };
  if (attr !== "src" && attr !== "href" && attr !== "xlink:href") return { act: "keep" };
  const v = pcNormalize(String(value));
  if (attr === "src") {
    if (tag !== "img") return { act: "drop", left: "other" };
    if (v === "") return { act: "drop" };
    if (/^data:image\//i.test(v)) return { act: "keep" }; // an SVG too: an image runs no script
    return pcRelative(v) ? { act: "image" } : { act: "drop", left: "images" };
  }
  if (v === "") return { act: "drop" };
  if (tag === "a" || tag === "area") return { act: "link" };
  if (v.startsWith("#")) return { act: "keep" };
  if (tag === "image" || tag === "feimage") return /^data:image\//i.test(v) ? { act: "keep" } : { act: "drop", left: "images" };
  return { act: "drop", left: "other" };
}

// pageUses takes the address off every <use> that could hold the tab: the browser copies what a <use> draws, with every <use> in it.
//   - one inside a drawing that is itself used, or that is used itself: a few levels of that are more copies than any browser can make;
//   - one of a drawing that is not there, or whose id is written with %xx (the browser reads that as another id than the one looked at here);
//   - all from the first that brings what is copied, in characters of the page (long words and long lines weigh too), over PAGE_USE_COPIES.
function pageUses(doc) {
  const uses = [], insides = new Map(); // insides: parent -> the ids round it, once for all the uses in it
  for (const el of doc.querySelectorAll("use")) {
    let inside = insides.get(el.parentElement);
    if (!inside) {
      insides.set(el.parentElement, inside = []);
      for (let p = el.parentElement; p; p = p.parentElement) if (p.id) inside.push(p.id);
    }
    for (const a of [...el.attributes]) if (/^(xlink:)?href$/i.test(a.name)) uses.push({ el, a, inside, to: pcNormalize(a.value).slice(1) });
  }
  const used = new Set(uses.map((u) => u.to).filter(Boolean)); // without "", the id of every element that has none
  const sizes = new Map(); // id -> characters
  let left = PAGE_USE_COPIES;
  for (const u of uses) {
    let stays = left > 0 && !u.to.includes("%") && !used.has(u.el.id) && !u.inside.some((id) => used.has(id));
    if (stays) {
      if (!sizes.has(u.to)) { const t = doc.getElementById(u.to); sizes.set(u.to, t ? t.outerHTML.length : -1); }
      const n = sizes.get(u.to);
      stays = n >= 0 && n <= left;
      if (n >= 0) left = stays ? left - n : 0; // none after it either: each would be measured again
    }
    if (!stays) u.el.removeAttributeNode(u.a);
  }
}

// pageCount: what the page as written holds that the frame will not: {scripts, images, sheets, other}. `doc` is the original text parsed inert.
function pageCount(doc, css) {
  const left = { scripts: 0, images: 0, sheets: 0, other: 0 };
  for (const el of doc.querySelectorAll("*")) {
    const tag = el.localName.toLowerCase();
    if (tag === "script") { left.scripts++; continue; }
    if (tag === "link") { if (/(^|\s)stylesheet(\s|$)/i.test(el.getAttribute("rel") || "")) left.sheets++; continue; }
    if (tag === "iframe" || tag === "frame" || tag === "object" || tag === "embed") { left.other++; continue; }
    let why = "";
    for (const a of el.attributes) {
      const name = a.name.toLowerCase();
      if (name.startsWith("on")) left.scripts++;
      else why = why || pageAttr(tag, name, a.value).left || "";
    }
    if (why) left[why]++;
  }
  for (const c of css) { const l = pageCssLeft(c); left.sheets += l.sheets; left.other += l.other; }
  return left;
}

// pageWalk applies pageAttr to the cleaned document in place, and reads the options: an element with data-choice, in a group of its own
// under a data-question, several per group under a data-multiselect. An option carries data-cb-opt="<group>:<n>" for PageView.
function pageWalk(doc) {
  const links = [], images = [], options = [];
  const groups = new Map(); // the question's element (null: the page's own group) -> its index in options
  const asked = new Map(); // an element with data-question -> the question's name
  let count = 0;
  for (const el of doc.querySelectorAll("*")) {
    const tag = el.localName.toLowerCase();
    const set = [];
    for (const a of [...el.attributes]) {
      const d = pageAttr(tag, a.name.toLowerCase(), a.value);
      if (d.act === "keep") continue;
      el.removeAttributeNode(a);
      if (d.act === "link") { set.push(["data-cb-link", links.length], ["tabindex", "0"], ["role", "link"]); links.push(a.value.trim()); }
      if (d.act === "image") { set.push(["data-cb-img", images.length]); images.push(a.value.trim()); }
    }
    for (const [k, v] of set) el.setAttribute(k, String(v));
    if (!el.hasAttribute("data-choice")) continue;
    const name = pageName(el.getAttribute("data-choice"));
    if (!name || count >= PAGE_OPTIONS_MAX) continue;
    const at = el.closest("[data-question]");
    if (at && !asked.has(at)) asked.set(at, pageName(at.getAttribute("data-question"))); // once: it can be as long as the file
    const q = at ? asked.get(at) : "";
    const key = q ? at : null;
    if (!groups.has(key)) { groups.set(key, options.length); options.push({ q, multi: false, names: [] }); }
    const g = groups.get(key);
    if (el.closest("[data-multiselect]")) options[g].multi = true;
    if (!options[g].names.includes(name)) { options[g].names.push(name); count++; }
    el.setAttribute("data-cb-opt", g + ":" + options[g].names.indexOf(name));
  }
  return { links, images, options };
}

// pageStillClean: the finished text, parsed as the frame will parse it, holds nothing that could ask the network or move the frame.
// The cleaning is one parse earlier; this is the check that putting the document together again brought nothing back.
function pageStillClean(doc) {
  if (doc.querySelector("script, noscript, link, base, iframe, frame, frameset, object, embed, form, template, portal, applet")) return false;
  const metas = doc.querySelectorAll("meta");
  if (metas.length !== 1 || metas[0].parentNode !== doc.head || doc.head.firstChild !== metas[0] || metas[0].getAttribute("content") !== PAGE_CSP) return false;
  for (const el of doc.querySelectorAll("*")) {
    for (const a of el.attributes) {
      const act = pageAttr(el.localName.toLowerCase(), a.name.toLowerCase(), a.value).act;
      if (act !== "keep" && !(act === "drop" && a.name.startsWith("data-cb-"))) return false;
    }
  }
  return true;
}

// pageClean: opts = {purify, parse}: DOMPurify, and (html) => Document, inert (DOMParser in the browser). -> {html, options, links, images,
// leftOut}, or throws when the page cannot be made safe. html is the whole srcdoc.
//   options  [{q, multi, names}] in page order, q "" for the page's own group; links and images as the page wrote them, in the order of
//   data-cb-link and data-cb-img; leftOut {scripts, images, sheets, other}.
function pageClean(text, opts) {
  const cut = pageCssOut(text);
  const leftOut = pageCount(opts.parse(String(text)), cut.css);
  const doc = opts.parse(opts.purify.sanitize(cut.text, Object.assign({}, PAGE_PURIFY)));
  const found = pageWalk(doc);
  pageUses(doc);
  const style = (css) => { const s = doc.createElement("style"); s.textContent = css; return s; };
  pageCssBack(doc, cut.css);
  const csp = doc.createElement("meta");
  csp.setAttribute("http-equiv", "Content-Security-Policy");
  csp.setAttribute("content", PAGE_CSP);
  doc.head.prepend(csp, style(PAGE_BASE_CSS + (cut.css.length ? "" : PAGE_PLAIN_CSS)));
  doc.body.append(style(PAGE_OWN_CSS));
  const html = "<!doctype html>" + doc.documentElement.outerHTML;
  if (!pageStillClean(opts.parse(html))) throw new Error("the page could not be made safe");
  return { html, options: found.options, links: found.links, images: found.images, leftOut };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { PAGE_FRAME_SANDBOX, PAGE_CSP, PAGE_PURIFY, PAGE_NAME_MAX, PAGE_OPTIONS_MAX, PAGE_USE_COPIES, pageWalk, pageUses, pageCssOut, pageCssIn, pageCssBack, pageCssLeft, pageName, pageLeftOutLine, pageAttr, pageClean };
}
