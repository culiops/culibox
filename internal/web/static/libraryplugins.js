"use strict";

// Library slice 2 (Claude Code plugins, design section 19), desktop: the words of the plugin screens, the pure models behind them, and the two
// dialogs librarypage.js hands a marketplace or plugin answer to. "Which plugin?" (libp2Which) lists the plugins a marketplace holds and
// asks the server again for the one the user picks; step 2 (libp2Step) shows what that one plugin holds, rows in the order of the Words
// table's P20, before it is added. The Plugins table, the add flow's routing and the View of a plugin row are in librarypage.js and
// librarymodel.js; this file holds what is only about a plugin.
//
// Classic script: loads after librarypage.js and libraryupdates.js and before librarymodel.js, which reads LIBP_KIND and LIBP_CHIP_HOOKS by
// bare name behind typeof. This file reads the page's names (libpEl, libpKv, askDialog, ...) at call time only, so its load order against
// librarypage.js does not matter. Every top-level name here begins LIBP_ or libp2.

// ---------------------------------------------------------------------------------------------------------------------------
// The words (the plan's Words table, rows P2-P43). Each one is a constant; the Go ones (P8, P9, P11-P19, P23 and the rest) come from the
// server and are shown as sent. P1 (the table's title) is a literal of LIB_GROUPS, which loads first. P5 is LIB_ADD_HELP in librarypage.js.
const LIBP_KIND = "Claude Code plugin"; // P2: the Plugins row's sub-line, before the description; step 2's Kind value
const LIBP_RUNS = "This plugin runs its own programs in the box. They can use every credential this project holds."; // P3
const LIBP_WHICH_TITLE = "Which plugin?"; // P6
const LIBP_NEXT = "Next"; // P7
const LIBP_SKILLS_ROW = (n) => "Skills in this repository (" + n + ")"; // P10
const LIBP_APPROVES = "Some of its hooks can approve the agent's actions without asking you."; // P22
const LIBP_ASKS = (keys) => "CuliBox does not fill these: " + keys; // P24
const LIBP_CHIP_HOOKS = "has hooks"; // P25
const LIBP_HEADER_HOOK = ": hooks or allowed tools in its header"; // P41: after the file's name
const LIBP_SETTINGS_APPROVE = "Its settings can approve the agent's actions without asking you."; // P44: under Extra settings
// P42: the lead of a Programs line (bin/<file> is the path itself). binaries and module are the engine's two other kinds (draft forms).
const LIBP_MONITOR = "monitor: ";
const LIBP_WORKFLOW = "workflow: ";
const LIBP_LSP = "lsp: ";
const LIBP_BINARIES = "binaries: ";
const LIBP_MODULE = "module: ";
const LIBP_SEP = ": "; // the separator of a program line of a kind the engine may add later: kind, then command or file
// P23: the server, a dash, the reason. P21: the event, then the command (a hook without one: the type).
const LIBP_SERVER_LEFT_OUT = (name, reason) => name + " — " + reason;
const LIBP_HOOK = (event, rest) => event + LIBP_SEP + rest;
const LIBP_CHECK_ADDRESS = "Check this address"; // P43
const LIBP_NAME_UNUSABLE = "Its name is not one CuliBox can use."; // P12 as the title of a row whose entry has no usable name (draft, final review M2)
const LIBP_NO_PLUGIN = "This marketplace lists no plugin CuliBox can add."; // a marketplace with nothing listed and no skills (draft, final review M1)
// P20: the step 2 row labels. Scripts and Extra settings are 1a's.
const LIBP_LABELS = {
  skills: "Skills", commands: "Commands", agents: "Agents", hooks: "Hooks", mcp: "MCP servers", programs: "Programs it starts",
  scripts: "Scripts", extra: "Extra settings", asks: "Settings it asks for",
};

// ---------------------------------------------------------------------------------------------------------------------------
// The pure models. The inputs are the server's answers (internal/library/service_plugin.go: MarketRow, CheckPlugin).

