"use strict";
// The conversion's wiring (#371): copyDialogRun's loop on the page's globals (stubbed in a vm), and where the page calls it.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

function world(over) {
  const calls = [];
  const box = Object.assign({
    calls,
    api: async (p, o) => { calls.push([p, o && o.method, o && o.body ? JSON.parse(o.body) : null]); return { name: "claude", bin: "claude", rev: "r1", schema: "s1" }; },
    withRev: (b, l) => Object.assign({}, b, { rev: l.rev }),
    withSchema: (b, s) => Object.assign({}, b, { schema: s }),
    pfSchema: { get: () => "s1" },
    refreshProfilesQuiet: async () => { calls.push("refresh"); },
    profiles: [],
    pfvDuplicateDoc: (src, name, o) => { const d = Object.assign({}, src, { name, runtime: o.tier }); delete d.rev; delete d.schema; return d; },
    AbortController, setTimeout, clearTimeout, // a quiet Start measures the copy first (cdMeasure)
  }, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  new vm.Script(read("spawnpreview.js"), { filename: "spawnpreview.js" }).runInContext(ctx); // pfKind: the plan's Template or Project
  new vm.Script(read("tierpick.js"), { filename: "tierpick.js" }).runInContext(ctx); // loads before copydialog.js: tierLeaves (#387)
  new vm.Script(read("copydialog.js"), { filename: "copydialog.js" }).runInContext(ctx);
  return { box, ctx, calls, run: (code) => new vm.Script(code).runInContext(ctx) };
}
const refusal = { repo: "/home/u/repo", suggested: "/home/u/box-clones/claude", worktree: false, inside: false, lfs: false, git_home: false };
// A project whose folder is the repo: Start converts it in place. A Template (no folder) makes a new project instead (R3).
const o = { profileName: "claude", profile: { name: "claude", default_cwd: "/home/u/repo" }, home: "/home/u", hostOk: true };

test("copyDialogRun: a confirmed dialog saves the project as a copy (clone_of, default_cwd, runtime box, rev, schema) and refreshes the list", async () => {
  const t = world({});
  t.run("copyDialogAsk = async () => ({ outcome: 'confirm', dir: '/home/u/box-clones/claude', ack: false });");
  const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify(o) + ")");
  assert.strictEqual(r.dir, "/home/u/box-clones/claude");
  assert.strictEqual(r.created, undefined, "a converted project was not made by this Start");
  const put = t.calls.find((c) => c[1] === "PUT");
  assert.deepStrictEqual(put[2], { name: "claude", bin: "claude", runtime: "box", clone_of: "/home/u/repo", default_cwd: "/home/u/box-clones/claude", rev: "r1", schema: "s1" });
  assert.strictEqual(t.calls[t.calls.length - 1], "refresh");
});

test("copyDialogRun: Use <name> in the dialog comes back as {use: name} with no profile saved; useOk is passed on, and Restart passes none", async () => {
  const t = world({ profiles: [{ name: "claude", source: "config", editable: false }, { name: "claude-repo", clone_of: "/home/u/repo" }] });
  const asked = [];
  t.box.record = (a) => { asked.push(a); return { outcome: "use", profile: "claude-repo" }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  const cfg = { profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u", hostOk: true };
  const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify(Object.assign({ useOk: true }, cfg)) + ")");
  assert.strictEqual(JSON.stringify(r), JSON.stringify({ use: "claude-repo" }));
  assert.strictEqual(asked[0].useOk, true);
  assert.deepStrictEqual(t.calls, [], "no read, no POST, no refresh");
  await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify(cfg) + ")");
  assert.strictEqual(asked[1].useOk, false, "without o.useOk the dialog gets none");
});

test("copyDialogRun: backing out or picking Host saves nothing", async () => {
  for (const [out, want] of [["cancel", null], ["host", { host: true }]]) {
    const t = world({});
    t.run("copyDialogAsk = async () => ({ outcome: '" + out + "', dir: '', ack: false });");
    const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify(o) + ")");
    assert.strictEqual(JSON.stringify(r), JSON.stringify(want)); // a vm's objects have their own prototypes
    assert.strictEqual(t.calls.length, 0);
  }
});

test("copyDialogRun: inplace_history comes back into the dialog with the server's words and the box; the ticked box resends with ack_inplace_history", async () => {
  let puts = 0;
  const t = world({
    api: async (p, op) => {
      if (op && op.method === "PUT") {
        puts++;
        const body = JSON.parse(op.body);
        if (!body.ack_inplace_history) throw Object.assign(new Error("the .git may be box-written"), { status: 400, code: "inplace_history" });
        return { rev: "r2", body };
      }
      return { name: "claude", rev: "r1" };
    },
  });
  const asks = [];
  t.box.record = (a) => { asks.push(a); return asks.length === 1 ? { outcome: "confirm", dir: "/c/d", ack: false } : { outcome: "confirm", dir: "/c/d", ack: true }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify(o) + ")");
  assert.strictEqual(r.dir, "/c/d");
  assert.strictEqual(puts, 2);
  assert.strictEqual(asks[0].ackAsked, false);
  assert.strictEqual(asks[1].ackAsked, true);
  assert.strictEqual(asks[1].note, "the .git may be box-written");
  assert.strictEqual(asks[1].dir, "/c/d", "the location the user typed stays");
});

