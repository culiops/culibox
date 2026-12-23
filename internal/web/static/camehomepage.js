"use strict";

// The Came home page (desktop only, pagehost.js): the box/* branches of one repo that have work the base lacks, newest first, and what
// a person can do with each; and the count of them, in the sidebar's last row and on the project page. camehome.js has the model, the
// rows and the calls; this file has the page around them: which repo is shown, the search, the folds, the ⋯ menu.
//
// The page is painted again every 3 seconds while a return runs, and whenever a list, a profile or the count is read. Someone may be
// reading, typing or about to press Delete, so nothing is built again that says the same: chSync keeps a node while its key stays, the
// menu hangs outside the page, and focus goes back to the control it was on.
//
// Two private copies can share a repo: its branches are drawn once, and what belongs to one copy (Not home, Kept from boxes, Bring
// work home) is drawn per project, with its name.
// Every name and reason comes from a box or a repo: text nodes only. Top-level names are ch-prefixed.
// Classic script: camehome.js, keptview.js, kitmenu.js, pagehost.js and the profiles list are page globals.

const CH_ID = "camehome-page";
const CH_NEWEST = 5;
const CH_COUNT_MS = 5 * 60 * 1000;

// profile: the project the page was opened for ("" before one is known). gone: the deleted branches' fold as a person set it, null
// while nobody has. at: a project whose Not home card is to be scrolled to once it is drawn.
const chState = { profile: "", q: "", older: false, gone: null, at: "" };
const chBusy = new Set(); // the branches being deleted, as project + " " + branch
let chMenu = null; // {branch, el, btn, key}
let chLast = null; // the page's control that last had the focus
let chWired = false;
let chGen = 0; // the newest open wins

const chEl = (id) => document.getElementById(id);
const chPhone = () => typeof mobileActive === "function" && mobileActive(window.innerWidth);
const chOpen = () => currentPage() === CH_ID;
// chShows: the page is up and shows this project (camehome.js asks before it paints or polls).
const chShows = (name) => chOpen() && chNames().includes(name);

// --- which repo ------------------------------------------------------------------------------------------------

const chClones = () => (Array.isArray(profiles) ? profiles : []).filter((p) => p && typeof p.clone_of === "string" && p.clone_of !== "");
const chView = (name) => chClones().find((p) => p.name === name);
// chEntry: a project's repo in the last count, or undefined.
const chEntry = (name) => chCount.find((e) => e.profiles.includes(name));

// chCopies: the projects that are a private copy of the same repo as `name`, itself among them. The count knows two spellings of one
// folder as one repo; before it has been read, the same folder in the profile list does.
function chCopies(name) {
  const view = chView(name);
  if (!view) return [];
  const known = (chEntry(name) || { profiles: [] }).profiles;
  return chClones().filter((p) => p.name === name || known.includes(p.name) || p.clone_of === view.clone_of).map((p) => p.name);
}
const chNames = () => chCopies(chState.profile);
// chSrc: the copy whose list is on screen. Two copies of one repo answer in turn, so this is asked for at a press and is never part of
// a row's key: a row that says the same stays, with its focus and its pending button.
const chSrc = () => cameHomeNewest(chNames());

// chPick: the project to show when none was asked for: the repo with the newest waiting branch, else a copy with work not home, else
// a repo that could not be read (its error is on the page), else any copy.
function chPick() {
  const has = (e) => e.profiles.find((n) => chView(n));
  const waiting = chCount.filter((e) => e.waiting > 0 && has(e)).sort((a, b) => b.newest - a.newest || b.waiting - a.waiting);
  if (waiting.length) return has(waiting[0]);
  const left = chClones().find((p) => notHomeLine(p.not_home));
  if (left) return left.name;
  const bad = chCount.find((e) => e.error && has(e));
  return bad ? has(bad) : (chClones()[0] || { name: "" }).name;
}