const libp2Str = (v) => (typeof v === "string" ? v : "");
const libp2Objs = (v) => (Array.isArray(v) ? v.filter((x) => x && typeof x === "object") : []);
const libp2Strs = (v) => (Array.isArray(v) ? v.filter((x) => typeof x === "string" && x !== "") : []);
const libp2Uniq = (list) => list.filter((x, i) => x !== "" && list.indexOf(x) === i);
const libp2Plural = (n, one, many) => n + " " + (n === 1 ? one : many);

// libp2None: "none" for an empty Hooks, Programs it starts or Scripts row: 1a's LIB_SCRIPTS_NONE (librarypage.js), read by bare name at call time.
function libp2None() {
  return typeof LIB_SCRIPTS_NONE === "string" ? LIB_SCRIPTS_NONE : "";
}

// libp2Taken: P11, 1a's LIB_TAKEN (librarypage.js), read by bare name at call time.
function libp2Taken(name) {
  return typeof LIB_TAKEN === "function" ? LIB_TAKEN(name) : "";
}

// libp2WhichRows: the rows of "Which plugin?" -> [{name, sub, enabled, reason, address, skills}]
//   An entry with no usable name is a row too: LIBP_NAME_UNUSABLE as its name, the server's reason as its sub, never pickable.
//   reason: "" for a row that can be picked, "taken" (P11) or "unavailable" (the server's words, P8, P9, P12, P13, in `sub`).
//   A row that has a reason is never pickable, even when its name is also taken: the reason says how to add it.
//   address: where a plugin that lives in another repository can be added from ("" for the rest).
//   skills: the P10 row, which re-runs the 1a skill check; it is there only when the repository holds skill folders (res.skills > 0).
function libp2WhichRows(res) {
  const r = res && typeof res === "object" ? res : {};
  const rows = [];
  for (const p of libp2Objs(r.plugins)) {
    const name = libp2Str(p.name);
    if (name === "") {
      // An entry with no usable name is never dropped: its row cannot be ticked, and says why in the server's words.
      // The server's reason is the title's own sentence (P12): the title only, with no sub-line that repeats it.
      const why = libp2Str(p.reason);
      rows.push({ name: LIBP_NAME_UNUSABLE, sub: why === LIBP_NAME_UNUSABLE ? "" : why, enabled: false, reason: "unavailable", address: libp2Str(p.address), skills: false });
      continue;
    }
    const row = { name, sub: libp2Str(p.description), enabled: true, reason: "", address: libp2Str(p.address), skills: false };
    if (p.ok !== true) {
      row.enabled = false;
      row.reason = "unavailable";
      row.sub = libp2Str(p.reason);
    } else if (p.taken === true) {
      row.enabled = false;
      row.reason = "taken";
      row.sub = libp2Taken(name);
    }
    rows.push(row);
  }
  const n = Number(r.skills);
  if (n > 0) rows.push({ name: LIBP_SKILLS_ROW(Math.floor(n)), sub: "", enabled: true, reason: "", address: "", skills: true });
  return rows;
}

// libp2Sentence: P3 when the engine says the plugin runs programs of its own, else "". The page does not second-guess `runs`.
function libp2Sentence(plugin) {
  return plugin && typeof plugin === "object" && plugin.runs === true ? LIBP_RUNS : "";
}

// libp2Line: one line of a multi-line value: text = lead + mono + tail, the mono part in the machine face, amber when `warn`.
const libp2Line = (lead, mono, tail, warn) => ({ lead: lead || "", mono: mono || "", tail: tail || "", warn: !!warn });

// libp2PartsRow: the Skills, Commands or Agents row: "2 skills: a, b", with the part files to view. Left out when empty.
function libp2PartsRow(key, list, one, many) {
  const parts = libp2Objs(list).filter((x) => libp2Str(x.name) !== "" || libp2Str(x.path) !== "");
  if (!parts.length) return null;
  return {
    key, label: LIBP_LABELS[key], text: libp2Plural(parts.length, one, many) + ": " + parts.map((x) => libp2Str(x.name) || libp2Str(x.path)).join(", "),
    warn: false, view: libp2Uniq(parts.map((x) => libp2Str(x.path))),
  };
}

