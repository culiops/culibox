"use strict";
// The phone editor's "unsaved changes" test (app.js pfFormIsDirty, #428 final review): the form read now against the form read when
// fillForm last filled it, so every kind of change counts, including the ones that fire no input/change event (an env row's ×, an owner's ×,
// AWS Remove), and an unsaved new or duplicated project always counts. Runs the real fillForm / readForm / pfPhoneAddFolder over phoneeditor.js.
const test = require("node:test");
const assert = require("node:assert");
const { editorPage } = require("./phoneeditor.js");

const STORED = {
  work: {
    name: "work", bin: "claude", runtime: "box", base: "inherit", editable: true, rev: "r1",
    env: { A: "1", B: "2" }, context_paths: ["/a", "/b"],
    github: { owners: [{ owner: "acme", app: "app1", repos: ["x"] }, { owner: "beta", app: "app1", repos: ["y"] }] },
    aws: { profile: "legacy", region: "us-east-1" },
  },
  other: { name: "other", bin: "claude", runtime: "box", base: "inherit", editable: true, rev: "r1" },
};

function page(over) {
  const p = editorPage(Object.assign({ stored: STORED, profiles: [{ name: "work", editable: true }, { name: "other", editable: true }] }, over || {}));
  // pfPhoneAddFolder reads the modal's .editing class: the phone's editor is up.
  const modal = { classList: { contains: (c) => c === "editing" } };
  const byId = p.box.$;
  p.box.$ = (id) => (id === "settings-modal" ? modal : byId(id));
  p.box.editProfile = async (n) => { p.box.loadedFor = (p.box.loadedFor || []).concat(n); p.open(n); return true; };
  p.box.openSettings = () => {};
  p.box.Event = class { constructor(type, o) { this.type = type; Object.assign(this, o); } };
  return p;
}

test("an unchanged form is not dirty; any real change is, whichever way it was made", () => {
  const p = page();
  p.open("work");
  assert.strictEqual(p.run("pfFormIsDirty()"), false);
  assert.strictEqual(p.run("pfFormSig()"), p.box.pfFormSnapshot, "reading twice gives the same text");
  // typing
  p.$("pf-context").value = "/a\n/b\n/c";
  assert.strictEqual(p.run("pfFormIsDirty()"), true);
  p.$("pf-context").value = "/a\n/b";
  assert.strictEqual(p.run("pfFormIsDirty()"), false, "back to what was loaded");
});

test("removing an env row (the row's ×) is a change, though no input event fires", () => {
  const p = page();
  p.open("work");
  assert.strictEqual(p.box.pfEnvRows.length, 2);
  p.box.pfEnvRows.splice(0, 1);
  assert.strictEqual(p.run("pfFormIsDirty()"), true);
});

test("removing a GitHub owner (its ×) is a change, though no input event fires", () => {
  const p = page();
  p.open("work");
  const rm = p.$("pf-gh-owners").querySelectorAll(".pf-gh-rm");
  assert.strictEqual(rm.length, 2);
  assert.strictEqual(p.run("pfFormIsDirty()"), false);
  rm[0].dispatchEvent({ type: "click" });
  assert.strictEqual(p.run("readGhRows()").length, 1, "the owner went");
  assert.strictEqual(p.run("pfFormIsDirty()"), true);
});

test("AWS Remove is a change, and Undo puts it back", () => {
  const p = page();
  p.open("work");
  assert.strictEqual(p.run("pfFormIsDirty()"), false);
  p.box.pfAwsRemoved = true; // what the Remove click does (app.js, $("pf-aws-remove"))
  assert.strictEqual(p.run("pfFormIsDirty()"), true);
  p.box.pfAwsRemoved = false;
  assert.strictEqual(p.run("pfFormIsDirty()"), false);
});

