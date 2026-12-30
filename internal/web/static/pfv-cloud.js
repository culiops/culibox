"use strict";

// The project page's Access editor (#414 spec §8): today's Cloud and tokens, Also reachable and Network editors in one block (spec
// 5.3, 5.5, 5.6). Each grant is a row with Remove at its right: the removal is pending until Save (the row stays, struck through,
// with Undo, so a mistake is one click). A folder, a domain or a GitHub owner that is being added is an input row. What a save
// writes is profileedit.js's (pfvMergeBlock "access", of its cloud, reachable and network parts); this file draws the rows from the
// same sections the read view is made of (profileview.js pfvDetailView, so no wording of a row is invented here), keeps what the
// user has typed and says what the client refuses before the PUT. The editor registers with profilepage.js (pfvRegisterEditor), so
// it loads after it.
//
// Values (rec.values), one flat record of the three parts:
//   cloud part      aws: [{name}], tokens: [{name}], gh: [{was, owner, pick, repos}], perms: levels, legacy: {} | null
//                   A row that is pending removal has removed: true; one that was only just added has fresh: true (its
//                   Remove deletes it, there is nothing to undo). gh.pick is "app:<name>" or "token:<entry>"; perms are
//                   ghPermLevels' (off / read / write per permission); legacy is the old-style AWS setting, taken away
//                   or converted, never edited. also: {perms} | null, what only apps may read on GitHub: taken away, never edited.
//   reachable part  folders: [{path}], domains: [{host}], the same removed / fresh flags
//   network part    egress_open: bool
//
// The seams (spec 5.7): pfvOpenPicker(blockId) opens the "+ Add" picker of an open block and pfvClosePicker(blockId?) closes
// it, giving focus back to the link; pfvAddRow(blockId, what) puts a pending row in, what being {kind: "folder" | "domain" |
// "github"} for an input row ({kind: "github", login: "app:<name>" | "token:<name>"} signs the new owner in with that login) or
// {kind: "aws" | "token", name} for a name the instance defines. The picker's "New ..." items
// call pfvOpenDrawer(kind, blockId), kind "aws" | "github" | "token", when the page has that (the Credentials drawer, profilepage.js;
// what it creates comes back through pfvAddRow). pfvConvertAws is
// the old-style AWS row's "Move to a saved connection" (today's convert).
//
// Every top-level name here starts with pfc/PFC_, except the seams above (the page scripts share one scope).
// Classic script: profilepage.js's helpers (pfvMk, pfvReg, pfvFieldBox, pfvChanged, pfvDrawRow, ...), profileform.js's
// GitHub rules and the credential lists of app.js are globals read at call time.

const PFC_FOLDER_HINT = "Read only. List a folder rather than a single file.";
// A website (egress_allow) is a host a box that holds a credential binding may reach; "Allow any public website" opens every public
// host on 443 instead (docs/CONFIG.md, egress_allow and egress_open). With no binding a box already reaches any public host, so a
// website does nothing: the same rule as the save warning (config.go AgentConfig.EgressWarning, pfcBound). The row's one help line is
// an example (spec §6: "Websites"); the HTTPS-only, no-IP rule is the field's title (F12), and the server's refusal says it too.
const PFC_DOMAIN_FORM = "HTTPS only. IP addresses are not accepted.";
const PFC_DOMAIN_HINT = "A website, e.g. api.example.com or *.example.com.";
const PFC_DOMAIN_NO_EFFECT = PFV_DOMAIN_NO_EFFECT;
const PFC_DOMAIN_NEEDS_BOX = PFV_DOMAIN_NEEDS_BOX;
// The Access block in edit with no grant at all (draft, #414). Tier-neutral (D2): it claims no limit, since a Host session runs as
// you, with this machine's own logins (F9, Task 16 defect 2).
const PFC_ACCESS_EMPTY = "No access added yet.";
const PFC_DOMAIN_PICK = "A hostname or *.example.com, over HTTPS";
// The patterns are box/contextpaths.go SecretFilePatterns (the ones the server warns on), the common ones in short form.
const PFC_FOLDER_PICK = "Read only, at the same path inside the box. Never list a folder holding secrets: files named like .env*, *.pem, *.key, id_*, credentials*, *.tfstate, *.tfvars, kubeconfig and similar.";
// config/github.go: the permission set shapes the minted App token (broker/github.go passes it to Mint); a token owner's
// credential is used as it is, so the set does nothing for it (the old form's note says the same).
const PFC_PAT_NOTE = "A personal access token is not narrowed by CuliBox: it reaches whatever the token allows.";
const PFC_NO_OWNER = "Name the GitHub org or user.";
const PFC_NO_REPOS = "List at least one repository.";
const PFC_NO_LOGIN = "Pick a GitHub App or token to sign in with.";
const PFC_NO_LOGINS = "No GitHub App or token is defined yet.";
const PFC_MOVE = "Move to a saved connection";
// Access of a project that opens on Host and holds credentials: what Host means for them, and the one click to the tier that limits them.
// The phone form says the same line (index.html #pf-host-creds).
const PFC_HOST_CREDS_LINE = "This project opens on Host. There its credentials are the default, not a limit: any program running as you can get them.";
const PFC_OPEN_ON_BOX = "Open on Box instead";
const PFC_OPEN_ON_BOX_WAIT = "Save or discard the open block first";

const pfcNames = (l) => (Array.isArray(l) ? l.filter((x) => typeof x === "string" && x !== "") : []);
const pfcLive = (l) => l.filter((e) => e.removed !== true);

// pfcRowOf: the read model's row for a grant, so an edited row has the read view's own words.
function pfcRowOf(rows, kind, name) {
  return rows.find((r) => r.kind === kind && r.name === name) || { kind, name, sub: "", scope: "", tag: "", missing: false };
}

// pfcRows: the rows of section `id` ("cloud", "reachable") as the read view words them, over the profile as the form holds it now: `over` names
// what the form has in place of the stored lists (a row that is pending removal is still listed); `logins` the login each
// stored GitHub owner is signed in with in the form, so a row stops saying its App is gone once it is pointed at one that is not.
function pfcRows(id, over, logins) {
  const rv = pfvDetailView(Object.assign({}, pfvInputs(), { view: Object.assign({}, pfvState.view, over) }, logins ? { githubLogins: logins } : {}));
  const b = rv.blocks.find((x) => x.id === id);
  return b ? b.rows : [];
}

// pfcCounted: the list the server counted a refusal's [i] in (the field is its name: "aws_connections", "tokens", "context_paths",
// "egress_allow"). A block that was part of the failing save sent the list its merge builds (`built`); one that was not (a repair
// block, or one open and clean) had the stored list sent as it is, whatever order the store keeps it in. rec.sent says which.
function pfcCounted(rec, c, field, built) {
  return rec.sent === true ? built : Array.isArray(c.doc[field]) ? c.doc[field] : [];
}

function pfcRmButton(rec, what, key, removed, toggle) {
  const b = pfvMk("button", "pfv-rmbtn", removed ? "Undo" : "Remove");
  b.type = "button";
  b.setAttribute("aria-label", (removed ? "Undo removing " : "Remove ") + what);
  b.onclick = toggle;
  return pfvReg(rec, key, b);
}

// pfcToggle: Remove, or Undo, on a row. A row that was only just added goes outright. Its refusals were about
// positions in the list that has just changed, so they go too.
function pfcToggle(rec, list, e) {
  if (e.fresh === true) list.splice(list.indexOf(e), 1);
  else e.removed = e.removed !== true;
  rec.ferrs = [];
  pfvChanged(rec, "");
}

// pfcRowNode: a read view row with its Remove (Undo) at the right. o: {removed, key, toggle, err, off, line} (off, line: pfvDrawRow's).
function pfcRowNode(rec, r, o) {
  const rm = pfcRmButton(rec, pfvKindWord(r.kind) + " " + r.name, o.key, o.removed, o.toggle);
  // A refusal that names a stored row has no input to sit under: the Remove beside it is what answers it (a folder that is gone is
  // removed or replaced), so that is what reads it and what takes focus.
  const row = pfvDrawRow(r, rec.known, o.err || "", { edit: true, block: rec.id, bad: (words) => pfvBad(rec, rm, words, true), off: o.off, needsBox: o.needsBox, line: o.line });
  if (o.removed) row.classList.add("pfv-removed");
  row.append(rm);
  return row;
}