// libp2HookLine: P21 (`<event>: <command>`, a hook without one: `<event>: <type>`) and P41 (a header hook: the skill or command file).
function libp2HookLine(h) {
  const event = libp2Str(h.event);
  const command = libp2Str(h.command);
  if (event === "header" && libp2Str(h.type) === "header" && command === "") return libp2Line("", libp2Str(h.path), LIBP_HEADER_HOOK, true);
  if (command !== "") return libp2Line(event + LIBP_SEP, command, "", true);
  return libp2Line(LIBP_HOOK(event, libp2Str(h.type)), "", "", true);
}

// libp2ProgramLine: P42. monitor: <command>, bin/<file> (the path is already bin/<file>), workflow: <file>, and the engine's two other
// kinds in the same shape (draft forms, approved): binaries: <command> and module: <file>.
function libp2ProgramLine(g) {
  const kind = libp2Str(g.kind);
  const command = libp2Str(g.command);
  const file = libp2Str(g.path);
  if (kind === "bin") return libp2Line("", file, "", true);
  if (kind === "monitor") return libp2Line(LIBP_MONITOR, command || file, "", true);
  if (kind === "workflow") return libp2Line(LIBP_WORKFLOW, file, "", true);
  if (kind === "binaries") return libp2Line(LIBP_BINARIES, command || file, "", true);
  if (kind === "module") return libp2Line(LIBP_MODULE, command || file, "", true);
  return libp2Line(kind + LIBP_SEP, command || file, "", true);
}

// libp2ServerLine: one MCP server. A server that cannot load is P23 (amber): `<server> — <reason>`. Another shows its host (a remote
// server) or its command (a stdio one, which starts a program in the box, so it is amber like the Programs lines).
function libp2ServerLine(s) {
  const name = libp2Str(s.name);
  const leftOut = libp2Str(s.left_out);
  if (leftOut !== "") return libp2Line(LIBP_SERVER_LEFT_OUT(name, leftOut), "", "", true);
  const host = libp2Str(s.host);
  const command = libp2Str(s.command);
  if (host !== "") return libp2Line(name + " ", host, "", false);
  if (command !== "") return libp2Line(name + " ", command, "", true);
  return libp2Line(name, "", "", false);
}

// libp2ExtraKeys: the Extra settings row's list: the manifest's other keys (the answer's `extra`) and the header keys of the skills, commands
// and agents, sorted, each once (what GET /api/library lists for an added plugin too).
function libp2ExtraKeys(plugin) {
  const keys = libp2Strs(plugin.extra);
  for (const k of ["skills", "commands", "agents"]) for (const p of libp2Objs(plugin[k])) keys.push(...libp2Strs(p.extra));
  return libp2Uniq(keys.sort());
}

// libp2ExtraView: the files an Extra settings View shows: each skill, command or agent file whose header carries a key, then the manifest
// when the plugin has one (`manifest` is true: the file is optional) and an item names a key of it (an item that is not a folder, and not
// the plugin's settings.json), then settings.json when it is listed.
function libp2ExtraView(plugin) {
  const files = [];
  for (const k of ["skills", "commands", "agents"]) for (const p of libp2Objs(plugin[k])) if (libp2Strs(p.extra).length) files.push(libp2Str(p.path));
  const other = libp2Strs(plugin.extra);
  if (plugin.manifest === true && other.some((o) => !o.endsWith("/") && o !== "settings.json")) files.push(".claude-plugin/plugin.json");
  if (other.includes("settings.json")) files.push("settings.json");
  return libp2Uniq(files);
}

