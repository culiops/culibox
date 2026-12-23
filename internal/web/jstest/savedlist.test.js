"use strict";
// savedlist.js: the list of saved prompts and commands, its form, the project page's row, and what a project delete says. The rules of
// which item is shown where are savedmodel.test.js's.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { svPage, err, IT, settle } = require("./svpage.js");

const P = "culipulse";
const REVIEW = IT("a1", { name: "Review my changes", text: "Review the uncommitted changes.\nWorst first." });
const PLAN = IT("a2", { name: "Plan, do not apply", project: P, text: "Run terraform plan." });
const FMT = IT("a3", { name: "Format check", kind: "command", project: P, text: "terraform fmt -check" });
const WHAT = IT("a4", { name: "What changed", kind: "command", text: "git status -s" });
const LEFT = IT("a5", { name: "Old one", project: "gone-app", gone: true, text: "x y" });
const FOUR = [REVIEW, PLAN, FMT, WHAT];
const same = (a, b, msg) => assert.ok(a === b, msg || "another node");
const later = () => { let go, fail; const p = new Promise((a, b) => { go = a; fail = b; }); return Object.assign(p, { go, fail }); };
const saved = (method, url, body) => Object.assign(IT(method === "PUT" ? url.split("/").pop() : "new1"), body, { rev: (body.rev || 0) + 1, secret_ok: undefined });
const shown = (t) => (t.el("saved-form").hidden ? "list" : "form");

// --- the list --------------------------------------------------------------------------------------------------

test("the list: two headings, the project's own first, then the ones for all projects, each with its first line", async () => {
  const t = svPage({ items: FOUR });
  assert.strictEqual(await t.open(P), true);
  assert.strictEqual(t.modal.open, true);
  assert.strictEqual(t.el("saved-title").textContent, "Saved prompts and commands");
  assert.deepStrictEqual(t.heads(), ["PromptsAdd prompt", "CommandsAdd command"]);
  assert.deepStrictEqual(t.texts("svl-name"), ["Plan, do not apply", "Review my changes", "Format check", "What changed"]);
  assert.deepStrictEqual(t.texts("svl-tag"), ["all projects", "all projects"]);
  assert.deepStrictEqual(t.texts("svl-line"), ["Run terraform plan.", "Review the uncommitted changes.", "terraform fmt -check", "git status -s"]);
  assert.strictEqual(t.row("Review my changes").title, REVIEW.text, "the whole text is one hover away");
  assert.deepStrictEqual(t.row("Format check").querySelectorAll("button").map((b) => [b.textContent, b.getAttribute("aria-label")]), [["Edit", "Edit Format check"], ["Delete", "Delete Format check"]]);
  assert.strictEqual(t.el("saved-foot").hidden, true, "the list has nothing to save");
});

test("an empty kind is one line with its Add button; another project's items are not listed", async () => {
  const t = svPage({ items: [IT("z", { project: "docs" }), FMT] });
  await t.open(P);
  assert.deepStrictEqual(t.heads(), ["PromptsNothing saved yetAdd prompt", "CommandsAdd command"]);
  assert.deepStrictEqual(t.texts("svl-name"), ["Format check"]);
});

test("no project, or one that is gone: the all-projects items only, and a new item is for all projects", async () => {
  for (const p of ["", "no-such", undefined]) {
    const t = svPage({ items: FOUR, api: saved });
    await t.open(p);
    assert.deepStrictEqual(t.texts("svl-name"), ["Review my changes", "What changed"]);
    t.btn("Add prompt").click();
    assert.deepStrictEqual(t.texts("svl-for", t.modal), ["All projects"]);
    t.type("saved-name", "A");
    t.type("saved-text", "b c");
    t.btn("Save").click();
    await settle();
    assert.strictEqual(t.sent("POST")[0][2].project, "");
  }
});

test("items of a deleted project are listed apart, wherever the list was opened, and can be deleted or moved", async () => {
  const t = svPage({ items: [...FOUR, LEFT], api: (m, u, b) => (m === "DELETE" ? null : saved(m, u, b)) });
  await t.open(P);
  assert.strictEqual(t.heads()[2], "From deleted projects");
  assert.deepStrictEqual(t.texts("svl-tag", t.row("Old one")), ["prompt, gone-app"]);
  t.btn("Edit", t.row("Old one")).click();
  assert.strictEqual(t.el("saved-go").disabled, true, "it must be told where it goes");
  assert.match(t.el("saved-err-for").textContent, /^Its project gone-app no longer exists/);
  const radio = t.modal.querySelectorAll("input").filter((i) => i.type === "radio");
  assert.deepStrictEqual(radio.map((r) => !!r.checked), [false, false]);
  radio[0].checked = true;
  radio[0].dispatchEvent({ type: "change" });
  assert.strictEqual(t.el("saved-err-for").textContent, "");
  t.btn("Save").click();
  await settle();
  assert.deepStrictEqual(t.sent("PUT")[0].slice(1), ["/api/saved/a5", { rev: 1, name: "Old one", project: P, text: "x y" }]);
  assert.strictEqual(t.heads().length, 2, "none is left");
});