// pfcInputRow: a row that is one input: a folder or a domain being added. The kind column is its visible label. o.off: the row
// has no effect as things stand (drawn dimmed, .pfv-off; the input stays usable). o.vm: a pfcVMLine, the line under a folder the box
// VM cannot see: it is asked again 400 ms after the text last changed.
function pfcInputRow(rec, o) {
  const row = pfvMk("div", o.off === true ? "pfv-row pfv-off" : "pfv-row");
  row.append(pfvMk("span", "pfv-k", o.kind));
  const input = pfvTextCtl(rec, o.key, o.entry[o.prop], true, (val) => { o.entry[o.prop] = val; box.clear(); if (o.vm) o.vm.set(val, VMRP_DEBOUNCE_MS); pfcHostCredsPaint(rec); pfvPaint(); }, () => {});
  input.setAttribute("placeholder", o.placeholder);
  if (o.title) input.setAttribute("title", o.title);
  const box = pfvFieldBox(rec, o.errKey, o.label, input, [o.hint]);
  box.children[0].classList.add("pfv-sr");
  if (o.vm) box.append(o.vm.host);
  row.append(box, pfcRmButton(rec, o.label, o.rmKey, false, o.toggle));
  return row;
}

// --- the "+ Add" picker (spec 5.7; the mockup's `picker` state) -------------------------------------------------------------

// A popover under the "+ Add" link. What it offers is data: groups [{title, kind, note, items}], an item being {title, kind, sub, tag,
// added, add, create, act, key}: a group's `kind` (aws, github, token: ICON_RESOURCE's) is the glyph its heading draws, an item's `kind` (folder,
// domain) the glyph it draws when it has no heading to say it; none declared, none drawn; `add` is what pfvAddRow is given, `create` the kind of thing a "New ..." item makes (pfvOpenDrawer's),
// `act` a function run after the popover has closed (the Advanced block's "+ Add secret" menu: its items go to other blocks; `key`
// names the item), `added` that the profile holds it already (drawn, disabled, "Added"). A group with no title is drawn without a heading. The popover is
// open while rec.ui.picker is true: that is what draws it and what pfvState.picker and the Esc layering read.
const PFC_PICK_READ = "Read only";
const PFC_PICK_AWS_WRITE = "Read only; write after a granted window";
const PFC_PICK_GH_APP = "Through the GitHub App: 1-hour tokens, read only unless you change it";
const PFC_PICK_TOKENS = "Tokens are long-lived, and the agent can read them while it runs.";
const PFC_PICK_LEGACY = "Move the old-style AWS setting to a saved connection, or remove it, before adding connections.";
const PFC_PICK_NONE = "Nothing matches.";

// pfcPickOption: one option, a kit menu row (.menu-item): its name (with the PROD / production tag) and the line under it in
// one .menu-text, and on one that is added already the word at its right. Added ones are not buttons that do anything: a
// disabled button, no handler.
function pfcPickOption(rec, it) {
  const b = pfvMk("button", "menu-item pfv-opt" + (it.create ? " pfv-create" : ""));
  b.type = "button";
  const t = pfvMk("span", "pfv-opt-t");
  // An item draws a glyph only when it declares a kind of its own (the Also reachable picker, whose two items are the kinds and which
  // has no heading to say it); in a group with a heading the heading carries the kind (pfcPicker), so an option draws none.
  const kg = iconOf(ICON_RESOURCE, it.kind);
  if (kg) t.append(uiIcon(kg, { size: 14 }));
  t.append(it.title);
  if (it.tag) t.append(" ", pfvMk("span", "pfv-tag", it.tag));
  const text = pfvMk("span", "menu-text");
  text.append(t);
  if (it.sub) {
    const s = pfvMk("span", "pfv-opt-s");
    // it.danger: the part of the line drawn red (a full-access label), the text around it plain.
    const at = typeof it.danger === "string" && it.danger !== "" ? it.sub.indexOf(it.danger) : -1;
    if (at < 0) s.append(it.sub);
    else {
      const before = it.sub.slice(0, at), after = it.sub.slice(at + it.danger.length);
      s.append(...(before ? [before] : []), pfvMk("span", "c-red", it.danger), ...(after ? [after] : []));
    }
    text.append(s);
  }
  b.append(text);
  if (it.added === true) {
    b.disabled = true;
    b.append(pfvMk("span", "pfv-opt-r", "Added"));
    return b;
  }
  if (typeof it.act === "function") {
    b.onclick = () => { pfcPickClose(rec); it.act(); };
    return pfvReg(rec, "pick:act:" + it.key, b);
  }
  b.onclick = it.create ? () => pfcPickCreate(rec, it.create) : () => pfvAddRow(rec.id, it.add);
  return pfvReg(rec, "pick:" + (it.create ? "new:" + it.create : it.add.kind + (it.add.name ? ":" + it.add.name : "")), b);
}

// pfcPickCreate: a "New ..." item opens the Credentials drawer for that kind (pfvOpenDrawer), which takes over from the picker.
// A drawer that cannot open (false) leaves the choice as it was: the item does nothing. It is read off globalThis, the way the page
// reads what another script may not have defined (a top-level function there is a property of it), so scripts/lint.sh does not take
// it for a name nobody defines.
function pfcPickCreate(rec, kind) {
  if (typeof globalThis.pfvOpenDrawer !== "function") return;
  const entry = rec.ui.tokenEntry;
  pfcPickClose(rec);
  if (globalThis.pfvOpenDrawer(kind, rec.id) === false) {
    pfvOpenPicker(rec.id);
    rec.ui.tokenEntry = entry;
  }
}

// pfcPickEnd: the picker is not asked for any more: what was typed in its filter and the height it was pinned at go with it.
function pfcPickEnd(rec) {
  rec.ui.picker = false;
  rec.ui.pickQuery = "";
  rec.ui.pickMin = 0;
}

// pfcPickClose: the picker goes without focus being given to anything: the one that closes it by Esc or a pick says where focus goes.
function pfcPickClose(rec) {
  pfcPickEnd(rec);
  pfvRedrawForm(rec);
}

// pfcPickPin: the list may not get shorter than `px`. The popover hangs off the link and, when its block is the last on the page,
// it is what holds the page's scroll height: options that the filter hides would shorten it, the page would scroll back under the
// user's hands and the filter and the link would move down while it is typed in. The height is a custom property (desktop.css
// takes the smaller of it and the room there is), so it also survives the form being drawn again.
function pfcPickPin(rec, list) {
  if (rec.ui.pickMin > 0) list.style.setProperty("--pfv-pick-min", rec.ui.pickMin + "px");
}

// pfcPickTabbed: a Tab (or Shift+Tab) in the popover has been given to the browser; once focus has moved, a popover that focus is
// not in any more closes, so it does not stay open over the block's footer and Save. Focus is where the user tabbed: the form is
// drawn again with focus kept on that control (pfvRedrawForm), and nothing is given back to the link.
function pfcPickTabbed(rec) {
  setTimeout(() => {
    const pk = rec.ui.pickNodes;
    if (rec.ui.picker !== true || !pk || pk.pop.contains(document.activeElement)) return;
    pfcPickClose(rec);
  }, 0);
}

