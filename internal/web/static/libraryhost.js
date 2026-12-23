"use strict";

// Library slice 2, Part B (design section 9): "Add from this machine…", desktop. The Library tab's second button opens a list of what the
// user's own Claude setup on this machine holds (GET /api/library/host: skills, url MCP servers, plugins); the user ticks some and
// Next walks them through the same step 2 an address gets (librarypage.js libpSkillStep and libpMcpStep, libraryplugins.js libp2Step),
// one item at a time, in the list's order. Each item is checked on the server only when its step 2 comes up (POST /api/library/host/check),
// so no copy is staged ahead of the user's eyes (R27); the step 2 then adds it. Nothing leaves this machine without a tick and Add.
//
// Classic script: loads after libraryplugins.js. It reads the page's names (libpEl, libpPost, libpBusy, libpScrollTop, askDialog,
// withPending, api, LIB_GROUPS, LIB_TAKEN, LIB_BACK, LIB_LOADING, LIB_CHECKING, LIB_STEP2_TITLE, LIBP_NEXT, ...) at call time only, as
// libraryplugins.js does. Every top-level name here begins LIBH_ or libh.

// ---------------------------------------------------------------------------------------------------------------------------
// The words (rows Q1-Q5 and N1-N2, approved by the founder 2026-12-15). Each is one constant.
// Q1 ("Add from this machine…", the head button) is a literal of settingshead.js; Q3 ("copied <date>") is LIB_COPIED in librarymodel.js;
// N2 ("<title> (<i> of <n>)") is LIB_RUN_TITLE in librarypage.js, beside the step 2 words it changes. N1 and the D-words (why a row cannot
// be copied) come from Go as `reason_text`, shown as sent. P11 is LIB_TAKEN and P25 is LIBP_CHIP_HOOKS.
const LIBH_TITLE = "From your own Claude setup on this machine"; // Q2: the dialog's title
const LIBH_LEAD = "This is a copy. A change you make on this machine later does not reach it; add it again to take the change."; // Q4: under the title
const LIBH_NOTHING = "Nothing here can be copied."; // Q5: the empty state

// ---------------------------------------------------------------------------------------------------------------------------
// The pure model. The input is GET /api/library/host's answer (internal/library/service_host.go, internal/web/library_host_api.go).

const libhStr = (v) => (typeof v === "string" ? v : "");
const libhObjs = (v) => (Array.isArray(v) ? v.filter((x) => x && typeof x === "object") : []);

// The three groups, in the order the list shows them: skills, MCP servers, plugins (the Library's own group words, LIB_GROUPS).
const LIBH_GROUPS = [{ key: "skills", kind: "skill" }, { key: "mcp", kind: "mcp" }, { key: "plugins", kind: "plugin" }];

// libhGroupTitle: the Library's word for a group (Skills, MCP servers, Plugins), read from LIB_GROUPS (librarypage.js).
function libhGroupTitle(key) {
  const g = typeof LIB_GROUPS !== "undefined" ? LIB_GROUPS.find((x) => x.key === key) : null;
  return g ? g.title : "";
}

// libhRow: one row of the list -> {kind, name, enabled, sub, hooks}
//   sub: the muted line under a name that cannot be ticked: the server's words (`reason_text`: N1 for a program, the D-words), else P11
//   when the Library already has the item, naming the entry that holds it (`taken_by`: an MCP server's address can be held by an
//   entry of another name), else the row's own name. A row with a reason is never tickable, even when it is also taken (as
//   libp2WhichRows).
//   hooks: a plugin that declares hooks (the P25 chip).
function libhRow(kind, r) {
  const name = libhStr(r.name);
  const taken = r.taken === true;
  const by = libhStr(r.taken_by) !== "" ? libhStr(r.taken_by) : name;
  const reason = libhStr(r.reason);
  const text = libhStr(r.reason_text);
  const row = { kind, name, enabled: true, sub: "", hooks: kind === "plugin" && r.hooks === true };
  if (reason !== "") {
    row.enabled = false;
    row.sub = text !== "" ? text : taken ? LIB_TAKEN(by) : "";
  } else if (taken) {
    row.enabled = false;
    row.sub = LIB_TAKEN(by);
  }
  return row;
}