test("an unsaved new or duplicated project is always dirty, even when fillForm just filled it", () => {
  const p = page();
  p.open("work");
  p.box.selectedProfile = ""; // duplicateProfile / newProfile: selectedProfile "" then fillForm(draft)
  p.run('fillForm({ name: "work copy", bin: "claude", base: "inherit", env: { A: "1" } })');
  assert.strictEqual(p.run("pfFormSig()"), p.box.pfFormSnapshot, "fillForm cleared nothing the snapshot knows");
  assert.strictEqual(p.run("pfFormIsDirty()"), true);
});

test("a form that cannot be read counts as dirty", () => {
  const p = page();
  p.open("work");
  p.box.readForm = () => { throw new Error("incomplete"); };
  assert.strictEqual(p.run("pfFormSig()"), null);
  assert.strictEqual(p.run("pfFormIsDirty()"), true);
});

test("Use in a project: another project is refused for a removed row, a removed owner, AWS Remove or a duplicate draft; an unchanged form loads it; the same project is appended to", async () => {
  const refused = async (change) => {
    const p = page();
    p.open("work");
    change(p);
    const before = p.run("pfFormSig()");
    assert.strictEqual(await p.run('pfPhoneAddFolder("other", "/Users/me/notes")'), "refused");
    assert.strictEqual(p.box.loadedFor, undefined, "the other project was not loaded over the form");
    assert.strictEqual(p.run("pfFormSig()"), before, "nothing was replaced");
  };
  await refused((p) => p.box.pfEnvRows.splice(0, 1));
  await refused((p) => p.$("pf-gh-owners").querySelectorAll(".pf-gh-rm")[0].dispatchEvent({ type: "click" }));
  await refused((p) => { p.box.pfAwsRemoved = true; });
  await refused((p) => { p.box.selectedProfile = ""; p.run('fillForm({ name: "work copy", bin: "claude", base: "inherit" })'); });
  // unchanged: the project is loaded
  const clean = page();
  clean.open("work");
  assert.strictEqual(await clean.run('pfPhoneAddFolder("other", "/Users/me/notes")'), "added");
  assert.deepStrictEqual(clean.box.loadedFor, ["other"]);
  assert.strictEqual(clean.$("pf-context").value, "/Users/me/notes");
  // the same project, with unsaved edits: appended to the live box, never refilled
  const same = page();
  same.open("work");
  same.$("pf-context").value = "/a\n/b\n/typed";
  same.box.pfEnvRows.splice(0, 1);
  assert.strictEqual(await same.run('pfPhoneAddFolder("work", "/Users/me/notes")'), "added");
  assert.strictEqual(same.box.loadedFor, undefined);
  assert.strictEqual(same.$("pf-context").value, "/a\n/b\n/typed\n/Users/me/notes");
  assert.strictEqual(same.box.pfEnvRows.length, 1, "the removed env row stays removed");
});

test("Choose tokens (#448): the editor scrolls to the Library block; another project with unsaved edits is refused, an unchanged one is loaded, the same one is not refilled", async () => {
  const scrolled = [];
  const watch = (p) => { p.$("pf-lib-block").scrollIntoView = (o) => scrolled.push(o.block); };
  const same = page();
  same.open("work");
  watch(same);
  same.$("pf-context").value = "/a\n/b\n/typed";
  assert.strictEqual(await same.run('pfPhoneOpenLibrary("work")'), "opened");
  assert.strictEqual(same.box.loadedFor, undefined, "the typed text is not wiped");
  assert.strictEqual(same.$("pf-context").value, "/a\n/b\n/typed");
  assert.deepStrictEqual(scrolled, ["start"]);
  const dirty = page();
  dirty.open("work");
  dirty.box.pfEnvRows.splice(0, 1);
  assert.strictEqual(await dirty.run('pfPhoneOpenLibrary("other")'), "refused");
  assert.strictEqual(dirty.box.loadedFor, undefined);
  const clean = page();
  clean.open("work");
  assert.strictEqual(await clean.run('pfPhoneOpenLibrary("other")'), "opened");
  assert.deepStrictEqual(clean.box.loadedFor, ["other"]);
  assert.strictEqual(await clean.run('pfPhoneOpenLibrary("")'), "unavailable");
});