test("hostile names and texts are text, never markup", async () => {
  const bad = '<img src=x onerror="1">';
  const t = svPage({ items: [IT("h", { name: bad, text: bad }), IT("g", { name: bad + "2", project: bad, gone: true })], api: () => { throw err(400, "bad_saved", bad); } });
  await t.open(P); // the fake nodes throw on innerHTML
  assert.strictEqual(t.modal.querySelectorAll("img").length, 0);
  assert.strictEqual(t.texts("svl-name")[0], bad);
  t.btn("Edit", t.row(bad)).click();
  assert.deepStrictEqual([t.el("saved-name").value, t.el("saved-text").value], [bad, bad]);
  t.type("saved-text", "b c");
  t.btn("Save").click();
  await settle();
  assert.strictEqual(t.el("saved-err-text").textContent, bad);
});

test("a failed read says so with Try again, and with the server's reason; what was read before stays", async () => {
  let ans = () => { throw err(409, "saved_unreadable", "The saved list could not be read. Fix it."); };
  const t = svPage({ items: () => ans() });
  await t.open(P);
  assert.deepStrictEqual(t.texts("svl-fail"), ["The saved list could not be loaded.Try againThe saved list could not be read. Fix it."]);
  assert.deepStrictEqual(t.heads(), []);
  const again = t.btn("Try again");
  again.focus();
  ans = () => FOUR;
  again.click();
  await settle();
  assert.strictEqual(t.rows().length, 4);
  same(t.doc.activeElement, t.btn("Add prompt"), "the button is gone: the focus stays in the list");
  ans = () => { throw new TypeError("Failed to fetch"); };
  await t.box.svLoad();
  assert.deepStrictEqual(t.texts("svl-fail"), ["The saved list could not be loaded.Try again"]);
  assert.strictEqual(t.rows().length, 4);
});

test("one read at a time, and an answer older than a save is not shown", async () => {
  const first = later();
  let n = 0;
  const t = svPage({ items: () => (++n === 1 ? first : [PLAN, IT("new1", { name: "New", project: P })]), api: saved });
  const a = t.box.svLoad(), b = t.box.svLoad();
  same(a, b);
  t.box.svSaveForm({ kind: "prompt", name: "New", project: P, text: "a b" });
  t.type("saved-name", "New ");
  t.btn("Save").click();
  await settle();
  first.go([PLAN]); // asked before the save
  assert.deepStrictEqual((await a).map((x) => x.id), ["a2", "new1"]);
  assert.strictEqual(t.sent("GET").length, 2);
});

test("a repaint keeps the nodes and the focus", async () => {
  let items = FOUR;
  const t = svPage({ items: () => items });
  await t.open(P);
  const row = t.row("Format check"), btn = t.btn("Delete", row);
  btn.focus();
  items = [IT("a0", { name: "Aaa", project: P }), ...FOUR];
  await t.box.svLoad();
  same(t.row("Format check"), row);
  same(t.doc.activeElement, btn);
  items = items.map((i) => (i.id === "a3" ? Object.assign({}, i, { text: "other" }) : i));
  await t.box.svLoad();
  same(t.doc.activeElement, t.btn("Delete", t.row("Format check")), "the row was drawn again: the same button of it");
  items = items.filter((i) => i.id !== "a3");
  await t.box.svLoad();
  same(t.doc.activeElement, t.btn("Edit", t.row("What changed")), "the row is gone: the one in its place");
});

test("never at 700 px or below: no dialog and no request", async () => {
  const t = svPage({ width: 700, items: FOUR });
  assert.strictEqual(await t.open(P), false);
  assert.strictEqual(t.box.svSaveForm({ kind: "prompt", text: "a b", project: P }), false);
  assert.deepStrictEqual([t.modal.open, t.box.reqs], [undefined, []]);
});

// --- Start ------------------------------------------------------------------------------------------------------

test("Start is on a prompt, before Edit; never on a command or on what a deleted project left", async () => {
  const t = svPage({ items: [...FOUR, LEFT] });
  await t.open(P);
  const labels = (name) => t.row(name).querySelectorAll("button").map((b) => b.textContent);
  assert.deepStrictEqual(labels("Review my changes"), ["Start", "Edit", "Delete"]);
  assert.deepStrictEqual(labels("Format check"), ["Edit", "Delete"]);
  assert.deepStrictEqual(labels("Old one"), ["Edit", "Delete"]);
  assert.strictEqual(t.btn("Start", t.row("Review my changes")).getAttribute("aria-label"), "Start Review my changes");
});

