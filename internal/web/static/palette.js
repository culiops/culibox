"use strict";

// Command palette. Sessions and commands are filtered locally from state the app
// already polls; files come from /api/fs/search, past sessions from
// /api/past-sessions. Loaded before app.js, so this file only DEFINES things:
// initPalette() is called from app.js boot.

const PAL_DEBOUNCE_MS = 150;
// Deadline as well as the supersede-abort: this page's fetches can wedge behind
// a stale basic-auth challenge (the same failure PROBE_MS exists for in app.js),
// and a palette that hangs forever on stale results is worse than one that says
// the search is unavailable.
const PAL_FETCH_MS = 4000;
const PAL_PAST_MIN = 2; // characters typed before past sessions are asked for
const PAL_PAST_ROWS = 5;

let palItems = [];
let palSel = 0;
let palOrder = null; // the empty query's session order, fixed when the palette opens (palOrderFix); null on a phone
let palSeq = 0;   // guards against an older file response overwriting a newer one
let palTimer = null;
let palAbort = null;
let palPastAbort = null; // the past sessions' own request: neither search waits for the other
let palPast = [];        // the past sessions' rows for what is typed now
let palSaved = [];       // the saved items' rows for what is typed now (savedmenu.js svPaletteRows)
let palFront = null;     // the session that was in front when the palette opened: the one a saved item is typed into, whatever happens meanwhile
let palPastPart = false; // the server had not read them all
let palNote = "";        // the note under the list, without that
// Parallel to palItems: the actual <li> DOM node rendered for each row, in the
// same order. palSelect and palRender read/write selection through this array
// rather than `ul.children[i]` — the <ul> also holds non-selectable heading
// <li>s (see palSection/palRender), so a plain child index would drift off the
// real rows the moment a heading is inserted ahead of it.
let palRowEls = [];

// isInsertHotkey: palette.insert in the shortcut registry (Ctrl+Enter, ⌘+Enter
// on mac): insert the selected file's path at the focused prompt instead of
// opening it in a viewer. The registry match is exact on modifiers, so plain
// Enter stays the open action and AltGr / IME composition never match.
function isInsertHotkey(e, mac) {
  const matches = typeof shortcutMatches === "function" ? shortcutMatches : require("./shortcuts.js").shortcutMatches;
  return matches("palette.insert", e, mac);
}

function paletteOpen() {
  const d = document.getElementById("palette");
  return !!(d && d.open);
}

function openPalette() {
  const d = document.getElementById("palette");
  if (!d || d.open) return;
  const inp = document.getElementById("pal-input");
  inp.value = "";
  palFront = palFocusedSession();
  d.showModal();
  inp.focus();
  palOrderFix();
  palRefresh();
  if (!palMobile() && typeof svLoad === "function") svLoad().then(palSavedPaint);
}

function closePalette() {
  const d = document.getElementById("palette");
  if (d && d.open) d.close();
}

// palFocusedSession: the session whose terminal the focused pane shows, or
// null (a file viewer, or no tabs) — the one the per-session commands act on.
function palFocusedSession() {
  const t = typeof focusedTerminal === "function" ? focusedTerminal() : null;
  return t ? lastSessions.find((s) => s.id === t.id) || null : null;
}

// palPreferDir: where file search looks first — the focused terminal
// session's cwd, else the file tree's root.
function palPreferDir(session, treeRoot) {
  return (session && session.cwd) || treeRoot || "";
}

// palSessionMatchText: a session row matches on its name AND its summary, so
// "the login test" finds the agent that was working on it.
function palSessionMatchText(s) {
  const v = s || {};
  return [v.name || v.id || "", v.summary || ""].filter((x) => x !== "").join(" ");
}

// palSessionSub: the one-line summary beside a session's name. Plain text on
// desktop (plainSummary: no `**` drawn as text); mobile keeps its raw text this round.
function palSessionSub(s, mobile) {
  const sum = (s && s.summary) || "";
  if (mobile) return sum;
  return (typeof plainSummary === "function" ? plainSummary : require("./attention.js").plainSummary)(sum);
}

// palAgentKind: the declared kind of a session item, "claude", "shell" or "" (unknown: the row draws its dot only). It is
// deskRowKind's answer for the session and its profile, the sidebar row's own test, never read from a title or a command.
function palAgentKind(s, profile) {
  const k = (typeof deskRowKind === "function" ? deskRowKind : require("./deskshell.js").deskRowKind)(s, profile);
  return k ? k.kind : "";
}

// palSessionDot: a session row's dot. Desktop draws deskDot, the sidebar's and the
// pane header's dot, so a finished turn is neutral here too (F21-B: amber means
// blocked on you); the phone keeps activityClass(s.activity), with detachedWhy for a session the server gave up on.
function palSessionDot(s, mobile) {
  if (mobile) {
    const cls = typeof activityClass === "function" ? activityClass : require("./activity.js").activityClass;
    const why = typeof detachedWhy === "function" ? detachedWhy : require("./activity.js").detachedWhy;
    return cls((s || {}).activity, why(s));
  }
  return (typeof deskDot === "function" ? deskDot : require("./deskshell.js").deskDot)(s);
}

// palReg: the registry's hint renderers. In the browser they are globals of
// shortcuts.js (loaded first); under node --test they come from the module.
function palReg() {
  return typeof shortcutHint === "function" ? { shortcutHint, jumpHint } : require("./shortcuts.js");
}