// openCameHome: show the page for a project's repo (none: chPick). opts.at "nothome" goes to that project's Not home card.
// Resolves true when the page is on screen; false on a phone, for a project that is no private copy, and when another page keeps
// unsaved changes.
async function openCameHome(profile, opts) {
  const want = typeof profile === "string" ? profile : "";
  if (chPhone() || (want && !chView(want))) return false;
  const gen = ++chGen;
  if (!chOpen()) {
    const left = closePage();
    if (left !== true && !(await left)) return false;
    // The window may have crossed to a phone while the question was open. openPage, never openDialog: a phone has no such dialog.
    if (gen !== chGen || chPhone()) return false;
    Object.assign(chState, { profile: "", q: "", older: false, gone: null, at: "" });
    chWire();
    chEl("camehome-q").value = "";
    if (!openPage(CH_ID)) return false;
  }
  if (!want && !chCounted) {
    chPaint();
    await chCountRead();
    if (gen !== chGen || !chOpen()) return false;
  }
  // Pressed again with the page up: the repo on screen stays while it has work waiting.
  const to = want || ((chEntry(chState.profile) || {}).waiting ? chState.profile : chPick());
  if (opts && opts.at === "nothome") {
    // The card is not drawn while a search is on.
    chState.at = to;
    chSearch("");
    // The link may know more than the profile list (a session's own return): read it, and the card comes with it.
    // Only then: a card that turns up later must not take the focus from someone who is reading.
    refreshProfilesQuiet().finally(() => { chState.at = ""; });
  }
  chGo(to);
  return true;
}

// chGo: show this project's repo, and read it.
function chGo(name) {
  if (!chNames().includes(name)) {
    chMenuClose(false);
    Object.assign(chState, { older: false, gone: null });
    chSearch("");
  }
  chState.profile = name;
  chPaint();
  chReadAll();
}

// chProfiles: the profile list was read again (app.js). Not home comes from it; a project that is gone leaves the page to another. The
// count names the private copies, so it is read again when they are others. (The first list is not news: chStart reads the count.)
let chCloneSet = null;
function chProfiles() {
  const set = JSON.stringify(chClones().map((p) => [p.name, p.clone_of]).sort());
  if (chCloneSet !== null && set !== chCloneSet) chCountRead();
  chCloneSet = set;
  if (chOpen() && chState.profile && !chView(chState.profile)) chGo(chPick());
  else chPaint();
}

// chReadAll: read the repo's branches once per copy (each says whether its own return runs), and what boxes keep for each.
async function chReadAll() {
  if (!chOpen()) return;
  const names = chNames();
  const first = chState.profile;
  for (const n of names) {
    keptReload(n);
    if (n) cameHomeRead(n).fills = 0;
  }
  for (const n of [first, ...names.filter((x) => x !== first)]) if (n) await cameHomeReload(n);
}

// --- painting --------------------------------------------------------------------------------------------------

const chNodes = new WeakMap(); // a container -> Map(id -> {el, key})

// chSync: make `host` hold these items in this order. {id, key, make(), update(el)}: a node stays, with its focus, its open folders and
// a half-made click, while its key stays the same.
function chSync(host, items) {
  let map = chNodes.get(host);
  if (!map) chNodes.set(host, map = new Map());
  const ids = new Set(items.map((it) => it.id));
  for (const [id, n] of map) {
    if (ids.has(id)) continue;
    n.el.remove();
    map.delete(id);
  }
  items.forEach((it, i) => {
    let n = map.get(it.id);
    if (!n || n.key !== it.key) {
      const el = it.make();
      el.dataset.chId = it.id;
      if (n) { host.insertBefore(el, n.el); n.el.remove(); }
      map.set(it.id, n = { el, key: it.key });
    }
    if (host.children[i] !== n.el) host.insertBefore(n.el, host.children[i] || null);
    if (it.update) it.update(n.el);
  });
}

const chRows = (root) => Array.from(root.querySelectorAll("[data-ch-id]"));

// chWhere: which control of the page a node is, so the same one can be found after a repaint: its row, its name in the row, and the
// row's place, for when the row itself is gone. By walking, never by a selector made from a branch name.
function chWhere(root, node) {
  if (!node || !root.contains(node)) return null;
  let row = node;
  while (row && row !== root && !row.dataset.chId) row = row.parentElement;
  if (!row || row === root) return null;
  return { id: row.dataset.chId, ctl: node.dataset.ctl || "", at: chRows(root).indexOf(row) };
}

