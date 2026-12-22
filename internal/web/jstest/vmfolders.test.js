"use strict";
// Settings > VM folders (#70 Task 13): the pure model and add-card state, pinned word by word to the M9 copy index.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");
const { vmfModel, vmfAddState, vmfCheckFrom, vmfRemoveCopy, vmfAddHelp, VMF_HELPER, vmfPhoneModel, vmfFootModel, vmNotSharedText } = require("../static/vmfolders.js");

const row = (p, o) => Object.assign({ path: "/Users/me" + p, display: "~" + p, mode: "rw", origin: "Added by you", used_by: [], running: 0, pending: "" }, o);
const APPLIED = {
  state: "applied", added: 0, removed: 0, switched: 0, data_root: "~/.local/share/agent-box", running_boxed: ["culibox"], apply: null, list_error: "",
  rows: [
    row("/code/culibox", { origin: "Workspace of profile culibox; culibox-clone copies it", used_by: ["culibox", "culibox-clone"], uses: [{ profile: "culibox", as: "workspace" }, { profile: "culibox-clone", as: "original" }] }),
    row("/code/infra", { origin: "A boxed session ran here; no profile uses it", running: 1 }),
    row("/box-clones", { origin: "Where culibox-clone keeps its copies", used_by: ["culibox-clone"], uses: [{ profile: "culibox-clone", as: "copies" }] }),
    row("/notes/runbooks", { mode: "ro", origin: "Context path of profile ops", used_by: ["ops"], uses: [{ profile: "ops", as: "readable" }] }),
  ],
};

test("M9.1 applied: strip with a dot, 4 rows then the data row, count 4, the helper", () => {
  const m = vmfModel(APPLIED);
  assert.deepStrictEqual(m.strip, { dot: true, status: "Applied", detail: "The box VM sees only these 4 folders and CuliBox data." });
  assert.strictEqual(m.banner, null);
  assert.strictEqual(m.title, "Shared folders");
  assert.strictEqual(m.count, 4);
  assert.strictEqual(m.rows.length, 5);
  assert.strictEqual(m.rows[4].data, true);
  assert.strictEqual(m.rows[4].display, "CuliBox data");
  assert.strictEqual(m.rows[4].origin, "Box homes, the harness bundle and the Library, from ~/.local/share/agent-box. Never your config or credentials.");
  assert.strictEqual(m.rows[4].modeText, "Set by CuliBox");
  assert.strictEqual(m.rows[4].usedText, "Every box");
  assert.strictEqual(m.under, VMF_HELPER);
  assert.strictEqual(m.under, "Changes take effect when the box VM restarts. A folder that does not exist yet can be listed; boxes see it once you create it.");
  assert.strictEqual(m.headAddDisabled, false);
});

test("used by: each use with its kind, else the running sessions, else In no box yet (#428)", () => {
  const m = vmfModel(APPLIED);
  assert.deepStrictEqual(m.rows.slice(0, 4).map((r) => r.usedText), ["Workspace of culibox · Original of culibox-clone", "1 running session", "Copies of culibox-clone kept here", "Readable path of ops"]);
  assert.strictEqual(vmfModel({ state: "applied", rows: [row("/x", { running: 3 }), row("/y")] }).rows.map((r) => r.usedText).slice(0, 2).join("|"), "3 running sessions|In no box yet");
  assert.deepStrictEqual(m.rows.map((r) => r.seg).slice(0, 4), ["rw", "rw", "rw", "ro"]);
});

test("M9.2 whole home: no strip, the banner, Proposed folders; the body counts the folders", () => {
  const m = vmfModel(Object.assign({}, APPLIED, { state: "whole_home" }));
  assert.strictEqual(m.strip, null);
  assert.strictEqual(m.banner.title, "The box VM can see your whole home folder");
  assert.ok(m.banner.body.includes("the 4 folders your boxes use."), m.banner.body);
  assert.strictEqual(m.banner.body, "It shares `~` read & write, so a box that broke out of its container could change any file in it, like `~/.zshrc`. Apply the list below and the VM sees only the 4 folders your boxes use.");
  assert.strictEqual(m.banner.muted, "Nothing changes until you apply: sessions still start as before.");
  assert.strictEqual(m.banner.action, "Apply (restart box VM)");
  assert.strictEqual(m.banner.terminal, "or, in a terminal, `culibox box share apply`");
  assert.strictEqual(m.title, "Proposed folders");
  assert.strictEqual(m.subtitle, "Made from your projects and the folders boxed sessions ran in");
  assert.strictEqual(m.under, VMF_HELPER);
});

const PENDING = {
  state: "pending", added: 1, removed: 1, switched: 0, data_root: "~/.local/share/agent-box", running_boxed: ["culibox", "infra-audit"], apply: null, list_error: "",
  rows: [
    row("/code/culibox", { used_by: ["culibox"] }),
    row("/code/newproj", { pending: "added" }),
    row("/notes/runbooks", { mode: "ro", origin: "Context path of profile ops", used_by: ["ops"], pending: "removed" }),
  ],
};

test("M9.3 pending: strip without a dot, only the non-zero parts, the Apply button, the sessions line", () => {
  const m = vmfModel(PENDING);
  assert.deepStrictEqual(m.strip, { dot: false, status: "Changes not applied yet", detail: "1 added, 1 removed. The box VM still sees the old list.", action: "Apply (restart box VM)" });
  assert.strictEqual(m.note, "Applying restarts the box VM, about 20 s. The 2 sessions or app runs running in boxes end; host sessions keep running.");
  const [, added, removed] = m.rows;
  assert.strictEqual(added.chip, "Added · not applied");
  assert.strictEqual(removed.chip, "Removed · not applied");
  assert.strictEqual(removed.seg, null);
  assert.strictEqual(removed.modeText, "Read only");
  assert.strictEqual(removed.action, "Undo");
  assert.strictEqual(removed.origin, "Context path of profile ops · ops sessions are refused once applied");
  assert.strictEqual(m.count, 2, "a removed-pending row is not counted (the frame: 5 rows, chip 4)");
});

test("pending detail lists added, removed, switched in that order and skips zeros; switched is the new copy", () => {
  const d = (a, r, s) => vmfModel({ state: "pending", added: a, removed: r, switched: s, rows: [] }).strip.detail;
  assert.strictEqual(d(0, 2, 3), "2 removed, 3 switched. The box VM still sees the old list.");
  assert.strictEqual(d(1, 1, 1), "1 added, 1 removed, 1 switched. The box VM still sees the old list.");
  assert.strictEqual(d(0, 0, 1), "1 switched. The box VM still sees the old list.");
});

// #438: after an upgrade the user's list matches the VM but the VM lacks a folder of CuliBox's own; the page must offer the apply.
const DATA_ONLY = Object.assign({}, APPLIED, { state: "pending", data_pending: true });

test("a data folder the VM lacks: the pending strip with Apply and one plain sentence, no row marked", () => {
  const m = vmfModel(DATA_ONLY);
  assert.deepStrictEqual(m.strip, { dot: false, status: "Changes not applied yet", detail: "CuliBox needs to restart the box VM once so boxes get their Library skills, MCP servers and tools.", action: "Apply (restart box VM)" });
  assert.match(m.note, /^Applying restarts the box VM, about 20 s\./);
  assert.ok(m.rows.filter((r) => !r.data).every((r) => r.chip === ""), "no folder row is marked");
  assert.strictEqual(vmfFootModel(DATA_ONLY, null, false).apply, true, "the phone footer carries Apply too");
  const phone = vmfPhoneModel(m);
  assert.strictEqual(phone.strip.action, undefined);
  assert.strictEqual(phone.strip.detail, m.strip.detail);
});