// palModHint: what ⌘↵ / Ctrl+↵ does on the selected row. A session opens in a
// new pane; a file keeps inserting its path (the shipped behaviour); a saved prompt
// that would be typed starts a new session instead (startsNew).
function palModHint(kind, mac, startsNew) {
  const k = palReg().shortcutHint("palette.insert", mac);
  if (kind === "session") return k + " open in new pane";
  if (kind === "file") return k + " insert path";
  if (kind === "saved" && startsNew) return k + " start a new session";
  return "";
}

// palPaintModHint shows the selected row's ⌘↵ meaning, and hides the hint
// (with its separator) where ⌘↵ does nothing.
function palPaintModHint() {
  const hint = document.getElementById("pal-insert-hint");
  const sep = document.getElementById("pal-mod-sep");
  if (!hint) return;
  const it = palItems[palSel];
  hint.textContent = it ? palModHint(it.kind, IS_MAC, it.types && !!it.runNew) : "";
  hint.hidden = hint.textContent === "";
  if (sep) sep.hidden = hint.hidden;
}

// runItem closes the palette BEFORE acting. Several actions open another dialog
// or raise the undo toast, and a fixed-position toast paints *beneath* a modal
// dialog's backdrop: an Undo the user cannot click is worse than none.
// Awaited via Promise.resolve because some actions are now async (confirmKill
// opens a dialog). A bare try/catch around a promise-returning call would let a
// throw escape as an unhandled rejection instead of reaching the toast.
async function runItem(item) {
  if (!item) return;
  if (item.kind === "saved" && !palSavedReady(item)) return;
  closePalette();
  try { await Promise.resolve(item.run()); }
  catch (e) {
    const f = toastFailText(item.label ? 'run "' + item.label + '"' : "run that command", e);
    showToast("Failed: " + e.message, { error: true, human: f.text, detail: f.detail });
  }
}

function palAttention(s) {
  return (typeof attentionClass === "function" ? attentionClass : require("./attention.js").attentionClass)(s);
}

// paletteOrder: the ids of `sessions` (in sidebar order) with who needs you first: blocked on you, then finished
// and not looked at (`unread`), then the rest; inside each, the newest state change, else start. Ties keep the
// sidebar's order.
function paletteOrder(sessions, unread) {
  const rank = (s) => (palAttention(s) === "block" ? 0 : unread.has(s.id) ? 1 : 2);
  const at = (s) => Date.parse(s.state_since || s.created || "") || 0;
  return sessions.map((s) => ({ id: s.id, r: rank(s), t: at(s) }))
    .sort((a, b) => a.r - b.r || b.t - a.t)
    .map((x) => x.id);
}

function palUnread(s) {
  return typeof seenUnread === "function" && seenUnread(s);
}

// palOrderFix: taken once, at open, so a poll or a look cannot move a row under the pointer.
function palOrderFix() {
  if (palMobile()) { palOrder = null; return; }
  const list = jumpOrder(lastSessions, false);
  palOrder = paletteOrder(list, new Set(list.filter(palUnread).map((s) => s.id)));
}

// palInOrder: the session items as fixed at open; one that arrived since goes last.
function palInOrder(items) {
  if (!palOrder) return items;
  const at = new Map(palOrder.map((id, i) => [id, i]));
  const place = (it) => (at.has(it.sid) ? at.get(it.sid) : at.size);
  return items.slice().sort((a, b) => place(a) - place(b));
}

// palSessionRun: what picking a session row does. A shell nested under its
// parent (isNestedShell, the sidebar row's test) is revealed beside the parent
// like a sidebar click; anything else is opened. Its runNewPane stays the
// explicit "own pane" override.
function palSessionRun(s, nested, act) {
  return nested ? () => act.reveal(s.id) : () => act.open(s.id, s.name || s.id);
}

// --- item sources ------------------------------------------------------------
// The first nine rows the sidebar shows carry their jump shortcut instead of the
// cwd: rows in a collapsed group are skipped and show their folder. Past nine there
// is no key to advertise, and a hint that names a key nothing is bound to is worse
// than no hint. mac is threaded in from the caller (palRefresh) rather than computed
// again here — see the mac note on paletteCommands.
function paletteSessions(mac) {
  // The list holds every session, so a search still finds one in a collapsed group. The digit comes from
  // the order the jump shortcut uses, which skips collapsed groups, so the hint on a row is the key that
  // opens it and a row the sidebar hides has none (it shows its cwd instead).
  const mobile = typeof mobileActive === "function" && mobileActive(window.innerWidth);
  const numbered = jumpOrder(lastSessions, mobile, typeof deskWsCollapsedSet === "function" ? deskWsCollapsedSet() : null);
  return jumpOrder(lastSessions, mobile).map((s) => {
    const name = s.name || s.id;
    const n = numbered.findIndex((x) => x.id === s.id) + 1;
    // No digit hint on mobile: the jump shortcut has no keyboard there.
    const hintN = !mobile && n > 0 && n <= 9 ? palReg().jumpHint(n, mac) : "";
    // The same dot the sidebar row is built from (deskDot on desktop, activityClass
    // on the phone), so a session row here and its sidebar row agree on
    // colour/label for the same state.
    const act = palSessionDot(s, mobile);
    // Why a row is where it is in the empty query's order; the phone's order and rows are unchanged.
    const unread = !mobile && palUnread(s);
    const blocked = !mobile && palAttention(s) === "block";
    return {
      sid: s.id, unread, blocked, kind: "session", label: name, agentKind: palAgentKind(s, profiles.find((p) => p.name === s.agent)), hint: hintN || (s.cwd ? shortPath(s.cwd) : ""),
      sub: palSessionSub(s, mobile), match: palSessionMatchText(s),
      dotCls: act.cls, dotTitle: act.title,
      run: palSessionRun(s, isNestedShell(s, lastSessions), { reveal: revealShell, open: openTerminal }),
      runNewPane: () => openTerminal(s.id, name, { newPane: true }),
    };
  });
}