// chRefocus: focus was on a control the repaint took away (a deleted branch's row): it goes to the same control, else to the row that
// is now in its place, else to the page's title (titleId: pastpage.js has its own). Focus that is anywhere else is the user's.
function chRefocus(root, was, titleId) {
  const now = document.activeElement;
  if (!was || (now && now !== document.body && now !== document.documentElement)) return;
  const usable = (row) => (row ? Array.from(row.querySelectorAll('button, [data-ctl="title"]')).filter((b) => !b.disabled) : []);
  // A card's title before its buttons: an Enter that was meant for a control that is gone must not press another one.
  const any = (row) => usable(row).find((b) => b.dataset.ctl === "title") || usable(row)[0];
  const rows = chRows(root);
  const same = rows.find((r) => r.dataset.chId === was.id);
  const to = usable(same).find((b) => (b.dataset.ctl || "") === was.ctl) || any(same) || any(rows[was.at]) || any(rows[was.at - 1])
    || chEl(titleId || "camehome-title");
  to.focus({ preventScroll: true });
}

// chPaint: the page from what was last read. A no-op while it is not on screen.
function chPaint() {
  if (!chOpen()) return;
  const root = chEl("camehome-body");
  const was = chWhere(root, document.activeElement) || chLast;
  const names = chNames();
  const src = cameHomeNewest(names);
  const model = src ? cameHomeModel(cameHomeReads.get(src).data) : null;
  const q = chState.q.trim().toLowerCase();
  const list = q ? chFound(src, model, q) : chListItems(names, src, model);
  chHead(names, model);
  chSync(root, [
    ...(q ? [] : chHomeItems(names)),
    // Every branch may have been left out for its name: a line under the list says so, and there is no card to draw.
    ...(list.length ? [{ id: "list", key: "list", make: () => chCard("Branches waiting"), update: (el) => chSync(el, list) }] : []),
    ...(q || !model ? [] : [...chOlderItems(src, model), ...chBaseItems(src, model), ...chGoneItems(model)]),
    // Kept from boxes is hidden, not dropped, while a search is on: a folder someone opened stays open.
    ...names.map((n) => ({
      id: "kept " + n, key: String(names.length > 1), make: () => keptHost(n, names.length > 1 ? n : ""),
      update: (el) => { el.hidden = !!q; },
    })),
    ...chStatusItems(names, src, model),
  ]);
  chMenuSync(model);
  chRefocus(root, was);
  chScrollTo(root);
}

// chHead: the line under the title, the picker and Bring work home now. All in place: a select someone has open must not be rebuilt.
function chHead(names, model) {
  const desc = (names.length > 1 ? "Projects: " : "Project: ") + names.join(" and ");
  const base = (model && model.base) || (chEntry(chState.profile) || {}).base || "main";
  const text = names.length ? "Work from your boxes that is not on " + base + " yet. " + desc : "Work from your boxes that is not on main yet.";
  if (chEl("camehome-desc").textContent !== text) chEl("camehome-desc").textContent = text;
  chEl("camehome-bring").hidden = names.length !== 1;

  const pick = chEl("camehome-repo");
  const opts = [];
  for (const e of chCount) {
    const n = e.profiles.find((x) => names.includes(x)) || e.profiles.find((x) => chView(x));
    if (n && (e.waiting > 0 || e.error || names.includes(n))) opts.push({ name: n, label: e.profiles.join(", ") + (e.waiting ? " (" + e.waiting + (e.cut ? "+" : "") + ")" : "") });
  }
  // The repo on screen is always one of them, also before the count has been read.
  if (names.length && !opts.some((o) => names.includes(o.name))) opts.unshift({ name: names[0], label: names.join(", ") });
  const key = JSON.stringify(opts);
  if (pick.dataset.key !== key) {
    pick.dataset.key = key;
    pick.replaceChildren(...opts.map((o) => { const el = cameHomeMk("option", "", o.label); el.value = o.name; return el; }));
  }
  const on = opts.find((o) => names.includes(o.name));
  if (on && pick.value !== on.name) pick.value = on.name;
  pick.hidden = opts.length < 2;
}

function chCard(label) {
  const card = cameHomeMk("section", "ch-card");
  card.setAttribute("aria-label", label);
  return card;
}
const chLine = (id, cls, text) => ({ id, key: cls + text, make: () => cameHomeMk("p", cls, text) });
const chMsg = (id, text, bad) => chLine(id, bad ? "ch-msg ch-err" : "ch-msg", text);

