"use strict";
// New page globals (#414). The static scripts are classic scripts sharing one global scope; another script, or app.js, calls
// these names bare. A require() of the defining file hides a name that is not a page global (a top-level const is not on
// globalThis, and `module.exports` can list a name the page never sees), so each is looked up in a vm context that has NO
// `module`/`require`: only the defining scripts are run, never app.js's page wiring. Each later task that adds a global
// appends its names here.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");

// script -> { name: typeof it must have }
const NEW_GLOBALS = {
  "spawnpreview.js": { pfKind: "function", pfFolder: "function", pfGroups: "function", pfSamePath: "function", PF_PROJECTS: "string", PF_TEMPLATES: "string" },
};

for (const [file, names] of Object.entries(NEW_GLOBALS)) {
  test(file + " defines " + Object.keys(names).join(", ") + " as page globals (vm, no require)", () => {
    const ctx = vm.createContext({});
    new vm.Script(fs.readFileSync(path.join(STATIC, file), "utf8"), { filename: file }).runInContext(ctx);
    assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined", "the context has no module system");
    for (const [name, type] of Object.entries(names)) assert.strictEqual(vm.runInContext("typeof " + name, ctx), type, name);
    assert.strictEqual(vm.runInContext("PF_PROJECTS + '/' + PF_TEMPLATES", ctx), "Projects/Templates");
    // And they work called bare, as the page calls them.
    assert.strictEqual(vm.runInContext("pfKind({ default_cwd: '/h/x' }, '/h')", ctx), "project");
    assert.strictEqual(vm.runInContext("pfGroups([{ name: 'a' }], '/h').templates.length", ctx), 1);
  });
}