test("Start that cannot start is off, says why on hover, and a press writes it on the row", async () => {
  const word = IT("b1", { name: "Go on", text: "continue", starts: false });
  for (const [project, item, why] of [[P, word, "One word works in a running session only"], ["bash", REVIEW, "bash takes no first message"], ["", REVIEW, "No project takes a first message"]]) {
    const t = svPage({ items: [item], profiles: [{ name: "bash" }].concat(project === P ? [{ name: P, accepts_prompt: true }] : []) });
    await t.open(project);
    const b = () => t.btn("Start", t.row(item.name));
    assert.deepStrictEqual([b().getAttribute("aria-disabled"), b().title], ["true", why]);
    b().click();
    await settle();
    assert.deepStrictEqual(t.texts("svl-note"), [why]);
    assert.strictEqual(b().getAttribute("aria-disabled"), "true");
    assert.deepStrictEqual([t.box.starts.length, t.modal.open], [0, true], why);
  }
});

test("Start: the item as it is shown, for the page's project; the list says so while it is planned, and goes when it may go on", async () => {
  const t = svPage({ items: FOUR });
  await t.open(P);
  t.btn("Start", t.row("Review my changes")).click();
  t.btn("Start", t.row("Plan, do not apply")).click(); // one at a time
  await settle();
  assert.deepStrictEqual(t.box.starts.map((s) => [s.item.id, s.item.text, s.project]), [["a1", REVIEW.text, P]]);
  assert.strictEqual(t.btn("Start", t.row("Review my changes")).getAttribute("aria-disabled"), "true");
  await t.fire(1000);
  assert.ok(t.btn("Starting…", t.row("Review my changes")));
  assert.strictEqual(t.modal.open, true);
  assert.strictEqual(t.box.starts[0].how.go(), true);
  await settle();
  assert.strictEqual(t.modal.open, false);
});

test("Start refused before anything opened: the row says why and Start works again", async () => {
  const t = svPage({ items: FOUR });
  await t.open(P);
  t.btn("Start", t.row("Review my changes")).click();
  t.box.starts[0].how.say("Another session is starting. Try again when it is open.");
  t.box.starts[0].done(false);
  await settle();
  assert.deepStrictEqual(t.texts("svl-note"), ["Another session is starting. Try again when it is open."]);
  assert.strictEqual(t.btn("Start", t.row("Review my changes")).getAttribute("aria-disabled"), null);
  t.btn("Start", t.row("Review my changes")).click();
  assert.strictEqual(t.box.starts.length, 2);
  assert.deepStrictEqual(t.texts("svl-note"), []);
});

test("the person went on while a start was planned: it does not go on, and drops nothing", async () => {
  // Closed.
  let t = svPage({ items: FOUR });
  await t.open(P);
  t.btn("Start", t.row("Review my changes")).click();
  await t.key("Escape");
  assert.strictEqual(t.box.starts[0].how.go(), false);
  await t.open(P);
  assert.strictEqual(t.box.starts[0].how.go(), false, "nor in a list opened again");
  assert.strictEqual(t.modal.open, true);
  // Typing in the form.
  t = svPage({ items: FOUR });
  await t.open(P);
  t.btn("Start", t.row("Review my changes")).click();
  t.btn("Add prompt").click();
  t.type("saved-text", "half written");
  assert.strictEqual(t.box.starts[0].how.go(), false);
  assert.deepStrictEqual([t.modal.open, t.el("saved-text").value], [true, "half written"]);
  // Asked whether to delete.
  t = svPage({ items: FOUR });
  await t.open(P);
  t.btn("Start", t.row("Review my changes")).click();
  t.btn("Delete", t.row("Review my changes")).click();
  await settle();
  assert.strictEqual(t.box.starts[0].how.go(), false);
  assert.strictEqual(t.modal.open, true);
});

// --- the form --------------------------------------------------------------------------------------------------