test("a data folder and list changes together: the parts, then the one extra sentence", () => {
  const m = vmfModel(Object.assign({}, PENDING, { data_pending: true }));
  assert.strictEqual(m.strip.detail, "1 added, 1 removed. The box VM still sees the old list. The restart also gives boxes their Library skills, MCP servers and tools.");
  assert.strictEqual(vmfModel(PENDING).strip.detail, "1 added, 1 removed. The box VM still sees the old list.", "without it the words are as before");
});

test("the sessions line with none running says so; with one it is singular", () => {
  const n = (names) => vmfModel(Object.assign({}, PENDING, { running_boxed: names })).note;
  assert.strictEqual(n([]), "Applying restarts the box VM, about 20 s. No box sessions or app runs are running.");
  assert.strictEqual(n(["a"]), "Applying restarts the box VM, about 20 s. The 1 session or app run running in a box ends; host sessions keep running.");
});

test("while the VM restarts the header Add folder waits and the helper is gone (M9.7)", () => {
  const m = vmfModel(Object.assign({}, APPLIED, { apply: { state: "running" } }));
  assert.strictEqual(m.headAddDisabled, true);
  assert.strictEqual(m.under, "");
});

test("M9.5: the remove question exists only for a folder a profile uses, and says what the copy index says", () => {
  const m = vmfModel(APPLIED);
  const c = vmfRemoveCopy(m.rows[0]);
  assert.strictEqual(c.title, "Remove `~/code/culibox`?");
  assert.strictEqual(c.body, "culibox and culibox-clone use it. Once you apply, their sessions are refused until you add it back.");
  assert.strictEqual(c.note, "Files in the folder are not touched.");
  assert.strictEqual(vmfRemoveCopy(m.rows[1]), null, "only a running session: no profile, so no question");
  assert.strictEqual(vmfRemoveCopy(vmfModel({ state: "applied", rows: [row("/z")] }).rows[0]), null);
  assert.strictEqual(vmfRemoveCopy(vmfModel({ state: "applied", rows: [row("/z", { used_by: ["ops"] })] }).rows[0]).body,
    "ops uses it. Once you apply, its sessions are refused until you add it back.");
});

test("vmfAddState: nothing typed, nothing to add; a plain path is valid", () => {
  assert.deepStrictEqual(vmfAddState("", "rw", null), { invalid: false, error: "", note: "", addDisabled: true });
  assert.deepStrictEqual(vmfAddState("~/code/x", "rw", null), { invalid: false, error: "", note: "", addDisabled: false });
  assert.deepStrictEqual(vmfAddState("~/code/x", "rw", { kind: "ok" }), { invalid: false, error: "", note: "", addDisabled: false });
});

test("vmfAddState: a refusal is invalid with the server's text; Add stays enabled as drawn (M9.4a, M9.4c)", () => {
  const refused = vmfCheckFrom({ ok: false, code: "refused", error: "`~/.ssh` holds keys and sockets, so it can never be shared with the box VM." }, []);
  const s = vmfAddState("~/.ssh", "rw", refused);
  assert.strictEqual(s.invalid, true);
  assert.strictEqual(s.error, "`~/.ssh` holds keys and sockets, so it can never be shared with the box VM.");
  assert.strictEqual(s.addDisabled, false);
  const ro = vmfAddState("~/notes/runbooks/drafts", "rw", vmfCheckFrom({ ok: false, code: "rw_in_ro", error: "needs write access" }, []));
  assert.strictEqual(ro.invalid, true);
  assert.strictEqual(ro.addDisabled, false);
});

test("vmfAddState: already covered is a muted note, not an error, and disables Add (M9.4b)", () => {
  const check = vmfCheckFrom({ ok: true, result: { covered_by: "/Users/me/code/culibox", absorbed: [] } }, APPLIED.rows);
  assert.deepStrictEqual(check, { kind: "covered", display: "~/code/culibox", mode: "rw" });
  assert.deepStrictEqual(vmfAddState("~/code/culibox/docs", "rw", check),
    { invalid: false, error: "", note: "Already covered by `~/code/culibox`, which boxes can read and write. Nothing to add.", addDisabled: true });
  const ro = vmfCheckFrom({ ok: true, result: { covered_by: "/users/me/notes/RUNBOOKS" } }, APPLIED.rows);
  assert.strictEqual(vmfAddState("~/notes/runbooks/a", "ro", ro).note, "Already covered by `~/notes/runbooks`, which boxes can read. Nothing to add.", "case-folded match, read only wording");
  assert.strictEqual(vmfCheckFrom({ ok: true, result: { covered_by: "", absorbed: [] } }, []).kind, "ok");
  assert.strictEqual(vmfCheckFrom(null, []), null);
});

// A read & write add of a parent takes in the listed folders under it (vmshares.Add's absorbed), so a read-only one under it
// becomes writable for boxes once applied. The user's own sharing is theirs to decide (CLAUDE.md "Security has a usability cost"
// point 3), so the card says so where the choice is made and Add stays enabled; nothing switches silently (host review 2026-12-10).
test("vmfAddState: a read & write add that takes in a read-only folder says which one becomes writable", () => {
  const rows = APPLIED.rows.concat([row("/notes/team", { mode: "ro" })]);
  const one = vmfCheckFrom({ ok: true, result: { covered_by: "", absorbed: ["/Users/me/notes/runbooks"] } }, rows);
  assert.deepStrictEqual(one, { kind: "ok", absorbedRO: ["~/notes/runbooks"] });
  assert.deepStrictEqual(vmfAddState("~/notes", "rw", one),
    { invalid: false, error: "", note: "Adding `~/notes` read & write also lets boxes change `~/notes/runbooks`, which is read only now.", addDisabled: false });
  assert.strictEqual(vmfAddState("~/notes", "ro", one).note, "", "a read-only add widens nothing");

  const two = vmfCheckFrom({ ok: true, result: { covered_by: "", absorbed: ["/users/me/notes/TEAM", "/Users/me/notes/runbooks"] } }, rows);
  assert.deepStrictEqual(two.absorbedRO, ["~/notes/team", "~/notes/runbooks"], "case-folded match, in the server's order");
  assert.strictEqual(vmfAddState(" ~/notes ", "rw", two).note,
    "Adding `~/notes` read & write also lets boxes change `~/notes/team` and `~/notes/runbooks`, which are read only now.");
  const three = { kind: "ok", absorbedRO: ["~/a/x", "~/a/y", "~/a/z"] };
  assert.strictEqual(vmfAddState("~/a", "rw", three).note,
    "Adding `~/a` read & write also lets boxes change `~/a/x`, `~/a/y` and `~/a/z`, which are read only now.");

  // A read & write folder taken in changes nothing; an absorbed path missing from the rows has no known mode and is left out.
  const rwOnly = vmfCheckFrom({ ok: true, result: { covered_by: "", absorbed: ["/Users/me/code/infra"] } }, rows);
  assert.deepStrictEqual(rwOnly, { kind: "ok" });
  assert.strictEqual(vmfAddState("~/code", "rw", rwOnly).note, "");
  const unknown = vmfCheckFrom({ ok: true, result: { covered_by: "", absorbed: ["/Users/me/gone"] } }, rows);
  assert.deepStrictEqual(unknown, { kind: "ok" }, "a path not in the rows has no known mode: the server's Add decides, no guess");
});