// chHomeItems: at the top, what a return is doing or why the last one did not run (what Bring work home now, above it, just did), then
// a card per copy with work not home.
function chHomeItems(names) {
  const out = [];
  const many = names.length > 1;
  for (const n of names) {
    const m = cameHomeModel((cameHomeReads.get(n) || {}).data);
    for (const [k, t] of m ? [["run", m.returning], ["last", m.last]] : []) if (t) out.push(chLine(k + " " + n, "ch-status", (many ? n + ": " : "") + t));
  }
  for (const n of names) {
    const m = cameHomeNotHome(chView(n));
    if (!m) continue;
    out.push({
      id: "nothome " + n, key: JSON.stringify([m, many]),
      make: () => cameHomeNotHomeCard(m, many ? n : "", { onBring: cameHomeBringHome, onOverride: cameHomeOverride }),
    });
  }
  return out;
}

// chRowItem: one waiting branch. The handlers keep the row they were drawn from: a changed tip is a changed key, so a new row.
function chRowItem(src, r) {
  const busy = chIsBusy(r), lost = cameHomeLostState(chNames(), src, r);
  const sel = { branch: r.branch, get profile() { return chSrc(); }, get of() { return cameHomeRepo(chSrc()); } };
  const review = () => openHandback({ profile: sel.profile, branch: sel.branch, of: sel.of });
  return {
    id: "row " + r.branch, key: JSON.stringify([busy, lost, r]),
    make: () => cameHomeRow(r, {
      sel, busy, lost,
      onReview: review,
      // The edited scripts: a branch with a hand-back record is read by its record, one without at the branch.
      onBranch: () => (r.record ? openHandback(r.record) : review()),
      onDelete: chDiscard,
      onMore: (_, btn) => chMenuToggle(r.branch, btn),
    }),
  };
}

function chSameItem(src, r) {
  const busy = chIsBusy(r), lost = cameHomeLostState(chNames(), src, r);
  return {
    id: "same " + r.branch, key: JSON.stringify([busy, lost, r]),
    make: () => cameHomeSameRow(r, { busy, lost, onDelete: chDiscard, onFlags: () => cameHomeOpenFlags(chSrc(), r) }),
  };
}

function chGoneItem(r) {
  return {
    id: "gone " + r.id, key: JSON.stringify(r),
    make: () => cameHomeDeletedRow(r, { onBack: (_, btn) => cameHomeBringBack(chSrc(), r, btn, chNames()) }),
  };
}

// chListItems: the five newest branches, or why there is no list.
function chListItems(names, src, model) {
  if (model) {
    if (model.error) return [chMsg("error", model.error, true)];
    if (model.empty) return [chMsg("empty", model.empty)];
    return model.rows.slice(0, CH_NEWEST).map((r) => chRowItem(src, r));
  }
  if (!names.length) return [chMsg("none", chClones().length ? "Reading the branches…" : "No project here has a private copy, so there is no work to bring home.")];
  const reads = names.map((n) => cameHomeReads.get(n)).filter(Boolean);
  const failed = reads.find((r) => r.error);
  if (reads.some((r) => r.busy) || !reads.length) return [chMsg("reading", "Reading the branches…")];
  if (!failed) return [chMsg("refused", (reads.find((r) => r.refused) || { refused: "There is no private copy yet." }).refused)];
  return [chMsg("failed", "Could not read the branches: " + failed.error, true), {
    id: "again", key: "again",
    make: () => {
      const p = cameHomeMk("p", "ch-msg");
      p.append(cameHomeBtn("Try again", "btn btn-sm", "Try again", chReadAll));
      return p;
    },
  }];
}

// chFold: a card's head that opens and closes it, the arrow before its title.
function chFold(id, title, note, open, toggle) {
  return {
    id, key: JSON.stringify([title, note, open]),
    make: () => {
      const b = cameHomeMk("button", "ch-fold");
      b.type = "button";
      b.setAttribute("aria-expanded", open ? "true" : "false");
      b.append(uiIcon(open ? "chevron-down" : "chevron-right", { size: 14 }), cameHomeMk("span", "ch-line", title));
      if (note) b.append(cameHomeMk("span", "ch-meta", note));
      b.onclick = toggle;
      const wrap = cameHomeMk("div", "ch-foldhead");
      wrap.append(b);
      return wrap;
    },
  };
}