// paletteShells: the shells listed under a session in the sidebar, by the name they have there ("shell 1"). Only a typed
// query lists them (palRefresh): the empty list is the sessions, and jumpOrder leaves nested shells out of it and of the
// number hints. Found by that name, by the parent's, by the two together in either order, and by the shell's own name;
// the row says whose it is and where. Picking one reveals it, as its sidebar row does. None on a phone.
function paletteShells() {
  if (palMobile()) return [];
  return lastSessions.filter((s) => isNestedShell(s, lastSessions)).map((s) => {
    const parent = lastSessions.find((p) => p.id === s.parent_id);
    const label = shellLabel(s, lastSessions), of = parent.name || parent.id;
    const act = palSessionDot(s, false);
    return {
      sid: s.id, kind: "session", label, agentKind: "shell", hint: of + " \u00B7 " + (s.stopped ? "stopped" : shellRuns(s) ? shellPlace(s.id) : "ended"),
      match: [label, of, label, s.name || ""].join(" "), title: s.name || "",
      dotCls: act.cls, dotTitle: act.title,
      run: palSessionRun(s, true, { reveal: revealShell }),
      runNewPane: () => openTerminal(s.id, label, { newPane: true }),
    };
  });
}

// paletteShellCommands: the view commands whose set differs between desktop and
// mobile. Desktop has the Files dock, the Activity/Access pane views and the
// shortcuts dialog; the tree no longer lives in a collapsible pane there, so
// "Collapse/expand files" would be a dead entry (R17) and is mobile-only. `act` carries the callbacks, so this
// stays a pure function of its inputs.
function paletteShellCommands(mac, desktop, act) {
  if (!desktop) {
    return [
      { id: "steer-rail", kind: "view", label: "Toggle session detail rail", hint: "", run: act.steerRail },
      { id: "toggle-files", kind: "view", label: "Collapse/expand files", hint: palReg().shortcutHint("files.toggle", mac), run: act.toggleFiles },
    ];
  }
  return [
    { id: "next-needs", kind: "view", label: "Next that needs you", hint: palReg().shortcutHint("session.nextNeeds", mac), run: act.nextNeeds },
    { id: "activity-view", kind: "view", label: "Activity", hint: "", run: act.activityView },
    { id: "access-view", kind: "view", label: "Access", hint: "", run: act.accessView },
    { id: "files-drawer", kind: "view", label: "Toggle files dock", hint: palReg().shortcutHint("files.toggle", mac), run: act.filesDrawer },
    { id: "shortcuts", kind: "view", label: "Keyboard shortcuts", hint: palReg().shortcutHint("help.open", mac), run: act.shortcuts },
  ];
}

// paletteShellSpawn: the "+ Shell" entries. Desktop names the three places a
// shell can go (spawnShellIn's placements). "+ Shell below" is the shortcut's:
// it docks at the side the session's dock already has, below for a first dock,
// and never flips a Right dock (#431). Mobile draws no dock, so it keeps its one
// v0.2.0 entry.
function paletteShellSpawn(mac, desktop, spawn) {
  const below = palReg().shortcutHint("shell.below", mac);
  if (!desktop) return [{ kind: "new", label: "New shell here", hint: below, run: () => spawn("dock") }];
  return [
    { kind: "new", label: "+ Shell below", hint: below, run: () => spawn("dock") },
    { kind: "new", label: "+ Shell right", hint: "", run: () => spawn("right") },
    { kind: "new", label: "+ Shell in own pane", hint: "", run: () => spawn("own") },
  ];
}

// mac is read once by the caller (palRefresh) from IS_MAC (shortcuts.js) and
// threaded through here and into paletteSessions(), so the pure builders take
// it as a parameter and tests can inject either platform.
// One "New session · X" entry per profile. The hint stays empty on both
// layouts (v0.3.0): ProfileView.bin is for the spawn dialog, and an absolute
// shell path is no use as a right-aligned palette hint.
function paletteProfileSpawns(list, open) {
  return list.map((p) => ({ kind: "new", label: "New session · " + p.name, hint: "", run: () => open(p.name) }));
}

// paletteDeskCommand: "Start at Desk" (#397), the Desk button's own click (deskClick), only while the button is shown and usable.
// m is desk.js's button model; its words follow the one-click profile (dkStartLabel).
function paletteDeskCommand(m, run) {
  if (!m || !m.shown || m.disabled) return [];
  const label = m.label && m.label !== "Desk" ? "Start " + m.label : "Start at Desk";
  return [{ kind: "new", label, hint: "", run }];
}

// palettePageCommands: the page entries (S4). Desktop opens Audit, Analytics
// and each Settings section as a page; Audit and Analytics only when the
// server has them (`flags` mirrors /api/meta's audit/analytics, as their
// sidebar links do). Mobile keeps exactly the two v0.4.0 Settings entries.
// flags.camehome: some project has a private copy.
// h = { past(), audit(), analytics(), camehome(), settings(tab) }; the tab ids are the panel ids.
function palettePageCommands(desktop, flags, h) {
  const settings = (label, tab) => ({ kind: "settings", label: "Settings · " + label, hint: "", run: () => h.settings(tab) });
  if (!desktop) return [settings("Projects", "manage"), settings("Font sizes", "settings")];
  const out = [];
  out.push({ kind: "view", label: "Past sessions", hint: "", run: () => h.past() });
  if (flags && flags.camehome) out.push({ kind: "view", label: "Came home", hint: "", run: () => h.camehome() });
  if (flags && flags.audit) out.push({ kind: "view", label: "Audit", hint: "", run: () => h.audit() });
  if (flags && flags.analytics) out.push({ kind: "view", label: "Analytics", hint: "", run: () => h.analytics() });
  out.push(settings("Projects", "manage"), settings("Agent accounts", "accounts"), settings("Credentials", "creds"));
  if (flags && flags.vm_folders) out.push(settings("VM folders", "vmfolders"));
  out.push(
    settings("Device tokens", "tokens"), settings("Appearance", "settings"), settings("About", "about"),
  );
  return out;
}