test("adding a prompt: Save is off while a field is empty, then the item is in the list and has the focus", async () => {
  const t = svPage({ items: FOUR, api: saved });
  await t.open(P);
  t.btn("Add prompt").click();
  assert.strictEqual(shown(t), "form");
  assert.deepStrictEqual([t.el("saved-title").textContent, t.el("saved-text").tag], ["Add prompt", "textarea"]);
  same(t.doc.activeElement, t.el("saved-name"));
  assert.deepStrictEqual(t.texts("svl-for", t.modal), ["This project" + P, "All projects"]);
  assert.strictEqual(t.el("saved-go").disabled, true);
  t.type("saved-name", "Tests");
  assert.strictEqual(t.el("saved-go").disabled, true);
  t.type("saved-text", "  ");
  assert.strictEqual(t.el("saved-go").disabled, true, "spaces are empty");
  t.type("saved-text", "Run the\ntests");
  assert.strictEqual(t.el("saved-go").disabled, false);
  t.btn("Save").click();
  await settle();
  assert.deepStrictEqual(t.sent("POST")[0].slice(1), ["/api/saved", { kind: "prompt", name: "Tests", project: P, text: "Run the\ntests" }]);
  assert.strictEqual(shown(t), "list");
  same(t.doc.activeElement, t.btn("Edit", t.row("Tests")));
  assert.strictEqual(t.sent("GET").length, 1, "the answer is the item: the list is not read again");
});

test("one word: said under the text, and it can be saved", async () => {
  const t = svPage({ items: [], api: saved });
  await t.open(P, { add: "prompt" });
  const hint = () => (t.el("saved-hint").hidden ? "" : t.el("saved-hint").textContent);
  for (const [text, says] of [["continue", true], [" continue\n", true], ["go on", false], ["/review", false], ["", false], ["9lives", false]]) {
    t.type("saved-text", text);
    assert.strictEqual(hint(), says ? "One word works in a running session only." : "", JSON.stringify(text));
  }
  t.type("saved-name", "Go");
  t.type("saved-text", "continue");
  assert.strictEqual(t.el("saved-go").disabled, false);
  const c = svPage({ items: [] });
  await c.open(P, { add: "command" });
  c.type("saved-text", "ls");
  assert.strictEqual(c.el("saved-hint").hidden, true, "a command is one word often");
});

test("a command is one line: two lines pasted or dropped are refused, not joined; Enter saves", async () => {
  const t = svPage({ items: [], api: saved });
  await t.open(P, { add: "command" });
  const text = t.el("saved-text");
  assert.deepStrictEqual([text.tag, text.type], ["input", "text"]);
  const paste = (type, s) => { const e = { type, [type === "paste" ? "clipboardData" : "dataTransfer"]: { getData: () => s } }; text.dispatchEvent(e); return !!e.defaultPrevented; };
  for (const s of ["a\nb", "a\r\nb", "a\rb"]) {
    assert.strictEqual(paste("paste", s), true);
    assert.strictEqual(t.el("saved-err-text").textContent, "A command is one line");
    t.type("saved-text", "x");
    assert.strictEqual(t.el("saved-err-text").textContent, "");
  }
  assert.strictEqual(paste("drop", "a\nb"), true);
  assert.strictEqual(paste("paste", "git status\n"), false, "a line copied with its end is one line");
  t.type("saved-name", "S");
  t.type("saved-text", "git status");
  t.el("saved-name").focus();
  await t.key("Enter", { isComposing: true });
  await t.key("Enter", { repeat: true });
  assert.strictEqual(t.sent("POST").length, 0);
  await t.key("Enter");
  assert.strictEqual(t.sent("POST")[0][2].text, "git status");
});

test("text that looks like a secret: one line, and only a second press on Save anyway sends secret_ok", async () => {
  const t = svPage({ items: [], api: (m, u, b) => { if (!b.secret_ok) throw err(409, "looks_like_secret", "This looks like a secret. Saved prompts are stored as plain text."); return saved(m, u, b); } });
  await t.open(P, { add: "prompt" });
  t.type("saved-name", "K");
  t.type("saved-text", "use abc one");
  t.el("saved-go").focus();
  await t.key("Enter");
  await t.key("Enter", { repeat: true }); // the same Enter, still held
  t.el("saved-go").click(2); // the second half of a double click
  await settle();
  assert.strictEqual(t.sent("POST").length, 1);
  assert.strictEqual(t.el("saved-err-text").textContent, "This looks like a secret. Saved prompts are stored as plain text.");
  assert.strictEqual(t.el("saved-go").textContent, "Save anyway");
  same(t.doc.activeElement, t.el("saved-go"));
  t.type("saved-text", "use abc two");
  assert.deepStrictEqual([t.el("saved-go").textContent, t.el("saved-err-text").textContent], ["Save", ""]);
  t.btn("Save").click();
  await settle();
  t.btn("Save anyway").click();
  await settle();
  assert.deepStrictEqual(t.sent("POST").map((r) => r[2].secret_ok), [undefined, undefined, true]);
  assert.strictEqual(shown(t), "list");
});