test("the help line: the default, and M9.9b for an add that comes from a refused New session", () => {
  assert.strictEqual(vmfAddHelp(""), "A folder on this Mac. Not your whole home, and not a folder that holds keys, like `~/.ssh`, `~/.aws` or `~/Library`.");
  assert.strictEqual(vmfAddHelp("spawn"), "From New session: a box couldn’t use this folder because the box VM can’t see it. After you add it, Apply restarts the VM; New session then opens again with what you typed.");
});

test("vmfolders.js: no native dialogs, no innerHTML (a path is user input), and it is a classic script with a module guard", () => {
  const src = fs.readFileSync(path.join(__dirname, "../static/vmfolders.js"), "utf8");
  assert.doesNotMatch(src, /\b(alert|confirm|prompt)\(/);
  assert.doesNotMatch(src, /innerHTML/);
  assert.match(src, /typeof module !== "undefined" && module\.exports/);
});

test("one folder reads in the singular (new copy): the Applied strip and the whole-home banner", () => {
  const one = { state: "applied", rows: [row("/code/culibox")], running_boxed: [], apply: null };
  assert.strictEqual(vmfModel(one).strip.detail, "The box VM sees only this folder and CuliBox data.");
  const whole = vmfModel(Object.assign({}, one, { state: "whole_home" }));
  assert.ok(whole.banner.body.endsWith("Apply the list below and the VM sees only the folder your boxes use."), whole.banner.body);
});

const job = (state) => ({ id: 1, state, started_ms: 1, steps: [], error: "", detail: "" });

test("M9.7 a running job: card, no strip, no banner, no helper, table and header Add folder locked", () => {
  const m = vmfModel(Object.assign({}, PENDING, { apply: job("running") }));
  assert.strictEqual(m.card, true);
  assert.strictEqual(m.locked, true);
  assert.strictEqual(m.strip, null);
  assert.strictEqual(m.banner, null);
  assert.strictEqual(m.note, "");
  assert.strictEqual(m.under, "");
  assert.strictEqual(m.headAddDisabled, true);
  const whole = vmfModel(Object.assign({}, APPLIED, { state: "whole_home", apply: job("running") }));
  assert.strictEqual(whole.banner, null, "the whole-home banner gives way to the card");
});

test("M9.8 a failed job: the card replaces the strip, the table is enabled", () => {
  const m = vmfModel(Object.assign({}, PENDING, { apply: job("failed") }));
  assert.strictEqual(m.card, true);
  assert.strictEqual(m.locked, false);
  assert.strictEqual(m.strip, null);
  assert.strictEqual(m.under, "");
  assert.strictEqual(m.headAddDisabled, false);
});

test("a finished job is not a card: the strip is back", () => {
  const m = vmfModel(Object.assign({}, APPLIED, { apply: job("done") }));
  assert.strictEqual(m.card, false);
  assert.strictEqual(m.strip.status, "Applied");
  assert.strictEqual(m.under, VMF_HELPER);
});

// #70 Task 16: the phone's list, built from the same model (no copy of its own).
test("phone M9.1: a card per folder with path, origin, Used by, a two-way switch and a Remove; no table, no Apply", () => {
  const m = vmfPhoneModel(vmfModel(APPLIED));
  assert.strictEqual(m.rows.length, 5);
  const [a, b, , d, data] = m.rows;
  assert.strictEqual(a.display, "~/code/culibox");
  assert.strictEqual(a.origin, "Workspace of profile culibox; culibox-clone copies it");
  assert.strictEqual(a.usedLabel, "Used by");
  assert.strictEqual(a.usedText, "Workspace of culibox · Original of culibox-clone");
  assert.deepStrictEqual(a.seg, { value: "rw", items: [["rw", "Read & write"], ["ro", "Read only"]] });
  assert.strictEqual(a.action, "Remove");
  assert.strictEqual(b.usedText, "1 running session");
  assert.strictEqual(d.seg.value, "ro");
  assert.strictEqual(data.data, true);
  assert.strictEqual(data.seg, null);
  assert.strictEqual(data.action, "");
  assert.strictEqual(data.modeText, "Set by CuliBox");
  assert.strictEqual(m.rows.filter((r) => r.usedText === "").length, 0, "every row says something in Used by");
});

test("phone M9.3: the removed-pending row shows its chip, plain text and Undo; the armed question is the M9.5 text", () => {
  const m = vmfPhoneModel(vmfModel(PENDING));
  const removed = m.rows[2];
  assert.strictEqual(removed.chip, "Removed · not applied");
  assert.strictEqual(removed.seg, null);
  assert.strictEqual(removed.modeText, "Read only");
  assert.strictEqual(removed.action, "Undo");
  assert.strictEqual(m.rows[1].chip, "Added · not applied");
  assert.strictEqual(vmfRemoveCopy(m.rows[0]).body, "culibox uses it. Once you apply, its sessions are refused until you add it back.");
});

test("phone: the status line, the note and the banner come from the page model", () => {
  const m = vmfPhoneModel(vmfModel(PENDING));
  assert.strictEqual(m.strip.status, "Changes not applied yet");
  assert.strictEqual(m.strip.action, undefined, "the footer carries Apply on the phone");
  assert.match(m.note, /^Applying restarts the box VM/);
  const w = vmfPhoneModel(vmfModel(Object.assign({}, APPLIED, { state: "whole_home" })));
  assert.strictEqual(w.banner.title, "The box VM can see your whole home folder");
  assert.strictEqual(w.banner.action, undefined);
});

test("phone footer: Apply only when pending or whole-home, disabled while a job runs, Add folder waits with it", () => {
  assert.deepStrictEqual(vmfFootModel(APPLIED, null, false), { apply: false, applyDisabled: false, addDisabled: false });
  assert.deepStrictEqual(vmfFootModel(PENDING, null, false), { apply: true, applyDisabled: false, addDisabled: false });
  assert.deepStrictEqual(vmfFootModel(Object.assign({}, APPLIED, { state: "whole_home" }), null, false), { apply: true, applyDisabled: false, addDisabled: false });
  assert.deepStrictEqual(vmfFootModel(PENDING, { state: "running" }, false), { apply: true, applyDisabled: true, addDisabled: true });
  assert.strictEqual(vmfFootModel(APPLIED, null, true).addDisabled, true, "an open add form");
});

test("phone footer: the long Apply label wraps instead of being cut off, and gets the most room (CSS only)", () => {
  const CSS = fs.readFileSync(path.join(__dirname, "../static/app.css"), "utf8");
  assert.match(CSS, /#foot-vmfolders \.btn \{ white-space: normal;/);
  assert.match(CSS, /#foot-vmfolders #vmf-foot-apply \{ flex: 2 1 0; \}/);
});

test("phone footer and layout are wired in index.html and app.css", () => {
  const HTML = fs.readFileSync(path.join(__dirname, "../static/index.html"), "utf8");
  const CSS = fs.readFileSync(path.join(__dirname, "../static/app.css"), "utf8");
  assert.match(HTML, /<div class="dft" id="foot-vmfolders" hidden>[\s\S]*?data-close="settings-modal"[\s\S]*?id="vmf-foot-add"[\s\S]*?id="vmf-foot-apply"[^>]*>Apply \(restart box VM\)</);
  assert.doesNotMatch(CSS, /#settings-tabs \.t\[data-tab="vmfolders"\] \{ display: none; \}/, "the phone no longer hides the tab");
  assert.match(CSS, /#settings-modal:not\(\.as-page\) #vmfolders/);
});

test("the desktop page hides the phone's footer (#foot-vmfolders is in desktop.css's page-footer hide rule)", () => {
  const DESK = fs.readFileSync(path.join(__dirname, "../static/desktop.css"), "utf8");
  assert.match(DESK, /#page-host > #settings-modal\.as-page > #foot-vmfolders[^{]*\{ display: none; \}/);
});

test("G2: the helper line shows only in the list states; not while the add card is open, applying or failed", () => {
  assert.strictEqual(vmfModel(APPLIED, false).under, VMF_HELPER);
  assert.strictEqual(vmfModel(APPLIED, true).under, "");
  assert.strictEqual(vmfModel(Object.assign({}, APPLIED, { state: "pending", added: 1 }), true).under, "");
  assert.strictEqual(vmfModel(Object.assign({}, APPLIED, { apply: { state: "running" } }), false).under, "");
  assert.strictEqual(vmfModel(Object.assign({}, APPLIED, { apply: { state: "failed" } }), false).under, "");
});

test("G4: M9.4c reads as the copy index sentence, paths as code, ending with a period", () => {
  const srv = "~/notes/runbooks/drafts needs write access but ~/notes/runbooks is shared read-only; make ~/notes/runbooks read-write or remove it";
  const s = vmfAddState("~/notes/runbooks/drafts", "rw", vmfCheckFrom({ ok: false, code: "rw_in_ro", error: srv }, []));
  assert.strictEqual(s.error, "`~/notes/runbooks/drafts` needs write access but `~/notes/runbooks` is shared read-only; make `~/notes/runbooks` read-write or remove it.");
  // A text that does not parse keeps the server's words with a period ensured; an existing period is not doubled.
  assert.strictEqual(vmfAddState("x", "rw", vmfCheckFrom({ ok: false, code: "rw_in_ro", error: "needs write access" }, [])).error, "needs write access.");
  assert.strictEqual(vmfAddState("x", "rw", vmfCheckFrom({ ok: false, code: "other", error: "Done." }, [])).error, "Done.");
});

test("G1/G5: the data row label is sans, the remove title has no gap before the question mark", () => {
  const src = fs.readFileSync(path.join(__dirname, "../static/vmfolders.js"), "utf8");
  assert.ok(src.includes('row.data ? "t-md w-500" : "mono"'), "the data row label is t-md w-500, not mono");
  assert.ok(src.includes("vmf-asktitle"), "the title is a block, so the question mark sits against the code");
  const css = fs.readFileSync(path.join(__dirname, "../static/desktop.css"), "utf8");
  assert.ok(/#vmfolders \.vmf-asktitle \{ display: block; \}/.test(css));
});

test("G3: the add card's picker opens only on demand (Browse…), never on focus or click", () => {
  const src = fs.readFileSync(path.join(__dirname, "../static/vmfolders.js"), "utf8");
  assert.ok(src.includes("openOnFocus: () => false, openOnClick: () => false, openOnType: () => false"));
});

test("#341: the Read & write card says boxes can change and delete files there, and stays the default", () => {
  const src = fs.readFileSync(path.join(__dirname, "../static/vmfolders.js"), "utf8");
  const call = src.split("\n").find((l) => l.includes('vmfModeCard("rw", "rw", "Read & write"'));
  assert.ok(call, "the Read & write card is built in vmfBuildCard");
  assert.ok(call.includes("change and delete"), call);
  assert.ok(call.includes('mode !== "ro", pick'), "Read & write is on unless the add asked for read only");
  assert.ok(src.includes('mode: mode === "ro" ? "ro" : "rw"'), "the default mode is rw");
});

// The data row's lock is the vendored lock; it is an image alone (nothing beside it says why the row cannot change), so it keeps its name.
test("VM folders lock keeps its name", () => {
  const vm = require("node:vm");
  const { Node } = require("./fakedom.js");
  const doc = { createElement: (t) => new Node(t), createElementNS: (_ns, t) => new Node(t) };
  const ctx = vm.createContext({ document: doc, console });
  const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
  for (const f of ["icons.js", "iconmap.js", "svgicon.js", "spawnpreview.js", "vmfolders.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  const lock = new vm.Script("vmfLock()").runInContext(ctx);
  assert.strictEqual(lock.getAttribute("data-icon"), "lock");
  assert.strictEqual(lock.getAttribute("role"), "img");
  assert.strictEqual(lock.getAttribute("aria-label"), "Always shared, set by CuliBox");
  assert.strictEqual(lock.getAttribute("aria-hidden"), null);
  assert.deepStrictEqual(["width", "height", "viewBox"].map((k) => lock.getAttribute(k)), ["12", "12", "0 0 24 24"]);
  assert.match(lock.getAttribute("class"), /\bvmf-lock\b/, "the stylesheet's hook stays");
});

// #368: the failed card's terminal line is the command its sentence names. A disk-shrink start says to recreate, and
// `box share apply` would fail the same way; any other failure keeps the default line.
test("failed card: the terminal line and its Copy follow the job's command, else box share apply", () => {
  const vm = require("node:vm");
  const { Node } = require("./fakedom.js");
  const doc = { createElement: (t) => new Node(t), createElementNS: (_ns, t) => new Node(t) };
  const copied = [];
  const ctx = vm.createContext({ document: doc, console, copyText: (s) => copied.push(s) });
  const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
  for (const f of ["icons.js", "iconmap.js", "svgicon.js", "spawnpreview.js", "vmfolders.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  ctx.job = { state: "failed", error: "… run `culibox box setup -recreate -force` (…)", detail: "The full error is in the CuliBox log.", command: "culibox box setup -recreate -force" };
  const shrink = new vm.Script("vmfFailExtras(job)").runInContext(ctx);
  assert.strictEqual(shrink.querySelector(".vmf-cmd code").textContent, "culibox box setup -recreate -force");
  shrink.querySelector(".vmf-cmd button").onclick();
  assert.deepStrictEqual(copied, ["culibox box setup -recreate -force"]);
  ctx.job = { state: "failed", error: "The VM did not start.", detail: "The full error is in the CuliBox log." };
  const other = new vm.Script("vmfFailExtras(job)").runInContext(ctx);
  assert.strictEqual(other.querySelector(".vmf-cmd code").textContent, "culibox box share apply");
  other.querySelector(".vmf-cmd button").onclick();
  assert.deepStrictEqual(copied, ["culibox box setup -recreate -force", "culibox box share apply"]);
});

// #424: "X is not shared with the box VM" is said one way (vmNotSharedText); every place adds only its own tail and, on a Mac, the
// Share this folder… link (vmShareLink), which opens Settings > VM folders through openSafetyHome.
test("vmNotSharedText: the three states of a folder the box VM cannot use, no trailing period", () => {
  assert.strictEqual(vmNotSharedText("~/work/api", "not_shared"), "~/work/api is not shared with the box VM");
  assert.strictEqual(vmNotSharedText("~/work/api", "pending"), "~/work/api was added to the box VM folders but not applied yet");
  assert.strictEqual(vmNotSharedText("~/code", "read_only"), "~/code is a read-only box VM folder");
  assert.strictEqual(vmNotSharedText("/a/<b>", "not_shared"), "/a/<b> is not shared with the box VM", "a path is text, whatever it holds");
  assert.strictEqual(vmNotSharedText("", "not_shared"), " is not shared with the box VM", "no path: the phrase after it, for a caller that draws the path as code");
  assert.strictEqual(vmNotSharedText("~/x", "something else"), "~/x is not shared with the box VM", "an unknown state reads as the plain case");
});

function sharePage(on) {
  const doc = {};
  doc.createElement = (t) => new Node(t, doc);
  doc.getElementById = () => null;
  const opened = [];
  const ctx = vm.createContext({ document: doc });
  if (on !== undefined) ctx.vmFoldersOn = on;
  vm.runInContext(fs.readFileSync(path.join(__dirname, "..", "static", "safetyhome.js"), "utf8"), ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "..", "static", "vmfolders.js"), "utf8"), ctx);
  ctx.openSafetyHome = async (...a) => { opened.push(a); return true; }; // after the load: the script declares the real one
  return { ctx, opened };
}
const plainJSON = (x) => JSON.parse(JSON.stringify(x));

test("vmShareLink: a Share this folder… button per refused state, drawn only on a Mac (vmFoldersOn), with the path as text", async () => {
  const on = sharePage(true);
  const b = on.ctx.vmShareLink({ ok: false, state: "not_shared", folder: "/a/<b>" }, "settings");
  assert.strictEqual(b.textContent, "Share this folder…");
  assert.match(b.className, /\bsafety-home\b/);
  assert.match(b.className, /\bvm-share-link\b/);
  b.onclick({});
  await Promise.resolve();
  assert.deepStrictEqual(plainJSON(on.opened), [["vmfolder", { path: "/a/<b>", mode: "rw", from: "settings" }]]);
  // pending has its fix in Apply, so the link only opens the home (no add card)
  on.opened.length = 0;
  on.ctx.vmShareLink({ ok: false, state: "pending", folder: "~/code" }, "spawn").onclick({});
  assert.deepStrictEqual(plainJSON(on.opened), [["vmfolder", { path: "", from: "spawn" }]]);
});

// #424 host review: a read-only VM folder is one the user listed read-only on purpose. Its line says to pick a location outside
// it, so no button sits under it: an add card for that folder with Read & write picked would switch the user's share to read &
// write at the next Apply with no note (vmshares.Add treats a listed path as a mode change). Nothing preselects a listed folder's mode change.
test("vmShareLink: a read-only folder gets no button, whatever the caller", () => {
  const on = sharePage(true);
  for (const from of ["spawn", "settings", ""]) {
    assert.strictEqual(on.ctx.vmShareLink({ ok: false, state: "read_only", folder: "~/code" }, from), null, from);
  }
});

test("vmShareLink: nothing off a Mac, with the VM able to use the folder, or without an answer", () => {
  for (const off of [sharePage(false), sharePage(undefined)]) {
    assert.strictEqual(off.ctx.vmShareLink({ ok: false, state: "not_shared", folder: "~/a" }, "settings"), null);
  }
  const on = sharePage(true);
  assert.strictEqual(on.ctx.vmShareLink({ ok: true, folder: "~/a" }, "settings"), null);
  assert.strictEqual(on.ctx.vmShareLink(null, "settings"), null);
  assert.strictEqual(on.ctx.vmShareLink({ ok: false, state: "not_shared", folder: "" }, "settings").textContent, "Share this folder…", "an empty folder still opens the home");
});

// The three callers (spawnform.js, wspicker.js, copydialog.js) reach vmNotSharedText through a guarded accessor: a page where vmfolders.js did
// not load, and where there is no require (a browser), still says the plain sentence instead of throwing (#424 review).
test("the callers' accessors fall back to the plain sentence when vmfolders.js is missing and there is no require", () => {
  for (const [file, name] of [["spawnform.js", "spawnVMWords"], ["wspicker.js", "wsVMWords"], ["copydialog.js", "cdVMWords"]]) {
    const ctx = vm.createContext({});
    const src = fs.readFileSync(path.join(__dirname, "..", "static", file), "utf8");
    const at = src.indexOf("function " + name + "(");
    assert.ok(at > 0, name);
    vm.runInContext(src.slice(at, src.indexOf("\n}\n", at) + 3), ctx);
    assert.strictEqual(ctx[name]("~/a", "not_shared"), "~/a is not shared with the box VM", file);
    assert.strictEqual(ctx[name](null, "not_shared"), " is not shared with the box VM", file);
    ctx.vmNotSharedText = (p, s) => "global:" + p + ":" + s; // with it loaded, the one source wins
    assert.strictEqual(ctx[name]("~/a", "pending"), "global:~/a:pending", file);
  }
});

// #428: a row says which projects use the folder and how; a row in no box says so and offers "Use in a project…".
const { vmfUsesText, VMF_HELP_TWO_STEPS } = require("../static/vmfolders.js");

test("#428 vmfUsesText: each use with its kind, joined by ·; none says In no box yet; the data row never does", () => {
  const u = (as, profile) => ({ profile, as });
  assert.strictEqual(vmfUsesText({ uses: [u("workspace", "culibox")] }), "Workspace of culibox");
  assert.strictEqual(vmfUsesText({ uses: [u("copies", "culibox-clone")] }), "Copies of culibox-clone kept here");
  assert.strictEqual(vmfUsesText({ uses: [u("readable", "ops")] }), "Readable path of ops");
  assert.strictEqual(vmfUsesText({ uses: [u("original", "web")] }), "Original of web");
  assert.strictEqual(vmfUsesText({ uses: [u("workspace", "a"), u("readable", "b"), u("copies", "c")] }), "Workspace of a · Readable path of b · Copies of c kept here");
  assert.strictEqual(vmfUsesText({ uses: [] }), "In no box yet");
  assert.strictEqual(vmfUsesText({}), "In no box yet");
  assert.strictEqual(vmfUsesText({ data: true, uses: [] }), "Every box", "the data row has its own words, never In no box yet");
  assert.strictEqual(vmfUsesText({ uses: [{ profile: "x", as: "something-new" }] }), "Used by x", "an unknown kind still names the project");
});

test("#428 model: a row in no box says In no box yet and carries noBox; a used row and the data row do not", () => {
  const view = {
    state: "applied",
    rows: [
      row("/code/culibox", { used_by: ["culibox"], uses: [{ profile: "culibox", as: "workspace" }] }),
      row("/code/new", { uses: [] }),
      row("/code/two", { used_by: ["a", "b"], uses: [{ profile: "a", as: "workspace" }, { profile: "b", as: "readable" }] }),
      row("/gone", { uses: [], pending: "removed" }),
    ],
  };
  const m = vmfModel(view);
  assert.deepStrictEqual(m.rows.map((r) => r.usedText), ["Workspace of culibox", "In no box yet", "Workspace of a · Readable path of b", "In no box yet", "Every box"]);
  assert.deepStrictEqual(m.rows.map((r) => !!r.noBox), [false, true, false, false, false], "a folder being removed gets no offer; the data row neither");
  assert.strictEqual(m.rows[4].data, true);
  assert.strictEqual(m.rows[4].usedText, "Every box");
  const p = vmfPhoneModel(m);
  assert.deepStrictEqual(p.rows.map((r) => r.usedText), m.rows.map((r) => r.usedText));
  assert.deepStrictEqual(p.rows.map((r) => !!r.noBox), [false, true, false, false, false]);
});

test("#428 model: a boxed session running there still reads as running sessions (it is in a box), with the offer", () => {
  const m = vmfModel({ state: "applied", rows: [row("/x", { uses: [], running: 2 })] });
  assert.strictEqual(m.rows[0].usedText, "2 running sessions");
  assert.strictEqual(m.rows[0].noBox, true);
});

test("#428 Add card line text", () => {
  assert.strictEqual(VMF_HELP_TWO_STEPS, "The box VM seeing a folder does not put it in a box: a project uses it as its workspace or a readable path.");
});

function vmfPage(extra) {
  const doc = {};
  doc.createElement = (t) => new Node(t, doc);
  doc.createElementNS = (_ns, t) => new Node(t, doc);
  doc.createTextNode = (t) => { const n = new Node("#text", doc); n.own = String(t); return n; };
  doc.getElementById = () => null; // no settings modal: the phone's list is drawn when asked
  const calls = [];
  const ctx = vm.createContext(Object.assign({ document: doc, console, useCalls: calls }, extra || {}));
  const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
  for (const f of ["icons.js", "iconmap.js", "svgicon.js", "spawnpreview.js", "vmfolders.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  // vmfolders.js declares vmfUseInProject itself (#428); a test that passes its own stand-in gets it back after the load.
  if (extra && extra.vmfUseInProject) ctx.vmfUseInProject = extra.vmfUseInProject;
  return { ctx, calls };
}
const walk = (n, f, out = []) => { if (f(n)) out.push(n); for (const c of n.children || []) walk(c, f, out); return out; };
const useBtns = (n) => walk(n, (x) => x.tag === "button" && x.textContent === "Use in a project…");

test("#428 desktop row: the button only on a row in no box; its click calls vmfUseInProject(path); a missing function is a no-op", () => {
  const { ctx, calls } = vmfPage({ vmfUseInProject: (p) => calls.push(p) });
  const m = new vm.Script("vmfModel").runInContext(ctx)({ state: "applied", rows: [row("/code/new", { uses: [] }), row("/code/culibox", { uses: [{ profile: "culibox", as: "workspace" }] })] });
  const rowEl = new vm.Script("vmfRowEl").runInContext(ctx);
  const a = rowEl(m.rows[0], false), b = rowEl(m.rows[1], false), d = rowEl(m.rows[2], false);
  assert.strictEqual(useBtns(a).length, 1);
  assert.strictEqual(useBtns(b).length, 0);
  assert.strictEqual(useBtns(d).length, 0, "the data row");
  assert.ok(walk(a, (x) => x.textContent === "In no box yet").length > 0);
  useBtns(a)[0].onclick();
  assert.deepStrictEqual(calls, ["/Users/me/code/new"]);
  const bare = vmfPage();
  const rb = new vm.Script("vmfRowEl").runInContext(bare.ctx)(m.rows[0], false);
  assert.doesNotThrow(() => useBtns(rb)[0].onclick());
});

test("#428 phone row: the same button and text", () => {
  const { ctx, calls } = vmfPage({ vmfUseInProject: (p) => calls.push(p) });
  const m = vmfPhoneModel(new vm.Script("vmfModel").runInContext(ctx)({ state: "applied", rows: [row("/code/new", { uses: [] }), row("/code/culibox", { uses: [{ profile: "culibox", as: "workspace" }] })] }));
  const prow = new vm.Script("vmfPhoneRow").runInContext(ctx);
  const a = prow(m.rows[0], false), b = prow(m.rows[1], false);
  assert.strictEqual(useBtns(a).length, 1);
  assert.strictEqual(useBtns(b).length, 0);
  assert.ok(walk(a, (x) => x.textContent === "In no box yet").length > 0);
  useBtns(a)[0].onclick();
  assert.deepStrictEqual(calls, ["/Users/me/code/new"]);
});

// Drives vmfBuildCard itself: the line is drawn inside the mode fieldset, on the page and on the phone.
for (const phone of [false, true]) {
  test("#428 Add card (" + (phone ? "phone" : "desktop") + ") draws the two-steps line under the mode cards", () => {
    const { ctx } = vmfPage();
    const slot = new Node("div", ctx.document);
    ctx.document.getElementById = (id) => id === "vmf-card-slot" ? slot : id === "settings-modal" && !phone ? { classList: { contains: (c) => c === "as-page" } } : null;
    ctx.document.querySelector = () => null;
    const mk = ctx.document.createElement;
    ctx.document.createElement = (t) => Object.assign(mk(t), { addEventListener() {} });
    new vm.Script('vmfBuildCard("", "rw", "")').runInContext(ctx);
    const fsets = walk(slot, (x) => x.tag === "fieldset" && /\bvmf-modes\b/.test(x.className));
    assert.strictEqual(fsets.length, 1);
    const ps = walk(fsets[0], (x) => x.tag === "p" && /\bvmf-twosteps\b/.test(x.className));
    assert.strictEqual(ps.length, 1);
    assert.strictEqual(ps[0].textContent, VMF_HELP_TWO_STEPS);
    assert.ok(fsets[0].children.indexOf(ps[0]) > fsets[0].children.findIndex((c) => /\bvmf-optrow\b/.test(c.className)), "after the mode cards");
  });
}

// A Browse pick sets the field in code (no input event), so the card must drop the last path's dry-run answer itself: else, until
// the new answer, the note names the read-only folders of the path before (host review 2026-12-10).
test("Add card (desktop): a Browse pick drops the last path's answer, so its note never names another path's folders", () => {
  const { ctx } = vmfPage();
  const slot = new Node("div", ctx.document);
  ctx.document.getElementById = (id) => id === "vmf-card-slot" ? slot : id === "settings-modal" ? { classList: { contains: (c) => c === "as-page" } } : null;
  ctx.document.querySelector = () => null;
  const mk = ctx.document.createElement;
  ctx.document.createElement = (t) => Object.assign(mk(t), { addEventListener() {} });
  let picker = null;
  ctx.createWsPicker = (o) => { picker = o; return { set: (v) => { o.input.value = v; }, isOpen: () => false }; };
  ctx.setTimeout = () => 0;
  ctx.clearTimeout = () => {};
  new vm.Script('vmfBuildCard("~/a", "rw", "")').runInContext(ctx);
  assert.ok(picker, "the desktop card uses the picker");
  const run = (src) => new vm.Script(src).runInContext(ctx);
  run('vmfCard.check = { kind: "ok", absorbedRO: ["~/a/x"] }; vmfCardSync();');
  assert.match(run("vmfCard.els.msg.textContent"), /~\/a\/x/, "the note for ~/a");
  picker.input.value = "~/b";
  picker.onPick();
  assert.strictEqual(run("vmfCard.check"), null, "the answer for ~/a is dropped");
  assert.doesNotMatch(run("vmfCard.els.msg.textContent"), /~\/a\/x/);
});

test("#428 a running-sessions row is not muted; In no box yet is; the button's name starts with its words", () => {
  const { ctx } = vmfPage();
  const m = new vm.Script("vmfModel").runInContext(ctx)({ state: "applied", rows: [row("/a", { uses: [], running: 2 }), row("/b", { uses: [] })] });
  const rowEl = new vm.Script("vmfRowEl").runInContext(ctx);
  const cellOf = (el) => walk(el, (x) => x.tag === "td")[2];
  assert.doesNotMatch(cellOf(rowEl(m.rows[0], false)).className, /muted/);
  assert.match(cellOf(rowEl(m.rows[1], false)).className, /muted/);
  const b = useBtns(rowEl(m.rows[1], false))[0];
  assert.strictEqual(b.getAttribute("aria-label"), "Use in a project: ~/b");
  assert.ok(b.getAttribute("aria-label").startsWith(b.textContent.replace("…", "")));
});

// ---- #428 Use in a project…: the dialog and what follows it ---------------------------------------------------

// A page that runs the real vmfUseInProject with stand-ins for the ask, the two openers and the toast. `answer(opts, sel)` plays the user.
function usePage(over) {
  const asks = [], toasts = [], opened = [];
  const box = Object.assign({
    asks, toasts, opened, window: { innerWidth: 1280 }, Promise,
    mobileActive: (w) => w <= 700,
    profiles: [
      { name: "ops", runtime: "box", editable: true, default_cwd: "/work/ops" }, { name: "<b>hostile</b>", runtime: "box", default_cwd: "/work/h" },
      { name: "laptop-only", runtime: "host", editable: true, default_cwd: "/work/l" }, { name: "claude", runtime: "box", editable: false },
    ],
    askDialog: async (opts) => {
      asks.push(opts);
      const sel = (opts.extra || []).flatMap((n) => walk(n, (x) => x.tag === "select"))[0];
      if (box.pick && sel) sel.value = box.pick;
      return { outcome: box.outcome || "confirm", value: "" };
    },
    pfvAddFolder: async (n, p) => { opened.push(["desk", n, p]); return box.said || "added"; },
    pfPhoneAddFolder: async (n, p) => { opened.push(["phone", n, p]); return box.said || "added"; },
    showToast: (m, o) => toasts.push([m, !!(o && o.error)]),
  }, over || {});
  const { ctx } = vmfPage(box);
  return { box, ctx, run: (p) => new vm.Script("vmfUseInProject").runInContext(ctx)(p) };
}
const selects = (opts) => (opts.extra || []).flatMap((n) => walk(n, (x) => x.tag === "select"));

test("#428 Use in a project: the select lists the boxed, editable projects by name, as text; confirm is Open project", async () => {
  const u = usePage();
  await u.run("/Users/me/<i>notes</i>");
  const o = u.box.asks[0];
  assert.strictEqual(o.title, "Use /Users/me/<i>notes</i> in a project");
  assert.strictEqual(o.confirmLabel, "Open project");
  const sel = selects(o);
  assert.strictEqual(sel.length, 1);
  const opts = sel[0].children.filter((c) => c.tag === "option");
  assert.deepStrictEqual(opts.map((c) => c.textContent), ["<b>hostile</b>", "ops"], "boxed and editable only, A-Z");
  assert.deepStrictEqual(opts.map((c) => c.value), ["<b>hostile</b>", "ops"]);
  assert.strictEqual((o.extra || []).flatMap((n) => walk(n, (x) => x.tag === "b")).length, 0, "no markup from a name: the dialog's own nodes hold none");
  assert.deepStrictEqual(u.box.opened, [["desk", "<b>hostile</b>", "/Users/me/<i>notes</i>"]], "the first project is the one selected when the user changes nothing");
});

test("#428 Use in a project: the select is ordered like the nav, projects A-Z then templates, so Desk is never the preselected one", async () => {
  const u = usePage({
    profiles: [
      { name: "Desk", runtime: "box", desk: true, editable: true },
      { name: "tpl", runtime: "box", editable: true },
      { name: "zeta", runtime: "box", editable: true, default_cwd: "/work/zeta" },
      { name: "alpha", runtime: "box", editable: true, default_cwd: "/work/alpha" },
      { name: "copy", runtime: "box", editable: true, clone_of: "/work/orig" },
    ],
  });
  await u.run("/Users/me/notes");
  const opts = selects(u.box.asks[0])[0].children.filter((c) => c.tag === "option");
  assert.deepStrictEqual(opts.map((c) => c.value), ["alpha", "copy", "zeta", "Desk", "tpl"]);
  assert.deepStrictEqual(u.box.opened, [["desk", "alpha", "/Users/me/notes"]]);
});

test("#428 Use in a project: the pick, not the first, is opened; desktop and phone", async () => {
  const d = usePage({ pick: "<b>hostile</b>" });
  assert.strictEqual(await d.run("/Users/me/notes"), "added");
  assert.deepStrictEqual(d.box.opened, [["desk", "<b>hostile</b>", "/Users/me/notes"]]);
  const p = usePage({ pick: "ops", window: { innerWidth: 390 } });
  assert.strictEqual(await p.run("/Users/me/notes"), "added");
  assert.deepStrictEqual(p.box.opened, [["phone", "ops", "/Users/me/notes"]]);
  assert.deepStrictEqual(p.box.toasts, [], "added needs no word: the new line is on screen");
});

test("#428 Use in a project: no boxed project says so, draws no select and opens nothing", async () => {
  const u = usePage({ profiles: [{ name: "laptop-only", runtime: "host", editable: true }] });
  assert.strictEqual(await u.run("/Users/me/notes"), "none");
  const o = u.box.asks[0];
  assert.strictEqual(selects(o).length, 0);
  const text = (o.extra || []).map((n) => n.textContent).join("|");
  assert.ok(text.includes("No project runs in a box yet."), text);
  assert.strictEqual(o.footless, true, "no footer: there is nothing to confirm");
  assert.strictEqual(o.confirmLabel, undefined, "no OK button");
  assert.deepStrictEqual(u.box.opened, []);
});

test("#428 Use in a project: cancel opens nothing; a path-less call asks nothing", async () => {
  const u = usePage({ outcome: "cancel" });
  assert.strictEqual(await u.run("/Users/me/notes"), "cancel");
  assert.deepStrictEqual(u.box.opened, []);
  assert.strictEqual(await u.run(""), "unavailable");
  assert.strictEqual(u.box.asks.length, 1);
});

test("#428 Use in a project: present, refused and unavailable are said; a throw is an error toast", async () => {
  const say = async (said) => { const u = usePage({ said, pick: "ops" }); await u.run("/Users/me/notes"); return u.box.toasts; };
  assert.deepStrictEqual(await say("present"), [["/Users/me/notes is already a readable path of ops. Save it there if it is not saved yet.", false]]);
  assert.deepStrictEqual(await say("refused"), [["Settings holds unsaved changes. Save or discard them, then open it again.", false]]);
  assert.deepStrictEqual(await say("unavailable"), [["Could not open the project ops here.", false]]);
  const t = usePage({ pick: "ops", pfvAddFolder: async () => { throw new Error("boom"); } });
  await t.run("/Users/me/notes");
  assert.deepStrictEqual(t.box.toasts, [["boom", true]]);
});

test("#428 Use in a project: the opener runs after the ask has closed (the ask resolved first)", async () => {
  const order = [];
  const u = usePage({
    askDialog: async () => { order.push("ask"); await Promise.resolve(); order.push("closed"); return { outcome: "confirm", value: "" }; },
    pfvAddFolder: async () => { order.push("open"); return "added"; },
  });
  await u.run("/Users/me/notes");
  assert.deepStrictEqual(order, ["ask", "closed", "open"]);
});

// ---- #428: the readable-path line (vmrpMount) -------------------------------------------------------------------------------

// A page with a mocked /api/vm-folders/check, a stand-in safetyHomeLink that records what it was given, and timers the test runs.
function rpPage(over) {
  const box = { vmFoldersOn: true, gets: [], timers: [], links: [], answers: {}, ctxs: [] };
  box.globalThis = box;
  Object.assign(box, {
    api: async (p) => {
      box.gets.push(p);
      const path = decodeURIComponent(p.split("path=")[1]);
      const a = box.answers[path];
      if (a instanceof Error) throw a;
      return a === undefined ? { state: "shared", read_only: false } : a;
    },
    setTimeout: (fn, ms) => { box.timers.push({ fn, ms }); return box.timers.length; },
    clearTimeout: (id) => { if (box.timers[id - 1]) box.timers[id - 1].gone = true; },
    safetyHomeLink: (label, state, ctx, o) => {
      box.ctxs.push([label, state, ctx, o && o.cls]);
      const b = new Node("button", box.document);
      b.textContent = label;
      return b;
    },
  }, over || {});
  const t = vmfPage(box);
  box.document = t.ctx.document;
  const mount = (host) => new vm.Script("vmrpMount").runInContext(t.ctx)(host || new Node("div", t.ctx.document));
  // The timers a test runs: the debounce ones that were set and not cleared.
  const flush = async () => { for (const tm of box.timers.splice(0)) if (!tm.gone) await tm.fn(); await new Promise((r) => setImmediate(r)); };
  const settle = () => new Promise((r) => setImmediate(r));
  return { ctx: t.ctx, box, mount, flush, settle };
}
const lineTexts = (host) => walk(host, (x) => x.className.split(" ").includes("vmrp-line")).map((p) => p.children.map((c) => c.textContent).join("|"));

test("#428 readable line: not_shared and pending draw the #424 sentence and Share this folder…; shared and anything else draw nothing", async () => {
  const p = rpPage();
  p.box.answers = { "/Users/me/a": { state: "not_shared" }, "/Users/me/b": { state: "pending" }, "/Users/me/c": { state: "shared" }, "/Users/me/d": { state: "weird" } };
  const host = new Node("div", p.ctx.document);
  p.mount(host).set(["/Users/me/a", "/Users/me/b", "/Users/me/c", "/Users/me/d"], 0);
  await p.settle();
  assert.deepStrictEqual(lineTexts(host), [
    "/Users/me/a is not shared with the box VM, so a box can’t read it.|Share this folder…",
    "/Users/me/b was added to the box VM folders but not applied yet, so a box can’t read it.|Open VM folders",
  ]);
  // not_shared: the add card filled in, read only (a readable path is never writable); pending: already listed, so the list only.
  assert.deepStrictEqual(p.box.ctxs.map((c) => [c[1], c[2].path, c[2].mode, c[2].from]), [["vmfolder", "/Users/me/a", "ro", "settings"], ["vmfolder", "", undefined, "settings"]]);
});

test("#428 readable line: nothing is asked off a Mac, for a relative or blank path, or twice for one path; a failed check draws nothing and is asked again", async () => {
  const off = rpPage({ vmFoldersOn: false });
  const h0 = new Node("div", off.ctx.document);
  off.mount(h0).set(["/Users/me/a"], 0);
  await off.settle();
  assert.deepStrictEqual(off.box.gets, []);
  assert.deepStrictEqual(lineTexts(h0), []);
  const p = rpPage();
  p.box.answers = { "/Users/me/a": { state: "not_shared" }, "/Users/me/bad": new Error("boom"), "/Users/me/null": null };
  const host = new Node("div", p.ctx.document);
  const m = p.mount(host);
  m.set(["relative/path", "", "  ", "~/home", "/Users/me/a", "/Users/me/a"], 0);
  await p.settle();
  assert.deepStrictEqual(p.box.gets, ["/api/vm-folders/check?path=%2FUsers%2Fme%2Fa"], "one request, for the one absolute path");
  m.set(["/Users/me/a"], 0);
  await p.settle();
  assert.strictEqual(p.box.gets.length, 1, "the answer is cached per path");
  m.set(["/Users/me/bad", "/Users/me/null"], 0);
  await p.settle();
  assert.deepStrictEqual(lineTexts(host), [], "a failed or empty check draws nothing and shows no error");
  m.set(["/Users/me/bad"], 0);
  await p.settle();
  assert.strictEqual(p.box.gets.filter((g) => g.includes("bad")).length, 2, "a failure is not kept");
});

test("#428 readable line: an edit waits 400 ms, clears the old line at once, and a stale answer never paints", async () => {
  const p = rpPage();
  p.box.answers = { "/Users/me/a": { state: "not_shared" }, "/Users/me/b": { state: "pending" } };
  const host = new Node("div", p.ctx.document);
  const m = p.mount(host);
  m.set(["/Users/me/a"], 0);
  await p.settle();
  assert.strictEqual(lineTexts(host).length, 1);
  m.set(["/Users/me/b"], 400);
  assert.deepStrictEqual(lineTexts(host), [], "the line for the old text is gone before the new answer");
  assert.deepStrictEqual(p.box.timers.map((t) => t.ms), [400]);
  assert.strictEqual(p.box.gets.length, 1, "nothing asked until the pause ends");
  m.set(["/Users/me/a"], 400);
  assert.strictEqual(p.box.timers[0].gone, true, "typing again restarts the wait");
  await p.flush();
  assert.strictEqual(lineTexts(host).length, 1);
  assert.ok(lineTexts(host)[0].startsWith("/Users/me/a is not shared"));
  // A slow answer for text that is no longer there.
  let release;
  p.ctx.api = (u) => new Promise((r) => { release = () => r({ state: "not_shared" }); p.box.gets.push(u); });
  m.set(["/Users/me/slow"], 0);
  await p.settle();
  m.set([], 0);
  release();
  await p.settle();
  assert.deepStrictEqual(lineTexts(host), []);
});

test("#428 readable line: the cache is dropped when the VM folders list changes; a path is text, never markup", async () => {
  const p = rpPage();
  p.box.answers = { "/Users/me/<img src=x onerror=alert(1)>": { state: "not_shared" } };
  const host = new Node("div", p.ctx.document);
  const m = p.mount(host);
  m.set(["/Users/me/<img src=x onerror=alert(1)>"], 0);
  await p.settle();
  assert.strictEqual(lineTexts(host)[0].split("|")[0], "/Users/me/<img src=x onerror=alert(1)> is not shared with the box VM, so a box can’t read it.");
  assert.strictEqual(walk(host, (x) => x.tag === "img").length, 0);
  p.box.answers["/Users/me/<img src=x onerror=alert(1)>"] = { state: "shared" };
  m.set(["/Users/me/<img src=x onerror=alert(1)>"], 0);
  await p.settle();
  assert.strictEqual(lineTexts(host).length, 1, "still the cached answer");
  new vm.Script("vmfSetView").runInContext(p.ctx)({ state: "applied", rows: [] });
  m.set(["/Users/me/<img src=x onerror=alert(1)>"], 0);
  await p.settle();
  assert.deepStrictEqual(lineTexts(host), [], "a new list: asked again, now shared");
});

test("#428 readable line: a file path offers its folder; a pending path's link is labelled for what it opens", async () => {
  const p = rpPage();
  p.box.answers = {
    "/Users/me/docs/todo.md": { state: "not_shared", folder: "/Users/me/docs" },
    "/Users/me/dir": { state: "not_shared", folder: "/Users/me/dir" },
    "/Users/me/old": { state: "not_shared" }, // an older server: no folder, the path itself
    "/Users/me/p": { state: "pending", folder: "/Users/me" },
  };
  const host = new Node("div", p.ctx.document);
  p.mount(host).set(["/Users/me/docs/todo.md", "/Users/me/dir", "/Users/me/old", "/Users/me/p"], 0);
  await p.settle();
  assert.deepStrictEqual(lineTexts(host).map((l) => l.split("|")[0]), [
    "/Users/me/docs/todo.md is not shared with the box VM, so a box can’t read it.", // the sentence names the path the user typed
    "/Users/me/dir is not shared with the box VM, so a box can’t read it.",
    "/Users/me/old is not shared with the box VM, so a box can’t read it.",
    "/Users/me/p was added to the box VM folders but not applied yet, so a box can’t read it.",
  ]);
  assert.deepStrictEqual(p.box.ctxs.map((c) => [c[0], c[2].path, c[2].mode]), [
    ["Share this folder…", "/Users/me/docs", "ro"], ["Share this folder…", "/Users/me/dir", "ro"], ["Share this folder…", "/Users/me/old", "ro"], ["Open VM folders", "", undefined],
  ]);
  // vmrpState still answers the state alone.
  assert.strictEqual(await new vm.Script("vmrpState").runInContext(p.ctx)("/Users/me/docs/todo.md"), "not_shared");
});

test("desktop.css keeps the strip's status on one line, however long the sentence beside it", () => {
  const css = require("node:fs").readFileSync(require("node:path").join(__dirname, "..", "static", "desktop.css"), "utf8");
  assert.match(css, /#vmfolders \.vmf-status \{ flex: none; white-space: nowrap; font-weight: 500; \}/);
});