// paletteOpenView: the Activity or Access view of the focused pane. A page hides the panes, so it is closed first, and
// a page that is asking about unsaved changes holds the view until the answer is Discard (Keep editing opens nothing).
function paletteOpenView(kind) {
  const open = () => { if (focusedCell) focusedCell.toggleView(kind); };
  if (!closePageHolds(open)) open();
}

function paletteCommands(mac) {
  const cmds = [];
  // A profile's spawn goes through the form: under containment the workspace choice
  // IS the security boundary, so the palette preselects the profile and lets
  // the form ask the rest rather than starting an agent from a keystroke. Start at
  // Desk is the Desk button's click, which spawns directly only when oneClickPlan says so (#397).
  if (typeof dkModelNow === "function" && dkReady) cmds.push(...paletteDeskCommand(dkModelNow(), () => deskClick()));
  cmds.push(...paletteProfileSpawns(profiles, openSpawnDialog));
  cmds.push({ kind: "new", label: "New session…", hint: "", run: () => openSpawnDialog() });
  const shellFor = palFocusedSession(); // an Open session from an app run has no companion shell (the server refuses one)
  if (window.shellProfile && !(shellFor && shellFor.app_open === true)) {
    const deskShell = !(typeof mobileActive === "function" && mobileActive(window.innerWidth));
    cmds.push(...paletteShellSpawn(mac, deskShell, (placement) => spawnShellIn(focusedCell, placement)));
  }
  // The focused session's control commands, through the same dispatch the
  // row menu uses (runSessionAction) — one handler per action.
  const focused = palFocusedSession();
  if (focused) {
    const fname = focused.name || focused.id;
    for (const a of paletteActionItems(focused)) {
      cmds.push({ kind: "session-action", label: a.label + " · " + fname, hint: "", run: () => runSessionAction(a.id, focused) });
    }
  }
  for (const s of lastSessions) {
    const name = s.name || s.id;
    cmds.push({ kind: "kill", label: "End session · " + name, hint: "", run: () => confirmKill(s.id, name) });
  }
  for (const n of [1, 2, 4]) {
    cmds.push({ kind: "layout", label: "Layout · " + n + (n === 1 ? " window" : " windows"), hint: "", run: () => applyCap(n) });
  }
  {
    const deskPages = !(typeof mobileActive === "function" && mobileActive(window.innerWidth));
    const linkShown = (id) => { const b = document.getElementById(id); return !!b && !b.hidden; };
    cmds.push(...palettePageCommands(deskPages, { audit: linkShown("side-audit"), analytics: linkShown("side-analytics"), vm_folders: globalThis.vmFoldersOn === true,
        camehome: profiles.some((p) => p && !!p.clone_of) },
      { past: () => openPastSessions(), audit: () => openAudit(), camehome: () => openCameHome(), analytics: openAnalytics, settings: (tab) => openSettings(tab) }));
  }
  // toggleSidebar is a no-op on mobile, so don't offer it there.
  if (!(typeof mobileActive === "function" && mobileActive(window.innerWidth))) {
    cmds.push({ kind: "view", label: "Toggle sidebar", hint: palReg().shortcutHint("sidebar.toggle", mac), run: toggleSidebar });
  }
  // Desktop: the rail's content lives in the pane's Access view (R6: one
  // entry), beside the Activity view. Both toggle on the focused pane's agent.
  const desktop = typeof mobileActive === "function" && !mobileActive(window.innerWidth) && typeof toggleDrawer === "function";
  const focusedId = () => (cellTerminal(focusedCell) || {}).id;
  const shell = paletteShellCommands(mac, desktop, {
    shortcuts: showShortcuts,
    filesDrawer: () => toggleDrawer("files", focusedId()), // toggleDrawer closes a page itself
    // A page hides the panes: the view must open where the user can see it.
    activityView: () => paletteOpenView("activity"),
    accessView: () => paletteOpenView("access"),
    steerRail: toggleSteerRail,
    toggleFiles: () => togglePane("files"),
    nextNeeds: goNextNeedsYou,
  });
  const shellCmd = (id) => shell.find((c) => c.id === id);
  for (const id of ["next-needs", "activity-view", "access-view", "steer-rail"]) if (shellCmd(id)) cmds.push(shellCmd(id));
  if (!desktop) cmds.push({ kind: "view", label: "Collapse/expand sessions", hint: palReg().shortcutHint("sidebar.toggle", mac), run: () => togglePane("sessions") });
  for (const id of ["toggle-files", "files-drawer", "shortcuts"]) if (shellCmd(id)) cmds.push(shellCmd(id));
  cmds.push({ kind: "view", label: "Refresh files", hint: "re-read the tree", run: () => ftLoadRoot({ fresh: true }) });
  cmds.push({ kind: "view", label: "Increase font size", hint: palReg().shortcutHint("zoom.in", mac), run: () => zoomFocused(+fontPrefs.STEP) });
  cmds.push({ kind: "view", label: "Decrease font size", hint: palReg().shortcutHint("zoom.out", mac), run: () => zoomFocused(-fontPrefs.STEP) });
  cmds.push({ kind: "view", label: "Reset font size", hint: palReg().shortcutHint("zoom.reset", mac), run: () => resetZoomFocused() });
  return cmds;
}