test("a refusal shows the server's sentence beside its field, keeps the form, and Save works again", async () => {
  const cases = [
    [err(400, "bad_saved", "The name is longer than 80 characters."), "saved-err-name"],
    [err(400, "bad_saved", "The name looks like a secret, and names are written to the audit log. Choose another name."), "saved-err-name"],
    [err(400, "bad_saved", "The prompt is longer than 8 KiB."), "saved-err-text"],
    [err(409, "saved_full", "This project has 100 saved items. Delete one first."), "saved-err-for"],
    [err(404, "no_such_project", "This project no longer exists. Choose another one."), "saved-err-for"],
    [err(409, "saved_changed", "This was changed in another window. Reopen it to see the newer text."), "saved-err"],
    [err(409, "saved_unreadable", "The saved list could not be read, so nothing was changed."), "saved-err"],
    [new TypeError("Failed to fetch"), "saved-err", "CuliBox did not answer, so this may not be saved. Try again."],
  ];
  let e;
  const t = svPage({ items: FOUR, api: () => { throw e; } });
  await t.open(P);
  t.btn("Edit", t.row("Plan, do not apply")).click();
  t.type("saved-text", "mine, typed");
  for (const [x, id, says] of cases) {
    e = x;
    t.btn("Save").click();
    await settle();
    const lines = ["saved-err-name", "saved-err-text", "saved-err-for", "saved-err"].map((i) => t.el(i).textContent);
    assert.strictEqual(t.el(id).textContent, says || x.message);
    assert.strictEqual(lines.filter(Boolean).length, 1, id);
    assert.deepStrictEqual([shown(t), t.el("saved-text").value, t.el("saved-go").disabled, t.el("saved-go").textContent], ["form", "mine, typed", false, "Save"]);
  }
});

test("changed in another window: the typed text stays, and reopening shows the newer text and rev", async () => {
  let items = FOUR;
  const t = svPage({ items: () => items, api: (m, u, b) => { if (b.rev !== 2) throw err(409, "saved_changed", "This was changed in another window. Reopen it to see the newer text."); return saved(m, u, b); } });
  await t.open(P);
  t.btn("Edit", t.row("Plan, do not apply")).click();
  t.type("saved-text", "mine");
  items = FOUR.map((i) => (i.id === "a2" ? Object.assign({}, i, { text: "theirs now", rev: 2 }) : i));
  t.btn("Save").click();
  await settle();
  assert.strictEqual(t.el("saved-text").value, "mine");
  t.btn("Save").click();
  await settle();
  assert.deepStrictEqual(t.sent("PUT").map((r) => r[2].rev), [1, 1], "the newer text is never written over from here");
  t.btn("Cancel").click();
  await settle();
  await t.answer("ask-ok");
  t.btn("Edit", t.row("Plan, do not apply")).click();
  assert.strictEqual(t.el("saved-text").value, "theirs now");
  t.type("saved-text", "both");
  t.btn("Save").click();
  await settle();
  assert.strictEqual(t.sent("PUT")[2][2].rev, 2);
  assert.strictEqual(shown(t), "list");
});

test("while a save is out nothing can be typed, pressed twice or closed; after a second it says Saving…", async () => {
  const ans = later();
  const t = svPage({ items: [], api: () => ans });
  await t.open(P, { add: "prompt" });
  t.type("saved-name", "A");
  t.type("saved-text", "b c");
  t.el("saved-go").focus();
  t.el("saved-go").click();
  t.el("saved-go").click();
  await settle();
  assert.strictEqual(t.sent("POST").length, 1);
  assert.deepStrictEqual([t.el("saved-name").readOnly, t.el("saved-text").readOnly, t.el("saved-go").textContent], [true, true, "Save"]);
  same(t.doc.activeElement, t.el("saved-go"), "not disabled: that would drop the focus");
  await t.fire(1000);
  assert.deepStrictEqual([t.el("saved-go").textContent, t.el("saved-go").getAttribute("aria-disabled")], ["Saving…", "true"]);
  await t.key("Escape");
  await t.backdrop();
  assert.deepStrictEqual([t.modal.open, t.ask.open, shown(t)], [true, undefined, "form"]);
  ans.fail(err(500, "failed", "Could not save this."));
  await settle();
  assert.deepStrictEqual([t.el("saved-name").readOnly, t.el("saved-go").textContent, t.el("saved-go").getAttribute("aria-disabled")], [false, "Save", null]);
});

test("an edit that changed nothing goes back without a request", async () => {
  const t = svPage({ items: FOUR });
  await t.open(P);
  t.btn("Edit", t.row("Format check")).click();
  assert.strictEqual(t.el("saved-title").textContent, "Edit command");
  t.btn("Save").click();
  await settle();
  assert.deepStrictEqual([shown(t), t.sent("PUT").length], ["list", 0]);
  same(t.doc.activeElement, t.btn("Edit", t.row("Format check")));
});

// --- leaving --------------------------------------------------------------------------------------------------