// pfcPicker: the popover. spec: {label, filter, groups}; filter is the filter's name (and placeholder), "" for none. Typing in
// the filter narrows the options in place (by name and by the line under it), hides a group with nothing left and says when
// nothing matches; what was typed is kept on rec.ui, so drawing the form again does not lose it.
function pfcPicker(rec, spec) {
  const pop = pfvMk("div", "pfv-pick menu");
  pop.setAttribute("role", "dialog");
  pop.setAttribute("aria-label", spec.label);
  let first = null;
  let find = null;
  if (spec.filter) {
    find = pfvMk("input", "pfv-ctl pfv-pick-find");
    find.type = "search";
    find.setAttribute("placeholder", spec.filter);
    find.setAttribute("aria-label", spec.filter);
    find.setAttribute("autocomplete", "off");
    find.setAttribute("spellcheck", "false");
    pfvReg(rec, "pick:filter", find);
    pop.append(find);
    first = find;
  }
  // The options scroll inside the popover (the filter stays put above them): an instance can define far more than a screen holds.
  const list = pfvMk("div", "pfv-pick-list");
  pfcPickPin(rec, list);
  pop.append(list);
  const groups = [];
  for (const g of spec.groups) {
    const node = pfvMk("div", "pfv-pick-grp");
    // A div, not a p: the page zeroes the padding of every p (desktop.css, `#pfv :is(h2, h3, h4, p, dl, dd)`), and the kit label's
    // own padding is what lines the heading up with the rows.
    // The heading draws the glyph of the group's declared kind (a group with none, or a kind the map has not, draws the words alone).
    if (g.title) {
      const head = pfvMk("div", "menu-label grp-label");
      const gg = iconOf(ICON_RESOURCE, g.kind);
      if (gg) head.append(uiIcon(gg, { size: 12 }));
      head.append(g.title);
      node.append(head);
    }
    if (g.note) node.append(pfvMk("p", "pfv-pick-note", g.note));
    const mine = [];
    for (const it of g.items) {
      const b = pfcPickOption(rec, it);
      node.append(b);
      mine.push({ node: b, hay: (it.title + " " + (it.sub || "")).toLowerCase() });
      first = first || (b.disabled === true ? null : b);
    }
    groups.push({ node, opts: mine });
    list.append(node);
  }
  const none = pfvMk("p", "pfv-pick-none", PFC_PICK_NONE);
  none.hidden = true;
  list.append(none);
  const narrow = (q) => {
    const w = q.trim().toLowerCase();
    let any = false;
    for (const g of groups) {
      let n = 0;
      for (const o of g.opts) {
        o.node.hidden = w !== "" && !o.hay.includes(w);
        if (!o.node.hidden) n++;
      }
      g.node.hidden = w !== "" && n === 0;
      any = any || n > 0;
    }
    none.hidden = w === "" || any;
  };
  if (find) {
    find.value = typeof rec.ui.pickQuery === "string" ? rec.ui.pickQuery : "";
    find.oninput = () => { rec.ui.pickQuery = find.value; narrow(find.value); };
    narrow(find.value);
  }
  pop.addEventListener("keydown", (ev) => { if (ev.key === "Tab") pfcPickTabbed(rec); });
  return { node: pop, first, list };
}

// pfvOpenPicker: the "+ Add" picker of an open block, with focus in it (the filter, else the first option) and the popover in
// view. false if the block is not open.
function pfvOpenPicker(blockId) {
  const rec = pfvState.edits[blockId];
  if (!rec) return false;
  pfcPickEnd(rec);
  // A Library entry's "Add access" sets this after it opens the picker; any other opening is not for an entry.
  rec.ui.tokenEntry = null;
  rec.ui.picker = true;
  pfvRedrawForm(rec);
  const pk = rec.ui.pickNodes;
  if (pk && pk.list.offsetHeight > 0) {
    rec.ui.pickMin = pk.list.offsetHeight;
    pfcPickPin(rec, pk.list);
  }
  if (pk && typeof pk.pop.scrollIntoView === "function") pk.pop.scrollIntoView({ block: "nearest" });
  pfvFocusBlock(blockId);
  return true;
}

// pfvClosePicker: close the open picker (of block `blockId`, else of every open block) and give focus back to the link that
// opened it. false when none was open.
function pfvClosePicker(blockId) {
  const open = Object.values(pfvState.edits).filter((r) => r.ui && r.ui.picker === true && (blockId === undefined || r.id === blockId));
  for (const rec of open) pfcPickClose(rec);
  const add = open.length ? open[0].fields.add : null;
  if (add && typeof add.focus === "function") add.focus();
  return open.length > 0;
}

// A click anywhere outside an open picker closes it, and focus stays wherever the click put it (a field, another link). In the
// capture phase, so it runs before the clicked control's own handler: that handler may draw the form again, and a node the form
// has dropped is inside nothing. The link has its own toggle, so a click on it is not "outside".
if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
  document.addEventListener("click", (ev) => {
    for (const rec of Object.values(pfvState.edits)) {
      const wrap = rec.ui && rec.ui.pickNodes ? rec.ui.pickNodes.wrap : null;
      if (rec.ui && rec.ui.picker === true && !(wrap && wrap.contains(ev.target))) pfcPickClose(rec);
    }
  }, true);
}

// pfvAddRow: a pending row in an open block. true when it added one (or brought a removed row back).
function pfvAddRow(blockId, what) {
  const rec = pfvState.edits[blockId];
  const ed = PFV_EDITORS[blockId];
  if (!rec || !rec.values || !ed || typeof ed.add !== "function") return false;
  const key = ed.add(rec, what || {});
  if (!key) return false;
  pfcPickEnd(rec);
  rec.ferrs = [];
  pfvChanged(rec, "");
  const el = rec.fields[key];
  if (el && typeof el.focus === "function") el.focus();
  return true;
}

// pfcFoot: what ends the form of a block of rows: the empty line and the "+ Add" link, which carries the picker while it is asked
// for. pick() is the picker's spec, asked for only while it is open. empty: the sentence of a list with no row.
function pfcFoot(rec, list, pick, empty) {
  const out = [list];
  if (list.children.length === 0) out.push(pfvMk("p", "pfv-empty", empty));
  const wrap = pfvMk("div", "pfv-addwrap");
  const add = pfvDrawLink(rec.block.add || "+ Add", "pfv-add");
  add.setAttribute("aria-expanded", rec.ui.picker === true ? "true" : "false");
  add.setAttribute("aria-haspopup", "dialog");
  add.onclick = () => {
    if (rec.ui.picker !== true) { pfvOpenPicker(rec.id); return; }
    pfvClosePicker(rec.id);
  };
  pfvReg(rec, "add", add);
  wrap.append(add);
  rec.ui.pickNodes = null;
  if (rec.ui.picker === true) {
    const pk = pfcPicker(rec, pick());
    wrap.append(pk.node);
    rec.ui.pickNodes = { wrap, pop: pk.node, list: pk.list };
    if (pk.first) rec.first = pk.first;
  }
  out.push(wrap);
  return out;
}

// --- Cloud and tokens ---------------------------------------------------------------------------------------------------

const pfcRepos = (g) => String(g.repos || "").split(/[\s,]+/).filter(Boolean);
// The owner rows a save sends (ghBindingFromForm drops one with no owner and no repository), in the order the server names them.
const pfcLiveGh = (v) => v.gh.filter((g) => g.removed !== true && (String(g.owner).trim() !== "" || pfcRepos(g).length > 0));

function pfcCloudValues(c) {
  const d = c.doc;
  const gh = d.github && typeof d.github === "object" ? d.github : null;
  const owners = gh && Array.isArray(gh.owners) ? gh.owners.filter((o) => o && typeof o === "object") : [];
  return {
    aws: pfcNames(d.aws_connections).map((name) => ({ name })),
    tokens: pfcNames(d.tokens).map((name) => ({ name })),
    gh: owners.map((o) => ({
      was: String(o.owner || ""), owner: String(o.owner || ""), pick: o.token ? "token:" + o.token : o.app ? "app:" + o.app : "", repos: pfcNames(o.repos).join(", "),
    })),
    perms: ghPermLevels(gh),
    also: gh && gh.app_permissions && typeof gh.app_permissions === "object" && Object.keys(gh.app_permissions).length ? { perms: gh.app_permissions } : null,
    legacy: d.aws && typeof d.aws === "object" ? {} : null,
  };
}

// pfcBinding: the binding the rows make (ghBindingFromForm's), or null when none is left. A token owner carries no app.
function pfcBinding(v) {
  const owners = pfcLiveGh(v).map((g) => ({
    owner: g.owner, app: g.pick.startsWith("app:") ? g.pick.slice(4) : "", token: g.pick.startsWith("token:") ? g.pick.slice(6) : "", repos: g.repos,
  }));
  const gone = !!v.also && v.also.removed === true;
  const out = ghBindingFromForm({ owners, permissions: v.perms, app_permissions: v.also && !gone ? v.also.perms : undefined }) || null;
  // null: taken away. The merge puts back what a form does not name.
  if (out && gone) out.app_permissions = null;
  return out;
}

function pfcCloudMerge(rec) {
  const v = rec.values;
  const out = { aws_connections: pfcLive(v.aws).map((e) => e.name), tokens: pfcLive(v.tokens).map((e) => e.name), github: pfcBinding(v) };
  // The old-style setting is not edited: it goes back as stored, or is taken away.
  if (v.legacy && v.legacy.removed === true) out.aws = null;
  return out;
}

// pfcCheck: what the client refuses before the PUT: an owner row that cannot be a binding. {field, text} or null.
function pfcCloudCheck(rec) {
  const live = pfcLiveGh(rec.values);
  for (let i = 0; i < live.length; i++) {
    const g = live[i];
    const at = "github.owners[" + i + "]";
    if (String(g.owner).trim() === "") return { field: at + ".owner", text: PFC_NO_OWNER };
    if (pfcRepos(g).length === 0) return { field: at + ".repos", text: PFC_NO_REPOS };
    if (g.pick === "") return { field: at + ".app", text: PFC_NO_LOGIN };
  }
  return null;
}