// --- local filtering ---------------------------------------------------------
// Substring hits rank above scattered subsequence hits; earlier hits rank above
// later ones. Deliberately simpler than the server-side file scorer: these
// lists are dozens of items, not tens of thousands.
function palMatch(text, q) {
  const t = text.toLowerCase();
  const i = t.indexOf(q);
  if (i >= 0) return 100 - Math.min(i, 90);
  let qi = 0;
  for (let k = 0; k < t.length && qi < q.length; k++) if (t[k] === q[qi]) qi++;
  return qi === q.length ? 1 : -1;
}

function palFilter(items, q) {
  if (!q) return items;
  return items
    .map((it) => ({ it, s: palMatch(it.match || it.label, q) }))
    .filter((x) => x.s >= 0)
    .sort((a, b) => b.s - a.s)
    .map((x) => x.it);
}

// --- query pipeline ----------------------------------------------------------
function palRefresh() {
  const raw = document.getElementById("pal-input").value;
  const seq = ++palSeq;
  palSel = 0;
  palStop();
  palPast = [];
  palSaved = [];
  palPastPart = false;
  // Computed once here and threaded into paletteSessions()/paletteCommands()
  // rather than each recomputing it.
  const mac = IS_MAC;

  if (raw.charAt(0) === ">") { // VS Code convention: > means commands only
    palRender(palFilter(paletteCommands(mac), raw.slice(1).trim().toLowerCase()), "");
    return;
  }
  const q = raw.trim();
  if (!q) {
    palRender(palInOrder(paletteSessions(mac)).concat(paletteCommands(mac)), "");
    return;
  }
  const lq = q.toLowerCase();
  const local = palFilter(paletteSessions(mac).concat(paletteShells()), lq).concat(palFilter(paletteCommands(mac), lq));
  palSaved = palSavedRows(lq);
  palRender(local.concat(palSaved), "searching files…");
  palTimer = setTimeout(() => {
    palSearchFiles(q, seq, local);
    if (!palMobile() && [...q].length >= PAL_PAST_MIN) palSearchPast(q, seq);
  }, PAL_DEBOUNCE_MS);
}

// palSavedRows: the saved items for what is typed, by name, then by first line. As typed, not scattered letters: the first row of the list
// is what a quick Enter takes, and this one goes into a terminal. None on a phone.
function palSavedRows(q) {
  if (palMobile() || typeof svPaletteRows !== "function" || svItems === null) return [];
  const score = (it) => {
    const n = it.label.toLowerCase().indexOf(q), l = it.sub.toLowerCase().indexOf(q);
    return n >= 0 ? 200 - Math.min(n, 90) : l >= 0 ? 100 - Math.min(l, 90) : -1;
  };
  return svPaletteRows(svItems, palFront, profiles).map((it) => ({ it, s: score(it) })).filter((x) => x.s >= 0)
    .sort((a, b) => b.s - a.s).map((x) => x.it);
}

// palSavedPaint: the saved rows as they are now, when they are not what is on screen: the list was read, or a session changed. The
// selected row is followed; when it is gone nothing is selected, so that Enter does not take another.
function palSavedPaint() {
  const raw = document.getElementById("pal-input").value, q = raw.trim().toLowerCase();
  if (!paletteOpen() || !q || raw.charAt(0) === ">") return;
  const rows = palSavedRows(q), key = (list) => JSON.stringify(list.map((it) => [it.item, it.hint, it.off, !!it.runNew]));
  if (key(rows) === key(palSaved)) return;
  palSaved = rows;
  const on = palItems[palSel];
  palRender(palItems.filter((it) => it.kind !== "saved").concat(rows), palNote);
  const at = on ? palItems.findIndex((it) => it === on || (it.kind === "saved" && on.kind === "saved" && it.item.id === on.item.id)) : -1;
  if (at >= 0) { palSelect(at); return; }
  palSel = -1;
  for (const el of palRowEls) el.classList.toggle("sel", false);
  palPaintModHint();
}

// palSavedReady: may a saved row do what it says? Not when the answer has changed since it was drawn: then it is drawn again, and the next
// Enter takes it. A prompt that may not be typed stays where it is; a command goes on, to be offered as Copy.
function palSavedReady(it) {
  if (it.why() !== it.off) { palSavedPaint(); return false; }
  return !it.off || (it.types && it.item.kind === "command");
}

// palStop: the searches still to run or running are not wanted any more.
function palStop() {
  clearTimeout(palTimer);
  if (palAbort) { palAbort.abort(); palAbort = null; }
  if (palPastAbort) { palPastAbort.abort(); palPastAbort = null; }
}

// palPs: pastmodel.js, a page global in the browser (loaded after this file, used only at run time).
function palPs() {
  return typeof psRows === "function" ? { psRows, psButton, psTitle, psAgo, psSearch, psListPath, PS_PARTIAL } : require("./pastmodel.js");
}

// palPastItem: a past session's row. q: what was typed, for the page a row with nothing to resume opens instead.
function palPastItem(row, q) {
  const m = palPs();
  const b = m.psButton(row);
  const project = typeof row.project === "string" ? row.project : "";
  return {
    kind: "past", label: m.psTitle(row), hint: [project, m.psAgo(row.last_activity, Date.now())].filter(Boolean).join(" \u00B7 "),
    run: b && b.act !== "new" ? () => pastResume(row) : () => openPastSessions({ q, project: "" }),
  };
}