test("changed text is asked about once, by Cancel, Esc, the close button and the backdrop alike; Keep editing keeps it", async () => {
  const ways = { Cancel: (t) => t.btn("Cancel").click(), Esc: (t) => t.key("Escape"), x: (t) => t.el("saved-x").click(), backdrop: (t) => t.backdrop() };
  for (const [name, leave] of Object.entries(ways)) {
    const t = svPage({ items: FOUR });
    await t.open(P);
    t.btn("Edit", t.row("Format check")).click();
    t.type("saved-text", "half written");
    t.el("saved-text").focus();
    await leave(t);
    await settle();
    assert.deepStrictEqual([t.modal.open, t.ask.open], [true, true], name);
    assert.strictEqual(t.el("ask-title").textContent, "Discard unsaved changes?");
    same(t.doc.activeElement, t.el("ask-cancel"), "a second key by reflex drops nothing");
    await t.key("Escape"); // keeps
    await t.key("Escape", { repeat: true }); // the same Esc, still held
    assert.deepStrictEqual([t.modal.open, t.ask.open, shown(t), t.el("saved-text").value], [true, false, "form", "half written"], name);
    if (name === "Cancel" || name === "Esc") same(t.doc.activeElement, name === "Esc" ? t.el("saved-text") : t.doc.activeElement);
    await leave(t);
    await settle();
    await t.answer("ask-ok");
    const all = name === "x" || name === "backdrop";
    assert.deepStrictEqual([t.modal.open, t.ask.open], [!all, false], name + " after Discard");
    if (!all) { assert.strictEqual(shown(t), "list"); same(t.doc.activeElement, t.btn("Edit", t.row("Format check"))); }
  }
});

test("nothing changed: Esc in the form goes to the list, Esc in the list closes, the backdrop closes", async () => {
  const t = svPage({ items: FOUR });
  await t.open(P);
  t.btn("Add command").click();
  await t.key("Escape");
  assert.deepStrictEqual([shown(t), t.modal.open, t.ask.open], ["list", true, undefined]);
  same(t.doc.activeElement, t.btn("Add command"));
  await t.key("Escape");
  assert.strictEqual(t.modal.open, false);
  assert.strictEqual(t.list().children.length, 0, "no saved text stays in the page");
  await t.open(P);
  await t.backdrop();
  assert.strictEqual(t.modal.open, false);
});

test("Save as prompt from New session: the form alone, Esc closes only it, and the focus goes back", async () => {
  const t = svPage({ items: FOUR, api: saved });
  const spawn = t.el("spawn-modal"), link = t.doc.createElement("button");
  spawn.append(link);
  spawn.showModal();
  link.focus();
  const got = [];
  const open = () => t.box.svSaveForm({ kind: "prompt", text: "Do it all", project: "docs" }, (it) => got.push(it));
  assert.strictEqual(open(), true);
  await settle();
  assert.deepStrictEqual([t.el("saved-title").textContent, t.el("saved-text").value, t.el("saved-name").value, shown(t)], ["Save as prompt", "Do it all", "", "form"]);
  assert.deepStrictEqual(t.texts("svl-for", t.modal), ["This projectdocs", "All projects"]);
  await t.key("Escape"); // nothing typed here: the text is still in New session
  assert.deepStrictEqual([t.modal.open, spawn.open, t.ask.open], [false, true, undefined]);
  same(t.doc.activeElement, link);
  open();
  t.type("saved-name", "All");
  t.btn("Save").click();
  await settle();
  assert.deepStrictEqual([t.modal.open, spawn.open, got.length, got[0].name], [false, true, 1, "All"]);
  assert.deepStrictEqual(t.box.toasts, [['Saved "All"', ""]]);
  same(t.doc.activeElement, link);
  assert.strictEqual(t.box.stolen, 0, "the terminal did not take the keyboard");
});

test("a second list or form never opens over the first one's typed text", async () => {
  const t = svPage({ items: FOUR });
  await t.open(P, { add: "prompt" });
  t.type("saved-text", "typed");
  assert.strictEqual(t.box.svOpenList(P), false);
  assert.strictEqual(t.box.svSaveForm({ kind: "command", text: "ls", project: P }), false);
  assert.strictEqual(t.el("saved-text").value, "typed");
});

test("an Enter still held from the button that opened the list or the form presses nothing in it", async () => {
  const t = svPage({ items: [] });
  await t.open(P);
  t.btn("Add prompt").focus();
  await t.key("Enter", { repeat: true });
  assert.strictEqual(shown(t), "list");
  await t.key("Enter");
  assert.strictEqual(shown(t), "form");
  const e = await (async () => { t.el("saved-text").focus(); return t.key("Enter", { repeat: true }); })();
  assert.ok(!e.defaultPrevented, "in the text it is a new line");
});

// --- delete ---------------------------------------------------------------------------------------------------