// pfcLogins: what an owner can sign in with: the instance's GitHub Apps and its GitHub token entries. A stored login the
// lists no longer have stays selectable, so opening and saving never re-points it quietly; the server then names it.
function pfcLogins(pick) {
  const apps = (typeof ghApps !== "undefined" && Array.isArray(ghApps) ? ghApps : []).filter((n) => typeof n === "string");
  const toks = ghUsableTokens(typeof stEntries !== "undefined" && Array.isArray(stEntries) ? stEntries : []).map((e) => e.name);
  if (pick.startsWith("app:") && !apps.includes(pick.slice(4))) apps.push(pick.slice(4));
  if (pick.startsWith("token:") && !toks.includes(pick.slice(6))) toks.push(pick.slice(6));
  return apps.map((n) => ({ value: "app:" + n, label: n + " · GitHub App, 1-hour tokens" }))
    .concat(toks.map((n) => ({ value: "token:" + n, label: n + " · personal access token" })));
}

// pfcPermWords: the permission set in words: the preset's name and what it holds, else what can be written and what only read.
function pfcPermWords(levels) {
  const on = GH_PERMS.filter((k) => levels[k] !== "off");
  const words = (l) => l.map((k) => k.replace(/_/g, " ")).join(", ");
  if (on.length === 0) return ["No permission ticked."];
  if (pfvGhPreset(levels) === "read-only") return ["Read only ", pfvMk("span", "pfv-muted", "(" + on.length + " of " + GH_PERMS.length + ": " + words(on) + ")")];
  const write = on.filter((k) => levels[k] === "write");
  const read = on.filter((k) => levels[k] !== "write");
  return [[write.length ? "Can write: " + words(write) + "." : "", read.length ? "Read only: " + words(read) + "." : ""].filter(Boolean).join(" ")];
}

// The order Customise lists them in (the mockup's): the three the server lets be written first, then those that are only read.
// A permission the server adds later is listed last rather than lost.
const PFC_PERM_ORDER = ["contents", "pull_requests", "issues", "metadata", "actions", "checks", "statuses"];
const pfcPermOrder = () => PFC_PERM_ORDER.filter((k) => GH_PERMS.includes(k)).concat(GH_PERMS.filter((k) => !PFC_PERM_ORDER.includes(k)));

// pfcPermRow: one permission: ticked means read, and the three the server lets be written also say read or write.
function pfcPermRow(rec, k) {
  const v = rec.values;
  const lev = v.perms[k];
  const row = pfvMk("div", "pfv-perm");
  const lab = pfvMk("label", "pfv-check");
  const cb = pfvMk("input");
  cb.type = "checkbox";
  cb.checked = lev !== "off";
  cb.onchange = () => { v.perms[k] = cb.checked ? "read" : "off"; pfvChanged(rec, "github.permissions"); };
  pfvReg(rec, "gh:perm:" + k, cb);
  lab.append(cb, pfvMk("span", "pfv-check-t", k.replace(/_/g, " ")));
  row.append(lab);
  if (!GH_WRITABLE.includes(k)) row.append(pfvMk("span", "pfv-hint", "read"));
  else if (lev !== "off") row.append(pfvSegCtl(rec, "gh:level:" + k, ["read", "write"], lev === "write" ? "write" : "read", (val) => { v.perms[k] = val; pfvChanged(rec, "github.permissions"); }));
  return row;
}

// pfcPermsField: the "Read only" preset (the server's default set), with Customise for the seven and the three toggles.
function pfcPermsField(rec, c) {
  const v = rec.values;
  const body = pfvMk("div", "pfv-perms");
  const sum = pfvMk("p", "pfv-permsum");
  sum.append(...pfcPermWords(v.perms));
  const cust = pfvDrawLink("Customise", "pfv-cust");
  cust.setAttribute("aria-expanded", rec.ui.customise === true ? "true" : "false");
  cust.onclick = () => { rec.ui.customise = rec.ui.customise !== true; pfvRedrawForm(rec); };
  pfvReg(rec, "gh:customise", cust);
  body.append(sum, cust);
  if (rec.ui.customise === true) for (const k of pfcPermOrder()) body.append(pfcPermRow(rec, k));
  const warn = ghWriteWarning(v.perms, wmModeOf(c.doc) !== "copy");
  if (warn) body.append(pfvMk("p", "pfv-warnw", warn));
  const box = pfvFieldBox(rec, "github.permissions", "Permissions", body, [], "fieldset");
  // A refusal about the set is about its checkboxes (none ticked, say): the first one is what is marked and takes focus, or the
  // Customise link while they are folded away.
  const words = box.words();
  if (words) {
    const first = rec.fields["gh:perm:" + pfcPermOrder()[0]];
    pfvStandIn(rec, body, first || cust, words, !first);
  }
  return box;
}

// --- Choose from GitHub ---------------------------------------------------------------------------------------------------
//
// The Repos field of a row that signs in with a GitHub App can be filled from the App's installation on the owner: the host asks
// GitHub (POST /api/credentials/github-apps/<app>/repos) and the repositories come back as checkboxes. State per row, in
// rec.ui.ghRepos[i]: {app, owner, state: "loading" | "list" | "error", names, truncated, filter, msg, soft, href}. It belongs to the
// App and owner it was asked for: a row signed in with another login or given another owner drops it. The typed names stay in the
// field whatever the list holds (ghReposToggle only adds or takes out the one name ticked).

const PFC_GH_OWNER = /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$/;
const PFC_GH_FILTER_FROM = 12; // a longer list gets a filter
const PFC_GH_SHOWN = 50;

// pfcGhState: row i's picker state while it still belongs to the row's App and owner, else dropped (undefined).
function pfcGhState(rec, i, g) {
  const all = rec.ui.ghRepos;
  const st = all ? all[i] : undefined;
  if (st && (st.app !== g.pick.slice(4) || !g.pick.startsWith("app:") || st.owner !== String(g.owner).trim())) {
    delete all[i];
    return undefined;
  }
  return st;
}

// pfcGhChoose: the button: ask the host which repositories the App's installation on the owner reaches.
async function pfcGhChoose(rec, i, g) {
  const owner = String(g.owner).trim();
  const app = g.pick.slice(4);
  rec.ui.ghRepos = rec.ui.ghRepos || {};
  const was = pfcGhState(rec, i, g);
  if (was && was.state === "loading") return;
  if (!PFC_GH_OWNER.test(owner)) {
    rec.ui.ghRepos[i] = { app, owner, state: "error", msg: "Type the org or user first.", soft: true };
    pfvRedrawForm(rec);
    return;
  }
  const st = { app, owner, state: "loading", names: [], truncated: false, filter: "", msg: "", soft: false, href: "" };
  rec.ui.ghRepos[i] = st;
  pfvRedrawForm(rec);
  try {
    const res = await api("/api/credentials/github-apps/" + encodeURIComponent(app) + "/repos", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ owner }),
    });
    st.names = res && Array.isArray(res.repos) ? res.repos.filter((n) => typeof n === "string") : [];
    st.truncated = !!(res && res.truncated);
    st.state = "list";
  } catch (e) {
    const body = e && e.body && typeof e.body === "object" ? e.body : {};
    st.state = "error";
    if (e && e.status === 404 && body.code === "not_installed") {
      st.msg = "The GitHub App is not installed on " + owner + ".";
      st.href = ghInstallURLOK(body.install_url) ? body.install_url : "";
    } else {
      // Only a sentence the host sent (an HTTP status is set) is shown; a failed fetch has the browser's own words ("Failed to fetch").
      st.msg = e && e.status && e.message ? String(e.message) : "Could not read the App's repositories.";
    }
  }
  // The row may have been given another login or owner, or the page left, while GitHub answered: then this answer is not wanted.
  if (pfvState.edits[rec.id] === rec && rec.ui.ghRepos && rec.ui.ghRepos[i] === st) pfvRedrawForm(rec);
}