// libp2StepRows: the rows of step 2 after Kind and Updates, in the order of P20 -> [{key, label, text | lines, warn, view}]
//   text: a one-line value; lines: [{lead, mono, tail, warn}] for a value of several lines (Hooks, MCP servers, Programs it starts).
//   view: paths inside the plugin the row's View shows (the dialog puts the plugin's name in front: the R13 path), absent for no View.
//   Hooks, Programs it starts and Scripts always show (none when empty, so the absence is seen); the other rows are left out when empty.
function libp2StepRows(plugin) {
  const p = plugin && typeof plugin === "object" ? plugin : {};
  const rows = [];
  const add = (r) => { if (r) rows.push(r); };
  add(libp2PartsRow("skills", p.skills, "skill", "skills"));
  add(libp2PartsRow("commands", p.commands, "command", "commands"));
  add(libp2PartsRow("agents", p.agents, "agent", "agents"));
  // Hooks: one amber line per hook, then P22 when a hook can approve. With no hook the row says none.
  const hooks = libp2Objs(p.hooks);
  const hookApproves = hooks.some((h) => h.approves === true);
  const hookLines = hooks.map(libp2HookLine);
  if (hookApproves) hookLines.push(libp2Line(LIBP_APPROVES, "", "", true));
  if (hookLines.length) rows.push({ key: "hooks", label: LIBP_LABELS.hooks, lines: hookLines, warn: true, view: libp2Uniq(hooks.map((h) => libp2Str(h.path))) });
  else rows.push({ key: "hooks", label: LIBP_LABELS.hooks, text: libp2None(), warn: false });
  const servers = libp2Objs(p.mcp).map(libp2ServerLine);
  if (servers.length) rows.push({ key: "mcp", label: LIBP_LABELS.mcp, lines: servers, warn: false });
  // Programs it starts: monitors, bin files, workflows and the engine's other kinds, then the language servers (an LSP server is a program).
  const progs = libp2Objs(p.programs).map(libp2ProgramLine).concat(libp2Objs(p.lsp).map((l) => libp2Line(LIBP_LSP, libp2Str(l.command) || libp2Str(l.name), "", true)));
  if (progs.length) rows.push({ key: "programs", label: LIBP_LABELS.programs, lines: progs, warn: true });
  else rows.push({ key: "programs", label: LIBP_LABELS.programs, text: libp2None(), warn: false });
  const scripts = libp2Strs(p.scripts);
  if (scripts.length) rows.push({ key: "scripts", label: LIBP_LABELS.scripts, text: libp2Plural(scripts.length, "script", "scripts") + " the agent can run: " + scripts.join(", "), warn: true, view: scripts });
  else rows.push({ key: "scripts", label: LIBP_LABELS.scripts, text: libp2None(), warn: false });
  // Extra settings: the keys, amber; then P44 under them when the plugin's settings can approve. Whenever the engine says the plugin can
  // approve, P22 or P44 shows: with no hook that approves and no settings key to name, P44 stands alone.
  const extra = libp2ExtraKeys(p);
  const settingsApprove = libp2Strs(p.extra).some((o) => o.toLowerCase() === "settings.permissions");
  const showP44 = settingsApprove || (p.approves === true && !hookApproves);
  const extraView = libp2ExtraView(p);
  if (showP44) {
    const lines = [];
    if (extra.length) lines.push(libp2Line(extra.join(", "), "", "", true));
    lines.push(libp2Line(LIBP_SETTINGS_APPROVE, "", "", true));
    rows.push({ key: "extra", label: LIBP_LABELS.extra, lines, warn: true, view: extraView, viewLine: extra.length ? 0 : lines.length - 1 });
  } else if (extra.length) rows.push({ key: "extra", label: LIBP_LABELS.extra, text: extra.join(", "), warn: true, view: extraView });
  const asks = libp2Strs(p.asks);
  if (asks.length) rows.push({ key: "asks", label: LIBP_LABELS.asks, text: LIBP_ASKS(asks.join(", ")), warn: false });
  return rows;
}

// ---------------------------------------------------------------------------------------------------------------------------
// The dialogs (browser only: libpEl, libpKv, libpPost, libpBusy, libpCloseAsk, libpScrollTop, libpFetchText, libpFileDialog, askDialog and
// withPending are librarypage.js' and shell.js' names, read at call time).

