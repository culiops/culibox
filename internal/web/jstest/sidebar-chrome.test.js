"use strict";
// Task 6 of UI plan 2 (#172): the desktop sidebar chrome as frames m1-1 / m1-2 draw it. app.js and
// shell.js are classic page scripts that cannot be required, so each function is cut out of its
// source and run against tiny stand-ins (the pattern of railmeters.test.js and quotaage.test.js);
// the markup and the stylesheet are read as text.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const SC = require("../static/shortcuts.js");
const { meterModel } = require("../static/usage.js");
const { acctWinAge, acctAgeNote } = require("../static/accounts.js");
const DS = require("../static/drawersize.js");
const { railItems } = require("../static/steerrail.js");
const { iconStubs } = require("./iconpage.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const app = read("app.js");
const shell = read("shell.js");
const html = read("index.html");

// fn(src, name): the text of a top-level function, from its "function name(" to the closing "}" at column 0.
function fn(src, name) {
  const start = src.indexOf("function " + name + "(");
  assert.ok(start >= 0, name + " not found");
  return src.slice(start, src.indexOf("\n}\n", start) + 3);
}

class El {
  constructor(tag) {
    this.tag = tag; this.children = []; this.className = ""; this.text = ""; this.attrs = {}; this.style = {};
    this.hidden = false; this.title = ""; this.dataset = {}; this.handlers = {};
    const self = this;
    this.classList = {
      add: (c) => { if (!self.classList.contains(c)) self.className = (self.className + " " + c).trim(); },
      contains: (c) => self.className.split(/\s+/).includes(c),
      toggle: (c, on) => {
        const has = self.classList.contains(c);
        if (on && !has) self.classList.add(c);
        if (!on && has) self.className = self.className.split(/\s+/).filter((x) => x !== c).join(" ");
      },
    };
  }
  set textContent(v) { this.text = String(v); }
  get textContent() { return this.text; }
  append(...cs) { cs.forEach((c) => this.children.push(c)); }
  // The one selector the row painter uses: a descendant by class.
  querySelector(sel) {
    const cls = sel.slice(1);
    for (const c of this.children) {
      if (c && typeof c === "object") {
        if ((c.className || "").split(/\s+/).includes(cls)) return c;
        const d = c.querySelector && c.querySelector(sel);
        if (d) return d;
      }
    }
    return null;
  }
  appendChild(c) { this.children.push(c); return c; }
  replaceChildren(...cs) { this.children = cs; this.text = ""; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  addEventListener(t, f) { this.handlers[t] = f; }
}

// ---- F31: the footer hides "0 elevated" and says "N elevated" in red ----------------------------
function paintElevated(n) {
  const el = new El("span");
  el.hidden = false; el.text = "stale";
  const document = { createElement: (t) => new El(t), createTextNode: (t) => ({ textContent: t }) };
  const ctx = { $: () => el, elevatedCount: () => n, lastSessions: [], Date, document };
  vm.runInNewContext(fn(app, "paintSideElevated") + "\npaintSideElevated();", ctx);
  return el;
}
// What the footer reads: its children's text, in order.
const footText = (el) => el.children.map((c) => c.textContent).join("");

test("0 elevated is hidden, not shown as a count that says nothing", () => {
  const el = paintElevated(0);
  assert.equal(el.hidden, true);
  assert.equal(el.classList.contains("hot"), false);
});

test("N elevated shows in the red look while any session has a write window open", () => {
  for (const n of [1, 3]) {
    const el = paintElevated(n);
    assert.equal(el.hidden, false);
    assert.equal(footText(el), "● " + n + " elevated", "as M6.4 draws it: ● then the count");
    assert.equal(el.classList.contains("hot"), true);
    // The ● is decoration: a screen reader says "N elevated" and not "black circle".
    const [dot] = el.children;
    assert.equal(dot.tag, "span");
    assert.equal(dot.attrs["aria-hidden"], "true");
    assert.equal(dot.textContent, "●");
  }
  const back = paintElevated(0); // a lapsed window clears on the next poll
  assert.equal(back.hidden, true);
  assert.equal(footText(back), "", "nothing left to read, not even the dot");
});

// ---- F32: the quota row at 100% says "limit reached" (desktop sidebar only) -----------------------
const NOW = 1_700_000_000;
function render(rl, limitLine) {
  const host = new El("div");
  const ctx = { document: { createElement: (t) => new El(t) }, Date: { now: () => NOW * 1000 }, Math, meterModel, acctWinAge, acctAgeNote };
  vm.runInNewContext(fn(app, "renderRateLimitsInto") + "\nthis.out = renderRateLimitsInto(host, rl, limitLine);", Object.assign(ctx, { host, rl, limitLine }));
  return host.children;
}
const full = { updated_at: NOW - 30, five_hour: { used_percentage: 100, resets_at: NOW + 25 * 60 }, seven_day: { used_percentage: 78, resets_at: NOW + 3 * 86400 } };

test("the sidebar's 100% row hides the percentage and says limit reached with the reset", () => {
  const [five, week] = render(full, true);
  const [, , pc, rs] = five.children;
  assert.equal(pc.className, "pc");
  assert.equal(pc.hidden, true);
  assert.equal(rs.textContent, "limit reached · resets 25m");
  assert.ok(rs.classList.contains("limit"));
  assert.match(five.attrs["aria-label"], /limit reached · resets 25m/);
  // The text can be cut at a narrow sidebar: the full line is also the element's title.
  assert.equal(rs.title, "limit reached · resets 25m");
  // The other window is an ordinary row.
  assert.equal(week.children[2].hidden, false);
  assert.equal(week.children[2].textContent, "78%");
  assert.equal(week.children[3].textContent, "3d 0h left");
  assert.ok(!week.children[3].classList.contains("limit"));
});

test("the same 100% reading anywhere else (header, phone band) keeps its percentage and countdown", () => {
  for (const flag of [false, undefined]) {
    const [five] = render(full, flag);
    const [, , pc, rs] = five.children;
    assert.equal(pc.hidden, false);
    assert.equal(pc.textContent, "100%");
    assert.equal(rs.textContent, "25m left");
    assert.equal(rs.className, "rs");
    assert.equal(rs.title, "", "no title on an ordinary countdown");
    assert.equal(five.attrs["aria-label"], "5h usage 100%, 25m left");
    assert.equal(five.children.length, 4);
  }
});

test("99% and 99.5% are ordinary rows in the sidebar too; an unknown reset time says only limit reached", () => {
  const [ninety] = render({ five_hour: { used_percentage: 99, resets_at: NOW + 60 } }, true);
  assert.equal(ninety.children[2].hidden, false);
  assert.equal(ninety.children[3].textContent, "1m left");
  // 99.5 is drawn "100%" but is not the limit: no limit line.
  const [almost] = render({ five_hour: { used_percentage: 99.5, resets_at: NOW + 25 * 60 } }, true);
  assert.equal(almost.children[2].hidden, false);
  assert.equal(almost.children[2].textContent, "100%");
  assert.equal(almost.children[3].textContent, "25m left");
  assert.equal(almost.children[3].className, "rs");
  assert.equal(almost.children[3].title, "");
  const [noReset] = render({ five_hour: { used_percentage: 100, resets_at: 0 } }, true);
  assert.equal(noReset.children[3].textContent, "limit reached");
});

test("only the desktop sidebar's host is asked for the limit line", () => {
  const body = fn(app, "renderRateLimits");
  assert.match(body, /renderRateLimitsInto\(host, lims, id === "limits-side"\)/);
});

test("the limit line is --fg at weight 600, and nothing amber or warn", () => {
  const css = read("desktop.css").replace(/\/\*[\s\S]*?\*\//g, "");
  const m = /#limits-side \.mtr \.limit\s*\{([^}]*)\}/.exec(css);
  assert.ok(m, "no #limits-side .mtr .limit rule");
  assert.match(m[1], /color:\s*var\(--fg\)/);
  assert.match(m[1], /font-weight:\s*(var\(--w-semibold\)|600)/);
  assert.ok(!/amber|warn/.test(m[1]));
});

// ---- F33: the palette and collapse buttons name the real chord -------------------------------------
function paintHints(mac) {
  const els = { "side-palette": new El("button"), "side-collapse": new El("button") };
  const ctx = { $: (id) => els[id], hintTitle: SC.hintTitle, IS_MAC: mac };
  vm.runInNewContext(fn(app, "paintSideHints") + "\npaintSideHints();", ctx);
  return els;
}

test("the palette and collapse buttons carry the chord of this platform as title and name", () => {
  const lin = paintHints(false);
  assert.equal(lin["side-palette"].title, "Command palette (Ctrl+Shift+K)");
  assert.equal(lin["side-palette"].attrs["aria-label"], "Command palette (Ctrl+Shift+K)");
  assert.equal(lin["side-collapse"].title, "Hide sidebar (Ctrl+Shift+B)");
  assert.equal(lin["side-collapse"].attrs["aria-label"], "Hide sidebar (Ctrl+Shift+B)");
  const mac = paintHints(true);
  assert.equal(mac["side-palette"].title, "Command palette (⇧⌘K)");
  assert.equal(mac["side-collapse"].title, "Hide sidebar (⇧⌘B)");
});

test("boot paints those titles once, after the sidebar markup exists", () => {
  assert.match(app, /^paintSideHints\(\);$/m);
});

test("the sidebar top's palette and collapse are kit ghost icon buttons; the palette is a search placeholder, not a font glyph", () => {
  const tag = (id) => new RegExp('<button id="' + id + '"[^>]*>[\\s\\S]*?</button>').exec(html);
  for (const id of ["side-palette", "side-collapse"]) {
    const m = tag(id);
    assert.ok(m, id + " not found");
    assert.match(m[0], /class="btn btn-ghost btn-icon btn-sm"/, id);
  }
  const pal = tag("side-palette")[0];
  // The magnifier is a placeholder painted at boot from the vendored set (#168): the 14-grid, 1.2-stroke family is retired.
  const svg = /<svg[^>]*><\/svg>/.exec(pal);
  assert.ok(svg, "the palette button holds an empty svg placeholder");
  for (const a of ['data-uicon="search"', 'width="14"', 'height="14"', 'aria-hidden="true"']) assert.ok(svg[0].includes(a), a);
  assert.ok(!/&#8984;|⌘|&#8981;|⌕/.test(pal), "no font glyph is left in the palette button");
  assert.ok(!/&#171;|«/.test(tag("side-collapse")[0]), "the « text glyph is replaced by the panel-left-close glyph (#168)");
  // #340 S6: the layouts row is gone; New session shares one row with the layout button, the palette and «.
  const row = /<div class="xnewrow">[\s\S]*?\n {8}<\/div>/.exec(html);
  assert.ok(row, "div.xnewrow exists");
  assert.match(row[0], /<button [^>]*class="btn btn-ghost btn-icon btn-sm xlay"/);
  assert.ok(!html.includes('id="side-layouts"'), "no #side-layouts");
  assert.ok(!html.includes('class="side-ctl"'), "no .side-ctl");
  const top = html.slice(html.indexOf('<div id="side-top">'), html.indexOf('<div id="side-notices"'));
  const at = ["id=\"side-new\"", "xlay\"", "id=\"side-palette\"", "id=\"side-collapse\""].map((s) => top.indexOf(s));
  assert.ok(at.every((i) => i > 0), "all four are in #side-top");
  assert.deepEqual([...at].sort((a, b) => a - b), at, "New session, layout, palette, collapse");
});

// ---- F57: the rail, top to bottom: logo, » toggle, +, dots, meters ----------------------------------
function paintRail() {
  const rail = new El("nav");
  const mark = (n) => { const e = new El("span"); e.className = n; return e; };
  const ctx = {
    $: () => rail, document: { createElement: (t) => new El(t) }, window: { innerWidth: 1440 },
    railItems, jumpOrder: (l) => l, lastSessions: [{ id: "a", name: "alpha", activity: "working" }, { id: "b", name: "beta", activity: "idle" }],
    mobileActive: () => false, selectedSessionId: () => "", IS_MAC: false,
    railLogo: () => mark("rail-logo"), railMeters: () => mark("rail-meters"), paintRailMeters() {},
    toggleSidebar() {}, openSpawnDialog() {}, openTerminal() {},
  };
  vm.runInNewContext('let rail48Key = "";\n' + fn(app, "renderRail48") + "\nrenderRail48();", ctx);
  return rail.children;
}

test("the rail's expand control sits at the top where the sidebar's collapse sits", () => {
  const kids = paintRail();
  const cls = (e) => e.className.split(/\s+/);
  assert.deepEqual(kids.map((e) => (e.tag === "button" ? cls(e).find((c) => ["tog", "add"].includes(c)) : e.className.split(" ")[0])),
    ["rail-logo", "tog", "add", "rin", "rail-meters"]);
  const [, tog, add, dots] = kids;
  assert.equal(tog.textContent, "»");
  assert.equal(tog.title, "Show sidebar (Ctrl+Shift+B)");
  assert.equal(tog.attrs["aria-label"], "Show sidebar (Ctrl+Shift+B)");
  assert.equal(add.title, "New session");
  assert.equal(dots.children.length, 2);
});

test("the rail toggle is the sidebar collapse's twin, and toggleSidebar still hands focus between them", () => {
  const body = fn(app, "toggleSidebar");
  assert.match(body, /rail\.querySelector\("\.ri\.tog"\)/);
  assert.match(body, /\$\("side-collapse"\)/);
  assert.match(fn(app, "renderRail48"), /mac: IS_MAC/);
});

// ---- F71: #split-v is a keyboard separator ------------------------------------------------------------
test("#split-v is a focusable vertical separator with its bounds and a name", () => {
  const m = /<div id="split-v"[^>]*>/.exec(html);
  assert.ok(m, "#split-v not found");
  for (const a of ['role="separator"', 'aria-orientation="vertical"', 'aria-label="Resize sidebar"', 'tabindex="0"',
    'aria-valuemin="200"', 'aria-valuemax="560"', 'aria-valuenow="290"']) assert.ok(m[0].includes(a), a);
});

function wireSplitter(width) {
  const handle = new El("div");
  const sidebar = new El("aside");
  // The drawn width follows --sidebar-w once a step sets it, as it does in the page.
  sidebar.getBoundingClientRect = () => ({ left: 0, width });
  const log = { set: [], saved: [], fit: 0 };
  const ctx = {
    document: {
      getElementById: (id) => (id === "split-v" ? handle : sidebar),
      documentElement: { style: { setProperty: (k, v) => { if (k === "--sidebar-w") width = parseFloat(v); } } },
    },
    stepWidth: DS.stepWidth, widthKeyDir: DS.widthKeyDir,
    fitAll() { log.fit++; }, localStorage: { setItem: (k, v) => log.saved.push([k, v]) },
  };
  // setSidebarWidth + persistSidebarWidth + the constants, then the splitter itself.
  const head = shell.slice(shell.indexOf("const WIDTH_KEY"), shell.indexOf("// minHeightOf"));
  vm.runInNewContext(head + "\n" + fn(shell, "initWidthSplitter") + "\ninitWidthSplitter();", ctx);
  const key = (k, mods) => {
    let prevented = false;
    handle.handlers.keydown(Object.assign({ key: k, preventDefault() { prevented = true; } }, mods));
    return prevented;
  };
  return { handle, log, key, sidebar, setWidth: (w) => { width = w; } };
}

test("ArrowRight widens the sidebar by 16px and ArrowLeft narrows it; the width is kept and the terminals refit", () => {
  const s = wireSplitter(290);
  assert.equal(s.key("ArrowRight"), true);
  assert.deepEqual(s.log.saved, [["agent-box:sidebarWidth", "306"]]);
  assert.equal(s.handle.attrs["aria-valuenow"], "306");
  assert.equal(s.log.fit, 1);
  const l = wireSplitter(290);
  assert.equal(l.key("ArrowLeft"), true);
  assert.deepEqual(l.log.saved, [["agent-box:sidebarWidth", "274"]]);
  assert.equal(l.handle.attrs["aria-valuenow"], "274");
});

test("the keys stop at 200 and 560, and any other key is left alone", () => {
  const max = wireSplitter(560);
  assert.equal(max.key("ArrowRight"), true, "the key is still the splitter's: the page does not scroll");
  assert.deepEqual(max.log.saved, [], "a press at the clamp changes nothing, so nothing is written");
  assert.equal(max.log.fit, 0, "and the terminals do not refit");
  const min = wireSplitter(200);
  assert.equal(min.key("ArrowLeft"), true);
  assert.deepEqual(min.log.saved, []);
  assert.equal(min.log.fit, 0);
  // Steps that land on a bound still count: 550 -> 560 moves, and the next press at 560 does not.
  const edge = wireSplitter(550);
  edge.key("ArrowRight");
  assert.deepEqual(edge.log.saved, [["agent-box:sidebarWidth", "560"]]);
  assert.equal(edge.log.fit, 1);
  const other = wireSplitter(290);
  for (const k of ["ArrowUp", "Enter", "Tab", "Home"]) assert.equal(other.key(k), false, k);
  assert.deepEqual(other.log.saved, []);
  assert.equal(other.log.fit, 0);
  // A chord such as Ctrl+Arrow is the browser's or the page's, not a resize.
  const chord = wireSplitter(290);
  assert.equal(chord.key("ArrowRight", { ctrlKey: true }), false);
  assert.deepEqual(chord.log.saved, []);
});

test("a held key stops writing once the sidebar is at the clamp", () => {
  const s = wireSplitter(540);
  for (let i = 0; i < 6; i++) s.key("ArrowRight"); // 556, 560, then four repeats at 560
  assert.deepEqual(s.log.saved, [["agent-box:sidebarWidth", "556"], ["agent-box:sidebarWidth", "560"]]);
  assert.equal(s.log.fit, 2);
  assert.equal(s.handle.attrs["aria-valuenow"], "560");
  const l = wireSplitter(220);
  for (let i = 0; i < 4; i++) l.key("ArrowLeft"); // 204, 200, then two repeats at 200
  assert.equal(l.log.saved.length, 2);
  assert.equal(l.log.fit, 2);
});

test("the splitter's current width is what it measures when no key has been pressed", () => {
  const s = wireSplitter(333);
  assert.equal(s.handle.attrs["aria-valuenow"], "333");
});

test("a page loaded with the sidebar hidden does not keep announcing the static 290 once the handle is focused", () => {
  const s = wireSplitter(0); // hidden: drawn width 0, nothing to read yet
  assert.equal(s.handle.attrs["aria-valuenow"], undefined);
  s.setWidth(333); // the sidebar is shown at its stored width
  assert.equal(typeof s.handle.handlers.focus, "function", "the handle resyncs when it takes focus");
  s.handle.handlers.focus({});
  assert.equal(s.handle.attrs["aria-valuenow"], "333");
  s.setWidth(0); // hidden again: a focus on a zero-width handle leaves the last value
  s.handle.handlers.focus({});
  assert.equal(s.handle.attrs["aria-valuenow"], "333");
});

test("toggleSidebar's show path resyncs the splitter's aria-valuenow from the drawn width; the hide path does not", () => {
  const handle = new El("div");
  handle.attrs["aria-valuenow"] = "290"; // index.html's static value
  const sidebar = new El("aside");
  let hidden = true, drawn = 0;
  sidebar.getBoundingClientRect = () => ({ left: 0, width: hidden ? 0 : drawn });
  const root = { classList: { toggle: (c) => { hidden = !hidden; return hidden; } } };
  const els = { "split-v": handle, sidebar, rail48: null, "sidebar-toggle": null, "side-collapse": null };
  const ctx = {
    window: { innerWidth: 1440 }, mobileActive: () => false, localStorage: { setItem() {} },
    document: { activeElement: null, documentElement: root, getElementById: (id) => els[id] || null },
    $: (id) => els[id] || null, renderGrid() {}, renderRail48() {},
  };
  const head = shell.slice(shell.indexOf("function syncSplitterAria"), shell.indexOf("function persistSidebarWidth"));
  vm.runInNewContext(head + "\n" + fn(app, "toggleSidebar") + "\nglobalThis.t = toggleSidebar;", ctx);
  drawn = 412;
  ctx.t(); // hidden -> shown
  assert.equal(hidden, false);
  assert.equal(handle.attrs["aria-valuenow"], "412");
  drawn = 500;
  ctx.t(); // shown -> hidden: the sidebar is not drawn, nothing to read
  assert.equal(hidden, true);
  assert.equal(handle.attrs["aria-valuenow"], "412");
});

// ---- #sessions .kbtn: the row's ⋯ takes the kit look (Plan 1 follow-up 1) ------------------------------
test("the row's ⋯ is a kit ghost icon button, the phone's too (one builder)", () => {
  const compact = fn(app, "paintCompactRow");
  assert.match(compact, /kb\.className = "kbtn btn btn-ghost btn-icon btn-sm"/);
  assert.ok(!app.includes('kb.className = "kbtn";'), "no second, bare kbtn builder is left");
});

// ---- task 9b: the ask on the row reads "Asks to run" + the call in mono -------------------------------
// paintCompactRow is cut out and run against the stand-ins it reads; rowSubline is the real one.
const WH = require("../static/workhome.js");
function paintRow(s, over) {
  const D = require("../static/deskshell.js");
  const li = new El("li");
  li.classList.add("drow");
  if (over && over.nested) li.classList.add("nested");
  const sname = new El("div"), grow = new El("div");
  const ctx = {
    document: { createElement: (t) => new El(t) }, Date, boxRuntime: "", window: { HOME_DIR: "" },
    ...iconStubs(() => new El("svg")),
    rowChip: () => null, acctBadge: () => null, awsBadge: () => null, fmtSessionCost: () => "", tierBadge: () => null,
    rowSubline: D.rowSubline, rowMenuOpenFor: () => false, openSessionMenu: () => {}, openTerminal: () => {}, openPaneView: () => false, wmCopyLine: () => "", sessionWorkHome: () => "", handbackLine: () => null,
    sessionNotHomeLine: () => "", profiles: [], shPhone: () => false, sessionNotHomeState: WH.sessionNotHomeState, notHomeTitle: WH.notHomeTitle, homeCopyLines: WH.homeCopyLines,
  };
  vm.runInNewContext(fn(app, "rowChipEls") + "\n" + fn(read("safetyhome.js"), "safetyHomeLink") + "\n" + fn(read("safetyhome.js"), "shHomeTitle") + "\n" + fn(app, "notHomeRowLine") + "\n" + fn(app, "paintCompactRow") + "\npaintCompactRow(li, sname, grow, s, {}, phone);", Object.assign(ctx, { li, sname, grow, s, phone: !!(over && over.phone) }, over && over.ctx));
  return { li, sname, grow, sub: grow.children[0] };
}
const ASKING = { id: "a", name: "a", activity: "waiting", need: "ask", ask: "Bash(terraform plan -out=tf.plan)" };

// The desktop row draws no per-session cost, as the M1 frames draw it (founder 2026-11-08); the
// cost stays in the pane header's meta and in Analytics.
test("the desktop row shows no session cost, even when the server sends one", () => {
  const { sname } = paintRow({ id: "c", name: "c", activity: "working", cost_usd: 3.12 }, { ctx: { fmtSessionCost: () => "$3.12" } });
  const all = [];
  const walk = (n) => { if (n && typeof n === "object") { all.push(n); (n.children || []).forEach(walk); } };
  walk(sname);
  assert.ok(!all.some((n) => /\bdcost\b/.test(n.className || "")), "no .dcost element");
  assert.ok(!all.some((n) => /\$/.test(n.textContent || "")), "no $ text in the row name line");
});

test("an ask's sub-line is amber 'Asks to run ' and the command alone in a mono span", () => {
  const { sub } = paintRow(ASKING);
  assert.equal(sub.className, "sub amber");
  assert.equal(sub.children.length, 2);
  assert.equal(sub.children[0], "Asks to run ");
  assert.equal(sub.children[1].className, "mono");
  assert.equal(sub.children[1].textContent, "terraform plan -out=tf.plan");
  assert.equal(sub.text, "", "no textContent beside the parts");
});

test("another tool's ask reads Asks to run Tool(args), the call mono; a plain sub-line is still one text", () => {
  const rd = paintRow({ ...ASKING, ask: "Read(/etc/hosts)" }).sub;
  assert.equal(rd.children[0], "Asks to run ");
  assert.equal(rd.children[1].textContent, "Read(/etc/hosts)");
  const plain = paintRow({ id: "w", name: "w", activity: "working", summary: "fixing tests" }).sub;
  assert.equal(plain.className, "sub");
  assert.equal(plain.textContent, "fixing tests");
  assert.equal(plain.children.length, 0);
});

// Reopen all found the conversation open in another session: the row goes there, on the desktop (a phone's row stays as it was).
test("a stopped row whose conversation is open in another session has an Open button to it", () => {
  const s = { id: "a", name: "docs", exited: true, stopped: true, reopen_error: "This conversation is open in another CuliBox session.", reopen_session_id: "s2" };
  const went = [];
  const ctx = { psGoTo: (id, r) => went.push([id, r.title]) };
  const opens = (r) => r.grow.children.filter((c) => c.tag === "button" && c.textContent === "Open");
  const r = paintRow(s, { ctx });
  assert.equal(opens(r).length, 1);
  assert.equal(r.grow.children.indexOf(opens(r)[0]), 1, "right after the sub-line");
  let stopped = 0;
  opens(r)[0].onclick({ stopPropagation: () => { stopped++; } });
  assert.deepEqual(went, [["s2", "docs"]]);
  assert.equal(stopped, 1, "the row's own click does not run too");
  assert.equal(opens(paintRow({ ...s, reopening: true }, { ctx })).length, 0, "being reopened");
  assert.equal(opens(paintRow({ ...s, stopped: false }, { ctx })).length, 0, "reopened, or only ended");
  assert.equal(opens(paintRow({ ...s, reopen_session_id: undefined }, { ctx })).length, 0, "open in a terminal");
  assert.equal(opens(paintRow(s, { ctx: { ...ctx, handbackHostRunLine: () => null }, phone: true })).length, 0, "the phone");
});

// A clone session's not-home line is a line of its own under the sub-line (#424): a button that opens the home of that state, drawn
// whether or not the sub-line is amber. The whole text stays a line of the row tooltip.
const NH = "1 branch not home · 4 files not committed";
const nhCtx = { sessionNotHomeLine: () => NH, wmCopyLine: () => "Private copy of ~/x" };
const nhLine = (r) => r.grow.children.find((c) => /\bnh-line\b/.test(c.className));

test("a clone row's not-home line is its own button under the sub-line; the sub-line keeps the summary, the tooltip has the line", () => {
  const r = paintRow({ id: "c", name: "c", clone_of: "/r", agent: "proj", activity: "working", summary: "fixing tests" }, { ctx: nhCtx });
  assert.equal(r.sub.textContent, "fixing tests");
  assert.ok(!r.sub.title, "no prefix, so no whole-text title");
  const l = nhLine(r);
  assert.ok(l, "a .nh-line");
  assert.equal(l.tag, "button");
  assert.equal(l.textContent, NH);
  assert.match(l.className, /\bsub\b/);
  assert.match(l.className, /\bsafety-home\b/);
  assert.equal(r.grow.children.indexOf(l), r.grow.children.indexOf(r.sub) + 1, "right after the sub-line");
  assert.deepEqual(r.li.title.split("\n"), ["c", "Private copy of ~/x", NH]);
  assert.equal(r.sname.children.filter((c) => /chip/.test(c.className || "")).length, 0, "no new chip");
});

test("a clone row with no sub-line text shows the not-home line alone", () => {
  const r = paintRow({ id: "c", name: "c", clone_of: "/r" }, { ctx: { ...nhCtx, rowSubline: () => ({ text: "", amber: false }) } });
  assert.equal(r.grow.children.length, 1, "no empty sub-line beside it");
  assert.equal(nhLine(r).textContent, NH);
});

test("a clone row that waits on an ask keeps the ask first and whole, and still draws the not-home line", () => {
  const r = paintRow({ ...ASKING, clone_of: "/r" }, { ctx: nhCtx });
  assert.equal(r.sub.className, "sub amber");
  assert.equal(r.sub.children[0], "Asks to run ");
  assert.ok(!r.sub.title, "the ask line is unchanged");
  assert.ok(r.li.title.split("\n").includes(NH));
  assert.equal(nhLine(r).textContent, NH, "an ask no longer hides it");
});

test("a nested shell draws no not-home line", () => {
  const r = paintRow({ id: "c", name: "c", clone_of: "/r" }, { nested: true, ctx: nhCtx });
  assert.equal(nhLine(r), undefined);
});

test("the not-home line is shown as text whatever the branch holds, and its tooltip names the reasons", () => {
  const evil = '<b>x</b> not home';
  const s = { id: "c", name: "c", clone_of: "/r", agent: "proj", return: { not_home: [{ branch: '<img src=x>', reason: "not-ff" }] } };
  const r = paintRow(s, { ctx: { ...nhCtx, sessionNotHomeLine: () => evil, profiles: [{ name: "proj" }] } });
  const l = nhLine(r);
  assert.equal(l.textContent, evil);
  assert.equal(l.children.length, 0, "no element made from it");
  assert.ok(l.title.includes("<img src=x>"), "a reason line rides in the title, as text");
  assert.ok(l.title.endsWith("Open the Came home page"));
  assert.ok(nhLine(paintRow(s, { ctx: { ...nhCtx, shPhone: () => true } })).title.endsWith("Open this project's Branches"), "a phone");
});

test("the not-home line opens the session's project, not the terminal", () => {
  const opened = [], terminal = [];
  const r = paintRow({ id: "c", name: "c", clone_of: "/r", agent: "proj" }, { ctx: { ...nhCtx, openTerminal: (...a) => terminal.push(a), openSafetyHome: (...a) => opened.push(a) } });
  nhLine(r).onclick({ stopPropagation() {} });
  assert.deepEqual(opened, [["nothome", { profile: "proj" }]]);
  assert.deepEqual(terminal, []);
});

test("a row with nothing not home, and a non-clone row, are unchanged", () => {
  const plain = paintRow({ id: "c", name: "c", clone_of: "/r", activity: "working", summary: "fixing tests" }, { ctx: { wmCopyLine: () => "Private copy of ~/x" } });
  assert.equal(plain.sub.textContent, "fixing tests");
  assert.ok(!plain.sub.title);
  const host = paintRow({ id: "h", name: "h", activity: "working", summary: "s" }, { ctx: { sessionNotHomeLine: () => { throw new Error("asked for a host row"); } } });
  assert.equal(host.sub.textContent, "s");
  assert.equal(nhLine(plain), undefined);
});

test("a sub-line click still opens the terminal (the span is inside the clickable line)", () => {
  const opened = [];
  const { sub } = paintRow(ASKING, { ctx: { openTerminal: (id, name) => opened.push([id, name]) } });
  sub.onclick();
  assert.deepEqual(opened, [["a", "a"]]);
});

test("the row's ⋯ is built collapsed, and expanded when it is the opener of the open menu (task 9b)", () => {
  const kbOf = (r) => r.sname.children.find((c) => c.className.includes("kbtn"));
  assert.equal(kbOf(paintRow(ASKING)).getAttribute("aria-expanded"), "false");
  assert.equal(kbOf(paintRow(ASKING, { ctx: { rowMenuOpenFor: (id) => id === "a" } })).getAttribute("aria-expanded"), "true");
  assert.equal(kbOf(paintRow(ASKING)).getAttribute("aria-haspopup"), "menu");
});

// ---- #168 S2: the sidebar's new glyph sites ---------------------------------------------------------------
// index.html: each is an empty <svg data-uicon> placeholder painted at boot, beside the word (before it), at the
// size the approved frame draws (after/g4-workspace.js: K.S.row = 14), and never a label or title on the placeholder.
test("footer links carry nav glyphs: scroll-text, chart-no-axes-column, settings, each 14 before the word", () => {
  const btn = (id) => new RegExp('<button id="' + id + '"[^>]*>([\\s\\S]*?)</button>').exec(html)[1];
  const { ICON_NAV } = require("../static/iconmap.js");
  for (const [id, key, word] of [["side-audit", "audit", "Audit"], ["side-analytics", "analytics", "Analytics"], ["side-settings", "settings", "Settings"]]) {
    assert.equal(btn(id), '<svg data-uicon="' + ICON_NAV[key] + '" width="14" height="14" aria-hidden="true"></svg>' + word, id);
  }
  assert.equal(ICON_NAV.audit, "scroll-text");
  assert.equal(ICON_NAV.analytics, "chart-no-axes-column");
  assert.equal(ICON_NAV.settings, "settings");
});

test("#side-new has a plus 14 before 'New session'; #side-collapse is panel-left-close with its aria-label unchanged", () => {
  const inner = (id) => new RegExp('<button id="' + id + '"([^>]*)>([\\s\\S]*?)</button>').exec(html);
  const n = inner("side-new");
  assert.equal(n[2], '<svg data-uicon="plus" width="14" height="14" aria-hidden="true"></svg>New session');
  const c = inner("side-collapse");
  assert.equal(c[2], '<svg data-uicon="panel-left-close" width="14" height="14" aria-hidden="true"></svg>');
  assert.match(c[1], /aria-label="Hide sidebar"/);
  assert.match(c[1], /title="Hide sidebar"/);
});

test("the desktop row's ⋯ holds the ellipsis glyph, keeps its name, and is no text glyph", () => {
  const r = paintRow(ASKING);
  const kb = r.sname.children.find((c) => c.className.includes("kbtn"));
  assert.equal(kb.text, "", "no ⋯ text");
  assert.equal(kb.children.length, 1);
  assert.equal(kb.children[0].getAttribute("data-icon"), "ellipsis");
  assert.equal(kb.children[0].getAttribute("width"), "14");
  assert.equal(kb.getAttribute("aria-label"), "Session actions");
  assert.equal(kb.title, "Session actions");
});

test("a nested row's ↳ is drawn as corner-down-right at 12 where renderSession builds it, aria-hidden, with no text and no later swap", () => {
  const rs = fn(app, "renderSession");
  const at = rs.indexOf('arrow.className = "nest-arrow"');
  assert.ok(at > 0, "the arrow is built in renderSession's nested branch");
  const branch = rs.slice(rs.lastIndexOf("if (nested)", at), rs.indexOf("li.insertBefore(arrow, li.firstChild)", at));
  assert.match(branch, /arrow\.setAttribute\("aria-hidden", "true"\)/);
  assert.match(branch, /arrow\.append\(uiIcon\(ICON_ROW\.nested, \{ size: 12 \}\)\)/);
  assert.ok(!/u21B3|↳"/.test(branch.replace(/\/\/.*$/gm, "")), "no ↳ text left in the branch");
  assert.ok(!fn(app, "paintCompactRow").includes("nest-arrow"), "paintCompactRow no longer touches the arrow");
  assert.equal(require("../static/iconmap.js").ICON_ROW.nested, "corner-down-right");
});

// #168 fix round 1: the footer links are one line at every sidebar width (200 to 560).
test("footer link buttons are inline-flex nowrap with a 6px glyph gap, and the row drops the glyphs when they do not fit", () => {
  const css = read("desktop.css");
  const rule = (sel) => { const m = new RegExp("(?:^|\\n)\\s*" + sel.replace(/[.*+?^${}()|[\]\\]/g, "\\$&") + " \\{([^}]*)\\}").exec(css); assert.ok(m, sel); return m[1]; };
  const b = rule("#side-foot .side-links button");
  assert.match(b, /display: inline-flex;/);
  assert.match(b, /align-items: center;/);
  assert.match(b, /gap: 6px;/);
  assert.match(b, /white-space: nowrap;/);
  assert.match(rule("#side-foot .xlinks"), /container-type: inline-size;/);
  assert.match(css, /@container \(max-width: 239px\) \{ #side-foot \.side-links \.ui-icon \{ display: none; \} \}/);
  assert.match(rule("#side-foot .side-links button[hidden]"), /display: none;/);
});

// The real chain, not a stubbed sessionNotHomeLine: paintCompactRow -> notHomeRowLine -> sessionNotHomeLine -> workhome.js. The line comes
// from the session's own return (return.not_home is a LIST of {branch, reason, ...}, not a count) or, with no return that ran, from the
// project's not_home view ({branches: [...]}) found by s.agent in `profiles`; it needs s.clone_of and a row that is not nested.
test("a clone row's not-home line is drawn from a session's return.not_home or its project's not_home, through the real helpers (#424)", () => {
  const nh = [{ branch: "feat", reason: "not-ff" }, { branch: "old", reason: "checked-out" }];
  const real = {
    sessionNotHomeLine: (s) => WH.sessionNotHome(s, real.profiles.find((x) => x.name === s.agent)),
    profiles: [], wmCopyLine: () => "Private copy of ~/x",
  };
  const draw = (s, profiles, nested) => { real.profiles = profiles || []; return paintRow(s, { nested, ctx: Object.assign({}, real) }); };
  const base = { id: "c", name: "c", clone_of: "/r", agent: "proj" };
  const own = draw({ ...base, return: { not_home: nh } });
  assert.equal(nhLine(own).textContent, "2 branches not home", "the session's own return");
  assert.match(nhLine(own).className, /\bnh-line\b/);
  const prof = draw(base, [{ name: "proj", not_home: { branches: nh, uncommitted: 3 } }]);
  assert.equal(nhLine(prof).textContent, "2 branches not home · 3 files not committed", "the project's view when no return ran");
  const skipped = draw({ ...base, return: { skipped: true, not_home: [] } }, [{ name: "proj", not_home: { branches: nh } }]);
  assert.equal(nhLine(skipped).textContent, "2 branches not home", "a skipped return does not hide the project's state");
  assert.ok(prof.li.title.split("\n").includes(nhLine(prof).textContent));
  // What draws nothing: no clone_of, a nested shell, a profile the page does not list, a return whose not_home is not a list.
  assert.equal(nhLine(draw({ ...base, clone_of: "" }, [{ name: "proj", not_home: { branches: nh } }])), undefined);
  assert.equal(nhLine(draw({ ...base, return: { not_home: nh } }, [], true)), undefined, "nested");
  assert.equal(nhLine(draw(base, [{ name: "other", not_home: { branches: nh } }])), undefined, "agent does not match a listed project");
  assert.equal(nhLine(draw({ ...base, return: { not_home: 2 } })), undefined, "a count is not a list of branches");
});

// What came home (#459, #316) is read from the session's latest return: the top-level s.return after an agent
// turn, at exit or Bring work home now; s.clone.return is only the spawn-time one.
const homeLines = (r) => r.grow.children.filter((c) => /\bhome-line\b/.test(c.className || "")).map((c) => c.textContent);
test("the row's home-copy lines come from the latest return and go away with it", () => {
  const base = { id: "c", name: "c", clone_of: "/r", activity: "idle" };
  const spawn = { copied: { docs: 2 } };
  const turn = paintRow({ ...base, clone: { return: spawn }, return: { copied: { notes: 1 } } });
  assert.deepEqual(homeLines(turn), ["Brought home: 1 memory note"]);
  const later = paintRow({ ...base, clone: { return: spawn }, return: { at: "2026-12-17T10:00:00Z" } });
  assert.deepEqual(homeLines(later), [], "a later return that brought nothing shows no line, whatever the spawn return held");
  const spawnOnly = paintRow({ ...base, clone: { return: spawn } });
  assert.deepEqual(homeLines(spawnOnly), ["Brought home: 2 docs"], "before any turn the spawn return is the latest");
});

test("the home-copy line wraps on desktop and phone instead of being cut", () => {
  const css = (f) => read(f).match(/#sessions \.drow \.sub\.home-line \{[^}]*\}/);
  for (const f of ["desktop.css", "phone.css"]) {
    const rule = css(f);
    assert.ok(rule, f + " has a .home-line rule");
    assert.match(rule[0], /white-space: normal/, f);
    assert.match(rule[0], /overflow-wrap: anywhere/, f);
    assert.doesNotMatch(rule[0], /text-overflow: ellipsis/, f);
  }
});