// pfcGhListDraw: the checkboxes for the names (filtered and capped), into `box`.
function pfcGhListDraw(rec, i, g, st, repoKey, box) {
  const shown = ghReposShown(st.names, st.filter, PFC_GH_SHOWN);
  const choices = new Map(ghRepoChoices(g.repos, shown.list).rows.map((r) => [r.name, r.on]));
  const kids = [];
  for (const name of shown.list) {
    const lab = pfvMk("label", "pfv-check");
    const cb = pfvMk("input");
    cb.type = "checkbox";
    cb.checked = choices.get(name) === true;
    cb.onchange = () => { g.repos = ghReposToggle(g.repos, name, cb.checked); pfvChanged(rec, repoKey); };
    pfvReg(rec, "gh:" + i + ":repo:" + name, cb);
    lab.append(cb, pfvMk("span", "pfv-check-t", name));
    kids.push(lab);
  }
  if (st.names.length > 0 && shown.matched === 0) kids.push(pfvMk("p", "pfv-hint", "No repository matches."));
  else if (shown.matched > shown.list.length) kids.push(pfvMk("p", "pfv-hint", "Showing the first " + shown.list.length + " of " + shown.matched + ". Filter to narrow the list."));
  box.replaceChildren(...kids);
}

// pfcGhPicker: the button and what the last ask answered, under the Repos field. wrap.refill() draws it again from the state (the
// owner typed over, say) without drawing the form again.
function pfcGhPicker(rec, i, g, repoKey, ownerKey) {
  const wrap = pfvMk("div", "pfv-ghpick");
  const fill = () => {
    const btn = pfvMk("button", "btn btn-ghost btn-sm", "Choose from GitHub");
    btn.type = "button";
    btn.onclick = () => { pfcGhChoose(rec, i, g); };
    pfvReg(rec, "gh:" + i + ":choose", btn);
    const kids = [btn];
    const st = pfcGhState(rec, i, g);
    if (st && st.state === "loading") {
      btn.setAttribute("aria-busy", "true");
      kids.push(pfvMk("p", "pfv-hint", "Reading the App's repositories\u2026"));
    } else if (st && st.state === "error" && st.href && ownerKey && rec.ferrs.some((x) => x.field === ownerKey)) {
      // A refused save says the same thing (the App is not installed on this owner) at the owner field, with the link: once is enough.
    } else if (st && st.state === "error") {
      const p = pfvMk("p", st.soft ? "pfv-hint" : "pfv-ferr", st.msg);
      if (st.href) p.append(" ", pfvInstallLink(st.href));
      kids.push(p);
    } else if (st && st.names.length === 0) {
      kids.push(pfvMk("p", "pfv-hint", "The App's installation on " + st.owner + " has no repositories."));
    } else if (st) {
      const list = pfvMk("div", "pfv-ghlist");
      if (st.names.length > PFC_GH_FILTER_FROM) {
        const f = pfvTextCtl(rec, "gh:" + i + ":repofilter", st.filter, true, (val) => { st.filter = val; pfcGhListDraw(rec, i, g, st, repoKey, list); }, () => {});
        f.setAttribute("placeholder", "Filter");
        f.setAttribute("aria-label", "Filter the App's repositories");
        kids.push(f);
      }
      pfcGhListDraw(rec, i, g, st, repoKey, list);
      kids.push(list);
      if (st.truncated) kids.push(pfvMk("p", "pfv-hint", "Showing the first 1000 repositories."));
    }
    wrap.replaceChildren(...kids);
  };
  wrap.refill = fill;
  fill();
  return wrap;
}

// pfcGithubFields: one owner's fields: how it signs in, the login, its repositories and (on the row that holds them,
// for the owners that use an App) the permissions. at: the index the server names the row by, -1 when it is not sent.
function pfcGithubFields(rec, c, i, at, withPerms) {
  const g = rec.values.gh[i];
  const out = pfvMk("div", "pfv-fields");
  const key = (leaf) => (at >= 0 ? "github.owners[" + at + "]." + leaf : "");
  const logins = pfcLogins(g.pick);
  if (logins.length) {
    const errKey = key(g.pick.startsWith("token:") ? "token" : "app");
    const sel = pfvSelect(rec, "gh:" + i + ":pick", logins, g.pick, false, (val) => { g.pick = val; pfvChanged(rec, errKey); });
    out.append(pfvFieldBox(rec, errKey, "Sign in with", sel, g.pick.startsWith("token:") ? [PFC_PAT_NOTE] : []));
  } else {
    out.append(pfvMk("p", "pfv-hint", PFC_NO_LOGINS));
  }
  let pick = null; // "Choose from GitHub", for a row signed in with an App
  const own = pfvTextCtl(rec, "gh:" + i + ":owner", g.owner, true, (val) => {
    g.owner = val;
    ownBox.clear();
    // A list read for the old owner is not this owner's: it goes, and the picker is drawn again.
    if (pick && rec.ui.ghRepos && rec.ui.ghRepos[i] && !pfcGhState(rec, i, g)) pick.refill();
    pfcHostCredsPaint(rec);
    pfvPaint();
  }, () => {});
  own.setAttribute("placeholder", "culiops");
  const ownBox = pfvFieldBox(rec, key("owner"), "GitHub org or user", own, []);
  // One line, comma separated (a paste with line breaks is read the same: pfcRepos splits on both).
  const repos = pfvTextCtl(rec, "gh:" + i + ":repos", g.repos, true, (val) => { g.repos = val; reposBox.clear(); pfcHostCredsPaint(rec); pfvPaint(); }, () => {});
  repos.setAttribute("placeholder", "payments-api, runbooks");
  const reposBox = pfvFieldBox(rec, key("repos"), "Repos", repos, ["Comma separated."]);
  out.append(ownBox, reposBox);
  if (g.pick.startsWith("app:")) {
    pick = pfcGhPicker(rec, i, g, key("repos"), key("owner"));
    out.append(pick);
  }
  if (withPerms) out.append(pfcPermsField(rec, c));
  return out;
}

function pfcGithubRow(rec, c, rows, i, live, permsAt) {
  const v = rec.values;
  const g = v.gh[i];
  const toggle = () => pfcToggle(rec, v.gh, g);
  const gone = g.removed === true;
  const fields = gone ? null : pfcGithubFields(rec, c, i, live.indexOf(g), i === permsAt);
  if (g.fresh !== true) {
    const row = pfcRowNode(rec, pfcRowOf(rows, "GitHub", g.was), { removed: gone, key: "rm:gh:" + i, toggle });
    if (fields) {
      fields.classList.add("pfv-rowedit");
      row.append(fields);
    }
    return row;
  }
  // A row that is only being added: its fields are all there is to it.
  const row = pfvMk("div", "pfv-row");
  row.append(pfvMk("span", "pfv-k", "GitHub"));
  fields.classList.add("pfv-rowfields");
  row.append(fields, pfcRmButton(rec, "GitHub owner", "rm:gh:" + i, false, toggle));
  return row;
}

// pfcCloudRows: the cloud part's rows (AWS, the old-style setting, GitHub owners, tokens) into `list`.
function pfcCloudRows(rec, c, list) {
  const v = rec.values;
  const logins = {};
  for (const g of v.gh) if (g.was !== "" && g.pick !== "") logins[g.was] = g.pick;
  const rows = pfcRows("cloud", { aws_connections: v.aws.map((e) => e.name), tokens: v.tokens.map((e) => e.name) }, logins);
  // A named row: the server names it by its place in the list the failing save carried (pfcCounted): sorted when this block
  // sent it, as stored when another block's save did.
  const named = (kind, key, field, arr, built) => {
    const counted = pfcCounted(rec, c, field, built);
    for (const e of arr) {
      const gone = e.removed === true;
      const at = counted.indexOf(e.name);
      list.append(pfcRowNode(rec, pfcRowOf(rows, kind, e.name), {
        removed: gone, key: "rm:" + key + ":" + e.name, toggle: () => pfcToggle(rec, arr, e),
        err: gone || at < 0 ? "" : pfvFerr(rec, field + "[" + at + "]"),
      }));
    }
  };
  named("AWS", "aws", "aws_connections", v.aws, awscToSend(pfcLive(v.aws).map((e) => e.name)) || []);
  if (v.legacy) {
    const row = rows.find((r) => r.kind === "Old-style AWS") || { kind: "Old-style AWS", name: "Old-style AWS setting", sub: "", scope: "", tag: "", missing: false, action: PFC_MOVE };
    const gone = v.legacy.removed === true;
    list.append(pfcRowNode(rec, row, {
      removed: gone, key: "rm:legacy", err: gone ? "" : pfvFerr(rec, "aws"),
      toggle: () => { v.legacy.removed = !gone; rec.ferrs = []; pfvChanged(rec, ""); },
    }));
  }
  const live = pfcLiveGh(v);
  let permsAt = -1;
  v.gh.forEach((g, i) => { if (g.removed !== true && g.pick.startsWith("app:")) permsAt = i; });
  v.gh.forEach((g, i) => list.append(pfcGithubRow(rec, c, rows, i, live, permsAt)));
  // It goes with the last owner, so it is a row only while there is one.
  if (v.also && live.length) {
    const gone = v.also.removed === true;
    list.append(pfcRowNode(rec, { kind: "GitHub", name: appsGitHubAlso(v.also.perms), sub: "", scope: "", tag: "", missing: false }, {
      removed: gone, key: "rm:gh:also", err: gone ? "" : pfvFerr(rec, "github.app_permissions"), toggle: () => pfcToggle(rec, [], v.also),
    }));
  }
  named("Token", "token", "tokens", v.tokens, stTokensToSend(pfcLive(v.tokens).map((e) => e.name)) || []);
  // Where the stored tokens' variables are also set, on a Host project (pfv-leftover.js).
  list.append(...loNodes(pfvState.name, c.doc));
}

