"use strict";

// The desktop half of the New session dialog (spec 5.6): the profile list on the
// left and the "What it gets" box. The decisions are
// spawnpreview.js (pure); the form itself stays app.js's. Picking a profile only
// sets #agent and fires its change event, so every existing per-profile step
// (options, tier, account, replies, workspace) runs as it always did. Profile
// names, workspaces and connection names are server or operator text and go in
// through textContent only.

// What GET /api/credentials said when the dialog opened, or null (never fetched,
// or it failed: the box then simply has no Store row and no window).
let spawnCreds = null;
let spawnCredsSeq = 0;

const SPAWN_NAME_DEFAULT_PLACEHOLDER = "auto: working dir name";

function spawnPanelOn() {
  return typeof drawerDesktop === "function" && drawerDesktop();
}

function spawnPanelEl(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// spawnCurrentTier: the tier the form is on now. Without a box layer every
// session is host, whatever the profile says.
function spawnCurrentTier() {
  if (globalThis.spawnResume) return globalThis.spawnResume.where.runtime;
  if (!boxRuntime) return "host";
  return spawnWhere().runtime === "host" ? "host" : "box";
}

// spawnGateInput: what spawnBoxGate reads, from the page's own state.
function spawnGateInput() {
  return { profile: currentProfile(), metaLoaded, boxRuntime, boxUnavailableReason, boxDaemonReason, boxNextStep, boxInstallUrl, tier: spawnWhere().runtime || "" };
}

// The sentence a blocked submit wrote on the dialog's error line (spawnGateErr), so syncSpawnGate clears it, and only it, once the
// profile or tier on screen is no longer blocked.
let spawnGateErr = "";

// syncSpawnGate: what the dialog says about boxes (#142). #spawn-nobox shows "Boxes are unavailable on this machine: <reason>."
// (red when the profile on screen needs one, quiet otherwise), and Spawn is aria-disabled with the reason as its title while it is
// blocked: still hoverable, as every desktop control that cannot act yet (setDisabledReason); the submit handler refuses it. The
// phone has no block (F4): Spawn waits only when there is no box layer for a profile that needs one, and the reason is written on the
// dialog's error line instead. Returns the gate, for the submit handler.
function syncSpawnGate() {
  let g = spawnPanelOn() ? spawnBoxGate(spawnGateInput()) : spawnPhoneGate(spawnBoxGate(spawnGateInput()));
  if (g.blocked) g = Object.assign({}, g, { cause: "box" }); // which place says it in full (spawnopts.js spawnWhyReveal)
  // A past conversation's own reasons first: no project yet, or one that cannot take it where it ran. On Host it needs no box, whatever
  // the project opens on.
  const rs = globalThis.spawnResume;
  if (rs && rs.where.runtime === "host") g = Object.assign({}, g, { show: false, blocked: false });
  const rsWhy = rs ? spawnResumeBlock() : "";
  if (rsWhy) g = Object.assign({}, g, { blocked: true, noLayer: true, text: rsWhy, cause: "resume", more: "" });
  // The workspace line's own block (app.js): the box tier is picked and the box would refuse the folder (a Mac's VM cannot see it).
  // Not a boxes-unavailable case, so the submit handler need not re-read the daemon: noLayer says so.
  const wsWhy = typeof spawnWsCheckBlock === "function" ? spawnWsCheckBlock() : "";
  // No tier card can be picked (a git folder whose private copy is not available, #371): Start waits, Host is never chosen for
  // the user. Also not a boxes-unavailable case (noLayer).
  const tierWhy = typeof tierBlock === "function" ? tierBlock() : "";
  if (!g.blocked && tierWhy) g = Object.assign({}, g, { blocked: true, noLayer: true, text: tierWhy, cause: "tier" });
  if (!g.blocked && wsWhy) g = Object.assign({}, g, { blocked: true, noLayer: true, text: wsWhy, cause: "folder" });
  // An option that takes a typed value (the Model's "Other...") with an empty or invalid field (app.js optCustomBlock): Start waits for it.
  const optWhy = typeof optCustomBlock === "function" ? optCustomBlock() : "";
  if (!g.blocked && optWhy) g = Object.assign({}, g, { blocked: true, noLayer: true, text: optWhy, cause: "option" });
  // The field that holds Start is inside Change (desktop): it opens, whatever else blocks.
  if (optWhy && spawnPanelOn() && typeof spawnOptsOpen === "function") spawnOptsOpen(true);
  const el = $("spawn-nobox");
  if (el) {
    el.hidden = !g.show;
    el.classList.toggle("err", g.tone === "error");
    const kids = [];
    if (g.show) {
      kids.push(spawnPanelEl("span", "nb-line", g.line));
      if (g.more) kids.push(spawnPanelEl("span", "nb-more", g.more));
      if (g.link) {
        const a = spawnPanelEl("a", "link nb-link", "How to install Docker");
        a.href = g.link;
        a.target = "_blank";
        a.rel = "noopener noreferrer";
        kids.push(a);
      }
    }
    el.replaceChildren(...kids);
  }
  // Not while a spawn is in flight: the submit handler holds the button disabled and puts its label back itself.
  const go = $("spawn").querySelector('button[type="submit"]');
  // The phone gets a real `disabled` (it looks off, no press is taken); the desktop keeps aria-disabled so the reason stays hoverable.
  if (go && !spawnBusy) setDisabledReason(go, g.blocked, g.text, spawnPanelOn());
  if (spawnPanelOn() && typeof paintSpawnWhy === "function") {
    g.short = spawnWhyShort({
      cause: g.cause, noLayer: g.noLayer, text: g.text,
      hostOk: g.cause === "tier" && tierHostState(currentProfile()).ok, line: g.cause === "folder" ? spawnFolderLine() : null, locked: !!rs,
    });
    paintSpawnWhy(g);
  }
  if (typeof paintSpawnOpts === "function") paintSpawnOpts(); // every programmatic change of an option ends here
  if (spawnGateErr && g.text !== spawnGateErr) {
    const err = $("spawn-err");
    if (err && err.textContent === spawnGateErr) setDialogError("spawn-modal", "");
    spawnGateErr = "";
  }
  // The phone: the reason is the dialog's error line, when that is empty or still ours. Another note there is not overwritten.
  if (!spawnPanelOn() && g.blocked) {
    const err = $("spawn-err");
    if (err && (err.textContent === "" || err.textContent === spawnGateErr)) {
      setDialogError("spawn-modal", g.text);
      spawnGateErr = g.text;
    }
  }
  return g;
}

// spawnGateReveal: the phone's gated Spawn is disabled and takes no press, so the reason is shown when the gate engages: the
// error line (the form's first element since #414, above the fields) is scrolled into view, clear of the footer (app.css
// scroll-margin-bottom). Only our own gate text, never another note there; no scroll when it is already on screen.
function spawnGateReveal() {
  if (spawnPanelOn() || !spawnGateErr) return;
  const err = $("spawn-err");
  if (err && err.textContent === spawnGateErr && typeof err.scrollIntoView === "function") err.scrollIntoView({ block: "nearest" });
}

// spawnPlistPick: a click on a profile. The same two steps the Profile seg takes.
function spawnPlistPick(name) {
  const sel = $("agent");
  if (!sel || sel.value === name) return;
  sel.value = name;
  sel.dispatchEvent(new Event("change"));
}

// spawnPlistMove: ArrowDown/Up between the visible rows (a row the filter hid is
// skipped). ArrowUp from the first visible row goes back to the search box.
function spawnPlistMove(btn, dir) {
  const all = Array.from($("spawn-plist").querySelectorAll("button.sp-item:not([hidden])"));
  const i = all.indexOf(btn);
  if (dir < 0 && i <= 0) {
    const s = $("sp-search");
    if (s) s.focus();
    return;
  }
  const next = all[i + dir];
  if (next) next.focus();
}

// spawnPlistFilter hides the rows the search box does not match (the hidden
// attribute, never removal: spawnPlistSelect still finds the selected row, which
// keeps its .sel while filtered out), hides a group heading with no row left under it,
// and shows the muted no-match line. No box (fewer than PLIST_SEARCH_MIN rows) means an
// empty query: every row shows.
function spawnPlistFilter() {
  const host = $("spawn-plist");
  const box = host && host.querySelector("#sp-rows");
  if (!box) return;
  const input = host.querySelector("#sp-search");
  const q = input ? input.value : "";
  let shown = 0;
  const perGroup = {};
  for (const b of box.querySelectorAll("button.sp-item")) {
    // The search reads the touch line and, for a Project, its folder line (a private copy's source used to be in the touch line).
    const touch = b.querySelector(".sp-touch"), folder = b.querySelector(".sp-folder");
    const ok = profileMatches(b.dataset.name, (folder ? folder.textContent + " " : "") + (touch ? touch.textContent : ""), q);
    b.hidden = !ok;
    if (ok) { shown++; perGroup[b.dataset.group] = true; }
  }
  for (const h of box.querySelectorAll(".sp-grp")) h.hidden = !perGroup[h.dataset.group];
  const old = box.querySelector(".sp-nomatch");
  if (old) old.remove();
  if (shown === 0 && q.trim() !== "") box.append(spawnPanelEl("div", "sp-empty sp-nomatch", 'Nothing matches "' + q.trim() + '"'));
}

// spawnPlistResetSearch: a fresh open starts unfiltered.
function spawnPlistResetSearch() {
  const s = $("sp-search");
  if (!s || s.value === "") return;
  s.value = "";
  spawnPlistFilter();
}

// spawnPlistSearchKey: the search box lives outside <form id="spawn">, so it has
// its own keys. Real focus moves (no aria-activedescendant): ArrowDown goes to the
// first visible row, whose own keys take over. Enter picks the first visible match
// and focus stays in the box. Escape with text clears it and stops there, so the
// dialog stays open (a second Escape, on an empty box, closes it as today).
function spawnPlistSearchKey(e) {
  const input = e.currentTarget;
  if (isSubmitHotkey(e, IS_MAC)) {
    e.preventDefault();
    $("spawn").requestSubmit();
    return;
  }
  if (e.isComposing) return;
  if (e.key === "ArrowDown") {
    const first = $("spawn-plist").querySelector("button.sp-item:not([hidden])");
    if (first) { e.preventDefault(); first.focus(); }
  } else if (e.key === "Enter") {
    const first = $("spawn-plist").querySelector("button.sp-item:not([hidden])");
    e.preventDefault();
    // Empty search: Enter is a no-op, so it cannot drop the last-used
    // preselection (and flip boxed -> host by accident).
    if (first && input.value.trim() !== "") spawnPlistPick(first.dataset.name);
  } else if (e.key === "Escape" && input.value !== "") {
    // keydown's default action is what asks the <dialog> to close; stopping it
    // here keeps the dialog (and any document-level Escape handler) out of it.
    e.preventDefault();
    e.stopPropagation();
    input.value = "";
    spawnPlistFilter();
  }
}

function spawnPlistSearchInput() {
  const input = spawnPanelEl("input");
  input.id = "sp-search";
  input.type = "text";
  input.placeholder = "Search";
  input.autocomplete = "off";
  input.spellcheck = false;
  input.setAttribute("aria-label", "Search projects and templates");
  input.setAttribute("aria-controls", "sp-rows");
  input.addEventListener("input", spawnPlistFilter);
  input.addEventListener("keydown", spawnPlistSearchKey);
  return input;
}

// renderSpawnPlist rebuilds the list from profiles[]. Cheap (a handful of rows);
// called when profiles load and when the dialog opens. Layout: the search box (only
// from PLIST_SEARCH_MIN rows up), then #sp-rows: a "Projects" heading and its rows,
// a "Templates" heading and its rows (pfGroups; an empty group has no heading). Once
// the box exists a re-render replaces only the rows, so the box keeps its node, value
// and focus, and the current filter is applied to the new rows.
// For a past conversation the list has its own project alone, as text to read; or, when nobody knows its project, those it may be
// continued in, with the words that ask for one.
function renderSpawnPlist() {
  const host = $("spawn-plist");
  if (!host || !spawnPanelOn()) return;
  const cur = $("agent").value;
  const rs = globalThis.spawnResume;
  const offered = !rs ? profiles : rs.locked ? profiles.filter((p) => p.name === rs.agent) : spawnResumeMayPick(profiles);
  const groups = pfGroups(offered, window.HOME_DIR || "", true);
  const row = (p, group) => {
    const b = spawnPanelEl("button", "sp-item");
    b.type = "button";
    b.dataset.name = p.name;
    b.dataset.group = group;
    b.setAttribute("aria-pressed", p.name === cur ? "true" : "false");
    if (p.name === cur) b.classList.add("sel");
    const touch = spawnPanelEl("span", "sp-touch", profileTouchLine(p, metaLoaded ? boxRuntime : undefined, { noCopy: group === "projects" }));
    const nhLabel = notHomeLine(p.not_home);
    if (nhLabel) {
      const nh = spawnPanelEl("span", "sp-nothome", nhLabel);
      nh.title = notHomeTitle(p.not_home);
      touch.append(" ", nh);
    }
    // A long name ends in an ellipsis (desktop.css), so its whole text is the tooltip (frame M4.1's title attributes).
    const nm = spawnPanelEl("span", "sp-name");
    // The kind icon comes first: a terminal for a shell, the Claude mark for a Claude profile, nothing for any other.
    const kind = profileKind(p);
    if (kind === "shell") nm.append(uiIcon(ICON_LOCKED.shell, { size: 12 }));
    else if (kind === "claude") nm.append(uiIcon(ICON_LOCKED["agent-claude"], { size: 12 }));
    nm.append(p.name);
    nm.title = p.name;
    b.append(nm);
    // A Project's folder is its second line (its private copy's source when it has one, which is why its touch line leaves the copy out).
    if (group === "projects") {
      const fo = spawnPanelEl("span", "sp-folder", shortPath(pfFolder(p)));
      fo.title = pfFolder(p);
      b.append(fo);
    }
    b.append(touch);
    if (rs && rs.locked) {
      b.classList.add("locked");
      b.setAttribute("aria-disabled", "true");
      b.tabIndex = -1;
      return b;
    }
    b.onclick = () => spawnPlistPick(p.name);
    b.onkeydown = (e) => {
      if (e.key === "ArrowDown") { e.preventDefault(); spawnPlistMove(b, 1); }
      else if (e.key === "ArrowUp") { e.preventDefault(); spawnPlistMove(b, -1); }
    };
    return b;
  };
  const kids = [];
  let count = 0;
  for (const [group, label, list] of [["projects", PF_PROJECTS, groups.projects], ["templates", PF_TEMPLATES, groups.templates]]) {
    if (!list.length) continue;
    const h = spawnPanelEl("div", "sp-grp", label);
    h.dataset.group = group;
    kids.push(h, ...list.map((p) => row(p, group)));
    count += list.length;
  }
  if (rs && !(rs.locked && count)) {
    kids.unshift(spawnPanelEl("div", "sp-empty", rs.locked ? rs.agent + " is gone" : count ? SPAWN_RESUME_PICK : "No project here can run it on Host"));
  }
  const wantSearch = count >= PLIST_SEARCH_MIN;
  let box = host.querySelector("#sp-rows");
  if (!box || wantSearch !== !!host.querySelector("#sp-search")) {
    box = spawnPanelEl("div");
    box.id = "sp-rows";
    host.replaceChildren(...(wantSearch ? [spawnPlistSearchInput()] : []), box);
  }
  box.replaceChildren(...kids);
  spawnPlistFilter();
}

// spawnPlistSelect: only the selection moved (a change of #agent).
function spawnPlistSelect() {
  const host = $("spawn-plist");
  if (!host) return;
  const cur = $("agent").value;
  for (const b of host.querySelectorAll("button.sp-item")) {
    const on = b.dataset.name === cur;
    b.classList.toggle("sel", on);
    b.setAttribute("aria-pressed", on ? "true" : "false");
  }
}

// #375, #414: which credential kinds a Host start takes from this machine's own login instead of the project's binding. Until the
// user uses Change on the Host card it is the default (ownLoginDefault, D8, the server's own rule); once a radio under Change is
// picked (touched) the choice is the user's. Either way a Host start sends the list the Host lines show, [] included (R30), so the
// start does what the screen said even when the server's default would now differ (a page older than the server, the detector's
// cache turning over); an absent field stays the server default for API callers. The phone has no Change and sends what it shows.
// Per start: forgotten on a profile change, a runtime change and every open (spawnOwnLoginReset), never stored, never sent for a
// Box. `spawnOwnLogin` is the kinds on this machine's login once touched; `spawnOwnLoginOpen` is whether Change shows its radios.
let spawnOwnLogin = [];
let spawnOwnLoginTouched = false;
let spawnOwnLoginOpen = false;

function spawnOwnLoginReset() {
  spawnOwnLogin = [];
  spawnOwnLoginTouched = false;
  spawnOwnLoginOpen = false;
  spawnOwnLoginDrawn = { desktop: null, phone: null, reach: null };
}

// spawnOwnLoginDrawn: the own-login list each Host surface last drew (C3, R30): `desktop` the Host card's lines (tierpick.js
// renderTierPick), `phone` the phone's lines under the seg (app.js updateTierExplain); null while that surface shows no Host lines.
// A Host start sends this, never a list worked out again at Start: the 30 s /api/meta poll can change this machine's logins while
// the dialog is open, and the list sent must be the one the user read. A poll that changes them redraws the lines
// (spawnOwnLoginsChanged), so the recorded list follows the screen. `reach` is "What it gets" (renderSpawnReach) when it drew the
// choice with no Host lines on screen: an instance with no box layer has no cards or phone lines, and the box is then where the
// own-login choice shows (N1).
let spawnOwnLoginDrawn = { desktop: null, phone: null, reach: null };

// spawnOwnLoginShown: a surface drew its Host lines from `list` (spawnOwnLoginPicked at that draw), or none (null).
function spawnOwnLoginShown(surface, list) {
  spawnOwnLoginDrawn = Object.assign({}, spawnOwnLoginDrawn, { [surface]: Array.isArray(list) ? list.slice() : null });
}

// spawnOwnLoginOnScreen: the list the screen shows for this start, or null: the current surface's Host lines (the desktop card, or
// the phone's lines), else what "What it gets" drew without them.
function spawnOwnLoginOnScreen() {
  const lines = spawnOwnLoginDrawn[spawnPanelOn() ? "desktop" : "phone"];
  if (Array.isArray(lines)) return lines.slice();
  return Array.isArray(spawnOwnLoginDrawn.reach) ? spawnOwnLoginDrawn.reach.slice() : null;
}

// spawnOwnLoginForReach: the own-login list "What it gets" draws, so it and the request never disagree (N1): the list the Host lines
// drew when they are on screen; else spawnOwnLoginPicked, recorded as what the box showed (no box layer: there are no Host lines).
function spawnOwnLoginForReach() {
  if (spawnCurrentTier() !== "host") return [];
  const lines = spawnOwnLoginDrawn[spawnPanelOn() ? "desktop" : "phone"];
  if (Array.isArray(lines)) return lines.slice();
  const own = spawnOwnLoginPicked();
  spawnOwnLoginShown("reach", own);
  return own;
}

// spawnOwnLoginsChanged: applyBoxMeta read other own-login kinds than before. That moves the default (ownLoginDefault) and so the
// untouched Uses line and each group's radio order; what Change offers does not depend on it. While New session is open on Host, the Host lines
// (the desktop card and the phone's lines) and "What it gets" are drawn again from the new answer, so what is sent is what is shown.
function spawnOwnLoginsChanged() {
  const dlg = $("spawn-modal");
  if (!dlg || !dlg.open || spawnCurrentTier() !== "host") return;
  if (typeof renderTierPick === "function") renderTierPick();
  if (typeof updateTierExplain === "function") updateTierExplain();
  renderSpawnReach();
}

// spawnOwnLoginMachine: the kinds this machine has its own login for (/api/meta own_logins, app.js's ownLogins), [] before the
// first answer (and in a page without app.js).
function spawnOwnLoginMachine() {
  return typeof ownLogins !== "undefined" && Array.isArray(ownLogins) ? ownLogins : [];
}

// spawnOwnLoginSet: a radio under Change. The first one makes the choice the user's, starting from what was in effect (the default).
function spawnOwnLoginSet(kind, mine) {
  if (!spawnOwnLoginTouched) spawnOwnLogin = spawnOwnLoginPicked();
  spawnOwnLoginTouched = true;
  spawnOwnLogin = spawnOwnLogin.filter((k) => k !== kind);
  if (mine) spawnOwnLogin.push(kind);
  if (typeof renderTierPick === "function") renderTierPick();
  syncSpawnPreview();
}

// spawnOwnLoginToggle: Change, which shows or hides the radios. Opening alone changes nothing that is sent.
function spawnOwnLoginToggle() {
  spawnOwnLoginOpen = !spawnOwnLoginOpen;
  if (typeof renderTierPick === "function") renderTierPick();
}

// spawnOwnLoginPicked: the kinds the Host start takes from this machine's login, in the wire's fixed order, on the desktop and the
// phone alike, so the Uses line and the reach box say what the start will do: the default until Change was used (always on the
// phone), then the user's pick among the kinds the project binds (offered whether or not this machine's login was detected). [] on Box.
function spawnOwnLoginPicked() {
  if (spawnCurrentTier() !== "host") return [];
  if (!spawnPanelOn() || !spawnOwnLoginTouched) return ownLoginDefault(currentProfile(), spawnOwnLoginMachine());
  const offered = ownLoginChoices(currentProfile()).map((c) => c.kind);
  return ["github", "aws"].filter((k) => offered.includes(k) && spawnOwnLogin.includes(k));
}

// spawnOwnLoginToSend: the request's host_own_login. On Host, on the desktop and the phone alike, the list on screen
// (spawnOwnLoginOnScreen, C3, N1): the Host lines' list, else what "What it gets" drew without them; the default until Change was
// used, then the pick, [] when every kind is on the project's binding (R30). [] too when nothing drew it: a list the screen did not
// show is never sent. null (not sent) on Box.
function spawnOwnLoginToSend() {
  if (spawnCurrentTier() !== "host") return null;
  return spawnOwnLoginOnScreen() || [];
}

// spawnOwnLoginView: what the Host card draws for Change (tierpick.js), null when there is nothing to choose: off the desktop, on
// Box, or the project binds no GitHub or AWS. Each group is one kind, its default first (spec §7: GitHub "your login", AWS the
// binding), each option {mine, text, on}.
function spawnOwnLoginView() {
  if (!spawnPanelOn() || spawnCurrentTier() !== "host") return null;
  const p = currentProfile();
  const choices = ownLoginChoices(p);
  if (!choices.length) return null;
  const dflt = ownLoginDefault(p, spawnOwnLoginMachine());
  const picked = spawnOwnLoginPicked();
  const groups = choices.map((c) => {
    const yours = { mine: true, text: OWN_LOGIN_YOURS, on: picked.includes(c.kind) };
    const project = { mine: false, text: OWN_LOGIN_PROJECT + c.note, on: !picked.includes(c.kind) };
    return { kind: c.kind, label: c.label, opts: dflt.includes(c.kind) ? [yours, project] : [project, yours] };
  });
  return { open: spawnOwnLoginOpen, groups };
}

// The remote MCP servers a Box start would leave out for the project and account on screen (#409): the preview's rows once the
// reply for `key` (project and account) is in, and the server whose Allow for this project... confirm is open. A failed or slow
// read leaves rows null: the box says nothing and Start is never touched. `retried` is the pairs a failed read was asked again for
// since the dialog opened; `seq` numbers the reads, so only the latest one acts on its reply (it only ever grows).
const spawnMCP = { key: "", rows: null, asked: null, retried: [], seq: 0 };

// spawnMCPReset: a fresh open of the dialog forgets the last answer and the open confirm.
function spawnMCPReset() {
  if (typeof spawnLibReset === "function") spawnLibReset(); // the library preview is forgotten with it
  spawnMCP.key = "";
  spawnMCP.rows = null;
  spawnMCP.asked = null;
  spawnMCP.retried = [];
  spawnMCP.seq++; // a read in flight from before the open is void
}

// spawnMCPFetch: ask the server once per project and account (a change of either asks again), and return the rows known now for
// the pair on screen, or null while there are none. Only the latest read acts on its reply: one for a pair no longer on screen, or
// one a later read replaced (A, B, back to A: the first A's late reply is not the second's), is dropped. Its rows redraw the box.
// A failed read (no answer, an error status, not a list) forgets the pair, so the next redraw asks again: once per pair while the
// dialog is open, and the failure itself does not redraw, so a server that keeps failing is not asked in a loop. The reply holds
// hosts only, never a URL.
function spawnMCPFetch(p, account) {
  const key = p.name + "\u0000" + account;
  if (spawnMCP.key === key) return spawnMCP.rows;
  spawnMCP.key = key;
  spawnMCP.rows = null;
  spawnMCP.asked = null;
  const seq = ++spawnMCP.seq;
  (async () => {
    let rows = null;
    try {
      const v = await api("/api/profiles/" + encodeURIComponent(p.name) + "/mcp-left-out" + (account ? "?account=" + encodeURIComponent(account) : ""), { signal: deadlineSignal(5000) });
      if (Array.isArray(v)) rows = v;
    } catch (_) { /* no answer: nothing is said */ }
    if (spawnMCP.seq !== seq || spawnMCP.key !== key) return;
    if (!rows) {
      if (!spawnMCP.retried.includes(key)) {
        spawnMCP.retried.push(key);
        spawnMCP.key = "";
      }
      return;
    }
    spawnMCP.rows = rows;
    renderSpawnReach();
  })();
  return null;
}

// The Library preview of a start: what the project's Library picks add to the session and what they leave out, as
// GET /api/profiles/<name>/library answers. The same once-per-pair read as the MCP preview above: `rows` is the reply, an object
// {mcp, skills, plugins, folders, tools, left_out}, once the reply for `key` is in. A read still unanswered after PENDING_DELAY_MS (pending.js)
// marks its pair `slow`, and only then does the box say the library is being read: most reads answer sooner, and must show nothing. A failed or
// malformed read is asked once more at once, and then `failed` says it could not be read; Start is never touched. `retried` holds the pairs
// asked again, `seq` voids stale replies. A Host start asks with tier=host (#485): its pair is its own, and its rows are marked tier
// "host", so neither tier's answer is ever drawn for the other.
const spawnLib = { key: "", rows: null, failed: false, slow: "", timer: 0, retried: [], seq: 0, closed: false };

// spawnLibReset: a fresh open of the dialog forgets the last answer.
function spawnLibReset() {
  spawnLib.key = "";
  spawnLib.rows = null;
  spawnLib.failed = false;
  spawnLib.slow = "";
  clearTimeout(spawnLib.timer);
  spawnLib.retried = [];
  spawnLib.seq++;
}

// spawnLibHookClose: a dialog that closed wants neither the slow line nor the answer of a read still out, and starts no new one: `closed`
// holds until spawnPanelOpen, since a late redraw (the credentials answering) would else ask again. The dialog's own `open` cannot say
// this: the first read starts before it opens. Hooked once, at the first open.
// The event is queued, so one that runs when the dialog is open again is the old dialog's and is ignored.
let spawnLibCloseHooked = false;
function spawnLibHookClose() {
  const dlg = $("spawn-modal");
  if (spawnLibCloseHooked || !dlg || !dlg.addEventListener) return;
  dlg.addEventListener("close", () => {
    if (dlg.open) return;
    spawnLibReset();
    spawnLib.closed = true;
  });
  spawnLibCloseHooked = true;
}

// spawnLibFetch: the preview known now for the project, account and tier on screen, or null while there is none. The URL and the rules
// are spawnMCPFetch's: one read per pair, the latest read alone acts on its reply, one retry per pair after a failure. The retry does not
// wait for a change in the form: a slow disk or a busy Docker may answer the second time, and the folders would else go unsaid.
function spawnLibFetch(p, account, tier) {
  if (spawnLib.closed) return null;
  const host = tier === "host";
  const key = p.name + "\u0000" + account + (host ? "\u0000host" : "");
  const query = [account ? "account=" + encodeURIComponent(account) : "", host ? "tier=host" : ""].filter(Boolean).join("&");
  if (spawnLib.key === key) return spawnLib.rows;
  spawnLib.key = key;
  spawnLib.rows = null;
  spawnLib.failed = false;
  const seq = ++spawnLib.seq;
  // The mark is the pair's: the quiet retry of a slow read finds it and does not blink the line off. Another pair's read drops it.
  clearTimeout(spawnLib.timer);
  if (spawnLib.slow !== key) {
    spawnLib.slow = "";
    spawnLib.timer = setTimeout(() => {
      if (spawnLib.seq !== seq) return;
      spawnLib.slow = key;
      renderSpawnReach();
    }, PENDING_DELAY_MS);
  }
  // The server gives up on one look at a disk only after 5 s (box.ToolReads), so an answer can take longer than the page's usual 5 s, and a
  // second read with the same limit would be lost the same way. It gets the time of four such looks.
  const limit = spawnLib.retried.includes(key) ? 20000 : 5000;
  (async () => {
    let v = null;
    try {
      v = await api("/api/profiles/" + encodeURIComponent(p.name) + "/library" + (query ? "?" + query : ""), { signal: deadlineSignal(limit) });
    } catch (_) { /* no answer: handled as a malformed one */ }
    if (spawnLib.seq !== seq || spawnLib.key !== key) return;
    clearTimeout(spawnLib.timer);
    const ok = v && typeof v === "object" && !Array.isArray(v) && (Array.isArray(v.mcp) || Array.isArray(v.skills) || Array.isArray(v.left_out));
    if (!ok) {
      if (!spawnLib.retried.includes(key)) {
        spawnLib.retried.push(key);
        spawnLib.key = ""; // the redraw asks again
      } else {
        spawnLib.failed = true;
      }
      renderSpawnReach();
      return;
    }
    spawnLib.rows = { mcp: Array.isArray(v.mcp) ? v.mcp : [], skills: Array.isArray(v.skills) ? v.skills : [], plugins: Array.isArray(v.plugins) ? v.plugins : [], folders: Array.isArray(v.folders) ? v.folders : [], tools: Array.isArray(v.tools) ? v.tools : [], left_out: Array.isArray(v.left_out) ? v.left_out : [], remote: Array.isArray(v.remote) ? v.remote : [],
      // Library slice 2 Part B (Q6): the account's own items its boxes no longer get, {skills, mcp, plugins}; absent for an account the record does not name.
      not_carried: v.not_carried && typeof v.not_carried === "object" ? v.not_carried : null };
    if (host) Object.assign(spawnLib.rows, { tier: "host", skill_calls: v.skill_calls && typeof v.skill_calls === "object" ? v.skill_calls : {} });
    renderSpawnReach();
  })();
  return null;
}

// renderSpawnReach paints the "What it gets" box for what the form
// holds right now: the picked profile, the account and tier on screen, the
// workspace typed. The instance's connections and tokens come from /api/meta
// (awscEntries, stEntries); the elevate window and the store state from
// /api/credentials; the imports row from /api/meta's bundle_imports.
// It is closed to one summary line (reachSummary) and a click opens the rows (spec §7); a row that needs the user opens it by
// default (R16). The user's open or close stays while the dialog is open: the box's data-open remembers it across redraws, and
// opening the dialog clears it. The needs-a-box box is the exception: it is
// the reason Start waits, so it is shown whole under its title.
function renderSpawnReach() {
  const box = $("spawn-reach");
  if (!box) return;
  const cur = currentProfile();
  if (!cur) { box.replaceChildren(); return; }
  // A profile that needs a box when there is none: the host rows below would say "your whole user account" and "not contained"
  // for a session that will not start there (#142).
  const gate = spawnBoxGate(spawnGateInput());
  if (gate.noLayer && gate.blocked) {
    paintReachRows(box, spawnReachNeedsBox(boxUnavailableReason), { title: REACH_TITLE });
    return;
  }
  const acct = !$("spawn-account-row").hidden ? $("spawn-account").value : "";
  const w = spawnWhere(); // clone is the card's: false drops the copy's rows, true adds Work home, absent (the phone) is the profile's
  // The phone's Box on a git folder converts as the desktop's clone card does (tierPhoneConvertNow, R28): the same plan, the same rows.
  const convertNow = (w.clone === true && tierConvertNow()) || tierPhoneConvertNow();
  // R27: Start runs another project than the one in the form (it uses that project's copy, or converts a Template's one project for
  // this repo): its credentials are what the session gets, so the box shows them, a full-access connection in the danger tone.
  const planned = convertNow ? tierPlannedProfile() : null;
  const p = planned ? planned.profile : cur;
  // The private copy Start will make of the repo the check found: only when Start converts (convertNow: the desktop's Box · clone
  // card or the phone's plan) and not onto a used project's own copy. The path is the repo top, not a folder inside it. Never for a linked worktree or a repo at the
  // home folder: no copy is made of those (spawnCopyPossible), so no row promises one. A used project's copy exists: its own rows.
  const copyOf = convertNow && !(planned && planned.used) && spawnCopyPossible() ? shortPath(tierGitRepo(tierGitNow())) : "";
  const cwd = planned && planned.used && p.default_cwd ? p.default_cwd : spawnCwdFor(w); // a used project starts in its copy
  // The phone has no cards: for a git folder its Start is refused and the private-copy dialog makes the copy (app.js spawnNeedsCopy),
  // so its rows are the same copy rows. A project Start uses (R27) has its copy already: its own rows, as on the desktop.
  const used = !!planned && planned.used;
  const phoneRepo = used ? "" : spawnPhoneGitRepo();
  const tier = spawnCurrentTier();
  // #409: a Box start of a project that holds a credential (whatever runtime it is saved with) asks which remote MCP servers it would leave out; Host never does.
  // p is always a saved project: tierPlannedProfile answers only one in the list, so a Start that makes a project asks for the Template it copies.
  const mcpToday = tier !== "host" && accHoldsCredentials(p) ? spawnMCPFetch(p, acct) : null;
  // A Box start also asks which Library entries the project adds and which it leaves out (any project, bound or not); the
  // left-out ones join the MCP row's lines. A Host start asks only for a project that turns an entry on (#485), and says all of it
  // under the Library row.
  const asksLibrary = tier !== "host" || reachHasLibrary(p);
  const library = asksLibrary ? spawnLibFetch(p, acct, tier) : null;
  const mcpRows = tier === "host" ? null : reachLeftOut(mcpToday, library);
  const input = {
    profile: p,
    chosen: acct, // the account on screen names the row; the profile keeps its own pin for what the login rule can know (#384)
    accounts: accountsCache,
    tier,
    mcpRows,
    library,
    libraryState: library || !asksLibrary ? "" : spawnLib.failed ? "failed" : spawnLib.slow && spawnLib.slow === spawnLib.key ? "waiting" : "",
    clone: phoneRepo || used ? true : w.clone,
    copyOf: phoneRepo ? shortPath(phoneRepo) : copyOf,
    cwd: shortPath(cwd),
    cwdFull: cwd,
    meta: { aws_connections: awscEntries, static_tokens: stEntries },
    creds: spawnCreds,
    ownLogin: spawnOwnLoginForReach(), // N1: the list the request sends
    bundleImports,
    desktop: !mobileActive(window.innerWidth), // "starting" on the desktop, the phone's "spawn" otherwise
  };
  const rows = reachRows(input);
  // Closed by default, but open while a row needs the user (R16), unless they closed it: data-open is "1" opened, "0" closed by the
  // user, "" not touched since the dialog opened.
  const open = box.dataset.open === "1" || (box.dataset.open !== "0" && reachNeedsYou(rows));
  paintReachRows(box, rows, {
    summary: { parts: reachSummary(input), open, onToggle: (on) => { box.dataset.open = on ? "1" : "0"; } },
  });
}

// paintReachRows draws reachRows' rows into `box`, replacing what it held: the title (opts.title), or the summary button and a
// body holding the rows (opts.summary = {parts, open, onToggle}: reachSummary's parts; a click shows or hides the body in place and
// tells onToggle, so a focused button is not replaced), then one label/value grid
// (frame M4.1) with a row per key. A value's tooltip is its full text (`full` when the row abbreviates a path);
// a path inside it is its own mono span; an AWS row on a prod connection carries the red PROD tag after its name,
// and its `danger` part (the full-access label) is a red span.
// Every string is server or operator text, so it goes in through textContent only.
function paintReachRows(box, rows, opts) {
  const o = opts || {};
  // The row's danger part (a full-access label) as a red span, the text around it plain.
  const red = (r, s) => {
    const at = typeof r.danger === "string" && r.danger !== "" ? s.indexOf(r.danger) : -1;
    if (at < 0) return [s];
    const before = s.slice(0, at), after = s.slice(at + r.danger.length);
    return [...(before ? [before] : []), spawnPanelEl("span", "c-red", r.danger), ...(after ? [after] : [])];
  };
  const value = (r, cls) => {
    const v = spawnPanelEl("span", cls);
    v.title = r.full || r.v;
    const at = r.path ? r.v.indexOf(r.path) : -1;
    if (r.prod && r.name && r.v.startsWith(r.name)) {
      v.append(r.name, spawnPanelEl("span", "sr-prod", "PROD"), ...red(r, r.v.slice(r.name.length)));
    } else if (r.danger) {
      v.append(...red(r, r.v));
    } else if (at >= 0) {
      const before = r.v.slice(0, at), after = r.v.slice(at + r.path.length);
      v.append(...(before ? [before] : []), spawnPanelEl("span", "sr-path", r.path), ...(after ? [after] : []));
    } else {
      v.textContent = r.v;
    }
    return v;
  };
  // U3: an AWS row's sign-in line, then Sign in when the state needs it (calls spawnSignIn for the row's source profile).
  const signInNodes = (s) => {
    const line = spawnPanelEl("span", "sr-signin" + (s.tone === "warn" ? " tone-warn" : ""), "Sign-in: " + s.text);
    // The Sign in button and its flow are the desktop's (#143): the phone says the state as text only.
    if (!s.needsSignIn || !spawnPanelOn()) return [line];
    const b = spawnPanelEl("button", "btn btn-sm sr-signin-btn", "Sign in");
    b.type = "button";
    b.setAttribute("aria-label", "Sign in to " + s.profile);
    b.disabled = spawnSSOStarting.has(s.profile) || spawnSSOWaiting(s.profile);
    b.onclick = () => spawnSignIn(s.profile);
    return [line, b];
  };
  const signInFlow = (profile) => {
    const state = spawnSSO.get(profile);
    const flow = spawnPanelEl("div", "sr-ssoflow");
    flow.append(...ssoFlowNodes(state, profile, () => spawnSignIn(profile)));
    if (state && state.state === "gone" && state.msg) flow.append(spawnPanelEl("p", "hint", state.msg));
    return flow;
  };
  // #409: the MCP row's lines (accesstab.js), the confirm under the one asked. Opening the editor closes this dialog first.
  const mcpAsk = {
    get asked() { return spawnMCP.asked; },
    set: (name, focus) => {
      spawnMCP.asked = name;
      renderSpawnReach();
      const want = focus && Array.from(box.querySelectorAll("button")).find((b) => b.dataset.acAct === focus.act && (b.dataset.acConn || "") === focus.conn);
      if (want) want.focus();
    },
    beforeOpen: () => closeDialog("spawn-modal"),
  };
  const flowShown = new Set();
  const kids = [];
  if (o.title) kids.push(spawnPanelEl("div", "sr-title", o.title));
  const grid = spawnPanelEl("div", "sr-grid");
  for (const r of rows || []) {
    const row = spawnPanelEl("div", "sr-row");
    if (r.tone) row.classList.add("tone-" + r.tone);
    // The glyph comes from the row's declared id (reachRows), never from its label: a row with no id, or one the map does not
    // know, draws the label alone.
    const k = spawnPanelEl("span", "sr-k");
    const glyph = iconOf(ICON_REACH, r.id);
    if (glyph) {
      k.classList.add("has-ic");
      k.append(uiIcon(glyph, { size: 14 }));
    }
    k.append(r.k);
    const v = r.mcp || r.libLines ? spawnPanelEl("div", "sr-v") : value(r, "sr-v");
    if (r.mcp) v.appendChild(accMCPLines(r.mcp, r.project || "", mcpAsk));
    // R14: the Library row's value, then the skills it left out one line each in the MCP lines' style (no Allow, so no confirm).
    if (r.libLines) {
      if (r.v) v.appendChild(value(r, ""));
      v.appendChild(accMCPLines(r.libLines, "", mcpAsk));
    }
    if (r.signin) v.append(...signInNodes(r.signin));
    row.append(k, v);
    grid.append(row);
    // The flow of a profile signing in is drawn once, under the first row that uses it.
    const p = r.signin && r.signin.profile;
    if (p && spawnPanelOn() && spawnSSO.has(p) && !flowShown.has(p)) {
      flowShown.add(p);
      grid.append(signInFlow(p));
    }
  }
  if (!o.summary) {
    kids.push(grid);
    box.replaceChildren(...kids);
    return;
  }
  // Closed by default: the summary line is a button that shows the rows. A danger part (full access) is a span in the danger tone.
  const sum = o.summary;
  const body = spawnPanelEl("div", "reach-body");
  body.hidden = sum.open !== true;
  body.append(grid);
  const btn = spawnPanelEl("button", "reach-sum");
  btn.type = "button";
  btn.setAttribute("type", "button");
  const chev = spawnPanelEl("span", "reach-chev", sum.open === true ? " \u25be" : " \u25b8");
  const head = [spawnPanelEl("span", "reach-t", REACH_TITLE + (sum.parts.length ? ": " : ""))];
  // A part marked `closed` (N3) is drawn only while the box is closed: it and its separator are one span the toggle hides and shows.
  const closedOnly = [];
  sum.parts.forEach((part, i) => {
    const sep = i > 0 ? [document.createTextNode(" \u00b7 ")] : [];
    const text = part.tone ? spawnPanelEl("span", "tone-" + part.tone, part.t) : document.createTextNode(part.t);
    if (part.closed !== true) { head.push(...sep, text); return; }
    const wrap = spawnPanelEl("span", "reach-closed");
    wrap.append(...sep, text);
    wrap.hidden = sum.open === true;
    closedOnly.push(wrap);
    head.push(wrap);
  });
  btn.append(...head, chev);
  btn.setAttribute("aria-expanded", sum.open === true ? "true" : "false");
  btn.onclick = () => {
    const on = btn.getAttribute("aria-expanded") !== "true";
    btn.setAttribute("aria-expanded", on ? "true" : "false");
    body.hidden = !on;
    for (const w of closedOnly) w.hidden = on;
    chev.textContent = on ? " \u25be" : " \u25b8";
    if (typeof sum.onToggle === "function") sum.onToggle(on);
  };
  box.replaceChildren(btn, body);
}

// syncSpawnPreview: everything the dialog derives from the form. Called
// from the places the form already re-derives itself (profile change, tier or
// workspace change, account change), so it never needs a poll. The reach box is
// the phone's too (#143); the profile list and the name placeholder are the desktop's.
function syncSpawnPreview() {
  syncSpawnGate();
  syncSpawnCopyLine();
  renderSpawnReach();
  const nm = $("sess-name");
  if (!spawnPanelOn()) {
    if (nm && nm.placeholder !== SPAWN_NAME_DEFAULT_PLACEHOLDER) nm.placeholder = SPAWN_NAME_DEFAULT_PLACEHOLDER;
    return;
  }
  spawnPlistSelect();
  if (nm) nm.placeholder = spawnNamePlaceholder(getCwd());
}

// syncSpawnCopyLine: "Private copy of ~/x" under the workspace field when the
// picked profile is a private copy; hidden otherwise. Runs before the
// spawnPanelOn() early return so the phone layout gets it too. textContent only.
function syncSpawnCopyLine() {
  const el = $("spawn-copy-line");
  if (!el) return;
  const p = currentProfile() || {};
  const line = wmCopyLine(p.clone_of || "", window.HOME_DIR);
  // The suffix is workHomeSuffix's alone; no profile means no line at all.
  const text = line ? line + workHomeSuffix(p, !!(p.clone_of && p.github_write)) : "";
  // Box · in place edits the repo itself, not a private copy: on the desktop the line has nothing to say. The phone's is as it was.
  const inPlace = drawerDesktop() && spawnWhere().clone === false;
  el.textContent = inPlace ? "" : text;
  el.hidden = inPlace || text === "";
}

// U3: the sign-in flows started from the reach box. spawnSSO maps a source profile to the state ssoPanelNodes and
// ssoFlowNodes draw ({ st }, { state: "cmd", command } or { state: "gone", msg }); spawnSSOStarting holds the
// profiles whose start request is out. spawnSSOGen counts dialog opens and closes: a watch or a start belongs to the
// generation it began in, so one from a dialog that was closed, or closed and reopened inside a single poll tick,
// never writes into the next one. spawnSSOTimers holds each live watch's interval so a close can clear it.
const spawnSSO = new Map();
const spawnSSOStarting = new Set();
const spawnSSOTimers = new Set();
let spawnSSOGen = 0;
let spawnSSOCloseHooked = false;

// spawnSSOReset: forget every flow and stop every watch. The generation moves on, so a poll still in flight when
// this runs finds its watch not alive and never calls back.
function spawnSSOReset() {
  spawnSSOGen++;
  spawnSSO.clear();
  spawnSSOStarting.clear();
  for (const id of spawnSSOTimers) clearInterval(id);
  spawnSSOTimers.clear();
}

// spawnSSOWaiting: a sign-in for the profile has begun and is still in progress (its watch is running). A finished
// one ("ok", "failed"), a host command and a gone flow are not: Sign in or Try again may start another.
function spawnSSOWaiting(profile) {
  const f = spawnSSO.get(profile);
  return !!(f && f.st && f.st.state !== "ok" && f.st.state !== "failed");
}

// spawnSignIn: start the device sign-in for a source profile, the same one the Credentials screen starts, and keep
// its progress in spawnSSO. Ignored while a start for that profile is out or its sign-in is still waiting. When the sign-in ends "ok" the flow is
// dropped and the credentials are read again, so the row says "signed in until ..." from the host's own cache.
async function spawnSignIn(profile) {
  if (!spawnPanelOn()) return; // sign-in controls are the desktop's: no start, no watch on the phone
  if (spawnSSOStarting.has(profile) || spawnSSOWaiting(profile)) return;
  if (!spawnSSOCloseHooked) {
    const dlg = $("spawn-modal");
    if (dlg && dlg.addEventListener) {
      dlg.addEventListener("close", spawnSSOReset);
      spawnSSOCloseHooked = true;
    }
  }
  const gen = spawnSSOGen;
  spawnSSOStarting.add(profile);
  renderSpawnReach();
  const r = await ssoSourceStart(profile);
  if (gen !== spawnSSOGen) return;
  spawnSSOStarting.delete(profile);
  if (r.error) {
    spawnSSO.set(profile, { state: "gone", msg: awsErrText(r.error) });
  } else {
    spawnSSO.set(profile, r);
    if (r.st) {
      const id = ssoSourceWatch(profile, {
        alive: () => gen === spawnSSOGen,
        onState: (v) => { spawnSSO.set(profile, v); renderSpawnReach(); },
        // Repaint now: if the re-read fails, the stale "Signed in as" card must not stay.
        onEnd: (s) => { if (s === "ok") { spawnSSO.delete(profile); renderSpawnReach(); spawnCredsRefetch(); } },
        onStop: (t) => spawnSSOTimers.delete(t),
      });
      spawnSSOTimers.add(id);
    }
  }
  renderSpawnReach();
}

// spawnPanelOpen: the dialog is about to show. Build the list, paint the box from
// what is known, then fetch the credential state (store lock, elevate windows)
// and repaint. A failed or stale read leaves the box as it was: never throws.
function spawnPanelOpen() {
  spawnSSOReset();
  spawnLibHookClose();
  spawnLib.closed = false;
  const reach = $("spawn-reach");
  if (reach) reach.dataset.open = ""; // "What it gets" forgets the last toggle on every open: closed, unless a row needs you (reachNeedsYou)
  syncSpawnPreview();
  spawnCredsRefetch(); // the phone's reach box has a Store row too
  if (!spawnPanelOn()) return;
  renderSpawnPlist();
}

async function spawnCredsRefetch() {
  const seq = ++spawnCredsSeq;
  let got = null;
  try {
    const v = await api("/api/credentials", { signal: deadlineSignal(5000) });
    if (v && typeof v === "object") got = v;
  } catch (_) { /* no creds answer: no Store row, no window */ }
  if (seq !== spawnCredsSeq) return;
  spawnCreds = got;
  syncSpawnPreview();
}