// libhGroups: the groups the dialog draws, in the server's order within each -> [{key, kind, title, rows, note}]
//   A group with no row is left out, unless the server refused the group as a whole (`<key>_reason_text`: the skills folder, or the MCP
//   file or plugin list that cannot be read): then the group shows that sentence as its note. [] when there is nothing to show at all
//   (the empty state, Q5).
function libhGroups(list) {
  const l = list && typeof list === "object" ? list : {};
  const out = [];
  for (const g of LIBH_GROUPS) {
    const rows = libhObjs(l[g.key]).filter((r) => libhStr(r.name) !== "").map((r) => libhRow(g.kind, r));
    const note = libhStr(l[g.key + "_reason_text"]);
    if (!rows.length && note === "") continue;
    out.push({ key: g.key, kind: g.kind, title: libhGroupTitle(g.key), rows, note });
  }
  return out;
}

// libhKey: the tick's identity (one name can be a skill and a plugin).
const libhKey = (kind, name) => kind + "\n" + name;

// libhPicked: the ticked rows in list order -> [{kind, name}]
function libhPicked(groups, ticked) {
  const out = [];
  for (const g of groups) for (const r of g.rows) if (r.enabled && ticked.has(libhKey(r.kind, r.name))) out.push({ kind: r.kind, name: r.name });
  return out;
}

// ---------------------------------------------------------------------------------------------------------------------------
// The dialogs (browser only).

// libhListNodes: the list's nodes: a heading per group, then one `.lib-skill` block per row (the multi-skill add's own rows: a tick, the name,
// the chip, the muted line). `onTick()` runs after a box changes.
function libhListNodes(groups, ticked, onTick) {
  const list = libpEl("div", "lib2-which");
  for (const g of groups) {
    list.appendChild(libpEl("p", "libh-grp", g.title));
    if (g.note !== "") list.appendChild(libpEl("p", "lib-help", g.note));
    for (const row of g.rows) {
      const block = libpEl("div", "lib-skill");
      const label = libpEl("label", "pfv-check" + (row.enabled ? "" : " lib2-unpickable"));
      const box = libpEl("input");
      box.type = "checkbox";
      box.disabled = !row.enabled;
      box.checked = row.enabled && ticked.has(libhKey(row.kind, row.name));
      box.onchange = () => {
        if (box.checked) ticked.add(libhKey(row.kind, row.name));
        else ticked.delete(libhKey(row.kind, row.name));
        onTick();
      };
      label.append(box, libpEl("span", "pfv-check-t", row.name));
      if (row.hooks) label.appendChild(libpEl("span", "chip chip-needs libh-chip", LIBP_CHIP_HOOKS)); // P25
      if (row.sub !== "") label.appendChild(libpEl("span", "pfv-check-d", row.sub));
      block.appendChild(label);
      list.appendChild(block);
    }
  }
  return list;
}

// A folder of programs is not copied, it is added by its path (N6): the end of the list, and of the empty state, is the way there.
const LIBH_BY_PATH = "by-path";
function libhFolderWay(onGo) {
  const link = libpEl("button", "link", LIBF_ADD_BY_PATH);
  link.type = "button";
  link.onclick = onGo;
  const row = libpEl("div", "libf-way");
  row.appendChild(link);
  return [libpEl("p", "libh-grp", LIBF_KIND), row];
}