// palSearchPast: the past sessions that match, added when they come. A slow, refused or broken answer changes nothing and says nothing;
// one that lacks some says so, since "No matches" may not be true then.
// One with a session is under SESSIONS already. The rows go in above the files and commands, so the selected row is followed: Enter
// runs what it ran before the answer.
async function palSearchPast(q, seq) {
  const m = palPs();
  const ac = new AbortController();
  palPastAbort = ac;
  const timer = setTimeout(() => ac.abort(), PAL_FETCH_MS);
  let rows = [], part = false;
  try {
    const res = await fetch(m.psListPath(m.psSearch(q), "", PAL_PAST_ROWS, 0), { signal: ac.signal });
    if (res.ok) {
      const d = await res.json();
      rows = m.psRows(d.rows);
      part = d.partial === true;
    }
  } catch (_) {
    // the palette without them is the palette as it was
  } finally {
    clearTimeout(timer);
  }
  if (seq !== palSeq || !paletteOpen()) return;
  palPastAbort = null;
  palPast = rows.filter((r) => r.state !== "open").map((r) => palPastItem(r, q));
  palPastPart = part;
  if (!palPast.length && !part) return;
  const on = palItems[palSel];
  palRender(palItems.concat(palPast), palNote);
  if (on) palSelect(palItems.indexOf(on));
}

// palPaintFiles: the list once the file search has ended. A selected past row stays selected; otherwise the selection is the one the
// list would have with no past rows in it.
function palPaintFiles(items, note) {
  const own = (list) => list.filter((it) => it.kind !== "past");
  const on = palItems[palSel];
  const at = own(palItems).indexOf(on);
  palRender(items, note);
  if (on && palPast.length) palSelect(palItems.indexOf(at < 0 ? on : own(palItems)[at]));
}

async function palSearchFiles(q, seq, local) {
  const ac = new AbortController();
  palAbort = ac;
  const timer = setTimeout(() => ac.abort(), PAL_FETCH_MS);
  let data = null, failed = false;
  try {
    const prefer = palPreferDir(palFocusedSession(), typeof ftRootPath === "string" ? ftRootPath : "");
    const url = "/api/fs/search?limit=40&q=" + encodeURIComponent(q) + (prefer ? "&prefer=" + encodeURIComponent(prefer) : "");
    const res = await fetch(url, { signal: ac.signal });
    if (res.ok) data = await res.json();
    else failed = true;
  } catch (_) {
    failed = true;
  } finally {
    clearTimeout(timer);
  }
  if (seq !== palSeq) return;   // a newer query already won
  if (!paletteOpen()) return;   // closed while in flight: nothing to render into
  palAbort = null;
  if (failed || !data) { palPaintFiles(local.concat(palSaved, palPast), "file search unavailable"); return; }
  // Basename in the label column, directory in the hint column. Showing the
  // whole relative path in both truncated the part that identifies the file.
  const files = (data.results || []).map((r) => {
    const cut = r.rel.lastIndexOf("/");
    return {
      kind: "file",
      label: cut >= 0 ? r.rel.slice(cut + 1) : r.rel,
      hint: cut >= 0 ? tailDirs(r.rel.slice(0, cut)) : "",
      title: shortPath(r.path),
      // The absolute path, so the copy button and Ctrl+Enter do not have to
      // reconstruct it from the label and hint (both of which are truncated for
      // display and cannot be reassembled).
      path: r.path,
      run: () => openFile(r.path),
    };
  });
  palPaintFiles(local.concat(palSaved, palPast, files),
    data.truncated ? "index truncated: some files are not listed" : "");
}

// tailDirs keeps the last few components of a directory path. CSS would ellipsis
// the END of a long path, cutting exactly the part that identifies where a file
// lives ("…/internal/web/static" is useful; "culiops-agent-box/inter…" is not).
function tailDirs(dir, keep) {
  const parts = dir.split("/");
  keep = keep || 3;
  return parts.length <= keep ? dir : "…/" + parts.slice(-keep).join("/");
}

// --- rendering ---------------------------------------------------------------
// palSection maps an item's kind to the heading it renders under. Sessions,
// saved items, past sessions and files each get their own named section; every other kind (the "new"/"kill"/
// "layout"/"settings"/"view" commands) shares one COMMANDS section — that chip
// text is gone from the row, so the heading is the only thing that used to say
// what a command row was.
const PAL_SECTIONS = ["SESSIONS", "SAVED", "PAST SESSIONS", "FILES", "COMMANDS"];
function palSection(kind) {
  if (kind === "session") return "SESSIONS";
  if (kind === "saved") return "SAVED";
  if (kind === "past") return "PAST SESSIONS";
  if (kind === "file") return "FILES";
  return "COMMANDS";
}

// palGroup buckets items by section, preserving each item's relative order
// within its bucket, then concatenates the buckets in the fixed section order
// above. The caller's own order (sessions/commands interleaved, past sessions and
// files appended once their searches return) does not need to already match —
// this is what makes the sections render in that order regardless of when
// each list was produced.
function palGroup(items) {
  const buckets = Object.fromEntries(PAL_SECTIONS.map((s) => [s, []]));
  for (const it of items) buckets[palSection(it.kind)].push(it);
  return PAL_SECTIONS.flatMap((s) => buckets[s].map((it) => ({ it, section: s })));
}

// palMobile: the phone UI (#340 froze it: no new icon there), where a row keeps its text glyphs.
function palMobile() {
  return typeof mobileActive === "function" && mobileActive(window.innerWidth);
}