test("Delete asks once, sends the rev that was shown, and the focus goes to the next row", async () => {
  const t = svPage({ items: FOUR, api: () => null });
  await t.open(P);
  t.btn("Delete", t.row("Format check")).focus();
  t.btn("Delete", t.row("Format check")).click();
  await settle();
  assert.strictEqual(t.el("ask-body").textContent, 'Delete "Format check"? This cannot be undone.');
  same(t.doc.activeElement, t.el("ask-cancel"));
  await t.answer("ask-cancel");
  assert.strictEqual(t.sent("DELETE").length, 0);
  t.btn("Delete", t.row("Format check")).click();
  await settle();
  await t.answer("ask-ok");
  assert.deepStrictEqual(t.sent("DELETE").map((r) => r[1]), ["/api/saved/a3?rev=1"]);
  assert.strictEqual(t.row("Format check"), undefined);
  same(t.doc.activeElement, t.btn("Edit", t.row("What changed")));
});

test("Delete of an item changed elsewhere: it stays, the newer one is shown, and its row says so", async () => {
  let items = FOUR;
  const t = svPage({ items: () => items, api: (m, u) => { if (!u.endsWith("rev=2")) throw err(409, "saved_changed", "This was changed in another window. Reopen it to see the newer text."); return null; } });
  await t.open(P);
  t.btn("Delete", t.row("Format check")).focus();
  t.btn("Delete", t.row("Format check")).click();
  await settle();
  items = FOUR.map((i) => (i.id === "a3" ? Object.assign({}, i, { text: "terraform fmt", rev: 2 }) : i));
  await t.answer("ask-ok");
  const row = t.row("Format check");
  assert.deepStrictEqual([t.texts("svl-line", row), t.texts("svl-note", row)], [["terraform fmt"], ["Not deleted: it was changed in another window. This is the newer one."]]);
  same(t.doc.activeElement, t.btn("Delete", row));
  assert.strictEqual(t.sent("DELETE").length, 1, "never by itself");
  t.btn("Delete", row).click();
  await settle();
  await t.answer("ask-ok");
  assert.strictEqual(t.row("Format check"), undefined);
});

test("the list changed under the delete question: the focus is still in the dialog afterwards, and Esc is still heard with nothing focused", async () => {
  let items = FOUR;
  const t = svPage({ items: () => items, api: () => null });
  await t.open(P);
  t.btn("Delete", t.row("Format check")).focus();
  t.btn("Delete", t.row("Format check")).click();
  await settle();
  items = items.map((i) => (i.id === "a3" ? Object.assign({}, i, { name: "Fmt", rev: 2 }) : i));
  await t.box.svLoad(); // the row, and the button that asked, are other nodes now
  same(t.doc.activeElement, t.el("ask-cancel"), "the question keeps the keyboard");
  await t.answer("ask-ok");
  assert.deepStrictEqual(t.sent("DELETE").map((r) => r[1]), ["/api/saved/a3?rev=1"], "the one that was asked about");
  assert.ok(t.modal.contains(t.doc.activeElement));

  t.btn("Add prompt").click();
  t.type("saved-text", "typed");
  t.doc.focused = null; // a click on the empty part of the form
  for (let i = 0; i < 3; i++) { await t.key("Escape"); assert.strictEqual(t.modal.open, true); }
  assert.strictEqual(t.el("saved-text").value, "typed");
});

test("Delete that failed says why on its row; one that is already gone just goes", async () => {
  let e = err(500, "failed", "Could not save this. The full error is in the CuliBox log."), items = FOUR;
  const t = svPage({ items: () => items, api: () => { throw e; } });
  await t.open(P);
  const go = async (name) => { t.btn("Delete", t.row(name)).click(); await settle(); await t.answer("ask-ok"); };
  await go("What changed");
  assert.deepStrictEqual(t.texts("svl-note"), ["Not deleted. The full error is in the CuliBox log."]);
  e = new TypeError("Failed to fetch");
  await go("What changed");
  assert.deepStrictEqual(t.texts("svl-note"), ["CuliBox did not answer, so this may not be deleted."]);
  e = err(404, "not_found", "This saved item no longer exists.");
  items = FOUR.filter((i) => i.id !== "a4");
  await go("What changed");
  assert.deepStrictEqual([t.row("What changed"), t.texts("svl-note")], [undefined, []]);
});

// --- the project page's row --------------------------------------------------------------------------------------