// pfcAwsSub: the line under a connection in the picker: where it is, then what it can do.
function pfcAwsSub(c) {
  const place = spawnJoin([c.account_id ? "account " + c.account_id : "", c.region]);
  const words = c.mode === "sso_direct" ? spawnAWSScope({ direct: true, fullAccess: c.full_access === true }) : c.write_capable === true ? PFC_PICK_AWS_WRITE : PFC_PICK_READ;
  return place ? place + ". " + words : words;
}

// pfcCloudPick: what the "+ Add access" picker offers for the cloud part, in the instance's own order: what the profile holds is drawn as Added
// (one that is only pending removal is not held: picking it takes the removal back), and what cannot be added now is said in one
// line instead. The last item of a group makes the thing that is missing.
function pfcCloudPick(rec) {
  const v = rec.values;
  const held = (list) => new Set(pfcLive(list).map((e) => e.name));
  const heldAws = held(v.aws);
  const heldTok = held(v.tokens);
  const conns = typeof awscEntries !== "undefined" && Array.isArray(awscEntries) ? awscEntries : [];
  const tokens = typeof stEntries !== "undefined" && Array.isArray(stEntries) ? stEntries : [];
  // The server takes the old-style AWS setting or saved connections, never both (config/awsconn.go): while it stays, neither a
  // connection nor a new one can be added.
  const legacy = !!v.legacy && v.legacy.removed !== true;
  const aws = { title: "AWS connections", kind: "aws", note: legacy ? PFC_PICK_LEGACY : "", items: [] };
  if (!legacy) {
    for (const c of conns) {
      // danger: the full-access label, drawn red, only for a connection the server marks full_access.
      const danger = c.mode === "sso_direct" && c.full_access === true ? spawnFullText() : "";
      aws.items.push({ title: c.name, tag: c.prod ? "PROD" : "", sub: pfcAwsSub(c), danger, added: heldAws.has(c.name), add: { kind: "aws", name: c.name } });
    }
    aws.items.push({ title: "New AWS connection…", sub: "Set it up in Credentials without leaving this page", create: "aws" });
  }
  const logins = pfcLogins("");
  const gh = { title: "GitHub", kind: "github", note: logins.length ? "" : PFC_NO_LOGINS, items: [] };
  // An owner signs in with a GitHub App, else a personal access token: the App's words are true only when there is an App.
  if (logins.length) gh.items.push({ title: "Another org or user", sub: logins.some((l) => l.value.startsWith("app:")) ? PFC_PICK_GH_APP : PFC_PAT_NOTE, add: { kind: "github" } });
  gh.items.push({ title: "New GitHub App…", sub: "Install the App on an org, or paste a personal access token", create: "github" });
  const tok = { title: "Tokens", kind: "token", note: PFC_PICK_TOKENS, items: [] };
  for (const t of tokens) {
    tok.items.push({ title: t.name, tag: t.prod === true ? "production" : "", sub: spawnJoin([t.description].concat(spawnTokenHosts(t.hosts))), added: heldTok.has(t.name), add: { kind: "token", name: t.name } });
  }
  tok.items.push({ title: "New service token…", sub: "Kept in the encrypted credential store", create: "token" });
  return { label: "Add cloud access or a token", filter: "Filter connections and tokens", groups: [aws, gh, tok] };
}

// pfcCloudLocked: Desk (#397) fixes its credentials: its Access block keeps folders and websites, and draws no cloud part.
const pfcCloudLocked = (c) => !!c && !!c.view && c.view.desk === true && typeof dkBlockLocked === "function" && dkBlockLocked(c.view, "cloud");

// pfcCloudAdd: pfvAddRow's hook. A name the instance defines goes in as a row (a removed one comes back); a GitHub owner
// goes in as an input row signing in with the login it is given ("app:<name>" or "token:<name>", as pfcLogins lists them: the
// drawer's new App or token), else with the first login there is.
function pfcCloudAdd(rec, what) {
  const v = rec.values;
  if (what.kind === "aws" || what.kind === "token") {
    const list = what.kind === "aws" ? v.aws : v.tokens;
    const name = typeof what.name === "string" ? what.name : "";
    if (!name) return "";
    const have = list.find((e) => e.name === name);
    if (have && have.removed !== true) return "";
    if (have) have.removed = false;
    else list.push({ name, fresh: true });
    return "rm:" + what.kind + ":" + name;
  }
  if (what.kind === "github") {
    const logins = pfcLogins("");
    const login = typeof what.login === "string" && /^(app|token):./.test(what.login) ? what.login : "";
    v.gh.push({ fresh: true, owner: "", pick: login || (logins.length ? logins[0].value : ""), repos: "" });
    return "gh:" + (v.gh.length - 1) + ":owner";
  }
  return "";
}

// pfcCloudRemove: the read view's Remove link: on a row whose name is not defined any more, and on what apps may also read.
function pfcCloudRemove(rec, row) {
  const list = row.kind === "AWS" ? rec.values.aws : row.kind === "Token" ? rec.values.tokens : null;
  const e = row.also === true ? rec.values.also : list && list.find((x) => x.name === row.name);
  if (!e || e.removed === true) return;
  e.removed = true;
  rec.ferrs = [];
  pfvChanged(rec, "");
}

// --- Also reachable -----------------------------------------------------------------------------------------------------

function pfcReachValues(c) {
  return { folders: pfcNames(c.doc.context_paths).map((path) => ({ path })), domains: pfcNames(c.doc.egress_allow).map((host) => ({ host })) };
}

function pfcReachMerge(rec) {
  const v = rec.values;
  return { context_paths: pfcLive(v.folders).map((e) => e.path), egress_allow: pfcLive(v.domains).map((e) => e.host) };
}

// pfcFolderSent: each folder entry the save sends, with the index the server names it by (blank ones are dropped).
function pfcFolderSent(v) {
  const at = new Map();
  let n = 0;
  for (const e of pfcLive(v.folders)) if (e.path.trim() !== "") at.set(e, n++);
  return at;
}

// pfcReachCheck: the client refuses a folder that is not a full path before the PUT; the server stays the authority on the rest.
function pfcReachCheck(rec) {
  for (const [e, i] of pfcFolderSent(rec.values)) {
    if (!e.path.trim().startsWith("/")) return { field: "context_paths[" + i + "]", text: PFE_RELATIVE_PATH };
  }
  return null;
}

// pfcBound: the profile holds a credential binding, by the server's rule (config.go AgentConfig.EgressWarning: AWS, AWSConnections,
// GitHub, Tokens), over the saved profile; cloudRec, the open Access block's record, puts its draft in place of the fields it
// writes (a row pending removal no longer counts, a row just added does).
function pfcBound(doc, cloudRec) {
  const d = doc && typeof doc === "object" ? doc : {};
  const draft = cloudRec && cloudRec.id === "access" && cloudRec.values ? pfcCloudMerge(cloudRec) : null;
  const src = draft ? Object.assign({}, d, draft) : d;
  // pfcCloudMerge says aws: null for a legacy setting that is taken away, and leaves the key out otherwise.
  return !!src.aws || pfcNames(src.aws_connections).length > 0 || !!src.github || pfcNames(src.tokens).length > 0;
}

// pfcDomainState: how a domain reads in the open block. off: the draft holds no credential binding, so a domain does nothing yet (a
// box with none already reaches any public host: PFV_DOMAIN_NO_EFFECT). needsBox: the project is not saved as Box, so saving a domain
// also makes New session open on Box (pfAutoBox, #414 D2: the save is not refused any more): PFV_DOMAIN_NEEDS_BOX says so.
function pfcDomainState(rec, c) {
  const off = !pfcBound(c.doc, rec);
  return { off, needsBox: !off && c.tier !== "box" };
}