// libp2Which: "Which plugin?" for a marketplace answer. A one-tick list: the plugins that can be added, the ones that cannot (dimmed, with
// the reason; a plugin that lives in another repository also has a button that checks its address), and the skills row. Next asks the
// server again for what was picked; so does the address button, for the other address.
// -> "cancel" | {check: body} (the next request to /api/library/check) | {again: words} (back to step 1 with these words)
async function libp2Which(res, address) {
  const rows = libp2WhichRows(res);
  if (!rows.length) return { again: LIBP_NO_PLUGIN };
  let picked = rows.findIndex((r) => r.enabled && !r.skills); // the first plugin that can be added is ticked; the skills row never is
  let recheck = "";
  let ok = null;
  const sync = () => { if (ok) ok.disabled = picked < 0; };
  const list = libpEl("div", "lib2-which");
  rows.forEach((row, i) => {
    const block = libpEl("div", "lib-skill");
    const label = libpEl("label", "pfv-check" + (row.enabled ? "" : " lib2-unpickable"));
    const radio = libpEl("input");
    radio.type = "radio";
    radio.name = "lib2-which";
    radio.disabled = !row.enabled;
    radio.checked = i === picked;
    radio.onchange = () => { if (row.enabled) { picked = i; sync(); } };
    label.append(radio, libpEl("span", "pfv-check-t", row.name));
    if (row.sub !== "") {
      const d = libpEl("span", "pfv-check-d");
      // P8 ends with the address to copy: it sits in the mono face, where it can be selected.
      if (row.address !== "" && row.sub.endsWith(row.address)) d.append(document.createTextNode(row.sub.slice(0, row.sub.length - row.address.length)), libpEl("span", "mono", row.address));
      else d.textContent = row.sub;
      label.appendChild(d);
    }
    block.appendChild(label);
    if (row.address !== "") {
      const act = libpEl("div", "lib2-rowact");
      const b = libpEl("button", "btn btn-sm", LIBP_CHECK_ADDRESS);
      b.type = "button";
      b.onclick = () => { recheck = row.address; libpCloseAsk(); };
      act.appendChild(b);
      block.appendChild(act);
    }
    list.appendChild(block);
  });
  if (libpBusy()) return "cancel"; // opens nothing: sync() and the scroll below must not touch another dialog
  const asked = askDialog({
    title: LIBP_WHICH_TITLE, body: "", extra: [libpEl("p", "lib-where", libpStr(res.where)), list], confirmLabel: LIBP_NEXT, cancelLabel: "Cancel",
    focusCancel: true, wide: true, cls: "lib-check",
  });
  ok = document.getElementById("ask-ok");
  sync();
  libpScrollTop();
  const r = await asked;
  if (recheck !== "") return { check: { address: recheck } };
  if (r.outcome !== "confirm" || picked < 0) return "cancel";
  const row = rows[picked];
  return { check: row.skills ? { address, skills: true } : { address, plugin: row.name } };
}

// libp2Value: a step 2 row's value cell: its text, or its lines (mono for the machine part, amber for a line that asks for attention). A View
// of a many-line row sits at the end of its last line, as drawn.
function libp2Value(row, viewBtn) {
  if (!row.lines) return null;
  const box = libpEl("div", "lib2-lines");
  for (const l of row.lines) {
    const d = libpEl("div", l.warn ? "lib-warn" : "");
    if (l.lead) d.appendChild(document.createTextNode(l.lead));
    if (l.mono) d.appendChild(libpEl("span", "mono", l.mono));
    if (l.tail) d.appendChild(document.createTextNode(l.tail));
    box.appendChild(d);
  }
  if (viewBtn) {
    const lastLine = box.children[Number.isInteger(row.viewLine) ? row.viewLine : box.children.length - 1];
    lastLine.appendChild(document.createTextNode(" "));
    lastLine.appendChild(viewBtn);
  }
  return box;
}

