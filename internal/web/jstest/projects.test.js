"use strict";
// pfKind / pfFolder / pfGroups (#414 Task 1): a profile is a Project when it has a folder and a Template when it has none,
// derived on both desktop and phone from this one function. Pure: the page wiring is projects-lists.test.js.
const test = require("node:test");
const assert = require("node:assert");
const { pfKind, pfFolder, pfGroups, pfSamePath, profileTouchLine } = require("../static/spawnpreview.js");
const { tierSamePath } = require("../static/tierpick.js");

const home = "/home/u";

test("pfKind: no folder of its own is a Template, a folder makes a Project, Desk is always a Template", () => {
  for (const cwd of [undefined, "", "/home/u", "/home/u/", "~", "~/"]) assert.strictEqual(pfKind({ name: "t", default_cwd: cwd }, home), "template", JSON.stringify(cwd));
  assert.strictEqual(pfKind({ name: "w", default_cwd: "/home/u/code/w" }, home), "project");
  assert.strictEqual(pfKind({ name: "w", clone_of: "/home/u/code/w", default_cwd: "/home/u/box-clones/w" }, home), "project");
  assert.strictEqual(pfKind({ name: "desk", desk: true, default_cwd: "/home/u/Desk" }, home), "template");
  assert.strictEqual(pfKind({ name: "c", source: "config", editable: false, default_cwd: "/home/u/c" }, home), "project");
});

test("pfKind: the home folder is a Template whichever way it is spelled, even before the page knows home", () => {
  assert.strictEqual(pfKind({ default_cwd: "~" }, ""), "template");
  assert.strictEqual(pfKind({ default_cwd: "~/" }, undefined), "template");
  assert.strictEqual(pfKind({ default_cwd: "  /home/u//  " }, home), "template", "spaces and repeated trailing slashes");
  assert.strictEqual(pfKind({ default_cwd: "~/code" }, home), "project");
  assert.strictEqual(pfKind({ default_cwd: "/home/user2" }, home), "project", "a sibling of home is not home");
  assert.strictEqual(pfKind({ clone_of: "/home/u", default_cwd: "/home/u" }, home), "project", "a private copy is a folder of its own");
  assert.strictEqual(pfKind(undefined, home), "template");
  assert.strictEqual(pfKind(null, home), "template");
});

test("pfFolder is clone_of, else default_cwd", () => {
  assert.strictEqual(pfFolder({ clone_of: "/r", default_cwd: "/c" }), "/r");
  assert.strictEqual(pfFolder({ default_cwd: "/c" }), "/c");
  assert.strictEqual(pfFolder({}), "");
  assert.strictEqual(pfFolder(undefined), "");
});

test("pfGroups: Projects A-Z; Templates in config order, then built-ins, then Desk, then user templates A-Z", () => {
  const g = pfGroups([
    { name: "zeta", source: "runtime", default_cwd: "/home/u/z" }, { name: "claude", source: "config" },
    { name: "alpha", source: "runtime", default_cwd: "/home/u/a" }, { name: "mine-b", source: "runtime" },
    { name: "desk", source: "builtin", desk: true }, { name: "bash", source: "builtin" },
    { name: "mine-a", source: "runtime" }, { name: "helper", source: "config" }], home);
  assert.deepStrictEqual(g.projects.map((p) => p.name), ["alpha", "zeta"]);
  assert.deepStrictEqual(g.templates.map((p) => p.name), ["claude", "helper", "bash", "desk", "mine-a", "mine-b"]);
});

// UI simplify U11: the desktop's two lists (Settings nav, New session) name Desk last under Projects; every other caller (the phone's list
// and select, the VM folders' default, the New project page's source) keeps Desk a Template.
test("pfGroups with desk among the projects: Desk is the last Project, the Templates keep their order; without it nothing changes", () => {
  const list = [
    { name: "claude", source: "config" }, { name: "desk", source: "builtin", desk: true, default_cwd: "/home/u/culibox" }, { name: "bash", source: "builtin" },
    { name: "zeta", source: "runtime", default_cwd: "/home/u/zeta" }, { name: "alpha", source: "runtime", default_cwd: "/home/u/alpha" }, { name: "mine", source: "runtime" },
  ];
  const names = (g) => [g.projects.map((p) => p.name), g.templates.map((p) => p.name)];
  assert.deepStrictEqual(names(pfGroups(list, home, true)), [["alpha", "zeta", "desk"], ["claude", "bash", "mine"]]);
  assert.deepStrictEqual(names(pfGroups(list, home)), [["alpha", "zeta"], ["claude", "bash", "desk", "mine"]]);
  assert.deepStrictEqual(names(pfGroups([{ name: "claude", source: "config" }], home, true)), [[], ["claude"]], "no Desk: nothing moves");
});

test("pfGroups: a config.json agent with a folder is a Project, sorted with the others; nothing is lost or doubled", () => {
  const list = [
    { name: "ops", source: "config", default_cwd: "/home/u/ops" }, { name: "b", source: "runtime", default_cwd: "/home/u/b" },
    { name: "claude", source: "config" }, { name: "tpl", source: "runtime", default_cwd: "~" }];
  const g = pfGroups(list, home);
  assert.deepStrictEqual(g.projects.map((p) => p.name), ["b", "ops"]);
  assert.deepStrictEqual(g.templates.map((p) => p.name), ["claude", "tpl"]);
  assert.strictEqual(g.projects.length + g.templates.length, list.length);
  assert.deepStrictEqual(list.map((p) => p.name), ["ops", "b", "claude", "tpl"], "the input list is not reordered");
});

test("pfGroups: anything that is not a list gives two empty groups", () => {
  for (const bad of [undefined, null, "x", {}]) assert.deepStrictEqual(pfGroups(bad, home), { projects: [], templates: [] });
});

test("pfSamePath agrees with tierpick.js tierSamePath (its copy: that script loads after spawnpreview.js)", () => {
  const paths = ["", "~", "~/", "~/code", "/home/u", "/home/u/", "/home/u//", "/home/u/code", "/", "//", "  /home/u  ", "/home/user2", undefined, null];
  for (const h of ["", home])
    for (const a of paths) for (const b of paths) assert.strictEqual(pfSamePath(a, b, h), tierSamePath(a, b, h), JSON.stringify([a, b, h]));
});

test("profileTouchLine opts.noCopy drops only the private copy part", () => {
  const p = { runtime: "box", aws_connections: ["a"], tokens: ["t"], clone_of: "/home/u/repo", host_block: "locked" };
  assert.strictEqual(profileTouchLine(p, undefined), "aws a · tok t · private copy of /home/u/repo · Never run on Host");
  assert.strictEqual(profileTouchLine(p, undefined, { noCopy: true }), "aws a · tok t · Never run on Host");
  assert.strictEqual(profileTouchLine({ clone_of: "/home/u/repo" }, undefined, { noCopy: true }), "");
  assert.strictEqual(profileTouchLine(p, undefined, {}), profileTouchLine(p, undefined));
});