// libhPick: the list (B1) or, with nothing to copy, the empty state. Next is off until a row is ticked. Nothing is ticked at first: nothing
// is copied without the user's tick. -> [{kind, name}] in list order | LIBH_BY_PATH (the folder link) | null (cancelled, or the empty
// state's Back)
async function libhPick(list) {
  const groups = libhGroups(list);
  if (libpBusy()) return null; // opens nothing: the gate below must not touch another dialog
  let byPath = false;
  const way = libhFolderWay(() => { byPath = true; libpCloseAsk(); });
  if (!groups.length) {
    await askDialog({ title: LIBH_TITLE, body: "", extra: [libpEl("p", "libh-body", LIBH_NOTHING), ...way], info: true, confirmLabel: LIB_BACK });
    return byPath ? LIBH_BY_PATH : null;
  }
  const ticked = new Set();
  let ok = null;
  const sync = () => { if (ok) ok.disabled = libhPicked(groups, ticked).length === 0; };
  const nodes = [libhListNodes(groups, ticked, sync)];
  nodes[0].append(...way);
  const asked = askDialog({
    title: LIBH_TITLE, body: LIBH_LEAD, extra: nodes, confirmLabel: LIBP_NEXT, cancelLabel: "Cancel", focusCancel: true, wide: true, cls: "lib-check",
  });
  ok = document.getElementById("ask-ok");
  sync();
  libpScrollTop();
  const r = await asked;
  if (byPath) return LIBH_BY_PATH;
  if (r.outcome !== "confirm") return null;
  const picks = libhPicked(groups, ticked);
  return picks.length ? picks : null;
}

// libhRefusal: a refused item's step: the same title as its step 2 (with `(i of n)`), the refusal in the error tone, and a way on. The
// last item has only Back; an earlier one has Next (on to the next item) and Cancel (stops the run). -> true to go on, false to stop
async function libhRefusal(item, run, words, last) {
  if (libpBusy()) return false;
  const r = await askDialog({
    title: libpRunTitle(LIB_STEP2_TITLE(item.name), run), body: "", extra: [libpHelp(words, true)],
    confirmLabel: last ? LIB_BACK : LIBP_NEXT, cancelLabel: "Cancel", info: last, wide: true, cls: "lib-check",
  });
  return r.outcome === "confirm";
}

// libhStep2: step 2 of one checked item, by the kind of answer. -> "cancel" | "added" | {again: words}
function libhStep2(res, run) {
  if (res && res.kind === "mcp") return libpMcpStep(res, run);
  if (res && res.kind === "plugin") return libp2Step(res, run);
  if (res && Array.isArray(res.skills) && res.skills.length) return libpSkillStep(res, run);
  return { again: LIB_BAD_ANSWER };
}

// libhRun: the ticked items one after the other, in order. Item i is checked only when its step 2 is next (R27). Title `<title> (<i> of <n>)`
// for several (N2). Cancel in a step 2 stops the run; what was added stays added. A refused check, or an add the server refused, says
// why in that item's step and goes on to the next item (Next) or stops (Cancel); the last one has only Back. The list is read again at the
// end when anything was added. -> the number added
async function libhRun(items) {
  // The head's own button for this flow while a check is held, else the one Add (as in libhAddStart).
  const btn = document.getElementById("set-act-library-host") || document.getElementById("set-act-library") || document.createElement("span");
  let added = 0;
  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    const run = { i: i + 1, n: items.length };
    const last = i === items.length - 1;
    let out;
    try {
      const res = await withPending(btn, LIB_CHECKING, () => api("/api/library/host/check", libpPost({ kind: item.kind, name: item.name })));
      out = await libhStep2(res, run);
    } catch (e) {
      out = { again: (e && e.message) || LIB_BAD_ANSWER };
    }
    if (out === "cancel") break;
    if (out === "added") { added++; continue; }
    if (!(await libhRefusal(item, run, out.again, last))) break;
  }
  if (added > 0) await loadLibrary();
  return added;
}

// libhAddStart: the page head's second action. One Add flow at a time (libpAdding is Add from somewhere else's flag too).
async function libhAddStart() {
  if (libpAdding) return;
  libpAdding = true;
  let byPath = false;
  try {
    // The head's own button for this flow while a check is held, else the one Add (whose menu started it).
    const btn = document.getElementById("set-act-library-host") || document.getElementById("set-act-library") || document.createElement("span");
    let list;
    try {
      list = await withPending(btn, LIB_LOADING, () => api("/api/library/host"));
    } catch (e) {
      setLibraryErr(e.message);
      return;
    }
    setLibraryErr("");
    const items = await libhPick(list);
    if (items === LIBH_BY_PATH) byPath = true;
    else if (items) await libhRun(items);
  } finally {
    libpAdding = false;
  }
  // Step 1 of Add from somewhere else, once this flow has let go of the one-add-at-a-time flag.
  if (byPath) await libpAddStart({ folder: true });
}