function chOlderItems(src, model) {
  const older = model.error ? [] : model.rows.slice(CH_NEWEST);
  if (!older.length) return [];
  const toggle = () => { chState.older = !chState.older; chPaint(); };
  // The newest of them: the list is newest first.
  const day = cameHomeDay(older[0].when);
  const note = (older.length === 1 ? "1 branch" : older.length + " branches") + (day ? ", last change " + day : "");
  return [{
    id: "older", key: "older", make: () => chCard("Older branches"),
    update: (el) => chSync(el, [
      chFold("older fold", "Older", note, chState.older, toggle),
      ...(chState.older ? older.map((r) => chRowItem(src, r)) : []),
    ]),
  }];
}

// chBaseItems: the branches with nothing left to merge: one line and one Delete for the merged ones, a row each for the rest.
function chBaseItems(src, model) {
  const b = model.onBase;
  if (!b.merged && !b.same.length) return [];
  return [{
    id: "base", key: "base", make: () => chCard("Nothing left to merge"),
    update: (el) => chSync(el, [
      { id: "title", key: b.title, make: () => cameHomeMk("h2", "ch-h ch-cardhead", b.title) },
      ...(b.merged ? [{
        id: "merged", key: JSON.stringify(b.merged),
        make: () => cameHomeMerged(b.merged, { onDeleteMerged: (entries, btn) => cameHomeDelete(chSrc(), entries, btn) }),
      }] : []),
      ...b.same.map((r) => chSameItem(src, r)),
    ]),
  }];
}

// chGoneItems: the branches a person deleted. A short list is open: "1 deleted branch is not brought back" is news to someone who
// expected it home, and the way back should be in sight.
function chGoneItems(model) {
  const g = model.deleted;
  if (!g.rows.length && !g.error) return [];
  const open = chState.gone === null ? g.rows.length <= CH_NEWEST : chState.gone;
  const toggle = () => { chState.gone = !open; chPaint(); };
  return [{
    id: "gone", key: "gone", make: () => chCard("Deleted branches"),
    update: (el) => chSync(el, [
      ...(g.rows.length ? [chFold("gone fold", g.title, "", open, toggle)] : []),
      ...(open ? g.rows.map(chGoneItem) : []),
      ...(g.error ? [chMsg("error", g.error, true)] : []),
    ]),
  }];
}

// chFound: every branch the search matches, wherever the page has it, in one list. The folds stay as they are.
function chFound(src, model, q) {
  const hit = (r) => r.name.toLowerCase().includes(q);
  if (!model) return [chMsg("reading", "Reading the branches…")];
  if (model.error) return [chMsg("error", model.error, true)];
  const merged = chMergedNames(src).map((branch) => ({ branch, name: "box/" + branch })).filter(hit);
  const out = [
    ...model.rows.filter(hit).map((r) => chRowItem(src, r)),
    ...model.onBase.same.filter(hit).map((r) => chSameItem(src, r)),
    ...merged.map((r) => ({ id: "merged " + r.branch, key: r.branch, make: () => chPlainRow(r.name, "Merged into " + model.base + ".") })),
    ...model.deleted.rows.filter(hit).map(chGoneItem),
  ];
  return out.length ? out : [chMsg("nomatch", "No branch matches.")];
}

function chMergedNames(src) {
  const list = cameHomeReads.get(src).data.on_base;
  return [...new Set((Array.isArray(list) ? list : []).filter((e) => e && e.how === "merged" && typeof e.branch === "string" && e.branch !== "").map((e) => e.branch))];
}

function chPlainRow(name, text) {
  const row = cameHomeMk("div", "ch-row");
  const t = cameHomeMk("div", "ch-text");
  t.append(cameHomeMk("div", "ch-name", name), cameHomeMk("div", "ch-meta", text));
  row.append(t);
  return row;
}