// pfcVMLine(path): the line under a readable path the box VM cannot see (#428, vmfolders.js vmrpMount): {host, set(text, delay)}, null off a
// Mac or where vmfolders.js did not load. `path` is checked at once (the cache answers a path asked before); set() is the edit's.
function pfcVMLine(path) {
  if (globalThis.vmFoldersOn !== true || typeof vmrpMount !== "function") return null;
  const host = pfvMk("div", "vmrp-lines");
  const m = vmrpMount(host);
  m.set([path], 0);
  return { host, set: (text, delay) => m.set([text], delay) };
}

// pfcReachRows: the reachable part's rows (folders, then domains, then the ones being added) into `list`. What a private copy
// shares and the CLAUDE.md imports are More settings' (they were Files rows of Also reachable).
function pfcReachRows(rec, c, list) {
  const v = rec.values;
  const { off, needsBox } = pfcDomainState(rec, c);
  const stored = (l) => l.filter((e) => e.fresh !== true);
  const rows = pfcRows("reachable", { context_paths: stored(v.folders).map((e) => e.path), egress_allow: stored(v.domains).map((e) => e.host) });
  // The place the server counts an entry at (pfcCounted): in what this block's merge builds (blanks dropped, domains split and
  // deduped) when it sent the save, else in the stored list.
  const sentFolder = pfcFolderSent(v);
  const storedFolders = pfcCounted(rec, c, "context_paths", []);
  const folderAt = (e) => (rec.sent === true ? (sentFolder.has(e) ? sentFolder.get(e) : -1) : storedFolders.indexOf(e.path));
  const sentDomains = pfcCounted(rec, c, "egress_allow", egressAllowFromText(pfcLive(v.domains).map((e) => e.host).join("\n")));
  const domainAt = (e) => sentDomains.indexOf(rec.sent === true ? egressAllowFromText(e.host)[0] : e.host);
  v.folders.forEach((e, i) => {
    if (e.fresh === true) return;
    const gone = e.removed === true;
    const vm = gone ? null : pfcVMLine(e.path);
    list.append(pfcRowNode(rec, pfcRowOf(rows, "Folder", e.path), {
      removed: gone, key: "rm:folder:" + i, toggle: () => pfcToggle(rec, v.folders, e), line: vm && vm.host,
      err: gone || folderAt(e) < 0 ? "" : pfvFerr(rec, "context_paths[" + folderAt(e) + "]"),
    }));
  });
  v.domains.forEach((e, i) => {
    if (e.fresh === true) return;
    const gone = e.removed === true;
    list.append(pfcRowNode(rec, pfcRowOf(rows, "Domain", e.host), {
      removed: gone, key: "rm:domain:" + i, toggle: () => pfcToggle(rec, v.domains, e), off, needsBox,
      err: gone || domainAt(e) < 0 ? "" : pfvFerr(rec, "egress_allow[" + domainAt(e) + "]"),
    }));
  });
  v.folders.forEach((e, i) => {
    if (e.fresh !== true) return;
    list.append(pfcInputRow(rec, {
      kind: "Folder", label: "Folder the agent can read", entry: e, prop: "path", key: "folder:" + i, rmKey: "rm:folder:" + i,
      errKey: folderAt(e) >= 0 ? "context_paths[" + folderAt(e) + "]" : "", placeholder: "/home/you/other-repo/docs", hint: PFC_FOLDER_HINT,
      toggle: () => pfcToggle(rec, v.folders, e), vm: pfcVMLine(e.path),
    }));
  });
  v.domains.forEach((e, i) => {
    if (e.fresh !== true) return;
    list.append(pfcInputRow(rec, {
      kind: "Website", label: "Website", entry: e, prop: "host", key: "domain:" + i, rmKey: "rm:domain:" + i,
      errKey: domainAt(e) >= 0 ? "egress_allow[" + domainAt(e) + "]" : "", placeholder: "api.example.com or *.example.com",
      hint: off ? PFC_DOMAIN_NO_EFFECT : needsBox ? PFC_DOMAIN_NEEDS_BOX : PFC_DOMAIN_HINT, title: PFC_DOMAIN_FORM, off,
      toggle: () => pfcToggle(rec, v.domains, e),
    }));
  });
}

// pfcReachPick: the folder and website kinds of the "+ Add access" picker, each an input row (no drawer).
// off: no credential binding, so a domain has no effect (pfcBound), and the item says so before it is picked. needsBox: the project
// is not saved as Box, so saving a domain also makes New session open on Box, and the item says that instead.
const pfcReachPick = (off, needsBox) => ({
  title: "Folders and websites", note: "", items: [
    { title: "Folder it can read", kind: "folder", sub: PFC_FOLDER_PICK, add: { kind: "folder" } },
    { title: "Website", kind: "domain", sub: off ? PFC_DOMAIN_PICK + ". It has no effect until the project holds cloud access or a token." : needsBox ? PFC_DOMAIN_PICK + ". " + PFC_DOMAIN_NEEDS_BOX : PFC_DOMAIN_PICK, add: { kind: "domain" } },
  ],
});

// pfcAccessPick: what "+ Add access" offers: the cloud part's groups (none on Desk), then folders and websites.
function pfcAccessPick(rec, c) {
  const { off, needsBox } = pfcDomainState(rec, c);
  const reach = pfcReachPick(off, needsBox);
  if (pfcCloudLocked(c)) return { label: "Add access", filter: "", groups: [reach] };
  const cloud = pfcCloudPick(rec);
  return { label: "Add access", filter: "Filter access", groups: cloud.groups.concat([reach]) };
}

// pfcTierFixed: this page cannot change the project's tier: it is config.json's or a built-in, or Desk, whose tier is fixed.
const pfcTierFixed = (v) => v.editable === false || v.source === "config" || (v.source === "builtin" && v.desk !== true) ||
  (v.desk === true && typeof dkBlockLocked === "function" && dkBlockLocked(v, "runs"));

// pfcHostCredsNodes: what Access says after its rows, in the read view and in edit alike, on a project that holds credentials and stays on
// Host (pfvStaysHost: saved as Host, and nothing else opens it on Box): PFC_HOST_CREDS_LINE and the button to Box. [] for any other.
// c: pfvEditCtx. rec: in edit, the open Access block: the two are always in its form then, and shown by what it holds
// (pfcHostCredsPaint). No button where the tier is not this page's to change or there is no box; off while a block is open, as the page
// redraws after the save and what was typed there would be lost.
function pfcHostCredsNodes(c, rec) {
  if (!pfvStaysHost(c.view, c.doc) || (!rec && pfCredsPhrase(c.doc) === "")) return [];
  const out = [pfvMk("p", "pfv-tnote", PFC_HOST_CREDS_LINE)];
  if (c.boxAvailable && !pfcTierFixed(c.view)) {
    const b = pfvKitBtn(PFC_OPEN_ON_BOX, "btn-sm pfv-onbox", () => pfcOpenOnBox(b));
    b.disabled = Object.keys(pfvState.edits).length > 0;
    if (b.disabled) b.title = PFC_OPEN_ON_BOX_WAIT;
    out.push(b);
  }
  if (rec) {
    rec.hostCreds = out;
    pfcHostCredsPaint(rec);
  }
  return out;
}

// pfcHostCredsPaint: show or hide the two in the open form, by what its save would leave on Host: there with the first credential, before
// Save, and gone while the form also holds what takes the project to Box (a folder, a website, the network switch: pfvSettle). A GitHub
// row that names no owner is no credential yet. In place: a text input calls it for every letter, and a form drawn again would take the caret.
function pfcHostCredsPaint(rec) {
  if (!rec.hostCreds || !rec.hostCreds.length) return;
  const doc = pfvSettle(pfvTieredDraft([rec.id], pfvEditCtx()).doc, false).doc;
  const named = !!doc.github && (doc.github.owners || []).some((o) => o && o.owner);
  const on = doc.runtime === "host" && pfCredsPhrase(named ? doc : Object.assign({}, doc, { github: null })) !== "";
  for (const n of rec.hostCreds) n.hidden = !on;
}

