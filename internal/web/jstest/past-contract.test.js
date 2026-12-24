"use strict";
// The Past sessions page and New session on what the server really answers and takes. testdata/past-sessions.json is written by
// TestPastSessionsGolden from the endpoints; testdata/past-resume.json is what TestPastResumeAsks posts to them. Every field the page
// reads must be in the first, every field of it must be read, and what the page sends must be the second.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { psPage } = require("./pspage.js");
const { spawnPage } = require("./spawnpage.js");

const data = (f) => JSON.parse(fs.readFileSync(path.join(__dirname, "..", "testdata", f), "utf8"));
const GOLD = data("past-sessions.json");
const SENT = data("past-resume.json");
const NOW = Date.parse("2026-12-20T12:00:00Z");

// watch: v, noting in `read` each field that is asked for, under the kind of thing it is asked of.
const KIND = { "list.rows.*": "row", "item.form": "form", "picked": "item", "picked.form": "form" };
function watch(v, at, read) {
  if (v === null || typeof v !== "object") return v;
  const kind = KIND[at] || at;
  return new Proxy(v, { get(o, k) {
    if (typeof k === "symbol" || Array.isArray(o) && !/^\d+$/.test(k)) return Reflect.get(o, k);
    if (!Array.isArray(o) && k !== "then" && k !== "toJSON") (read[kind] = read[kind] || new Set()).add(k); // await and JSON ask for those
    return watch(o[k], at + "." + (Array.isArray(o) ? "*" : k), read);
  } });
}
const fields = (...objs) => [...new Set(objs.flatMap((o) => Object.keys(o)))].sort();

const enumOpt = (key, label, choices, value) => ({ key, label, type: "enum", choices, value });
const P = (name, more) => Object.assign({ name, editable: true, bin: "claude", claude: true, accepts_prompt: true, runtime: "box", default_cwd: "/home/user/" + name, replyable: false,
  options: [enumOpt("model", "Model", ["opus", "sonnet"], "opus"), enumOpt("permission_mode", "Permission mode", ["manual", "plan"], "manual")] }, more);

async function pageOn(read, item) {
  const t = psPage({ now: NOW, api: () => ({}) });
  t.box.api = async (url, op) => {
    if (op && op.method === "POST") { t.box.posts.push([url, JSON.parse(op.body)]); return { id: "web-9", name: "web" }; }
    return url.startsWith("/api/past-sessions/item?") ? watch(GOLD[item], item, read) : watch(GOLD.list, "list", read);
  };
  t.box.openSpawnDialog = async (...a) => { t.box.dialogs.push(a); };
  await t.open();
  return t;
}

test("each row, the open row and the form read only what the server sends, and all of it; the form sends what the server takes", async () => {
  const read = {}, bodies = {};
  for (const [name, item, id] of [["locked", "item", "aaaa-1"], ["picked", "picked", "aaaa-2"]]) {
    const t = await pageOn(read, item);
    t.fold("Chat " + id).click();
    await t.settle();
    t.act("Chat " + id).click();
    await t.settle();
    assert.strictEqual(t.box.dialogs.length, 1, name);
    const [agent, prefill] = t.box.dialogs[0];
    const s = spawnPage({ meta: { replies_enabled: true, own_logins: ["github"] }, accounts: [{ name: "default", default: true, login_state: "logged_in" }, { name: "work", login_state: "token" }],
      profiles: [P("web"), P("ops", { runtime: "host", host_drops: ["context paths"], host_guardrail: ["GitHub binding"], github_owners: ["me"] })] });
    s.run('repliesEnabled = true; ownLogins = ["github"]'); // what /api/meta set at page load
    await s.open(agent, { resume: prefill.resume });
    if (name === "picked") {
      assert.strictEqual(s.el("agent").value, "", "no project is assumed");
      s.el("agent").value = "ops";
      s.el("agent").dispatchEvent({ type: "change" });
      await s.settle();
    } else {
      assert.deepStrictEqual([s.el("agent").value, s.run("getCwd()"), s.el("spawn-account").value, s.run("JSON.stringify(spawnWhere())"), s.el("spawn-replyable").checked],
        ["web", "/home/user/web/api", "work", '{"runtime":"box","clone":true}', true]);
    }
    await s.submit();
    assert.strictEqual(s.posts().length, 1, name + ": " + s.err());
    assert.strictEqual(s.posts()[0][0], "/api/past-sessions/resume");
    bodies[name] = s.posts()[0][1];
  }
  // One click, on the row that needs no look.
  const t = await pageOn({}, "item");
  t.act("Chat aaaa-3").click();
  await t.settle();
  bodies.click = Object.assign(t.box.posts[0][1], { id: "aaaa-1" }); // its own row is another one
  assert.deepStrictEqual(bodies, SENT);

  // What is read is sent, and what is sent is read. The open row takes the rest of itself from the list.
  const unread = (kind, ...objs) => fields(...objs).filter((k) => !read[kind].has(k));
  const absent = (kind, ...objs) => [...read[kind]].filter((k) => !fields(...objs).includes(k));
  assert.deepStrictEqual([absent("list", GOLD.list), absent("row", ...GOLD.list.rows), absent("item", GOLD.item), absent("form", GOLD.item.form)], [[], [], [], []]);
  assert.deepStrictEqual([unread("list", GOLD.list), unread("row", ...GOLD.list.rows)], [[], []]);
  assert.deepStrictEqual(unread("item", GOLD.item), fields(...GOLD.list.rows).filter((k) => k in GOLD.item));
  assert.deepStrictEqual(unread("form", GOLD.item.form), ["reason"], "said by the row already");
});