// libp2Step: step 2 for a plugin answer: title, where line, P3 on top when the plugin runs programs, the rows, the note and Add to library.
// A View closes the dialog, shows the files, and asks step 2 again. -> "cancel" | "added" | {again: words}
async function libp2Step(res, run) {
  const plugin = res.plugin && typeof res.plugin === "object" ? res.plugin : null;
  const name = plugin ? libp2Str(plugin.name) : "";
  if (!plugin || name === "" || libp2Str(res.check) === "") return { again: LIB_BAD_ANSWER };
  const rows = libp2StepRows(plugin);
  for (;;) {
    let viewing = null;
    let settled = false;
    // The R13 path of a file of the check: the plugin's name, then the path inside it.
    const viewOf = (paths) => async (btn) => {
      const items = await withPending(btn, LIB_LOADING, () => Promise.all(paths.map(async (rel) => Object.assign({ path: rel },
        await libpFetchText("/api/library/check/" + encodeURIComponent(res.check) + "/file?path=" + encodeURIComponent(name + "/" + rel))))));
      if (settled) return; // the dialog was closed while the files loaded
      viewing = { title: name, items };
      libpCloseAsk();
    };
    const nodes = [libpEl("p", "lib-where", libpStr(res.where))];
    const sentence = libp2Sentence(plugin);
    if (sentence !== "") nodes.push(libpEl("p", "lib2-runs", sentence));
    nodes.push(...libpHostFacts(res)); // a copy from this machine: what looks like a secret in it (R26), amber facts
    const kvs = libpEl("div", "ac-kvs lib-kvs");
    libpKv(kvs, "Kind", LIBP_KIND);
    if (!libpIsHost(res)) {
      const up = libuStep2Row(res.follows, res.tag);
      libpKv(kvs, up.k, up.v);
    } // a copy from this machine follows nothing (R13): no Updates row
    for (const row of rows) {
      const view = row.view && row.view.length ? viewOf(row.view) : null;
      if (row.lines) {
        let btn = null;
        if (view) {
          btn = libpEl("button", "link", "View");
          btn.type = "button";
          btn.onclick = () => view(btn);
        }
        libpKv(kvs, row.label, libp2Value(row, btn), { warn: false });
      } else {
        libpKv(kvs, row.label, row.text, { warn: row.warn, view });
      }
    }
    nodes.push(kvs);
    if (libpBusy()) return "cancel"; // opens nothing: the scroll below must not touch another dialog
    const asked = askDialog({
      title: libpRunTitle(LIB_STEP2_TITLE(name), run), body: "", extra: nodes, notes: [[LIB_NOTE_SKILL]], confirmLabel: LIB_ADD_CONFIRM, cancelLabel: "Cancel",
      focusCancel: true, wide: true, cls: "lib-check",
    });
    libpScrollTop();
    const r = await asked;
    settled = true;
    if (viewing) {
      await libpFileDialog(viewing.title, viewing.items);
      continue;
    }
    if (r.outcome !== "confirm") return "cancel";
    try {
      await api("/api/library/add", libpPost({ check: res.check, plugin: name }));
    } catch (e) {
      return libpAddFailed(e);
    }
    return "added";
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    libp2WhichRows, libp2StepRows, libp2Sentence,
    LIBP_KIND, LIBP_RUNS, LIBP_WHICH_TITLE, LIBP_NEXT, LIBP_SKILLS_ROW, LIBP_APPROVES, LIBP_SETTINGS_APPROVE, LIBP_ASKS, LIBP_CHIP_HOOKS, LIBP_HEADER_HOOK,
    LIBP_MONITOR, LIBP_WORKFLOW, LIBP_LSP, LIBP_BINARIES, LIBP_MODULE, LIBP_SEP, LIBP_SERVER_LEFT_OUT, LIBP_HOOK,
    LIBP_CHECK_ADDRESS, LIBP_NAME_UNUSABLE, LIBP_NO_PLUGIN, LIBP_LABELS,
  };
}