// chStatusItems: what the list does not hold, and a read that failed after one that worked: the list is then from before.
function chStatusItems(names, src, model) {
  if (!model) return [];
  const out = model.status.map((t, i) => chLine("status " + i, "ch-status", t));
  const bad = names.map((n) => cameHomeReads.get(n)).find((r) => r && r.error);
  if (bad) {
    out.push({
      id: "stale", key: bad.error,
      make: () => {
        const p = cameHomeMk("p", "ch-status");
        p.append(cameHomeMk("span", "ch-err", "Could not read the branches again: " + bad.error), cameHomeBtn("Try again", "btn btn-sm ch-again", "Try again", chReadAll));
        return p;
      },
    });
  }
  return out;
}

// chScrollTo: a link asked for a project's Not home card: once, as soon as it is drawn.
function chScrollTo(root) {
  if (!chState.at) return;
  const card = chRows(root).find((r) => r.dataset.chId === "nothome " + chState.at);
  if (!card) return;
  chState.at = "";
  const h = card.querySelector(".ch-h");
  if (h) h.focus({ preventScroll: true });
  card.scrollIntoView({ block: "center" });
}

// --- the row's menu --------------------------------------------------------------------------------------------

// The menu hangs on <body> with a fixed place, as the sidebar's (sidenotices.js): the list scrolls and would clip it, and a repaint of
// the row under it does not touch it. It belongs to a branch, not to a button: chMenuSync ties it to the row's button of now.
function chMenuToggle(branch, btn) {
  if (chMenu && chMenu.branch === branch) { chMenuClose(false); return; }
  chMenuClose(false);
  const el = cameHomeMk("div", "menu ch-menu");
  el.setAttribute("role", "menu");
  el.setAttribute("aria-label", "More actions for box/" + branch);
  el.onkeydown = (e) => {
    if (e.key === "Escape") {
      e.preventDefault(); // pagehost.js closes a page on an Esc nobody took
      e.stopPropagation();
      chMenuClose(true);
    } else if (e.key === "Tab") chMenuClose(true);
    else kitMenuKeys(el, e);
  };
  el.addEventListener("focusout", chFocusLeft);
  document.body.appendChild(el);
  chMenu = { branch, el, btn, key: "" };
  chPaint(); // fills it from the row of now
  if (!chMenu) return;
  const first = Array.from(el.querySelectorAll(".menu-item"));
  const to = first.find((b) => b.getAttribute("aria-disabled") !== "true") || first[0];
  if (to) to.focus();
}

function chMenuClose(refocus) {
  if (!chMenu) return;
  const m = chMenu;
  chMenu = null;
  m.el.remove();
  m.btn.setAttribute("aria-expanded", "false");
  if (refocus) m.btn.focus();
}

// chMenuSync: after a repaint. The branch is gone, or its row is out of sight in a closed fold: the menu goes. Its actions changed
// (files were flagged meanwhile): it is filled again. A press always acts on the row of now.
function chMenuSync(model) {
  if (!chMenu) return;
  const r = model && model.rows.find((x) => x.branch === chMenu.branch);
  const row = r && chRows(chEl("camehome-body")).find((x) => x.dataset.chId === "row " + r.branch);
  const btn = row && row.querySelector('[data-ctl="more"]');
  if (!btn || btn.getAttribute("aria-disabled") === "true") {
    chMenuClose(false);
    return;
  }
  chMenu.btn = btn;
  btn.setAttribute("aria-expanded", "true");
  const items = cameHomeMenuItems(r, { onFlags: () => cameHomeOpenFlags(chSrc(), r), onCopy: cameHomeCopy, onDelete: chDiscard });
  const key = JSON.stringify([r, items]);
  if (chMenu.key !== key) {
    chMenu.key = key;
    const rows = Array.from(chMenu.el.querySelectorAll(".menu-item"));
    const at = rows.indexOf(document.activeElement);
    chMenu.el.replaceChildren(...items.flatMap((it) => (it.icon === "delete" && items.length > 1 ? [kitMenuSep(), chMenuItem(it)] : [chMenuItem(it)])));
    if (at >= 0) (chMenu.el.querySelectorAll(".menu-item")[Math.min(at, items.length - 1)]).focus();
  }
  chMenuPlace();
}

function chMenuItem(it) {
  const b = kitMenuButton(it.label, it.icon, !!it.danger, () => {
    if (it.disabled) return;
    chMenuClose(true);
    it.run();
  });
  if (it.disabled) b.setAttribute("aria-disabled", "true");
  return b;
}