test("copyDialogRun: another save failure comes back into the dialog with its words, and a back-out then ends it", async () => {
  const t = world({
    api: async (p, op) => { if (op && op.method === "PUT") throw Object.assign(new Error("a copy must be under your home"), { status: 400 }); return { name: "claude", rev: "r1" }; },
  });
  const asks = [];
  t.box.record = (a) => { asks.push(a); return asks.length === 1 ? { outcome: "confirm", dir: "/etc/x", ack: false } : { outcome: "cancel", dir: "", ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify(o) + ")");
  assert.strictEqual(r, null);
  assert.strictEqual(asks[1].note, "Could not make this project a private copy: a copy must be under your home");
  assert.strictEqual(asks[1].ackAsked, false);
});

test("the editors save through cdSendProfile; the dialog's own ack is the same body", () => {
  assert.match(read("profilepage.js"), /cdSendProfile\("\/api\/profiles\/" \+ encodeURIComponent\(name\), "PUT", body\)/);
  assert.match(read("pfv-new.js"), /cdSendProfile\("\/api\/profiles", "POST", body\)/);
  assert.match(read("app.js"), /cdSendProfile\(path, editing \? "PUT" : "POST"/);
  const t = world({});
  const sent = [];
  t.box.api = async (p, op) => { sent.push(JSON.parse(op.body)); if (sent.length === 1) throw Object.assign(new Error("ask"), { status: 400, code: "inplace_history" }); return { rev: "r" }; };
  t.box.cdAskAck = async () => true;
  return t.run("cdSendProfile('/api/profiles/p', 'PUT', { name: 'p' })").then(() => {
    assert.deepStrictEqual(sent, [{ name: "p" }, { name: "p", ack_inplace_history: true }]);
  });
});

test("the page opens the dialog from a needs_copy refusal of a start and of a restart, and from the card path before a start", () => {
  const app = read("app.js");
  assert.match(app, /spawnRefusedNeedsCopy\(e\.status, e\.code\)/);
  assert.match(app, /await restartNeedsCopy\(s, body\)/);
  // F5: the button reads "Preparing…" (busy) while the plan is prepared.
  assert.match(app, /if \(tierConvertNow\(\)\) \{\s*spawnBusy = true;\s*btnBusy\("Preparing…"\);\s*try \{\s*const refusal = await spawnCopyRefusal\(\);\s*if \(refusal\) copied = await spawnNeedsCopy\(refusal\);/);
  // The card path asks the server for this profile (its suggested folder and home verdict); the retry asks with Start still busy
  // ("Preparing…", F5) and no progress line.
  assert.match(app, /"\/api\/workspace\/check\?path=" \+ encodeURIComponent\(getCwd\(\)\) \+ "&profile=" \+ encodeURIComponent\(\$\("agent"\)\.value\)/);
  assert.match(app, /asked = true;\s*spawnPreparing\(\);\s*spawnBusy = true;[^\n]*\s*const got = await spawnNeedsCopy\(e\.body\);\s*if \(!got\) break;\s*if \(got\.created\) made = \{ name: got\.profile, rev: got\.rev \};\s*spawnBusyAgain\(\);/);
  // The cards follow the check: a git answer turns Box · in place off.
  assert.match(app, /function setSpawnWsCheck\(check\) \{\s*spawnWsCheck = check;\s*renderTierPick\(\);/);
  const html = read("index.html");
  assert.ok(html.indexOf('<script src="/upload.js"></script>') < html.indexOf('<script src="/copydialog.js"></script>'), "humanBytes loads first");
  assert.ok(html.indexOf('<script src="/tierpick.js"></script>') < html.indexOf('<script src="/copydialog.js"></script>'));
});

test("every server string reaches the dialog as text: copydialog.js has no innerHTML", () => {
  assert.doesNotMatch(read("copydialog.js"), /innerHTML|insertAdjacentHTML|outerHTML/);
});

test("cdSendProfile answers merge_home_ack: the dialog opens with the profile's repo, Turn on resends with ack_merge_home, Cancel does not", async () => {
  const body = { name: "p", clone_of: "/home/u/repo", clone_merge_home: true };
  const mk = (answer) => {
    const t = world({});
    const sent = [];
    const asked = [];
    t.box.api = async (p, op) => {
      const b = JSON.parse(op.body);
      sent.push(b);
      if (!b.ack_merge_home) throw Object.assign(new Error("clone_merge_home lets this box change your branch"), { status: 400, code: "merge_home_ack", body: { code: "merge_home_ack", field: "clone_merge_home" } });
      return { rev: "r" };
    };
    t.box.cdAskMergeHome = async (repo) => { asked.push(repo); return answer; };
    return { t, sent, asked };
  };
  const yes = mk(true);
  await yes.t.run("cdSendProfile('/api/profiles/p', 'PUT', " + JSON.stringify(body) + ")");
  assert.deepStrictEqual(yes.sent, [body, Object.assign({}, body, { ack_merge_home: true })]);
  assert.deepStrictEqual(yes.asked, ["/home/u/repo"]);
  const no = mk(false);
  await assert.rejects(no.t.run("cdSendProfile('/api/profiles/p', 'PUT', " + JSON.stringify(body) + ")"), /clone_merge_home lets this box/);
  assert.strictEqual(no.sent.length, 1);
});

test("the one warning dialog is built once: both forms' checkbox (through wmMergeTurnOn) and the 400 call cdAskMergeHome", () => {
  assert.match(read("pfv-workspace.js"), /wmMergeTurnOn\([^;]*cdAskMergeHome\)/);
  assert.match(read("app.js"), /wmMergeTurnOn\([^;]*cdAskMergeHome\)/);
  assert.match(read("copydialog.js"), /cdMergeHomeDialog\(repo\)/);
  assert.match(read("copydialog.js"), /cdAskMergeHome\(/);
});

test("copyDialogRun: a config profile gets a new profile: the source is read, the copy is POSTed, the source is never PUT", async () => {
  const t = world({ profiles: [{ name: "claude", source: "config", editable: false }, { name: "x", default_cwd: "/home/u/box-clones/repo" }] });
  const asked = [];
  t.box.record = (a) => { asked.push(a); return { outcome: "confirm", dir: a.newDir, ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  const cfg = { profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u", hostOk: true };
  const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify(cfg) + ")");
  assert.strictEqual(asked[0].newName, "repo");
  assert.strictEqual(asked[0].newDir, "/home/u/box-clones/repo-2", "x already holds that folder");
  assert.strictEqual(JSON.stringify(r), JSON.stringify({ dir: "/home/u/box-clones/repo-2", profile: "repo", rev: "r1", created: true }), "made by this Start, with the rev it was created at");
  assert.strictEqual(t.calls[0][0], "/api/profiles/claude", "the source is read first");
  const post = t.calls.find((c) => c[1] === "POST");
  assert.strictEqual(post[0], "/api/profiles");
  assert.deepStrictEqual([post[2].name, post[2].runtime, post[2].clone_of, post[2].default_cwd, post[2].schema, "rev" in post[2]],
    ["repo", "box", "/home/u/repo", "/home/u/box-clones/repo-2", "s1", false]);
  assert.ok(!t.calls.some((c) => c[1] === "PUT"), "the source is never written");
  assert.strictEqual(t.calls[t.calls.length - 1], "refresh");
});

test("copyDialogRun: another profile's ~ folder equal to the default copy folder moves the offer to -2", async () => {
  const t = world({ profiles: [{ name: "claude", source: "config", editable: false }, { name: "x", default_cwd: "~/box-clones/repo" }] });
  const asked = [];
  t.box.record = (a) => { asked.push(a); return { outcome: "cancel", dir: "", ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify({ profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u" }) + ")");
  assert.strictEqual(asked[0].newDir, "/home/u/box-clones/repo-2");
});

test("copyDialogRun: the dialog is told which profiles already copy this repo, and a plain profile is still converted in place", async () => {
  const t = world({ profiles: [{ name: "claude", source: "config", editable: false }, { name: "a", clone_of: "/home/u/repo/" }, { name: "b", clone_of: "~/repo" }, { name: "c", clone_of: "/home/u/other" }] });
  const asked = [];
  t.box.record = (a) => { asked.push(a); return { outcome: "cancel", dir: "", ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify({ profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u" }) + ")");
  assert.deepStrictEqual(Array.from(asked[0].repoProfiles), ["a", "b"]);
  // an editable project whose folder is the repo is changed as before: a PUT, no POST, no profile in the answer
  const u = world({ profiles: [{ name: "claude", default_cwd: "/home/u/repo" }] });
  u.box.record = () => ({ outcome: "confirm", dir: "/home/u/box-clones/claude", ack: false });
  u.run("copyDialogAsk = async (r, a) => record(a);");
  const r = await u.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify(o) + ")");
  assert.strictEqual(JSON.stringify(r), JSON.stringify({ dir: "/home/u/box-clones/claude" }));
  assert.ok(u.calls.some((c) => c[1] === "PUT"));
  assert.ok(!u.calls.some((c) => c[1] === "POST"));
});

test("copyDialogRun: a name taken meanwhile (409 profile_exists) refreshes the list and asks again with the next free name", async () => {
  let posts = 0;
  const t = world({ profiles: [{ name: "claude", source: "config", editable: false }] });
  t.box.api = async (p, op) => {
    if (op && op.method === "POST") { if (++posts === 1) throw Object.assign(new Error("a profile with this name already exists; nothing was saved"), { status: 409, code: "profile_exists" }); return { name: JSON.parse(op.body).name }; }
    return { name: "claude", bin: "claude", rev: "r1", schema: "s1" };
  };
  t.box.refreshProfilesQuiet = async () => { t.box.profiles = [{ name: "claude", source: "config", editable: false }, { name: "repo" }]; };
  const asked = [];
  t.box.record = (a) => { asked.push(a); return { outcome: "confirm", dir: a.newDir, ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify({ profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u" }) + ")");
  assert.deepStrictEqual(asked.map((a) => a.newName), ["repo", "repo-2"]);
  assert.match(asked[1].note, /already exists/);
  assert.strictEqual(asked[1].newDir, "/home/u/box-clones/repo-2");
  assert.strictEqual(asked[1].dir, "", "the folder the dialog offered is not kept: the next one offers the new name's");
  assert.strictEqual(r.profile, "repo-2");
  assert.strictEqual(r.dir, "/home/u/box-clones/repo-2");
});

test("copyDialogRun: a name taken meanwhile keeps the folder the user typed", async () => {
  let posts = 0;
  const t = world({ profiles: [{ name: "claude", source: "config", editable: false }] });
  t.box.api = async (p, op) => {
    if (op && op.method === "POST") { if (++posts === 1) throw Object.assign(new Error("exists"), { status: 409, code: "profile_exists" }); return { name: JSON.parse(op.body).name }; }
    return { name: "claude", rev: "r1" };
  };
  const asked = [];
  t.box.record = (a) => { asked.push(a); return { outcome: "confirm", dir: "/home/u/mine", ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify({ profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u" }) + ")");
  assert.strictEqual(asked[1].dir, "/home/u/mine");
});

test("copyDialogRun: inplace_history on the create reopens the dialog with the box; the ticked box resends the POST with the ack", async () => {
  const posts = [];
  const t = world({
    profiles: [{ name: "claude", source: "config", editable: false }],
    api: async (p, op) => {
      if (op && op.method === "POST") {
        const body = JSON.parse(op.body);
        posts.push(body);
        if (!body.ack_inplace_history) throw Object.assign(new Error("the .git may be box-written"), { status: 400, code: "inplace_history" });
        return { name: body.name };
      }
      return { name: "claude", rev: "r1" };
    },
  });
  const asks = [];
  t.box.record = (a) => { asks.push(a); return asks.length === 1 ? { outcome: "confirm", dir: "/c/d", ack: false } : { outcome: "confirm", dir: "/c/d", ack: true }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify({ profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u" }) + ")");
  assert.strictEqual(posts.length, 2);
  assert.strictEqual(asks[0].ackAsked, false);
  assert.strictEqual(asks[1].ackAsked, true);
  assert.strictEqual(asks[1].note, "the .git may be box-written");
  assert.strictEqual(asks[1].dir, "/c/d", "the location the user typed stays");
  assert.strictEqual(posts[0].ack_inplace_history, undefined);
  assert.strictEqual(posts[1].ack_inplace_history, true);
  assert.strictEqual(posts[1].name, "repo");
  assert.strictEqual(r.profile, "repo");
  assert.strictEqual(r.dir, "/c/d");
});

test("copyDialogRun: another failure of the create comes back with 'Could not make the new project: ', and a back-out ends it", async () => {
  const t = world({
    profiles: [{ name: "claude", source: "config", editable: false }],
    api: async (p, op) => { if (op && op.method === "POST") throw Object.assign(new Error("a copy must be under your home"), { status: 400 }); return { name: "claude", rev: "r1" }; },
  });
  const asks = [];
  t.box.record = (a) => { asks.push(a); return asks.length === 1 ? { outcome: "confirm", dir: "/etc/x", ack: false } : { outcome: "cancel", dir: "", ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify({ profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u" }) + ")");
  assert.strictEqual(r, null);
  assert.strictEqual(asks[1].note, "Could not make the new project: a copy must be under your home");
  assert.strictEqual(asks[1].ackAsked, false);
});

test("copyDialogRun: a create refused for an uninstalled GitHub App comes back with the server's sentence, link as text", async () => {
  const sentence = 'the GitHub App "main" is not installed on culiops; install it at https://github.com/apps/culibox-main/installations/new, then save again';
  const t = world({
    profiles: [{ name: "claude", source: "config", editable: false }],
    api: async (p, op) => { if (op && op.method === "POST") throw Object.assign(new Error(sentence), { status: 400, code: "github_not_installed" }); return { name: "claude", rev: "r1" }; },
  });
  const asks = [];
  t.box.record = (a) => { asks.push(a); return asks.length === 1 ? { outcome: "confirm", dir: "/c/d", ack: false } : { outcome: "cancel", dir: "", ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify({ profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u" }) + ")");
  assert.strictEqual(r, null);
  assert.strictEqual(asks[1].note, "Could not make the new project: " + sentence);
});

function fnSource(src, name) {
  const m = new RegExp("(?:async )?function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found");
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

test("spawnAdoptProfile adds the new profile's option once, selects it, and fires no change event (the dialog's option picks stay)", () => {
  // No optgroup yet (querySelectorAll finds none): the adopt makes the group itself; projects-lists.test.js runs the real groups.
  const og = { label: "", options: [], append(o) { this.options.push(o); } };
  const sel = {
    get options() { return [{ value: "claude" }].concat(og.options); }, value: "claude", events: [], groups: [],
    querySelectorAll: () => [], prepend(g) { this.groups.push(g); }, append(g) { this.groups.push(g); }, dispatchEvent(e) { this.events.push(e); },
  };
  const stubs = { seg: 0, plist: 0, tier: 0 };
  const box = {
    profiles: [{ name: "claude-repo", clone_of: "/home/u/repo", default_cwd: "/home/u/box-clones/claude-repo" }], window: { HOME_DIR: "/home/u" },
    $: (id) => (id === "agent" ? sel : null),
    document: { createElement: (t) => (t === "optgroup" ? og : { value: "", textContent: "" }) },
    renderProfileSeg: () => { stubs.seg++; },
    renderSpawnPlist: () => { stubs.plist++; },
    renderTierPick: () => { stubs.tier++; },
  };
  const ctx = vm.createContext(box);
  new vm.Script(read("spawnpreview.js")).runInContext(ctx);
  vm.runInContext(fnSource(read("app.js"), "spawnAdoptProfile") + "\nspawnAdoptProfile('claude-repo'); spawnAdoptProfile('claude-repo');", ctx);
  assert.deepStrictEqual(sel.options.map((x) => x.value), ["claude", "claude-repo"], "one option for the new profile, however often it is adopted");
  assert.strictEqual(sel.options[1].textContent, "claude-repo");
  assert.strictEqual(og.label, "Projects", "a profile with a folder joins the Projects group");
  assert.deepStrictEqual(sel.groups, [og], "the group is made once");
  assert.strictEqual(sel.value, "claude-repo");
  assert.strictEqual(sel.events.length, 0, "no change event: renderOptions would reset the dialog's option picks");
  assert.deepStrictEqual([stubs.seg, stubs.plist, stubs.tier], [2, 2, 2]);
});

test("the page starts the new profile: card path, needs_copy retry and Restart send agent = the new profile", () => {
  const app = read("app.js");
  // R29: a made project keeps the form's values when they are the picked one's (spawnValuesOf names it first), else its own are drawn
  // (C4); another project's are drawn (spawnSyncValues).
  assert.match(app, /if \(r\.profile\) \{\s*(?:\/\/[^\n]*\s*)*if \(r\.created\) spawnValuesOf = spawnValuesOf === \(prof && prof\.name\) \? r\.profile : "";\s*spawnAdoptProfile\(r\.profile\);\s*spawnSyncValues\(\);\s*\}/);
  assert.match(app, /if \(copied\) \{\s*Object\.assign\(req, \{ runtime: "box", clone: true, cwd: copied\.dir \}, copied\.profile \? \{ agent: copied\.profile \} : \{\}\);/);
  // #375/#414: the copy makes it a Box clone, which has no machine login to take, so a Change pick (even []) is not sent with it.
  assert.match(app, /if \(copied\) \{\s*Object\.assign\(req, [^\n]*\n\s*delete req\.host_own_login;/);
  // R29: the retry sends the options and the account the form shows once spawnNeedsCopy has drawn the project's own.
  assert.match(app, /toSend = Object\.assign\(\{\}, req, \{ runtime: "box", clone: true, cwd: got\.dir \}, got\.profile \? \{ agent: got\.profile, options: getOptions\(\) \} : \{\}\);/);
  assert.match(app, /if \(got\.profile\) \{\s*const acct = \$\("spawn-account-row"\)\.hidden \? "" : \$\("spawn-account"\)\.value;\s*if \(acct\) toSend\.account = acct;\s*else delete toSend\.account;\s*\}/);
  // Restart (restart-needs-copy.test.js runs it): the target is the made project, else the old session's.
  assert.match(app, /const target = r\.profile \|\| s\.agent;/);
  assert.match(app, /agent: target, name: s\.name, cwd: r\.dir, options, runtime: "box", clone: true, account, profile: known/);
});

test("the CLONE-MODE doc says Start makes a project named after the repo folder or converts the project in place, and when the dialog opens", () => {
  const doc = fs.readFileSync(path.join(__dirname, "..", "..", "..", "docs", "CLONE-MODE.md"), "utf8");
  assert.match(doc, /makes a new project named after the repo folder/);
  assert.match(doc, /converted in place/);
  assert.match(doc, /The copy dialog opens only when one of its checks needs you: not enough free disk, a copy location the box VM does not share \(macOS\), a folder inside the git repo at your home directory, a linked worktree, or/);
  assert.match(doc, /a project started on a folder that is not its own/);
  assert.match(doc, /the project that Start made is deleted again/);
  // R26, R27 (fix round 1): the dialog when no line said it, the phone's dialog, and the reach of another project.
  assert.match(doc, /no line was shown, or the project list changed since it was drawn/);
  // R28 (Task 14): the phone draws the same line under its seg.
  assert.match(doc, /On the phone, the same line sits under the Containment choice/);
  assert.doesNotMatch(doc, /which shows no line under its cards yet/);
  assert.match(doc, /"What it gets" shows that project's credentials/);
  assert.doesNotMatch(doc, /named `<profile>-<repo folder>`|It names the profile it changes|Use a separate profile|"Not in the copy" line/);
});

test("Use <profile> leaves the form as picking that profile would; a used or converted project shows its own values, a made one keeps the form's (R29)", async () => {
  const app = read("app.js");
  // What the real change handler re-derives (pinned below), modelled by what the form then holds.
  const handler = /\$\("agent"\)\.addEventListener\("change", \(\) => \{([^]*?)\n\}\);/.exec(app)[1];
  for (const fn of ["renderOptions", "syncRuntimeField", "syncSpawnAccount", "applyProfileCwd", "syncSpawnPreview"]) assert.ok(handler.includes(fn + "("), fn);
  const repo = "/home/u/repo";
  const profs = {
    claude: { name: "claude", editable: false, options: ["claude-opts"], runtime: "box", account: "a-claude", default_cwd: "" },
    "claude-repo": { name: "claude-repo", clone_of: repo, options: ["repo-opts"], runtime: "box", account: "a-repo", default_cwd: "/home/u/box-clones/claude-repo" },
  };
  async function run(answer, startCwd) {
    const form = { cwd: startCwd, options: ["claude-opts"], account: "a-claude", tier: "box", preview: 0 };
    const sel = { value: "claude", options: [{ value: "claude" }], querySelectorAll: () => [], prepend(g) { this.options.push(...g.options); }, append(g) { this.options.push(...g.options); }, dispatchEvent(e) { this.events = (this.events || 0) + 1; if (e.type === "change") change(); } };
    const change = () => {
      const p = profs[sel.value];
      form.options = p.options; form.account = p.account; form.tier = p.runtime;
      if (p.default_cwd) form.cwd = p.default_cwd; // applyProfileCwd
      form.preview++;
    };
    const box = {
      $: (id) => (id === "agent" ? sel : null), Event: function (type) { this.type = type; },
      document: { createElement: (t) => (t === "optgroup" ? { label: "", options: [], append(o) { this.options.push(o); } } : { value: "", textContent: "" }) },
      window: { HOME_DIR: "/home/u" }, profiles: Object.values(profs),
      renderProfileSeg() {}, renderSpawnPlist() {}, renderTierPick() {}, onSpawnCwdChanged() {}, syncSpawnPreview() { form.preview++; },
      currentProfile: () => profs[sel.value], tierHostState: () => ({ ok: true }), drawerDesktop: () => true,
      tierSamePath: (a, b) => a === b, getCwd: () => form.cwd, setSpawnCwd: (p) => { form.cwd = p; },
      copyDialogRun: async () => answer, tierStartLineShown: () => "",
      // R29, modelled: the form's values follow the project whose values it shows (spawn-plan-values.test.js runs the real one). No
      // change event: the tier, the card and the folder are not reset.
      spawnValuesOf: "claude",
      spawnSyncValues: () => {
        const p = profs[sel.value];
        if (box.spawnValuesOf === p.name) return;
        box.spawnValuesOf = p.name;
        form.options = p.options; form.account = p.account;
      },
    };
    const ctx = vm.createContext(box);
    new vm.Script(read("spawnpreview.js")).runInContext(ctx);
    vm.runInContext(["spawnAdoptProfile", "spawnNeedsCopy"].map((n) => fnSource(app, n)).join("\n"), ctx);
    const got = await vm.runInContext("spawnNeedsCopy(" + JSON.stringify({ repo }) + ")", ctx);
    return { form, sel, got };
  }
  for (const start of [repo, "/home/u/elsewhere"]) {
    const used = await run({ use: "claude-repo" }, start);
    assert.strictEqual(used.got, null, "Use only picks: the user presses Start");
    assert.strictEqual(used.sel.value, "claude-repo");
    assert.deepStrictEqual([used.form.options, used.form.account, used.form.tier], [["repo-opts"], "a-repo", "box"], "the adopted profile's, not the previous one's");
    assert.ok(used.form.preview > 0);
    // A project that existed before (Start used its copy, or converted a Template's one project): its own account and options, as
    // the Use button gives (R29), with no change event (the card and the folder stay).
    const existing = await run({ dir: "/home/u/box-clones/claude-repo", profile: "claude-repo" }, start);
    assert.strictEqual(used.form.cwd, existing.form.cwd, "the workspace is the same for Use and for a project Start runs (" + start + ")");
    assert.strictEqual(used.form.cwd, repo);
    assert.strictEqual(existing.sel.events, undefined, "no change event: the tier and the card are not reset");
    assert.deepStrictEqual([existing.form.options, existing.form.account], [["repo-opts"], "a-repo"], "that project's values, not the Template's");
    // A project this Start made is the Template's copy: the form's values stay what they were.
    const made = await run({ dir: "/home/u/box-clones/claude-repo", profile: "claude-repo", rev: "r9", created: true }, start);
    assert.strictEqual(made.sel.events, undefined, "the made-project path stays without a change event");
    assert.deepStrictEqual([made.form.options, made.form.account], [["claude-opts"], "a-claude"], "a made copy keeps the form's values");
  }
});

test("spawnNeedsCopy asks for Use buttons on the desktop and the phone (R28) and adopts the profile without starting; Restart asks for none", () => {
  const app = read("app.js");
  assert.match(fnSource(app, "spawnNeedsCopy"), /hostOk: tierHostState\(prof\)\.ok, useOk: true, folderOk: true, shown: tierStartLineShown\(\)/);
  assert.match(fnSource(app, "spawnNeedsCopy"), /if \(r\.use\) \{\s*(?:\/\/[^\n]*\s*)*spawnAdoptProfile\(r\.use, true\);/);
  assert.doesNotMatch(fnSource(app, "restartNeedsCopy"), /useOk|folderOk/);
});

// --- Start makes, uses or converts the project with no dialog (Task 13, #414 spec 7) ---------------------------------------------
// copyDialogRun with o.quiet: the plan (cdStartPlan) decides; the copy is measured first and the dialog opens only when a check needs
// the user (cdNeedsDialog). A stubbed api answers the estimate, the source read, the create and the conversion.
const TPL = { name: "claude", source: "builtin", editable: false, bin: "claude" };
const qRefusal = { repo: "/home/u/code/newproj1", suggested: "/home/u/box-clones/claude", worktree: false, inside: false, lfs: false, git_home: false };
function quietWorld(o) {
  const est = Object.assign({ git_bytes: 10, tree_bytes: 10, free_bytes: 1 << 30, enough: true, partial: false, lfs: false }, o.est || {});
  const t = world({
    profiles: o.profiles || [TPL],
    api: async (p, op) => {
      const m = (op && op.method) || "GET";
      t.calls.push([p, m, op && op.body ? JSON.parse(op.body) : null]);
      if (p === "/api/clone/estimate") { if (o.estErr) throw o.estErr; return est; }
      if (m === "POST") { if (o.postErr) { const e = o.postErr; o.postErr = null; throw e; } return { name: JSON.parse(op.body).name, rev: "r9" }; }
      if (m === "PUT") return { rev: "r2" };
      return Object.assign({ bin: "claude", rev: "r1", schema: "s1" }, (o.profiles || [TPL]).find((x) => "/api/profiles/" + encodeURIComponent(x.name) === p) || {});
    },
  });
  t.asks = [];
  t.box.record = (a) => { t.asks.push(a); return o.answer ? o.answer(a) : { outcome: "cancel", dir: "", ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  // R26: the submit tells copyDialogRun the start line on screen (o.shown). By default the line this plan paints, as the desktop
  // shows it before Start; a test passes shown: "" for no line (the phone, Restart) or another text for a stale line.
  t.go = (refusal, opts) => {
    const o = Object.assign({ home: "/home/u", hostOk: true }, opts);
    if (!("shown" in o)) o.shown = t.run("cdStartPlan(" + JSON.stringify({ refusal, list: t.box.profiles, profile: o.profile, profileName: o.profileName, home: o.home }) + ").line");
    return t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify(o) + ")");
  };
  return t;
}
const plain = (x) => JSON.parse(JSON.stringify(x)); // a vm's objects have their own prototypes

test("copyDialogRun quiet: no dialog when no check needs the user; returns created with rev", async () => {
  const t = quietWorld({});
  const r = await t.go(qRefusal, { profileName: "claude", profile: TPL });
  assert.deepStrictEqual(plain(r), { dir: "/home/u/box-clones/newproj1", profile: "newproj1", rev: "r9", created: true });
  assert.strictEqual(t.asks.length, 0, "no dialog");
  assert.deepStrictEqual(t.calls.map((c) => (Array.isArray(c) ? [c[0], c[1]] : c)), [["/api/clone/estimate", "POST"], ["/api/profiles/claude", "GET"], ["/api/profiles", "POST"], "refresh"]);
  assert.deepStrictEqual(t.calls[0][2], { of: "/home/u/code/newproj1", dir: "/home/u/box-clones/newproj1" }, "the copy is measured where it will go");
  const post = t.calls[2][2];
  assert.deepStrictEqual([post.name, post.runtime, post.clone_of, post.default_cwd, "rev" in post], ["newproj1", "box", "/home/u/code/newproj1", "/home/u/box-clones/newproj1", false]);
});

test("copyDialogRun quiet: each check that needs the user opens the dialog instead (disk, VM share, home repo, worktree, no estimate)", async () => {
  const cases = [
    [{ est: { enough: false } }, qRefusal, true],
    [{ est: { vm: { ok: false, state: "not_shared", folder: "~/box-clones" } } }, qRefusal, true],
    [{ estErr: new TypeError("Failed to fetch") }, qRefusal, true],
    [{}, Object.assign({}, qRefusal, { git_home: true }), false],
    [{}, Object.assign({}, qRefusal, { git_home: undefined }), false],
    [{}, Object.assign({}, qRefusal, { worktree: true }), false],
  ];
  for (const [o, ref, measured] of cases) {
    const t = quietWorld(o);
    const r = await t.go(ref, { profileName: "claude", profile: TPL });
    assert.strictEqual(r, null, JSON.stringify(o) + " backed out of the dialog");
    assert.strictEqual(t.asks.length, 1, "the dialog opened: " + JSON.stringify([o, ref]));
    assert.strictEqual(t.asks[0].newName, "newproj1");
    assert.strictEqual(t.calls.some((c) => c[0] === "/api/clone/estimate"), measured, "a refusal the dialog shows alone is not measured");
    assert.ok(!t.calls.some((c) => c[1] === "POST" && c[0] === "/api/profiles"), "nothing saved");
  }
  // LFS is no reason to ask: it is a line under the cards.
  const lfs = quietWorld({ est: { lfs: true } });
  const r = await lfs.go(Object.assign({}, qRefusal, { lfs: true }), { profileName: "claude", profile: TPL });
  assert.strictEqual(r.created, true);
  assert.strictEqual(lfs.asks.length, 0);
});

test("copyDialogRun quiet: a legacy Host project is converted in place (runtime box), with no dialog and never as made by this Start", async () => {
  const ops = { name: "claude-ops", runtime: "host", editable: true, default_cwd: "/home/u/code/ops" };
  const t = quietWorld({ profiles: [TPL, ops] });
  const r = await t.go({ ...qRefusal, repo: "/home/u/code/ops", suggested: "/home/u/box-clones/claude-ops" }, { profileName: "claude-ops", profile: ops });
  assert.deepStrictEqual(plain(r), { dir: "/home/u/box-clones/claude-ops" });
  assert.strictEqual(t.asks.length, 0);
  const put = t.calls.find((c) => c[1] === "PUT");
  assert.strictEqual(put[0], "/api/profiles/claude-ops");
  assert.deepStrictEqual([put[2].runtime, put[2].clone_of, put[2].default_cwd, put[2].rev], ["box", "/home/u/code/ops", "/home/u/box-clones/claude-ops", "r1"]);
  assert.ok(!t.calls.some((c) => c[1] === "POST" && c[0] === "/api/profiles"), "no new project");
});

test("copyDialogRun quiet: a Template's one project for the repo is used as it is, or converted when it has no copy yet", async () => {
  const assets = { name: "culilab-assets", editable: true, clone_of: "/home/u/code/culilab-assets", default_cwd: "/home/u/box-clones/culilab-assets" };
  const t = quietWorld({ profiles: [TPL, assets] });
  const r = await t.go({ ...qRefusal, repo: "/home/u/code/culilab-assets" }, { profileName: "claude", profile: TPL });
  assert.deepStrictEqual(plain(r), { dir: "/home/u/box-clones/culilab-assets", profile: "culilab-assets" });
  assert.deepStrictEqual([t.calls.length, t.asks.length], [0, 0], "nothing measured, saved or asked");
  const ops = { name: "claude-ops", runtime: "host", editable: true, default_cwd: "/home/u/code/ops" };
  const u = quietWorld({ profiles: [TPL, ops] });
  const c = await u.go({ ...qRefusal, repo: "/home/u/code/ops" }, { profileName: "claude", profile: TPL });
  assert.deepStrictEqual(plain(c), { dir: "/home/u/box-clones/claude-ops", profile: "claude-ops" }, "that project, not the Template, and not created");
  assert.strictEqual(u.calls.find((x) => x[1] === "PUT")[0], "/api/profiles/claude-ops");
  assert.ok(!u.calls.some((x) => x[1] === "PUT" && x[0] === "/api/profiles/claude"), "the Template is never written (R3)");
});

test("copyDialogRun quiet: several projects for the repo open today's chooser; a project on a folder not its own keeps the dialog", async () => {
  const a = { name: "a", clone_of: "/home/u/code/newproj1", default_cwd: "/home/u/box-clones/a" };
  const b = { name: "b", clone_of: "/home/u/code/newproj1", default_cwd: "/home/u/box-clones/b" };
  const t = quietWorld({ profiles: [TPL, a, b] });
  await t.go(qRefusal, { profileName: "claude", profile: TPL, useOk: true });
  assert.strictEqual(t.asks.length, 1);
  assert.deepStrictEqual(Array.from(t.asks[0].repoProfiles), ["a", "b"]);
  assert.strictEqual(t.asks[0].useOk, true);
  assert.strictEqual(t.calls.length, 0, "the dialog measures; nothing before it");
  const work = { name: "work", editable: true, default_cwd: "/home/u/code/work", aws_connections: ["staging-read"] };
  const u = quietWorld({ profiles: [TPL, work], answer: (x) => ({ outcome: "confirm", dir: x.newDir, ack: false }) });
  const r = await u.go({ ...qRefusal, suggested: "/home/u/box-clones/work" }, { profileName: "work", profile: work });
  assert.strictEqual(u.asks.length, 1, "one explicit confirm before a project with work's credentials is made");
  assert.strictEqual(u.asks[0].mode, "make");
  assert.deepStrictEqual(plain(r), { dir: "/home/u/box-clones/newproj1", profile: "newproj1", rev: "r9", created: true }, "made by this Start: rolled back on a refusal");
});

test("copyDialogRun quiet: an inplace_history 400 still opens the dialog with the ack box and the server's words", async () => {
  const t = quietWorld({
    postErr: Object.assign(new Error("the .git may be box-written"), { status: 400, code: "inplace_history" }),
    answer: () => ({ outcome: "confirm", dir: "/home/u/box-clones/newproj1", ack: true }),
  });
  const r = await t.go(qRefusal, { profileName: "claude", profile: TPL });
  assert.strictEqual(t.asks.length, 1);
  assert.deepStrictEqual([t.asks[0].ackAsked, t.asks[0].note], [true, "the .git may be box-written"]);
  const posts = t.calls.filter((c) => c[1] === "POST" && c[0] === "/api/profiles");
  assert.deepStrictEqual(posts.map((c) => c[2].ack_inplace_history), [undefined, true]);
  assert.strictEqual(r.created, true);
});

test("copyDialogRun quiet: another failed save asks (one quiet try), with the project words", async () => {
  const t = quietWorld({ postErr: Object.assign(new Error("disk full"), { status: 500, body: { error: "disk full" } }) });
  const r = await t.go(qRefusal, { profileName: "claude", profile: TPL });
  assert.strictEqual(r, null);
  assert.strictEqual(t.asks.length, 1);
  assert.strictEqual(t.asks[0].note, "Could not make the new project: disk full");
});

test("copyDialogRun R3: an editable Template with no folder makes a new project even in a dialog run (Restart); it is never PUT", async () => {
  const mine = { name: "mine", editable: true, source: "runtime" };
  const t = quietWorld({ profiles: [mine], answer: (x) => ({ outcome: "confirm", dir: x.newDir, ack: false }) });
  const r = await t.go({ ...qRefusal, suggested: "/home/u/box-clones/mine" }, { profileName: "mine", profile: mine, shown: "" });
  assert.strictEqual(t.asks.length, 1, "no line on screen: the dialog");
  assert.strictEqual(t.asks[0].mode, "make");
  assert.strictEqual(r.profile, "newproj1");
  assert.ok(!t.calls.some((c) => c[1] === "PUT"));
  assert.ok(t.calls.some((c) => c[1] === "POST" && c[0] === "/api/profiles"));
});

// --- R26 (fix round 1): quiet only when the line for the same plan was on screen ---------------------------------------------------
test("R26: with no start line on screen (the phone, Restart) Start opens the dialog for make, use and convert, and saves nothing first", async () => {
  const assets = { name: "culilab-assets", editable: true, clone_of: "/home/u/code/culilab-assets", default_cwd: "/home/u/box-clones/culilab-assets" };
  const ops = { name: "claude-ops", runtime: "host", editable: true, default_cwd: "/home/u/code/ops" };
  const cases = [
    ["make", qRefusal, { profileName: "claude", profile: TPL }],
    ["use", { ...qRefusal, repo: "/home/u/code/culilab-assets" }, { profileName: "claude", profile: TPL }],
    ["convert", { ...qRefusal, repo: "/home/u/code/ops", suggested: "/home/u/box-clones/claude-ops" }, { profileName: "claude-ops", profile: ops }],
  ];
  for (const [mode, ref, opts] of cases) {
    const t = quietWorld({ profiles: [TPL, assets, ops] });
    const planned = t.run("cdStartPlan(" + JSON.stringify({ refusal: ref, list: [TPL, assets, ops], profile: opts.profile, profileName: opts.profileName, home: "/home/u" }) + ")");
    assert.strictEqual(planned.mode, mode);
    const r = await t.go(ref, Object.assign({ shown: "" }, opts));
    assert.strictEqual(r, null, mode + ": backed out of the dialog");
    assert.strictEqual(t.asks.length, 1, mode + ": the dialog states the change before anything is saved");
    assert.ok(!t.calls.some((c) => Array.isArray(c) && (c[1] === "PUT" || (c[1] === "POST" && c[0] === "/api/profiles"))), mode + ": nothing saved");
    // In project words: a conversion says it changes the project; any other plan names the new project it makes.
    assert.strictEqual(t.asks[0].mode, mode === "convert" ? "convert" : "make");
    if (mode === "use") assert.deepStrictEqual(Array.from(t.asks[0].repoProfiles), ["culilab-assets"], "the project for this repo is named");
  }
});

test("R26: a stale line (painted: makes culilab-assets; the plan now: uses it) opens the dialog instead of a quiet use", async () => {
  const assets = { name: "culilab-assets", editable: true, clone_of: "/home/u/code/culilab-assets", default_cwd: "/home/u/box-clones/culilab-assets" };
  const ref = { ...qRefusal, repo: "/home/u/code/culilab-assets" };
  const t = quietWorld({ profiles: [TPL, assets] });
  const painted = "Starting makes the project culilab-assets: a git repo runs in a box as a private copy (kept in ~/box-clones/culilab-assets).";
  const r = await t.go(ref, { profileName: "claude", profile: TPL, shown: painted, useOk: true });
  assert.strictEqual(r, null);
  assert.strictEqual(t.asks.length, 1, "the list changed since the line was drawn: Start asks");
  assert.deepStrictEqual(Array.from(t.asks[0].repoProfiles), ["culilab-assets"]);
  // The same Start with the use line on screen goes quietly.
  const u = quietWorld({ profiles: [TPL, assets] });
  const q = await u.go(ref, { profileName: "claude", profile: TPL });
  assert.deepStrictEqual(plain(q), { dir: "/home/u/box-clones/culilab-assets", profile: "culilab-assets" });
  assert.strictEqual(u.asks.length, 0);
});

// spawnNeedsCopy is the submit's one way into copyDialogRun (the card path and the needs_copy retry): it hands over the start line on
// screen (tierStartLineShown), so the rule holds on every path. Run with the real copyDialogRun and tierpick.js over a fake page.
function needsCopyPage(o) {
  const assets = { name: "culilab-assets", editable: true, clone_of: "/home/u/code/culilab-assets", default_cwd: "/home/u/box-clones/culilab-assets" };
  const t = quietWorld({ profiles: [TPL, assets] });
  const { Node: FNode, Text: FText } = require("./fakedom.js");
  const doc = { createElement: (tag) => new FNode(tag, doc), createTextNode: (x) => new FText(x) };
  const line = new FNode("div", doc);
  line.hidden = o.lineText === undefined;
  if (o.lineText !== undefined) line.append(new FText(o.lineText));
  if (o.lfs) line.append(Object.assign(new FNode("div", doc), { own: "Git LFS files arrive as pointer files." }));
  const adopted = [];
  Object.assign(t.box, {
    document: doc, window: { HOME_DIR: "/home/u", shellProfile: "" },
    $: (id) => (id === "agent" ? { value: "claude" } : id === "tp-start-line" ? line : null),
    currentProfile: () => TPL, drawerDesktop: () => o.desktop !== false, getCwd: () => o.repo || qRefusal.repo,
    spawnAdoptProfile: (n) => adopted.push(n), setSpawnCwd() {}, onSpawnCwdChanged() {}, syncSpawnPreview() {}, tierPick() {}, setSegValue() {}, tierSegChanged() {},
    spawnSyncValues() {}, // R29: the form's values follow the project (spawn-plan-values.test.js runs the real one)
    spawnValuesOf: "", // the project whose values the form holds (C4 reads it before a made project names it)
  });
  t.run(fnSource(read("app.js"), "spawnNeedsCopy"));
  return { t, adopted, go: (ref) => t.run("spawnNeedsCopy(" + JSON.stringify(ref) + ")") };
}

test("spawnNeedsCopy runs quiet only when the start line on screen is the plan's line (R26): the phone and a stale line ask", async () => {
  const makeLine = "Starting makes the project newproj1: a git repo runs in a box as a private copy (kept in ~/box-clones/newproj1).";
  // The phone: no line under its seg (Task 14 draws one), so the make is asked.
  const phone = needsCopyPage({ desktop: false });
  assert.strictEqual(await phone.go(qRefusal), null);
  assert.strictEqual(phone.t.asks.length, 1, "the phone shows the dialog");
  // The desktop with the make line on screen (an LFS line under it is no part of the comparison): quiet, made.
  const desk = needsCopyPage({ lineText: makeLine, lfs: true });
  const made = await desk.go(qRefusal);
  assert.strictEqual(desk.t.asks.length, 0, "the line said it: no dialog");
  assert.deepStrictEqual([made.profile, made.created], ["newproj1", true]);
  assert.deepStrictEqual(desk.adopted, ["newproj1"]);
  // A stale line: it says makes, the plan is now use: the dialog.
  const stale = needsCopyPage({ lineText: "Starting makes the project culilab-assets: a git repo runs in a box as a private copy (kept in ~/box-clones/culilab-assets).", repo: "/home/u/code/culilab-assets" });
  assert.strictEqual(await stale.go({ ...qRefusal, repo: "/home/u/code/culilab-assets" }), null);
  assert.strictEqual(stale.t.asks.length, 1);
  // A hidden line counts as none, whatever it still holds.
  const hidden = needsCopyPage({ lineText: makeLine });
  hidden.t.box.$("tp-start-line").hidden = true;
  await hidden.go(qRefusal);
  assert.strictEqual(hidden.t.asks.length, 1);
});

test("cdRollback: DELETE /api/profiles/<name>?rev=<rev>, encoded; a failure is swallowed and answers false", async () => {
  const t = world({});
  const sent = [];
  t.box.api = async (p, op) => { sent.push([p, op && op.method]); return null; };
  assert.strictEqual(await t.run("cdRollback({ name: 'new proj', rev: 'a&b' })"), true);
  assert.deepStrictEqual(sent, [["/api/profiles/new%20proj?rev=a%26b", "DELETE"]]);
  t.box.api = async () => { throw Object.assign(new Error("changed"), { status: 409, code: "profile_changed" }); };
  assert.strictEqual(await t.run("cdRollback({ name: 'p', rev: 'r' })"), false);
  sent.length = 0;
  t.box.api = async (p, op) => { sent.push([p, op && op.method]); return null; };
  assert.strictEqual(await t.run("cdRollback(null)"), false);
  assert.strictEqual(await t.run("cdRollback({ name: 'p', rev: '' })"), false, "never a delete without the rev it was made at");
  assert.deepStrictEqual(sent, []);
});

// --- the submit (R8, Review Focus 2): app.js's real submit handler, with copydialog.js's real cdRollback and cdRollbackOK, over a
// stubbed api and page. spawnNeedsCopy answers what copyDialogRun would (tested above); spawnSession throws the failure under test.
function submitHandlerSrc() {
  const app = read("app.js");
  const at = app.indexOf('$("spawn").addEventListener("submit", async (ev) => {');
  assert.ok(at >= 0, "the submit handler");
  const open = app.indexOf("{", app.indexOf("=>", at));
  let depth = 0;
  for (let i = open; i < app.length; i++) {
    if (app[i] === "{") depth++;
    else if (app[i] === "}" && --depth === 0) return "async (ev) => " + app.slice(open, i + 1);
  }
  throw new Error("unbalanced braces in the submit handler");
}

const JSON_REFUSAL = () => Object.assign(new Error("Boxes are not available"), { status: 400, code: "box_unavailable", body: { error: "Boxes are not available", code: "box_unavailable" } });
const MADE = { dir: "/home/u/box-clones/newproj1", profile: "newproj1", rev: "r9", created: true };

function submitPage(o) {
  const log = []; // every api call and dialog line, in order
  const store = {};
  const opt = (value) => { const x = { value, textContent: value, remove() { sel.options = sel.options.filter((y) => y !== x); } }; return x; };
  const sel = { value: "claude", options: [opt("claude")] };
  const el = (x) => Object.assign({ value: "", textContent: "", hidden: true, checked: false }, x);
  const goBtn = { disabled: false, textContent: "Start session", classList: { add() {}, remove() {} }, setAttribute() {}, removeAttribute() {} };
  const els = {
    agent: sel, "sess-name": el(), "spawn-prompt": el(), "spawn-replyable": el(), "spawn-account-row": el({ hidden: true }), "spawn-account": el(),
    "spawn-err": el(), "spawn-progress": el(), "spawn-ws-input": el({ value: "~/code/newproj1" }), spawn: { querySelector: () => goBtn },
  };
  const results = (o.spawnNeedsCopy || []).slice();
  const box = {
    console, JSON, Object, Array, Date, Promise, encodeURIComponent, setInterval: () => 1, clearInterval() {},
    $: (id) => els[id] || null, log, store,
    spawnBusy: false, spawnGateErr: "", spawnUnavailMsg: "", spawnPromptKeep: () => true, metaLoaded: true, boxRuntime: "runc",
    boxUnavailableReason: "", boxDaemonReason: "", boxNextStep: "", SPAWN_TRIED_KEY: "agent-box:spawnTried",
    profiles: [{ name: "claude" }, { name: "culilab-assets", clone_of: "/home/u/code/culilab-assets" }],
    localStorage: { setItem: (k, v) => { store[k] = v; }, getItem: (k) => store[k] || null, removeItem: (k) => { delete store[k]; } },
    drawerDesktop: () => o.desktop !== false,
    spawnHotkeyAction: () => "", spawnWsPicker: { isOpen: () => false, highlighted: () => null, settle() {}, close() {} },
    cwd: "/home/u/code/newproj1", getCwd: () => box.cwd, setSpawnCwd: (p) => { log.push(["cwd", p]); box.cwd = p; }, onSpawnCwdChanged: () => log.push(["cwd-changed"]),
    window: { HOME_DIR: "/home/u" }, syncSpawnGate: () => { log.push(["gate"]); return { blocked: false }; }, refreshBoxMeta: async () => {},
    setDialogError: (id, msg) => { if (msg) log.push(["error", msg]); },
    spawnWhere: () => ({ runtime: "box", clone: true }), tierHostDrops: () => [], tierHostGuardrail: () => [],
    currentProfile: () => box.profiles.find((x) => x.name === sel.value),
    tierConvertNow: () => o.card !== false,
    spawnCopyRefusal: async () => { log.push(["refusal"]); return { repo: "/home/u/code/newproj1" }; },
    spawnNeedsCopy: async () => {
      log.push(["plan"]);
      const r = typeof o.hold === "function" ? await o.hold() : results.shift() || null;
      if (r && r.profile && !sel.options.some((x) => x.value === r.profile)) sel.options.push(opt(r.profile));
      if (r && r.profile) { sel.value = r.profile; if (!box.profiles.some((x) => x.name === r.profile)) box.profiles.push({ name: r.profile }); }
      // Adopting a clone project moves the workspace to its copy (tierEnterCloneDir), as the page does.
      if (r && r.dir) box.cwd = r.dir;
      return r;
    },
    spawnPayload: (f) => ({ agent: f.agent, cwd: f.cwd, runtime: f.runtime, clone: f.clone }),
    spawnCwdFor: () => "/home/u/code/newproj1", getOptions: () => ({}), spawnOwnLoginToSend: () => null, spawnAddsRoot: () => false,
    closeDialog: () => log.push(["closed"]), hideSpawnUnlock() {}, hideSpawnNotShared() {}, spawnProgressText: () => "", spawnSubmitPaint: (b) => { b.textContent = "Start session"; },
    spawnSession: async (req, opts) => {
      log.push(["start", req.agent]);
      const f = (o.fails || []).shift();
      if (f === "created") { opts.onCreated({ id: "s1" }); throw JSON_REFUSAL(); }
      if (f) throw f();
      opts.onCreated({ id: "s1" });
      return { id: "s1" };
    },
    // #425: the refusal's next-step control is drawn by app.js's own helpers (spawnshowrefusal.test.js runs them); here they only record the line
    spawnShowRefusal: (line) => { if (line) log.push(["error", line]); }, spawnNextClear() {}, spawnNextEnable() {},
    dkSpawnErrKind: () => "", spawnBoxRefusalLine: (x) => x.message, syncSpawnPreview() {}, toastFailText: () => ({ text: "", detail: "" }),
    showToast: (m) => log.push(["toast", m]), startVMApplyPoll() {},
    spawnAdoptProfile: (name) => { log.push(["adopt", name]); sel.value = name; },
    spawnSyncValues() {}, // R29: the form's values follow the project (spawn-plan-values.test.js runs the real one)
    spawnValuesOf: "", // the project whose values the form holds (C4 reads it before a made project names it)
    refreshProfilesQuiet: async () => { log.push(["refresh"]); },
    api: async (p, op) => {
      log.push(["api", (op && op.method) || "GET", p]);
      if (o.deleteFails && op && op.method === "DELETE") throw Object.assign(new Error("changed"), { status: 409, body: { error: "changed" } });
      return null;
    },
  };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  // The real refusal classifiers (spawnform.js) and cdRollback/cdRollbackOK (copydialog.js, which reads tierpick.js as it loads); the
  // stubs above are put back over what those scripts define (spawnWhere, spawnPayload, tierConvertNow...).
  const stubs = Object.assign({}, box);
  for (const f of ["spawnform.js", "tierpick.js", "copydialog.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  Object.assign(box, stubs);
  new vm.Script(fnSource(read("app.js"), "spawnUndoMade") + "\nthis.submit = " + submitHandlerSrc() + ";", { filename: "submit" }).runInContext(ctx);
  return { box, sel, log, store, submit: () => box.submit({ preventDefault() {} }) };
}
const deletes = (pg) => pg.log.filter((x) => x[0] === "api" && x[1] === "DELETE").map((x) => x[2]);

test("the submit deletes only the project this Start created, with its rev, for a CuliBox JSON refusal; the form goes back to its profile", async () => {
  const pg = submitPage({ spawnNeedsCopy: [MADE], fails: [JSON_REFUSAL] });
  await pg.submit();
  assert.deepStrictEqual(deletes(pg), ["/api/profiles/newproj1?rev=r9"]);
  assert.strictEqual(pg.store["agent-box:spawnTried"], undefined, "no tried record for a project that is gone");
  assert.strictEqual(pg.sel.value, "claude", "the form is back on the Template the Start began on");
  assert.deepStrictEqual(pg.sel.options.map((x) => x.value), ["claude"], "the deleted project's option is gone");
  assert.ok(!pg.box.profiles.some((x) => x.name === "newproj1"), "the list holds nothing of the try");
  assert.strictEqual(pg.box.cwd, "/home/u/code/newproj1", "the Folder is back on the repo, not the deleted project's copy (a retry must not start in place there)");
  assert.ok(pg.log.some((x) => x[0] === "cwd-changed"), "the check and the cards follow the folder");
  const del = pg.log.findIndex((x) => x[0] === "api" && x[1] === "DELETE");
  const err = pg.log.findIndex((x) => x[0] === "error" && x[1] === "Boxes are not available");
  assert.ok(del >= 0 && err > del, "the rollback runs before the error branch: " + JSON.stringify(pg.log));
});

test("the submit keeps the project when the start failed without a CuliBox JSON refusal (network, 502 page, abort): the session may exist", async () => {
  for (const fail of [() => new TypeError("Failed to fetch"), () => Object.assign(new Error("Bad Gateway"), { status: 502, body: null }),
    () => Object.assign(new Error("aborted"), { name: "AbortError" }), () => Object.assign(new Error("no answer"), { timedOut: true })]) {
    const pg = submitPage({ spawnNeedsCopy: [MADE], fails: [fail] });
    await pg.submit();
    assert.deepStrictEqual(deletes(pg), [], String(fail()));
    assert.strictEqual(pg.store["agent-box:spawnTried"], JSON.stringify({ agent: "newproj1" }), "New session opens on it next time");
    assert.strictEqual(pg.sel.value, "newproj1");
  }
});

test("the submit never deletes a project that existed before: used, converted, or one whose session was created", async () => {
  for (const got of [{ dir: "/home/u/box-clones/culilab-assets", profile: "culilab-assets" }, { dir: "/home/u/box-clones/claude" }, { dir: "/home/u/box-clones/claude-ops", profile: "claude-ops" }]) {
    const pg = submitPage({ spawnNeedsCopy: [got], fails: [JSON_REFUSAL] });
    await pg.submit();
    assert.deepStrictEqual(deletes(pg), [], JSON.stringify(got));
    assert.strictEqual(pg.store["agent-box:spawnTried"], undefined);
  }
  // The POST made the session, and something after it failed with a JSON-shaped error: its project stays (Restart needs it).
  const pg = submitPage({ spawnNeedsCopy: [MADE], fails: ["created"] });
  await pg.submit();
  assert.deepStrictEqual(deletes(pg), []);
});

test("the submit's needs_copy retry (the phone, a stale check) rolls back the project it made the same way", async () => {
  const needsCopy = () => Object.assign(new Error("a git repo boxes as a private copy"), { status: 400, code: "needs_copy", body: { error: "x", code: "needs_copy", repo: "/home/u/code/newproj1" } });
  for (const desktop of [true, false]) {
    const pg = submitPage({ card: false, desktop, spawnNeedsCopy: [MADE], fails: [needsCopy, JSON_REFUSAL] });
    await pg.submit();
    assert.deepStrictEqual(pg.log.filter((x) => x[0] === "start").map((x) => x[1]), ["claude", "newproj1"]);
    assert.deepStrictEqual(deletes(pg), ["/api/profiles/newproj1?rev=r9"], "desktop " + desktop);
    assert.strictEqual(pg.store["agent-box:spawnTried"], undefined);
  }
});

test("the submit keeps the project and its tried record when the delete itself fails", async () => {
  const pg = submitPage({ spawnNeedsCopy: [MADE], fails: [JSON_REFUSAL], deleteFails: true });
  await pg.submit();
  assert.deepStrictEqual(deletes(pg), ["/api/profiles/newproj1?rev=r9"]);
  assert.strictEqual(pg.store["agent-box:spawnTried"], JSON.stringify({ agent: "newproj1" }));
  assert.strictEqual(pg.sel.value, "newproj1", "still there: the form stays on it");
});

test("a second Start while the first one's project is being made is ignored (no second project)", async () => {
  let release;
  const pg = submitPage({ hold: () => new Promise((r) => { release = () => r(MADE); }) });
  const first = pg.submit();
  await new Promise((r) => setImmediate(r));
  await pg.submit();
  assert.strictEqual(pg.log.filter((x) => x[0] === "plan").length, 1, "one plan, one project");
  release();
  await first;
  assert.deepStrictEqual(pg.log.filter((x) => x[0] === "start").map((x) => x[1]), ["newproj1"]);
  // Backing out of the dialog: no start, and the Start button's gate is drawn again.
  const out = submitPage({ spawnNeedsCopy: [null] });
  await out.submit();
  assert.deepStrictEqual(out.log.filter((x) => x[0] === "start"), []);
  assert.strictEqual(out.box.spawnBusy, false);
  assert.strictEqual(out.log[out.log.length - 1][0], "gate");
});

// --- R28 (Task 14): a phone Start on a repo that has one project uses it; it never makes <repo>-2 -------------------------------------
// The real submit path at phone width: app.js's submit handler, spawnNeedsCopy and spawnCopyPossible; tierpick.js's spawnWhere (the
// seg), tierConvertNow, tierStartLine and tierStartLineShown; copydialog.js's copyDialogRun and cdStartPlan; spawnpreview.js's pfKind.
// The start line is painted by tierStartLine from the workspace check, as the phone paints it under its seg. The server is a stub: a
// start of the Template on the git folder is refused needs_copy with api.go's body, the next start is made.
function phoneStartPage(o) {
  const repo = "/home/u/code/culilab-assets";
  const assets = { name: "culilab-assets", editable: true, clone_of: repo, default_cwd: "/home/u/box-clones/culilab-assets" };
  const needsCopy = () => Object.assign(new Error("a git repo boxes as a private copy"), {
    status: 400, code: "needs_copy",
    body: { error: "a git repo boxes as a private copy", code: "needs_copy", repo, suggested: "/home/u/box-clones/claude", worktree: false, inside: false, lfs: false, git_home: false },
  });
  const pg = submitPage({ desktop: false, card: false, fails: [needsCopy] });
  const { Node: FNode, Text: FText } = require("./fakedom.js");
  const doc = { createElement: (t) => new FNode(t, doc), createTextNode: (x) => new FText(x) };
  const line = new FNode("div", doc);
  line.hidden = true;
  const seg = new FNode("div", doc);
  seg.dataset.value = "box";
  const asks = [];
  const reqs = [];
  const box = pg.box;
  const $ = box.$;
  const spawnSession = box.spawnSession;
  Object.assign(box, {
    document: doc, cwd: repo, cloneUnavailable: "", awscEntries: [], spawnWsCheck: { git_repo: repo, git_worktree: false, git_inside: false, git_home: false, suggested: "/home/u/box-clones/claude" },
    profiles: [{ name: "claude", source: "builtin", editable: false, bin: "claude" }, assets],
    window: { HOME_DIR: "/home/u", shellProfile: "" },
    $: (id) => (id === "tp-start-line" ? line : id === "runtime-seg" ? seg : id === "tierpick" ? { dataset: { value: "box" } } : $(id)),
    segValue: (el) => (el && el.dataset && el.dataset.value) || "",
    renderSpawnReach() {}, syncSpawnPreview() {}, tierPick() {}, setSegValue() {}, tierSegChanged() {},
    spawnSession: (req, opts) => { reqs.push(JSON.parse(JSON.stringify(req))); return spawnSession(req, opts); },
  });
  const ctx = vm.createContext(box);
  // spawnpreview.js for pfKind (cdStartPlan reads it); the page's stand-ins above are put back over what it defines (spawnHotkeyAction...).
  const stubs = Object.assign({}, box);
  new vm.Script(read("spawnpreview.js"), { filename: "spawnpreview.js" }).runInContext(ctx);
  Object.assign(box, stubs);
  const tp = read("tierpick.js");
  const real = ["spawnWhere", "tierConvertNow", "spawnCwdFor"].map((n) => fnSource(tp, n))
    .concat(["spawnNeedsCopy", "spawnCopyPossible"].map((n) => fnSource(read("app.js"), n))).join("\n");
  new vm.Script(real + "\ncopyDialogAsk = async (r, a) => { asked(a); return answer(a); };", { filename: "phone start" }).runInContext(ctx);
  box.asked = (a) => asks.push(a);
  box.answer = o && o.answer ? o.answer : () => ({ outcome: "cancel", dir: "", ack: false });
  if (!o || o.line !== false) vm.runInContext("tierStartLine()", ctx);
  return Object.assign(pg, { line, asks, reqs });
}

test("R28: a phone Start on a repo with one project uses that project quietly (the line said so): no new project, no dialog", async () => {
  const pg = phoneStartPage();
  assert.strictEqual(pg.line.hidden, false, "the phone paints the start line under its seg");
  assert.strictEqual(pg.line.textContent, "Starting uses the project culilab-assets (its private copy).");
  await pg.submit();
  assert.strictEqual(pg.asks.length, 0, "no dialog");
  assert.deepStrictEqual(pg.reqs.map((r) => r.agent), ["claude", "culilab-assets"], "refused in place, then the project's own copy");
  // R29: the retry carries the options the form shows for that project (getOptions; the stub page has none).
  assert.deepStrictEqual(pg.reqs[1], { agent: "culilab-assets", cwd: "/home/u/box-clones/culilab-assets", runtime: "box", clone: true, options: {} });
  assert.deepStrictEqual(pg.log.filter((x) => x[0] === "api"), [], "nothing saved: no POST /api/profiles, no culilab-assets-2");
  assert.ok(!pg.box.profiles.some((p) => p.name === "culilab-assets-2"));
  assert.ok(pg.log.some((x) => x[0] === "closed"), "the session started");
});

test("R28: with no line on screen (no check yet, a stale list) the phone asks, and its chooser offers Use culilab-assets, not only a new project", async () => {
  const pg = phoneStartPage({ line: false });
  assert.strictEqual(pg.line.hidden, true);
  await pg.submit();
  assert.strictEqual(pg.asks.length, 1);
  assert.strictEqual(pg.asks[0].useOk, true, "the Use button, as on the desktop");
  assert.deepStrictEqual(Array.from(pg.asks[0].repoProfiles), ["culilab-assets"]);
  assert.deepStrictEqual(pg.log.filter((x) => x[0] === "api"), [], "backing out saves nothing");
  // Use culilab-assets: the form takes the project and nothing is made; the next Start runs it.
  const use = phoneStartPage({ line: false, answer: () => ({ outcome: "use", dir: "", ack: false, profile: "culilab-assets" }) });
  await use.submit();
  assert.deepStrictEqual(use.log.filter((x) => x[0] === "adopt").map((x) => x[1]), ["culilab-assets"]);
  assert.deepStrictEqual(use.log.filter((x) => x[0] === "api"), []);
  assert.deepStrictEqual(use.reqs.map((r) => r.agent), ["claude"], "the refused start only; the user presses Start again");
});

// #424: the box VM line's Share link keeps the New session form (draft + close) first; Restart passes no such step.
test("spawnNeedsCopy hands copyDialogRun the share step (draft, then close New session); restartNeedsCopy hands none", () => {
  const app = read("app.js");
  const spawn = app.slice(app.indexOf("async function spawnNeedsCopy"), app.indexOf("// spawnUndoMade"));
  assert.match(spawn, /beforeShare: \(\) => \{ spawnShareDraftSave\(\); closeDialog\("spawn-modal"\); \}/);
  const restart = app.slice(app.indexOf("async function restartNeedsCopy"), app.indexOf("async function restartNeedsCopy") + 600);
  assert.doesNotMatch(restart, /beforeShare/);
});

// --- #425: a folder that cannot be copied offers a folder that can ------------------------------------------------------------------
test("copyDialogRun: the dialog's main and choose answers come back as {folder} and {choose}, with nothing saved; folderOk is passed on", async () => {
  const asked = [];
  for (const [ans, want] of [[{ outcome: "main", dir: "/home/u/repo" }, { folder: "/home/u/repo" }], [{ outcome: "choose", dir: "" }, { choose: true }]]) {
    const t = world({});
    t.box.record = (a) => { asked.push(a); return ans; };
    t.run("copyDialogAsk = async (r, a) => record(a);");
    const wt = { ...refusal, repo: "/home/u/repo-wt", worktree: true, main_repo: "/home/u/repo" };
    const r = await t.run("copyDialogRun(" + JSON.stringify(wt) + ", " + JSON.stringify(Object.assign({ folderOk: true }, o)) + ")");
    assert.strictEqual(JSON.stringify(r), JSON.stringify(want));
    assert.strictEqual(t.calls.length, 0, "no read, no POST");
  }
  assert.ok(asked.every((a) => a.folderOk === true));
  const t = world({});
  t.box.record = (a) => { asked.push(a); return { outcome: "cancel", dir: "", ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify(o) + ")");
  assert.strictEqual(asked[asked.length - 1].folderOk, false, "Restart passes none");
});

test("spawnNeedsCopy: Use the main repo fills the New session folder as the picker does and re-reads the check; Choose another folder opens the picker; both end the try", async () => {
  const mk = (answer) => {
    const log = [];
    const box = {
      $: (id) => (id === "agent" ? { value: "claude" } : id === "spawn-ws-input" ? { focus: () => log.push("focus") } : null),
      window: { HOME_DIR: "/home/u" }, spawnWsPicker: { open: () => log.push("open") },
      currentProfile: () => ({ name: "claude" }), tierHostState: () => ({ ok: true }), tierStartLineShown: () => "",
      drawerDesktop: () => true, tierSamePath: (a, b) => a === b, getCwd: () => "/home/u/repo-wt",
      setSpawnCwd: (p, s) => log.push("cwd:" + p + ":" + s), onSpawnCwdChanged: () => log.push("changed"), syncSpawnPreview: () => log.push("preview"),
      copyDialogRun: async (ref, opts) => { log.push("folderOk:" + opts.folderOk); return answer; },
      spawnShareDraftSave() {}, closeDialog() {},
    };
    const ctx = vm.createContext(box);
    vm.runInContext(["spawnOpenFolderPicker", "spawnNeedsCopy"].map((n) => fnSource(read("app.js"), n)).join("\n"), ctx);
    return { log, go: () => vm.runInContext("spawnNeedsCopy(" + JSON.stringify({ repo: "/home/u/repo-wt" }) + ")", ctx) };
  };
  const main = mk({ folder: "/home/u/repo" });
  assert.strictEqual(await main.go(), null);
  assert.deepStrictEqual(main.log, ["folderOk:true", "cwd:/home/u/repo:", "changed", "preview"]);
  const choose = mk({ choose: true });
  assert.strictEqual(await choose.go(), null);
  assert.deepStrictEqual(choose.log, ["folderOk:true", "focus", "open"]);
});