// palGlyph builds the leading per-row marker (mockup D4): a session's own
// activity dot (the exact <span class="dot ..."> the sidebar renders, built
// from the same activityClass() classes — paletteSessions already attached
// dotCls/dotTitle for this). On desktop every other row's marker is its type
// icon (palTypeIconName), so its glyph column is an empty cell that keeps the
// labels aligned; the phone keeps a file's ▸ and a command's >. The ">" the
// user can TYPE into #pal-input to switch to commands-only filtering (see
// palRefresh's `raw.charAt(0) === ">"` check) is the search field's own
// character, a separate thing from this decorative one.
function palGlyph(it, mobile) {
  const g = document.createElement("span");
  g.className = "pal-glyph";
  g.setAttribute("aria-hidden", "true"); // decorative; the row's own label/hint carry the meaning
  if (it.kind === "session") {
    const dot = document.createElement("span");
    dot.className = it.dotCls || "dot unknown";
    if (it.dotTitle) dot.title = it.dotTitle; // mouse-hover only; the glyph column itself is aria-hidden
    g.append(dot);
  } else if (mobile) {
    g.textContent = it.kind === "file" ? "▸" : ">";
  }
  return g;
}

// palTypeIconName: the glyph that says what kind of result a row is, "" for none. A session's is its declared
// agentKind (the Claude mark or the terminal; "" when the kind is unknown, so the dot stands alone); any other row's is
// ICON_PALETTE_KIND[item.kind]: one glyph per kind, never per command.
function palTypeIconName(it) {
  if (it.kind === "session") {
    return it.agentKind === "claude" ? ICON_LOCKED["agent-claude"] : it.agentKind === "shell" ? ICON_LOCKED.shell : "";
  }
  return iconOf(ICON_PALETTE_KIND, it.kind);
}

// palRowLabel: the text a row draws. A desktop "new" entry's "+ " prefix was the plus glyph's text stand-in (G4 72),
// so the row drops it; the item keeps its label, which the filter matches and the failure toast names.
function palRowLabel(it, mobile) {
  return it.kind === "new" && !mobile ? it.label.replace(/^\+ /, "") : it.label;
}

function palBuildRow(it, idx, selected) {
  const li = document.createElement("li");
  li.className = "pal-row" + (selected ? " sel" : "");
  if (it.off) li.setAttribute("aria-disabled", "true");
  const mobile = palMobile();
  li.append(palGlyph(it, mobile));
  const typeIcon = mobile ? "" : palTypeIconName(it);
  if (typeIcon) li.append(uiIcon(typeIcon, { size: 14, cls: "pal-ti" }));
  else if (!mobile) {
    // A session of no known kind draws no icon, but its label still starts where every other row's does.
    const gap = document.createElement("span");
    gap.className = "pal-ti-gap";
    gap.setAttribute("aria-hidden", "true");
    li.append(gap);
  }
  const label = document.createElement("span");
  label.className = "pal-label";
  label.textContent = palRowLabel(it, mobile);
  label.title = it.title || label.textContent;
  li.append(label);
  if (it.unread) {
    const dot = document.createElement("span");
    dot.className = "pal-new";
    dot.title = "Finished since you last looked";
    dot.setAttribute("aria-hidden", "true");
    li.append(dot);
  }
  if (it.unread || it.blocked) {
    const said = document.createElement("span"); // the dots are decoration to a screen reader
    said.className = "sr-only";
    said.textContent = it.unread ? ", finished, not looked at yet" : ", blocked on you";
    li.append(said);
  }
  if (it.sub) {
    // One-line summary beside the session's name (spec §2.6); clipped by CSS.
    const sub = document.createElement("span");
    sub.className = "pal-sub";
    sub.textContent = it.sub;
    sub.title = it.sub;
    li.append(sub);
  }
  if (it.hint) {
    const h = document.createElement("span");
    h.className = "pal-hint";
    h.textContent = it.hint;
    if (it.kind === "saved") h.title = it.hint; // it says where the text goes, or why it cannot: never only in part
    li.append(h);
  }
  if (it.path) {
    // Only on the selected row. li.onmousemove already selects the row under
    // the pointer, so this needs no separate hover state — the button appears
    // wherever the mouse is.
    const cp = document.createElement("button");
    cp.type = "button";
    cp.className = "pal-copy";
    if (mobile) cp.textContent = "⧉";
    else cp.append(uiIcon(ICON_ACTION["copy-text"], { size: 14 }));
    cp.title = "Copy path";
    cp.setAttribute("aria-label", "Copy path");
    cp.onclick = (e) => {
      e.stopPropagation(); // must not also run the item
      // Close FIRST: showModal() makes everything outside the dialog inert, so
      // copyText's off-screen-textarea fallback (this page is plain HTTP, so
      // navigator.clipboard is usually absent) cannot focus and copies nothing.
      closePalette();
      copyPath(it.path);
    };
    li.append(cp);
  }
  // Not mouseenter: that fires too when a repaint puts another row under a still pointer, and would move the selection under Enter.
  li.onmousemove = () => { if (palSel !== idx) palSelect(idx); };
  li.onclick = () => runItem(it);
  return li;
}

// palPaintEmpty: the "No matches" line. `none` shows it; on the desktop it carries the declared "matches" glyph (14 px, before
// the words, G4 78), drawn once and kept across repaints; the phone keeps its plain text (#340 frozen), and a window that
// became a phone drops a glyph it had.
function palPaintEmpty(el, none, mobile) {
  el.hidden = !none;
  if (mobile) {
    if (el.children.length) el.textContent = el.textContent;
  } else if (!el.children.length) {
    const e = emptyState("matches");
    el.prepend(uiIcon(e.icon, { size: 14, cls: "empty-glyph" }));
  }
}