// chMenuPlace: under its button, above it near the window's foot; closed when the button has scrolled out of the list.
function chMenuPlace() {
  if (!chMenu) return;
  const { el, btn } = chMenu;
  const r = btn.getBoundingClientRect(), view = chEl("camehome-body").getBoundingClientRect();
  if (view.height && (r.bottom < view.top || r.top > view.bottom)) { chMenuClose(el.contains(document.activeElement)); return; }
  const w = el.offsetWidth || 180, h = el.offsetHeight || 0;
  let top = (r.bottom || r.top || 0) + 4;
  if (top + h > window.innerHeight - 8) top = Math.max(8, (r.top || 0) - h - 4);
  el.style.top = top + "px";
  el.style.left = Math.max(8, Math.min((r.right || r.left || 0) - w, window.innerWidth - w - 8)) + "px";
}

const chIsBusy = (r) => chNames().some((n) => chBusy.has(n + " " + r.branch));

// chDiscard: delete one branch (camehome.js asks and tells); its row says so while the server works.
function chDiscard(r) {
  if (chIsBusy(r)) return;
  const src = chSrc(), id = src + " " + r.branch;
  return cameHomeDiscard(src, r, (on) => {
    if (on) chBusy.add(id);
    else chBusy.delete(id);
    chPaint();
  }, chNames());
}

// --- the page's own controls -----------------------------------------------------------------------------------

function chSearch(q) {
  chState.q = q;
  if (chEl("camehome-q").value !== q) chEl("camehome-q").value = q;
}

// chFocusCame: the page's control that has the focus is remembered, for when a repaint takes it away. Focus that goes elsewhere (the
// sidebar, a session) is not: a later repaint must not pull it back. The menu, the question and the review were opened from a row and
// give the focus back to it, so going there is not leaving.
function chFocusCame(e) {
  if (chEl(CH_ID).contains(e.target)) chLast = chWhere(chEl("camehome-body"), e.target);
  else if (!(chMenu && chMenu.el.contains(e.target)) && !["ask-modal", "handback-modal"].some((id) => chEl(id) && chEl(id).contains(e.target))) chLast = null;
}

// chFocusLeft: focus that goes nowhere because the user clicked on an empty place is not lost; a removed or disabled control's is.
function chFocusLeft(e) {
  if (!e.relatedTarget && e.target.isConnected && !e.target.disabled) chLast = null;
}

// chWire: the static controls' listeners, once.
function chWire() {
  if (chWired) return;
  chWired = true;
  const dlg = chEl(CH_ID), q = chEl("camehome-q");
  q.addEventListener("input", () => { chMenuClose(false); chSearch(q.value); chPaint(); });
  q.addEventListener("keydown", (e) => {
    // Esc clears a search first; the page closes on the next one.
    if (e.key !== "Escape" || q.value === "") return;
    e.preventDefault();
    chSearch("");
    chPaint();
  });
  const pick = chEl("camehome-repo");
  pick.addEventListener("change", () => chGo(pick.value));
  const bring = chEl("camehome-bring");
  bring.addEventListener("click", () => cameHomeBringHome(chState.profile, bring));
  chEl("camehome-body").addEventListener("scroll", chMenuPlace);
  document.addEventListener("focusin", chFocusCame);
  dlg.addEventListener("focusout", chFocusLeft);
  dlg.addEventListener("close", () => { chLast = null; chState.at = ""; chMenuClose(false); });
  window.addEventListener("resize", () => chMenuClose(false));
  document.addEventListener("click", (e) => {
    if (chMenu && !chMenu.el.contains(e.target) && !chMenu.btn.contains(e.target)) chMenuClose(false);
  }, true);
  // Flags may have been marked reviewed there.
  const review = chEl("handback-modal");
  if (review) review.addEventListener("close", () => { if (chOpen()) { chReadAll(); chCountRead(); } });
}

// --- the count -------------------------------------------------------------------------------------------------

// GET /api/came-home as last read: [{repo, profiles, base, waiting, cut, newest, error}], one per repo. Kept when a read fails.
let chCount = [];
let chCounted = false; // an answer came
let chCounting = null; // the read under way
let chCountStale = false; // something changed since it started
let chCountAt = 0;
let chSeen = null; // session id -> when its returns ended, from the last sessions poll

