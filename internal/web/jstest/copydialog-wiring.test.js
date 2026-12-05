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
  }, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  new vm.Script(read("tierpick.js"), { filename: "tierpick.js" }).runInContext(ctx); // loads before copydialog.js: tierLeaves (#387)
  new vm.Script(read("copydialog.js"), { filename: "copydialog.js" }).runInContext(ctx);
  return { box, ctx, calls, run: (code) => new vm.Script(code).runInContext(ctx) };
}
const refusal = { repo: "/home/u/repo", suggested: "/home/u/box-clones/claude", worktree: false, inside: false, lfs: false, git_home: false };
const o = { profileName: "claude", profile: { name: "claude" }, home: "/home/u", hostOk: true };

test("copyDialogRun: a confirmed dialog saves the profile as a copy (clone_of, default_cwd, rev, schema) and refreshes the list", async () => {
  const t = world({});
  t.run("copyDialogAsk = async () => ({ outcome: 'confirm', dir: '/home/u/box-clones/claude', ack: false });");
  const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify(o) + ")");
  assert.strictEqual(r.dir, "/home/u/box-clones/claude");
  const put = t.calls.find((c) => c[1] === "PUT");
  assert.deepStrictEqual(put[2], { name: "claude", bin: "claude", clone_of: "/home/u/repo", default_cwd: "/home/u/box-clones/claude", rev: "r1", schema: "s1" });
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
  assert.strictEqual(asks[1].note, "Could not make this profile a private copy: a copy must be under your home");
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
  assert.match(app, /if \(tierConvertNow\(\)\) \{\s*const refusal = await spawnCopyRefusal\(\);\s*if \(!refusal\) return;\s*copied = await spawnNeedsCopy\(refusal\);/);
  // The card path asks the server for this profile (its suggested folder and home verdict), and the retry asks outside the busy state.
  assert.match(app, /"\/api\/workspace\/check\?path=" \+ encodeURIComponent\(getCwd\(\)\) \+ "&profile=" \+ encodeURIComponent\(\$\("agent"\)\.value\)/);
  assert.match(app, /asked = true;\s*spawnIdle\(\);\s*const made = await spawnNeedsCopy\(e\.body\);\s*if \(!made\) break;\s*(?:if \(made\.profile\) madeProfile = made\.profile;\s*)?spawnBusyAgain\(\);/);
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
  const t = world({ profiles: [{ name: "claude", source: "config", editable: false }, { name: "x", default_cwd: "/home/u/box-clones/claude-repo" }] });
  const asked = [];
  t.box.record = (a) => { asked.push(a); return { outcome: "confirm", dir: a.newDir, ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  const cfg = { profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u", hostOk: true };
  const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify(cfg) + ")");
  assert.strictEqual(asked[0].newName, "claude-repo");
  assert.strictEqual(asked[0].newDir, "/home/u/box-clones/claude-repo-2", "x already holds that folder");
  assert.strictEqual(JSON.stringify(r), JSON.stringify({ dir: "/home/u/box-clones/claude-repo-2", profile: "claude-repo" }));
  assert.strictEqual(t.calls[0][0], "/api/profiles/claude", "the source is read first");
  const post = t.calls.find((c) => c[1] === "POST");
  assert.strictEqual(post[0], "/api/profiles");
  assert.deepStrictEqual([post[2].name, post[2].runtime, post[2].clone_of, post[2].default_cwd, post[2].schema, "rev" in post[2]],
    ["claude-repo", "box", "/home/u/repo", "/home/u/box-clones/claude-repo-2", "s1", false]);
  assert.ok(!t.calls.some((c) => c[1] === "PUT"), "the source is never written");
  assert.strictEqual(t.calls[t.calls.length - 1], "refresh");
});

test("copyDialogRun: another profile's ~ folder equal to the default copy folder moves the offer to -2", async () => {
  const t = world({ profiles: [{ name: "claude", source: "config", editable: false }, { name: "x", default_cwd: "~/box-clones/claude-repo" }] });
  const asked = [];
  t.box.record = (a) => { asked.push(a); return { outcome: "cancel", dir: "", ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify({ profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u" }) + ")");
  assert.strictEqual(asked[0].newDir, "/home/u/box-clones/claude-repo-2");
});

test("copyDialogRun: the dialog is told which profiles already copy this repo, and a plain profile is still converted in place", async () => {
  const t = world({ profiles: [{ name: "claude", source: "config", editable: false }, { name: "a", clone_of: "/home/u/repo/" }, { name: "b", clone_of: "~/repo" }, { name: "c", clone_of: "/home/u/other" }] });
  const asked = [];
  t.box.record = (a) => { asked.push(a); return { outcome: "cancel", dir: "", ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify({ profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u" }) + ")");
  assert.deepStrictEqual(Array.from(asked[0].repoProfiles), ["a", "b"]);
  // an editable profile is changed as before: a PUT, no POST, no profile in the answer
  const u = world({ profiles: [{ name: "claude" }] });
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
  t.box.refreshProfilesQuiet = async () => { t.box.profiles = [{ name: "claude", source: "config", editable: false }, { name: "claude-repo" }]; };
  const asked = [];
  t.box.record = (a) => { asked.push(a); return { outcome: "confirm", dir: a.newDir, ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify({ profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u" }) + ")");
  assert.deepStrictEqual(asked.map((a) => a.newName), ["claude-repo", "claude-repo-2"]);
  assert.match(asked[1].note, /already exists/);
  assert.strictEqual(asked[1].newDir, "/home/u/box-clones/claude-repo-2");
  assert.strictEqual(asked[1].dir, "", "the folder the dialog offered is not kept: the next one offers the new name's");
  assert.strictEqual(r.profile, "claude-repo-2");
  assert.strictEqual(r.dir, "/home/u/box-clones/claude-repo-2");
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
  assert.strictEqual(posts[1].name, "claude-repo");
  assert.strictEqual(r.profile, "claude-repo");
  assert.strictEqual(r.dir, "/c/d");
});

test("copyDialogRun: another failure of the create comes back with 'Could not make the new profile: ', and a back-out ends it", async () => {
  const t = world({
    profiles: [{ name: "claude", source: "config", editable: false }],
    api: async (p, op) => { if (op && op.method === "POST") throw Object.assign(new Error("a copy must be under your home"), { status: 400 }); return { name: "claude", rev: "r1" }; },
  });
  const asks = [];
  t.box.record = (a) => { asks.push(a); return asks.length === 1 ? { outcome: "confirm", dir: "/etc/x", ack: false } : { outcome: "cancel", dir: "", ack: false }; };
  t.run("copyDialogAsk = async (r, a) => record(a);");
  const r = await t.run("copyDialogRun(" + JSON.stringify(refusal) + ", " + JSON.stringify({ profileName: "claude", profile: { name: "claude", editable: false, source: "config" }, home: "/home/u" }) + ")");
  assert.strictEqual(r, null);
  assert.strictEqual(asks[1].note, "Could not make the new profile: a copy must be under your home");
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
  assert.strictEqual(asks[1].note, "Could not make the new profile: " + sentence);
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
  assert.match(app, /if \(r\.profile\) spawnAdoptProfile\(r\.profile\);/);
  assert.match(app, /if \(copied\) \{\s*Object\.assign\(req, \{ runtime: "box", clone: true, cwd: copied\.dir \}, copied\.profile \? \{ agent: copied\.profile \} : \{\}\);/);
  // #375/#414: the copy makes it a Box clone, which has no machine login to take, so a Change pick (even []) is not sent with it.
  assert.match(app, /if \(copied\) \{\s*Object\.assign\(req, [^\n]*\n\s*delete req\.host_own_login;/);
  assert.match(app, /toSend = Object\.assign\(\{\}, req, \{ runtime: "box", clone: true, cwd: made\.dir \}, made\.profile \? \{ agent: made\.profile \} : \{\}\);/);
  assert.match(app, /agent: r\.profile \|\| s\.agent/);
  assert.match(app, /profile: profiles\.find\(\(x\) => x\.name === \(r\.profile \|\| s\.agent\)\) \|\| prof/);
});

test("the CLONE-MODE doc says the dialog makes a new profile and leaves the original unchanged", () => {
  const doc = fs.readFileSync(path.join(__dirname, "..", "..", "..", "docs", "CLONE-MODE.md"), "utf8");
  assert.match(doc, /makes a new profile instead, named `<profile>-<repo folder>`/);
  assert.match(doc, /It leaves the original unchanged and starts the new one/);
  assert.doesNotMatch(doc, /It names the profile it changes|also for a profile whose copy is of another repo|Use a separate profile/);
});

test("Use <profile> leaves the form as picking that profile would, and the workspace where a made profile leaves it", async () => {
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
      copyDialogRun: async () => answer,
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
    const made = await run({ dir: "/home/u/box-clones/claude-repo", profile: "claude-repo" }, start);
    assert.strictEqual(used.form.cwd, made.form.cwd, "the workspace is the same for Use and for a made profile (" + start + ")");
    assert.strictEqual(used.form.cwd, repo);
    assert.strictEqual(made.sel.events, undefined, "the made-profile path stays without a change event");
  }
});

test("spawnNeedsCopy asks for Use buttons on the desktop only and adopts the profile without starting; Restart asks for none", () => {
  const app = read("app.js");
  assert.match(fnSource(app, "spawnNeedsCopy"), /hostOk: tierHostState\(prof\)\.ok, useOk: drawerDesktop\(\)/);
  assert.match(fnSource(app, "spawnNeedsCopy"), /if \(r\.use\) \{\s*(?:\/\/[^\n]*\s*)*spawnAdoptProfile\(r\.use, true\);/);
  assert.doesNotMatch(fnSource(app, "restartNeedsCopy"), /useOk/);
});