// pfcOpenOnBox: the stored project with runtime "box" and nothing else changed, saved as every other save of the page is (pfvSendDoc).
// Nothing is asked: Box is the tier that limits the credentials. Refused while a block is open (the button is off then) or a save is
// out. btn: the pressed button.
async function pfcOpenOnBox(btn) {
  const name = pfvState.name;
  if (!name || !pfvState.doc || pfvState.saving || pfcConverting || Object.keys(pfvState.edits).length > 0) return false;
  let refused = null;
  const ok = await pfvSendDoc(Object.assign({}, pfvState.doc, { runtime: "box" }), { ids: [], block: "access", btn, line: "", failed: (e) => { refused = pfvShowError(e, "access"); } });
  if (ok || !refused || refused.kind !== "stale") return ok;
  // Changed elsewhere: nothing was written. Show what is stored now under the sentence, so the next press is checked against that. A
  // block opened meanwhile is being edited: it is left alone, and its own save says the same with Reload.
  await loadProfiles(false);
  let doc;
  try { doc = await api("/api/profiles/" + encodeURIComponent(name)); } catch (e) { return false; }
  if (pfvState.name !== name || pfvState.page || pfvState.saving || Object.keys(pfvState.edits).length > 0) return false;
  pfvSeq++; // an older pfvShow answer must not land over this one
  pfvState.doc = doc;
  pfvTakeRow(name);
  pfvRender();
  return false;
}

// pfcAccessDraw: the Access block in edit: every grant as a row (cloud, then folders and domains, then what is being added), the
// token note, the Network switch, what Host means for the credentials (pfcHostCredsNodes), then "+ Add access" with its picker. That
// part comes and goes with what is typed and ticked, so it is under all of it: nothing moves away from the pointer.
function pfcAccessDraw(rec, c) {
  const v = rec.values;
  const list = pfvMk("div", "pfv-rows");
  if (!pfcCloudLocked(c)) pfcCloudRows(rec, c, list);
  pfcReachRows(rec, c, list);
  const out = pfcFoot(rec, list, () => pfcAccessPick(rec, c), PFC_ACCESS_EMPTY);
  const extra = [];
  // The note comes once, after the rows, while any token is still bound.
  if (pfcLive(v.tokens).length) extra.push(pfvMk("p", "pfv-tnote", SPAWN_TOKEN_NOTE));
  rec.hostCreds = [];
  extra.push(...pfvNetworkForm(rec, c), ...pfcHostCredsNodes(c, rec));
  out.splice(out.length - 1, 0, ...extra);
  return out;
}

// pfcAccessAdd: pfvAddRow's hook: a folder or a domain is the reachable part's, anything else the cloud part's.
function pfcAccessAdd(rec, what) {
  if (what.kind === "folder" || what.kind === "domain") return pfcReachAdd(rec, what);
  return pfcCloudLocked(pfvEditCtx()) ? "" : pfcCloudAdd(rec, what);
}

// pfcAccessValues: the three parts' values, as stored.
function pfcAccessValues(c) {
  return Object.assign({}, pfcCloudValues(c), pfcReachValues(c), pfvNetworkValues(c));
}

// pfcAccessNote: the footer's box line, by the part that changed. Every part belongs to a box; domains and the Network switch reach
// running sessions too (#95), folders and credentials only the next one.
function pfcAccessNote(rec, c) {
  if (c.tier !== "box") return "";
  const v = pfcAccessSettled(rec.values);
  const was = pfcAccessSettled(pfcAccessValues(c));
  const differs = (keys) => keys.some((k) => pfvStable(v[k]) !== pfvStable(was[k]));
  const next = differs(["aws", "tokens", "gh", "perms", "legacy", "folders"]);
  const live = differs(["domains", "egress_open"]);
  if (next && live) return PFV_NEW_BOX_LIVE_DOMAINS;
  if (live) return PFV_NEW_BOX_LIVE_NET;
  // What apps may also read is in no session's box.
  if (!next && v.also && v.also.removed === true) return "";
  return true;
}

// pfcAccessSettled: a row added and still blank is no change.
function pfcAccessSettled(v) {
  return Object.assign({}, v, {
    gh: v.gh.filter((g) => !pfcBlankNew(g, "owner", "repos")),
    folders: v.folders.filter((e) => !pfcBlankNew(e, "path")),
    domains: v.domains.filter((e) => !pfcBlankNew(e, "host")),
  });
}

function pfcReachAdd(rec, what) {
  const v = rec.values;
  if (what.kind === "folder") {
    v.folders.push({ path: typeof what.path === "string" ? what.path : "", fresh: true }); // what.path: the VM folders page's "Use in a project…" (#428)
    return "folder:" + (v.folders.length - 1);
  }
  if (what.kind === "domain") {
    v.domains.push({ host: typeof what.host === "string" ? what.host : "", fresh: true }); // what.host: the Access tab's refused host (#388)
    return "domain:" + (v.domains.length - 1);
  }
  return "";
}

// --- the old-style AWS setting: Move to a saved connection ----------------------------------------------------------------

let pfcConverting = false;

// pfvConvertAws: today's convert (app.js convertPfAws) from the profile page: ask, POST, and when the role can write ask
// again and send the acknowledgement; then show what the server holds now. It changes the stored profile, so it is refused
// while any block holds changes (the old form discarded them; here the user decides).
async function pfvConvertAws() {
  const name = pfvState.name;
  if (!name || !pfvState.doc || pfvState.saving || pfcConverting) return false;
  if (pfvAnyDirty()) {
    pfvNudge();
    return false;
  }
  if (!(await askConfirm({ title: "Move to a saved connection", body: convertAWSConfirm(name), confirmLabel: "Move" }))) return false;
  pfcConverting = true;
  try {
    let res = null;
    let ack = false;
    for (;;) {
      try {
        res = await api("/api/profiles/" + encodeURIComponent(name) + "/convert-aws", {
          method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(ack ? { ack_write: true } : {}),
        });
        break;
      } catch (e) {
        if (e && e.status === 409 && e.code === "needs_ack" && !ack) {
          // The role the profile uses can write to the account: today's words, then the same request with ack_write.
          const v = (e.body && e.body.verdict) || {};
          const acts = Array.isArray(v.actions) && v.actions.length ? " Allowed here: " + v.actions.join(", ") + "." : "";
          const yes = await askConfirm({ title: "This role can change the account", body: CRED_D4 + " " + CRED_D4_REMEDY + acts, confirmLabel: "I understand, move it", danger: true });
          if (!yes) return false;
          ack = true;
          continue;
        }
        if (pfvState.name !== name) return false;
        // The stored profile moved under the convert: show what it holds now, with the sentence.
        if (e && e.code === "profile_changed") return pfcAfterConvert(name, convertAWSErrText(e));
        pfvState.errors = [convertAWSErrText(e) || awsErrText(e)];
        pfvRender();
        return false;
      }
    }
    return pfcAfterConvert(name, "Converted to the connection " + String(res && res.connection) + ". The project now uses it; the next session gets a new box.");
  } finally {
    pfcConverting = false;
  }
}

// pfcAfterConvert: show what the server holds now, with the result line. The new connection is listed before the profile
// is drawn, or its row would read "Not found in Credentials".
async function pfcAfterConvert(name, line) {
  try {
    await loadProfiles(false);
    await refreshCredLists();
    const doc = await api("/api/profiles/" + encodeURIComponent(name));
    if (pfvState.name !== name) return true;
    pfvSeq++;
    pfvState.doc = doc;
    pfvDropEdits();
    pfvTakeRow(name);
    pfvState.errors = [];
    pfvState.warnings = [line];
    pfvRender();
  } catch (e) {
    if (pfvState.name === name) {
      pfvState.errors = ["Converted, but reloading the project failed: " + e.message];
      pfvRender();
    }
  }
  return true;
}

// pfcBlankNew: a row that was added in this edit and is still empty is no change (a save drops it: the old form did). The props
// are the entry's fields that must all be empty.
const pfcBlankNew = (e, ...props) => e.fresh === true && props.every((p) => String(e[p] || "").trim() === "");

pfvRegisterEditor("access", {
  values: pfcAccessValues, draw: pfcAccessDraw,
  // Desk's cloud part is not this save's to write (it is fixed, and drawn as nothing).
  merge: (rec, c) => Object.assign(pfcCloudLocked(c) ? {} : { cloud: pfcCloudMerge(rec) }, { reachable: pfcReachMerge(rec), network: { egress_open: rec.values.egress_open === true } }),
  check: (rec) => pfcCloudCheck(rec) || pfcReachCheck(rec),
  add: pfcAccessAdd, remove: pfcCloudRemove,
  // The permission rows folded open stay open when a forced close keeps the edit (see PFV_EDITORS); the open "+ Add" choice does not.
  keep: ["customise"],
  settled: pfcAccessSettled,
  note: pfcAccessNote,
});