// chCountRead: read the count again. Callers come in bursts (every session's return, a delete): one read at a time, and one more when
// something changed under it. Resolves when the count is from after the call. Not on a phone, which shows it nowhere.
function chCountRead() {
  if (chPhone()) return Promise.resolve();
  chCountStale = true;
  if (!chCounting) chCounting = chCountRun().finally(() => { chCounting = null; if (chCountStale) return chCountRead(); });
  return chCounting;
}

async function chCountRun() {
  while (chCountStale) {
    chCountStale = false;
    chCountAt = Date.now();
    let d = null;
    try { d = await api("/api/came-home"); } catch (_) { /* what it said stays */ }
    if (!d || !Array.isArray(d.repos)) continue;
    const num = (n) => (typeof n === "number" && n > 0 ? n : 0);
    chCount = d.repos.filter((e) => e && Array.isArray(e.profiles)).map((e) => ({
      profiles: e.profiles.filter((n) => typeof n === "string"), base: cameHomeText(e.base) || "main",
      waiting: num(e.waiting), cut: e.cut === true, newest: num(e.newest), error: cameHomeText(e.error),
    }));
    chCounted = true;
  }
  chCountPaint();
}

// chCountPaint: everywhere the count is shown.
function chCountPaint() {
  if (typeof noticeSet === "function") noticeSet("camehome", chNotice(chCount));
  if (typeof pfvCameLinePaint === "function") pfvCameLinePaint();
  chPaint();
}

// chNotice: the sidebar's row, null when nothing waits. A repo that could not be read is left out: its page says why.
function chNotice(repos) {
  const some = repos.filter((e) => e.waiting > 0 && !e.error);
  const n = some.reduce((sum, e) => sum + e.waiting, 0);
  if (!n) return null;
  const more = some.some((e) => e.cut) ? "+" : "";
  return {
    key: "camehome", tone: "plain", icon: "git-compare", live: "off",
    text: n + more + (n === 1 && !more ? " branch came home" : " branches came home"),
    tip: some.map((e) => e.profiles.join(", ") + ": " + e.waiting + (e.cut ? "+" : "")).join("\n"),
    action: { label: "Review", aria: "Review the branches that came home", run: () => openCameHome() },
  };
}

// chProjectLine: the count as the project page says it, "" before it has been read.
function chProjectLine(name) {
  const e = chEntry(name);
  if (!e) return "";
  if (e.error) return "The branches could not be read";
  if (!e.waiting) return "Nothing waiting";
  const n = e.waiting + (e.cut ? "+" : "");
  return n + (n === "1" ? " branch" : " branches") + " not on " + e.base + " yet";
}

// chOnSessions: from the sessions poll. A return that ended, or a private copy's session that went, may have brought branches home.
// The first poll only records what is there: chStart reads the count itself.
function chOnSessions(sessions) {
  const now = new Map();
  for (const s of Array.isArray(sessions) ? sessions : []) {
    if (!s || !s.clone_of) continue;
    const at = (r) => (r && typeof r.at === "string" ? r.at : "");
    now.set(s.id, at(s.return) + "|" + at(s.clone && s.clone.return));
  }
  const was = chSeen;
  chSeen = now;
  if (!was || chPhone()) return;
  const moved = [...now].some(([id, at]) => at !== (was.get(id) || "|")) || [...was.keys()].some((id) => !now.has(id));
  if (!moved) return;
  chCountRead();
  chReadAll();
}

// chStart: once, at page load. Every 5 minutes while the tab is in front, at once when it comes back after longer than that, and when
// a phone-sized window grows.
function chStart() {
  const due = () => { if (!document.hidden && Date.now() - chCountAt >= CH_COUNT_MS) chCountRead(); };
  chCountRead();
  setInterval(due, CH_COUNT_MS);
  document.addEventListener("visibilitychange", due);
  if (typeof mobileMediaQuery === "function" && window.matchMedia) {
    window.matchMedia(mobileMediaQuery()).addEventListener("change", () => { chMenuClose(false); if (!chPhone()) chCountRead(); });
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { chNotice };
}