test("the row's words for each state", async () => {
  const say = async (items, p) => { const t = svPage({ items }); await t.box.svLoad(); const r = t.box.svProjectRow(p === undefined ? P : p); return [r.line, r.sub, r.action]; };
  assert.deepStrictEqual(await say([...FOUR, IT("b", { name: "B", project: P }), IT("c", { kind: "command", name: "C", project: P })]), ["2 prompts, 2 commands", "B, Plan, do not apply, C, Format check", "Edit"]);
  assert.deepStrictEqual(await say([PLAN]), ["1 prompt", "Plan, do not apply", "Edit"]);
  assert.deepStrictEqual(await say([FMT, REVIEW]), ["1 command", "Format check", "Edit"]);
  assert.deepStrictEqual(await say([REVIEW]), ["Only your all-projects items", "", "Edit"]);
  assert.deepStrictEqual(await say([]), ["Nothing saved yet", "", "Add"]);
  assert.deepStrictEqual(await say([IT("z", { project: "docs" })]), ["Nothing saved yet", "", "Add"]);
  assert.deepStrictEqual(await say([LEFT]), ["Nothing saved yet", "1 item from a deleted project", "Edit"]);
  assert.deepStrictEqual(await say(FOUR, "constructor"), ["Only your all-projects items", "", "Edit"]);
  const t = svPage({ items: () => { throw err(409, "saved_unreadable", "Fix it."); } });
  assert.deepStrictEqual(Object.values(t.box.svProjectRow(P)), ["Reading…", "", ""]);
  await t.box.svLoad();
  assert.deepStrictEqual(Object.values(t.box.svProjectRow(P)), ["The saved list could not be loaded.", "Fix it.", "Try again"]);
});

test("the row is painted in place: the button keeps the focus, opens the list, and gets the focus back", async () => {
  let items = [];
  const t = svPage({ items: () => items, api: saved });
  const row = t.box.svRowBlock({ id: "saved", label: "Saved", name: P });
  t.el("page").append(row);
  const btn = row.querySelector("button"), line = row.querySelector(".pfv-main");
  assert.deepStrictEqual([line.textContent, btn.hidden, row.dataset.block], ["Reading…", true, "saved"]);
  await settle();
  assert.deepStrictEqual([line.textContent, btn.textContent, btn.hidden], ["Nothing saved yet", "Add", false]);
  btn.focus();
  btn.click();
  await settle();
  same(t.doc.activeElement, t.btn("Add prompt"), "Add leads to the two Add buttons");
  t.btn("Add prompt").click();
  t.type("saved-name", "One");
  t.type("saved-text", "a b");
  t.btn("Save").click();
  await settle();
  assert.deepStrictEqual([line.textContent, btn.textContent], ["1 prompt", "Edit"]);
  await t.key("Escape");
  assert.strictEqual(t.modal.open, false);
  same(t.doc.activeElement, btn);
});

test("a page drawn again while the list is open: the focus goes to the new row's button", async () => {
  const t = svPage({ items: FOUR });
  const old = t.box.svRowBlock({ id: "saved", label: "Saved", name: P });
  t.el("page").append(old);
  t.doc.querySelectorAll = ((q) => (s) => (s === "dialog[open]" ? [t.el("page"), ...q(s)] : q(s)))(t.doc.querySelectorAll); // Settings, as a page
  await settle();
  old.querySelector("button").focus();
  old.querySelector("button").click();
  await settle();
  const now = t.box.svRowBlock({ id: "saved", label: "Saved", name: P });
  old.remove();
  t.el("page").append(now);
  await t.key("Escape");
  same(t.doc.activeElement, now.querySelector("button"));
});

// --- deleting a project -----------------------------------------------------------------------------------------

test("svGoesWith: how many items go with a project: its own; none for one that goes back to config.json; null when the list cannot be read", async () => {
  const t = svPage({ items: FOUR });
  assert.strictEqual(await t.box.svGoesWith({ name: P }), 2);
  assert.strictEqual(await t.box.svGoesWith({ name: "docs" }), 0);
  assert.strictEqual(await t.box.svGoesWith({ name: P, reverts: true }), 0);
  assert.strictEqual(t.sent("GET").length, 2, "nothing is read for one that stays");
  const f = svPage({ items: () => { throw new TypeError("Failed to fetch"); } });
  assert.strictEqual(await f.box.svGoesWith({ name: P }), null);
  const slow = svPage({ items: () => later() });
  const got = slow.box.svGoesWith({ name: P });
  await settle();
  assert.strictEqual(await slow.fire(3000), true);
  assert.strictEqual(await got, null, "a list that does not answer does not hold the question back");
});

test("index.html: the dialog is after Desk's, and has no close button that skips the question", () => {
  const html = fs.readFileSync(path.join(__dirname, "..", "static", "index.html"), "utf8");
  assert.ok(html.indexOf('<dialog id="desk-modal"') < html.indexOf('<dialog id="saved-modal"'));
  assert.ok(!html.includes('data-close="saved-modal"'));
  assert.match(html, /<script src="\/savedlist\.js"><\/script>/);
});