function palRender(items, note) {
  const grouped = palGroup(items);
  palItems = grouped.map((g) => g.it);
  if (palSel >= palItems.length) palSel = 0;

  const ul = document.getElementById("pal-list");
  const children = [];
  const rowEls = [];
  let section = null;
  grouped.forEach(({ it, section: s }, idx) => {
    if (s !== section) {
      section = s;
      const head = document.createElement("li");
      head.className = "pal-head";
      head.textContent = s;
      children.push(head);
    }
    const li = palBuildRow(it, idx, idx === palSel);
    children.push(li);
    rowEls.push(li);
  });
  ul.replaceChildren(...children);
  palRowEls = rowEls;

  palPaintEmpty(document.getElementById("pal-empty"), palItems.length === 0 && !palPastPart, palMobile());
  palNote = note || "";
  document.getElementById("pal-note").textContent = [palNote, palPastPart ? palPs().PS_PARTIAL : ""].filter(Boolean).join(" \u00B7 ");
  palPaintModHint();
}

function palSelect(i) {
  if (!palItems.length) return;
  palSel = (i + palItems.length) % palItems.length;
  for (let k = 0; k < palRowEls.length; k++) palRowEls[k].classList.toggle("sel", k === palSel);
  const el = palRowEls[palSel];
  if (el) el.scrollIntoView({ block: "nearest" });
  palPaintModHint();
}

// --- wiring ------------------------------------------------------------------
function initPalette() {
  const d = document.getElementById("palette");
  const inp = document.getElementById("pal-input");
  if (!d || !inp) return;
  const combo = shortcutHint("palette.open", IS_MAC);
  // The fallback is written next to the primary everywhere the combo appears:
  // when another app has grabbed the primary system-wide, the user needs to be
  // told a second one exists: they cannot guess it.
  const combos = combo + " or " + shortcutHint("palette.open.alt", IS_MAC);

  const openBtn = document.getElementById("palette-open");
  if (openBtn) {
    // The button is labelled with the shortcut itself rather than a magnifier
    // glyph: it doubles as the only always-visible place the combo is written
    // down (the hint bar can be dismissed for good).
    //
    // Write into .pal-long, NOT the button: the markup carries a second span
    // (.pal-short) that the narrow breakpoint swaps in, because a keyboard
    // shortcut means nothing on a phone and its width is what lets the product
    // name stay in the header. Assigning textContent here would delete it.
    const long = openBtn.querySelector(".pal-long");
    if (long) long.textContent = combo;
    else openBtn.textContent = combo;
    openBtn.title = "Command palette (" + combos + ")";
    openBtn.onclick = openPalette;
  }
  // The mobile Files screen hides the global header (and its palette button)
  // and promotes the Files pane header into the screen's topbar, so it carries
  // its own ⌘ trigger (M6). Same handler, no shortcut label — a phone has no
  // keyboard to write down. Invisible on desktop (CSS), harmless if absent.
  const filesPal = document.getElementById("ft-palette");
  if (filesPal) filesPal.onclick = openPalette;

  inp.addEventListener("input", palRefresh);
  inp.addEventListener("keydown", (e) => {
    if (e.key === "ArrowDown") { e.preventDefault(); palSelect(palSel + 1); }
    else if (e.key === "ArrowUp") { e.preventDefault(); palSelect(palSel - 1); }
    // Before the others: an Enter that is held, or that ends a composition, types nothing, and ⌘↵ never means the plain one.
    else if (e.key === "Enter" && palItems[palSel] && palItems[palSel].kind === "saved") {
      e.preventDefault();
      if (e.repeat || e.isComposing) return;
      const it = palItems[palSel];
      if (!isInsertHotkey(e, IS_MAC)) runItem(it);
      else if (it.runNew) runItem({ label: it.label, run: it.runNew });
    }
    else if (isInsertHotkey(e, IS_MAC) && palItems[palSel] && palItems[palSel].runNewPane) {
      e.preventDefault();
      const it = palItems[palSel];
      closePalette();
      it.runNewPane();
    }
    else if (isInsertHotkey(e, IS_MAC) && palItems[palSel] && palItems[palSel].path) {
      e.preventDefault();
      const p = palItems[palSel].path;
      closePalette(); // see the copy button: a modal dialog makes the rest of the page inert
      insertPathAtPrompt(p, typeof focusedTerminal === "function" ? focusedTerminal() : null); // the palette keeps the terminal that has the keyboard
    }
    else if (e.key === "Enter") { e.preventDefault(); runItem(palItems[palSel]); }
  });
  // Esc, backdrop click and programmatic close all land here: drop any in-flight
  // search so a late response cannot render into a closed palette.
  d.addEventListener("close", palStop);

  // Hotkeys: the chords and why they are what they are (Ctrl+K is readline's
  // kill-line, so non-mac needs Shift; Ctrl+Shift+Space is the fallback when
  // another app owns a letter combo system-wide) live in the shortcuts.js
  // registry. The ⌕ header button is the mouse path, and the guaranteed one
  // when something outside the page claims a combo. The registry's allow table
  // already keeps a real text field out; opening over a terminal is the point.
  const openFromKey = () => (paletteOpen() ? false : (openPalette(), true));
  bindShortcut("palette.open", openFromKey);
  bindShortcut("palette.open.alt", openFromKey);
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { isInsertHotkey, palSection, palGroup, palPreferDir, paletteOrder, palSessionMatchText, palSessionSub, palAgentKind, palSessionDot, palModHint, paletteShellCommands, paletteShellSpawn, palSessionRun, paletteProfileSpawns, palettePageCommands, paletteDeskCommand };
}
