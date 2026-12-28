"use strict";

// PageView draws an HTML page an agent wrote (spec "Agent pages", section 6): the text cleaned by pageClean (pageclean.js), in an iframe
// by srcdoc. The frame's sandbox is PAGE_FRAME_SANDBOX and nothing else, set before its text: no script runs in it, so CuliBox may
// read the frame's document, and that is how it sees a press and marks what is picked. It decides nothing about what is safe; that is
// pageclean.js's work.
//
// Safari hands none of the frame's events to CuliBox (WebKit bug 218086). There the bar's buttons (pagebar.js) carry the answer, links do
// nothing, a shortcut stays with the browser, and marking and the place still work, for they need no event.
//
// Images beside the page are read here, by the file route, and put in as data: addresses. Never as an object URL: a workspace SVG
// opened from one would run its script as CuliBox.
//
// A frame that is taken out of the page and put back is loaded again by the browser, so all that is done to its document is done in
// drawn(), on every load.

const PAGE_IMG_FILES = 40;               // files one page may show
const PAGE_IMG_BYTES = 10 * 1024 * 1024; // and their bytes together
const PAGE_IMG_DRAWN = 64 * 1024 * 1024; // characters of data: addresses put in one document: an image used again costs its whole length again
const PAGE_BADGE_W = 220;                // an option smaller than this is marked by the outline alone
const PAGE_BADGE_H = 72;

