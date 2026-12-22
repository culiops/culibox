"use strict";
// What the phone posts when a program folder is unticked, on a claude project stored without options and base: the phone's form
// writes every bool option and the base, and the server must still read the save as "only the library changed", or a folder that
// does not answer keeps itself on the project (profile_folders.go turnsPicksOffOnly). testdata/phone-untick.json is shared with
// TestThePhonesUntickGetsPastAHungFolder: this test holds `posted` to the real form, that one gives it to the real server.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { editorPage, fnSource } = require("./phoneeditor.js");

const fixture = JSON.parse(fs.readFileSync(path.join(__dirname, "..", "testdata", "phone-untick.json"), "utf8"));
const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");

test("the phone's untick of a program folder posts what the fixture holds", async () => {
  const stored = Object.assign({ rev: "r1", schema: "s1" }, fixture.stored);
  const p = editorPage({ stored: { p: stored }, profiles: [{ name: "p", editable: true, runtime: "box" }] });
  p.box.pfvRegisterEditor = () => {};
  const apiBefore = p.box.api;
  p.box.api = async (u, op) => (u === "/api/library"
    ? { entries: fixture.stored.library.map((l) => ({ name: l.name, kind: l.kind, origin: "added", source: { type: "folder", path: "/srv/" + l.name } })) }
    : apiBefore(u, op));
  new vm.Script(read("pfv-library.js"), { filename: "pfv-library.js" }).runInContext(p.ctx);
  // The harness stands these two in; here the options and the working folder are what is posted, so they are the real ones.
  p.box.optionDefs = fixture.options;
  p.box.workspacesCache = [];
  new vm.Script(["renderPfOptions", "optApplies", "pfPermUnsetLabel", "renderPfWorkspaceOptions"].map(fnSource).join("\n"), { filename: "app.js (options)" }).runInContext(p.ctx);

  p.open("p");
  await p.flush();
  const row = p.$("pf-lib-list").querySelectorAll("label").find((l) => l.querySelector(".pf-st-text").children[0].textContent === "tools");
  const cb = row.querySelector("input");
  cb.checked = false;
  cb.dispatchEvent({ type: "change" });
  await p.run("saveProfile()");

  const puts = p.sent.filter((s) => s[0] === "PUT");
  assert.strictEqual(puts.length, 1, JSON.stringify(p.said));
  assert.deepStrictEqual(puts[0][2], fixture.posted);
});