// pageImagePath: the path of an image beside the page, from its src: no query, no fragment, the %xx read.
function pageImagePath(path, rel) {
  const name = rel.replace(/[?#].*$/s, "");
  let plain = name;
  try { plain = decodeURIComponent(name); } catch (_) { /* a "%" that is only a "%" */ }
  return path.slice(0, path.lastIndexOf("/") + 1) + plain;
}

// pageImage reads one image of at most `room` bytes: {url, size}, or null for anything that is not one.
async function pageImage(url, room, signal) {
  try {
    const r = await fetch(url, { signal });
    if (!r.ok || !/^image\//i.test(r.headers.get("Content-Type") || "") || Number(r.headers.get("Content-Length")) > room) {
      if (r.body) r.body.cancel().catch(() => {});
      return null;
    }
    const b = await r.blob();
    if (b.size > room) return null;
    const data = await new Promise((done, failed) => {
      const f = new FileReader();
      f.onload = () => done(f.result);
      f.onerror = () => failed(f.error);
      f.readAsDataURL(b);
    });
    return /^data:image\//i.test(data) ? { url: data, size: b.size } : null;
  } catch (_) {
    return null;
  }
}

class PageView {
  // o = {path, box, onPick(group, name), onLink(address)}: the file, the session whose box holds it ("" for a file of the host), a press
  // on an option, a press on a link that leads out of the page (as the page wrote it). onScroll(y), if given: the reader scrolled.
  constructor(o) {
    this.path = o.path;
    this.box = o.box || "";
    this.onPick = o.onPick;
    this.onLink = o.onLink;
    this.onScroll = o.onScroll || (() => {});
    this.page = null;        // what pageClean made of the text; null when it could not
    this.picks = null;       // pagepick.js's state, for the marks
    this.pics = new Map();   // an image's src as the page wrote it -> its data: address
    this.missed = 0;         // image files that could not be read
    this.over = 0;           // places of an image past PAGE_IMG_DRAWN
    this.room = PAGE_IMG_DRAWN;
    this.doc = null;         // the document of the frame as it is loaded now
    this.y = 0;              // the place the page is read at
    this.put = null;         // where the frame stopped when it was last sent there; the page may still be too short
    this.pressed = null;     // the option of the press the browser is in
    this.gen = 0;
    this.stop = null;        // ends the reading of images
    this.el = document.createElement("div");
    this.el.className = "pg-view";
    this.left = document.createElement("div");
    this.left.className = "pg-left";
    this.left.hidden = true;
    this.say = document.createElement("div");
    this.say.className = "viewer-msg";
    this.say.textContent = "The page could not be drawn. Source shows the file.";
    this.say.hidden = true;
    this.frame = document.createElement("iframe");
    this.frame.className = "pg-frame";
    this.frame.setAttribute("sandbox", PAGE_FRAME_SANDBOX);
    this.frame.title = "Page " + this.path.slice(this.path.lastIndexOf("/") + 1);
    this.frame.addEventListener("load", () => this.drawn());
    this.el.append(this.left, this.say, this.frame);
  }

  get options() {
    return this.page ? this.page.options : [];
  }

  setText(text) {
    this.y = this.scroll;
    this.gen++;
    if (this.stop) this.stop.abort();
    this.doc = null;
    this.pics = new Map();
    this.page = null;
    try {
      this.page = pageClean(text, { purify: DOMPurify, parse: (html) => new DOMParser().parseFromString(html, "text/html") });
    } catch (_) { /* said below */ }
    this.say.hidden = !!this.page;
    this.frame.hidden = !this.page;
    this.frame.srcdoc = this.page ? this.page.html : "";
    this.missed = 0;
    this.over = 0;
    this.paintLeft();
    if (this.page) this.readImages(this.gen, this.page);
  }

  // paintLeft: the line over the page about what it asks for and does not get.
  paintLeft() {
    const l = this.page ? this.page.leftOut : null;
    this.left.textContent = l ? pageLeftOutLine(Object.assign({}, l, { other: l.other + this.missed + this.over })) : "";
    this.left.hidden = !this.left.textContent;
  }

  async readImages(gen, page) {
    const stop = this.stop = new AbortController();
    let room = PAGE_IMG_BYTES;
    let n = 0;
    for (const src of new Set(page.images)) {
      const at = pageImagePath(this.path, src);
      const got = n++ < PAGE_IMG_FILES ? await pageImage(this.box ? boxFileURL(this.box, at) : "/api/fs/read?path=" + encodeURIComponent(at), room, stop.signal) : null;
      if (gen !== this.gen) return;
      if (!got) { this.missed++; continue; }
      room -= got.size;
      this.pics.set(src, got.url);
      this.drawImages();
    }
    if (this.missed) this.paintLeft();
  }

  drawImages() {
    if (!this.doc) return;
    let over = 0;
    for (const img of this.doc.querySelectorAll("[data-cb-img]")) {
      const url = this.pics.get(this.page.images[Number(img.getAttribute("data-cb-img"))]);
      if (!url || img.getAttribute("src")) continue;
      if (url.length > this.room) { over++; continue; }
      this.room -= url.length;
      img.setAttribute("src", url);
    }
    if (over !== this.over) { this.over = over; this.paintLeft(); }
  }

  // drawn: the frame has a document. Everything about it starts here.
  drawn() {
    const doc = this.frame.contentDocument;
    if (!doc || !this.page) return;
    this.doc = doc;
    this.room = PAGE_IMG_DRAWN;
    doc.addEventListener("click", (e) => this.press(e));
    doc.addEventListener("keydown", (e) => this.key(e));
    doc.addEventListener("scroll", () => { this.onScroll(this.scroll); }, { passive: true });
    doc.addEventListener("load", () => { if (this.put !== null && this.put === doc.defaultView.scrollY) this.go(); }, true); // an image arrived
    for (const t of ["dragover", "drop"]) doc.addEventListener(t, (e) => e.preventDefault()); // a file dropped here would open in the frame
    this.drawImages();
    this.mark();
    this.go();
  }

  // showPicks marks what is picked. `state` is pagepick.js's: its groups are in the order of `options`.
  showPicks(state) {
    this.picks = state;
    this.mark();
  }

  mark() {
    if (!this.doc || !this.picks) return;
    const all = [...this.doc.querySelectorAll("[data-cb-opt]")].map((el) => {
      const at = this.optionAt(el);
      const g = at && this.picks.groups[at.group];
      if (!g || !g.on.includes(at.name)) return [el, null];
      const r = el.getBoundingClientRect();
      return [el, r.width < PAGE_BADGE_W || r.height < PAGE_BADGE_H ? "small" : ""]; // the badge would cover its words
    });
    // Written after every size is read: a read after a write lays the whole page out again.
    for (const [el, on] of all) { if (on === null) el.removeAttribute("data-cb-on"); else el.setAttribute("data-cb-on", on); }
  }

  optionAt(el) {
    const [g, n] = el.getAttribute("data-cb-opt").split(":").map(Number);
    const group = this.options[g];
    return group && group.names[n] !== undefined ? { group: g, name: group.names[n] } : null;
  }

  // press: a click in the page. A link inside an option opens; an option that is a link itself (a card written as <a href="#">), or that
  // holds a link to a place in the page, is picked.
  press(e) {
    const at = e.target && e.target.closest ? e.target : e.target && e.target.parentElement;
    if (!at) return;
    const link = at.closest("[data-cb-link]");
    const opt = at.closest("[data-cb-opt]");
    if (link) {
      e.preventDefault();
      const to = this.page.links[Number(link.getAttribute("data-cb-link"))] || "";
      if (!opt || (link !== opt && !link.contains(opt) && !to.startsWith("#"))) { this.follow(to); return; }
    }
    if (!opt || opt === this.pressed) return;
    // A press on a label reaches its input as a second click, before the browser goes on to anything else.
    this.pressed = opt;
    setTimeout(() => { if (this.pressed === opt) this.pressed = null; }, 0);
    const pick = this.optionAt(opt);
    if (pick) this.onPick(pick.group, pick.name);
  }

  follow(to) {
    if (!to.startsWith("#")) { this.onLink(to); return; }
    let id = to.slice(1);
    try { id = decodeURIComponent(id); } catch (_) { /* as written */ }
    const el = id ? this.doc.getElementById(id) : null;
    if (el) this.scroll = el.getBoundingClientRect().top + this.doc.defaultView.scrollY;
    else if (id === "" || id === "top") this.scroll = 0;
  }

  // key: the keyboard is in the page after a press there. Enter opens a link; a shortcut is said again outside the frame, where CuliBox
  // listens (Mod+S would be the browser's own Save otherwise).
  key(e) {
    if (e.key === "Enter" && e.target && e.target.closest && e.target.closest("[data-cb-link]")) { this.press(e); return; }
    if (!(e.ctrlKey || e.metaKey || e.altKey || e.key === "Escape" || /^F\d+$/.test(e.key))) return;
    const again = new KeyboardEvent("keydown", {
      key: e.key, code: e.code, ctrlKey: e.ctrlKey, metaKey: e.metaKey, altKey: e.altKey, shiftKey: e.shiftKey, repeat: e.repeat, bubbles: true, cancelable: true,
    });
    if (!this.el.dispatchEvent(again)) e.preventDefault();
  }

  focus() {
    this.frame.focus({ preventScroll: true });
  }

  // scroll: where the page is read, in px. The frame knows only while the document it holds is the one that was drawn: before that it is
  // an empty one at 0.
  get scroll() {
    if (this.doc && this.frame.contentDocument === this.doc) {
      const now = this.doc.defaultView.scrollY;
      if (now !== this.put) { this.y = now; this.put = null; } // the reader's own scroll
    }
    return this.y;
  }

  set scroll(y) {
    this.y = y;
    this.go();
  }

  go() {
    if (!this.doc || this.frame.contentDocument !== this.doc) return;
    const win = this.doc.defaultView;
    win.scrollTo({ top: this.y, behavior: "instant" });
    this.put = win.scrollY;
  }

  dispose() {
    this.gen++;
    if (this.stop) this.stop.abort();
    this.doc = null;
    this.page = null;
    this.el.remove();
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { pageImagePath };
}
