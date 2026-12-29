"use strict";
// The picker of skills in the Turn on dialog (a setting of type skills): appsskills.js's model, and the dialog with the real appsmodel.js,
// appsskills.js, appsenable.js, appsgithub.js and pfv-appsenable.js in a vm context with NO require, as the browser runs them. The list is
// GET …/apps/{app}/skills (internal/web/apps_skills.go); each list stays open until the test answers it.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { EvNode, Text } = require("./fakedom.js");

const S = require("../static/appsskills.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const tick = async (n) => { for (let i = 0; i < (n || 4); i++) await new Promise((r) => setImmediate(r)); };
// The model's answers, as plain values: a vm context's arrays are not this one's.
const plain = (v) => JSON.parse(JSON.stringify(v));

const skill = (name, runs, whose, place) => ({ name, runs, whose: whose || "project", place: place || "" });
const listOf = (skills, notRead, picked) => {
  const l = S.appsSkillsNew(picked || []);
  S.appsSkillsTake(l, { skills, not_read: notRead || [] });
  return l;
};
const names = (v) => v.rows.map((r) => r.name);
const many = (n) => Array.from({ length: n }, (_, i) => skill("skill-" + String(i + 1).padStart(2, "0"), n - i));

test("the rows are by runs, most first, then by name", () => {
  const v = S.appsSkillsView(listOf([skill("b", 2), skill("z", 9), skill("a", 2), skill("m", 30)]), []);
  assert.deepStrictEqual(names(v), ["m", "z", "a", "b"]);
  assert.deepStrictEqual(v.rows.map((r) => r.runs), ["30 runs", "9 runs", "2 runs", "2 runs"]);
  assert.strictEqual(S.appsSkillsView(listOf([skill("a", 1)]), []).rows[0].runs, "1 run");
});

test("whose a skill is, in words", () => {
  assert.strictEqual(S.appsSkillsWhose("project", ""), "yours, this project");
  assert.strictEqual(S.appsSkillsWhose("person", ""), "yours, all projects");
  assert.strictEqual(S.appsSkillsWhose("linked", "kit/far"), "linked from kit/far");
  assert.strictEqual(S.appsSkillsWhose("linked", ""), "linked from somewhere else");
  assert.strictEqual(S.appsSkillsWhose("library", ""), "Library copy");
  assert.strictEqual(S.appsSkillsWhose("plugin", ""), "plugin: suggestions become rules for this project");
  assert.strictEqual(S.appsSkillsWhose("missing", ""), "its file was not found");
  assert.strictEqual(S.appsSkillsWhose("something new", "x"), "");
  assert.strictEqual(S.appsSkillsWhose("constructor", ""), "", "a name every object has is not a kind");
});

test("a picked skill that no longer runs stays in the list with 0 runs, also once unticked", () => {
  const l = listOf([skill("here", 4)], [], ["gone", "here"]);
  let v = S.appsSkillsView(l, ["gone", "here"]);
  assert.deepStrictEqual(names(v), ["here", "gone"]);
  assert.deepStrictEqual(v.rows.map((r) => [r.runs, r.checked, r.whose]), [["4 runs", true, "yours, this project"], ["0 runs", true, ""]]);
  v = S.appsSkillsView(l, S.appsSkillsTick(l, ["gone", "here"], "gone", false));
  assert.deepStrictEqual(names(v), ["here", "gone"], "an unticked row does not leave under the pointer");
  assert.strictEqual(v.rows[1].checked, false);
});

test("while the list is read, and after it failed, the picks are shown as they are, with no count of runs", () => {
  const l = S.appsSkillsNew(["one", "two"]);
  let v = S.appsSkillsView(l, ["one", "two"]);
  assert.strictEqual(v.reading, "Reading your past runs…");
  assert.deepStrictEqual(v.rows.map((r) => [r.name, r.checked, r.runs]), [["one", true, ""], ["two", true, ""]]);
  assert.strictEqual(v.line, "", "nothing is known of their runs: no count of looks");
  S.appsSkillsFail(l, "Your past runs could not be read.");
  v = S.appsSkillsView(l, ["one", "two"]);
  assert.strictEqual(v.reading, "");
  assert.strictEqual(v.err, "Your past runs could not be read.");
  assert.deepStrictEqual(v.rows.map((r) => [r.name, r.checked]), [["one", true], ["two", true]]);
  S.appsSkillsAgain(l);
  v = S.appsSkillsView(l, ["one", "two"]);
  assert.strictEqual(v.reading, "Reading your past runs…");
  assert.strictEqual(v.err, "");
});

test("a filter field when there are more than 12 rows; it hides rows and unticks none", () => {
  assert.strictEqual(S.appsSkillsView(listOf(many(12)), []).filterable, false);
  const l = listOf(many(13));
  assert.strictEqual(S.appsSkillsView(l, []).filterable, true);
  l.filter = " SKILL-1 ";
  const v = S.appsSkillsView(l, ["skill-02"]);
  assert.deepStrictEqual(v.rows.filter((r) => !r.hidden).map((r) => r.name), ["skill-10", "skill-11", "skill-12", "skill-13"]);
  assert.strictEqual(v.rows.find((r) => r.name === "skill-02").checked, true);
  assert.strictEqual(v.noMatch, "");
  l.filter = "nothing like it";
  assert.strictEqual(S.appsSkillsView(l, []).noMatch, "No skill matches");
});

// A skill is looked at at most once in 7 days (4 times a month) and after 5 new runs.
test("looks a month: the runs of each picked skill over 5, at most 4 each, rounded up once", () => {
  const rows = [skill("a", 33), skill("b", 10), skill("c", 3), skill("d", 4), skill("e", 0)];
  const looks = (...p) => S.appsSkillsLooks(rows, p);
  assert.strictEqual(looks("a"), 4, "33 runs: not more than 4");
  assert.strictEqual(looks("b"), 2);
  assert.strictEqual(looks("c"), 1, "3 runs are under one look, and rounded up");
  assert.strictEqual(looks("c", "d"), 2, "7 runs together: rounded once, not for each skill");
  assert.strictEqual(looks("a", "b"), 6);
  assert.strictEqual(looks("e", "nowhere"), 0);
});

test("the line under the list, also over 30 looks, and with nothing picked", () => {
  const rows = many(9).map((s) => Object.assign(s, { runs: 100 }));
  const l = listOf(rows);
  const line = (n) => S.appsSkillsView(l, rows.slice(0, n).map((s) => s.name)).line;
  assert.strictEqual(line(2), "About 8 looks a month; one skill a day");
  assert.strictEqual(line(8), "About 32 looks a month; one skill a day (more than there are days, so some wait longer)");
  assert.strictEqual(S.appsSkillsView(listOf([skill("a", 5)]), ["a"]).line, "About 1 look a month; one skill a day");
  const thirty = listOf(many(8).map((s, i) => Object.assign(s, { runs: i === 7 ? 10 : 20 })));
  assert.strictEqual(S.appsSkillsView(thirty, many(8).map((s) => s.name)).line, "About 30 looks a month; one skill a day", "30 is not over 30");
  const none = S.appsSkillsView(l, []);
  assert.strictEqual(none.line, "Pick at least one skill");
  assert.strictEqual(none.none, true);
});

test("nothing ran: the list says so; rows that are not skills are left out", () => {
  assert.strictEqual(S.appsSkillsView(listOf([]), []).empty, "No skill ran in this project in the last 30 days");
  const v = S.appsSkillsView(listOf([null, { name: 3 }, { name: "" }, skill("a", 1), skill("a", 9)], ["x", 4, null]), []);
  assert.deepStrictEqual(names(v), ["a"]);
  assert.deepStrictEqual(v.notRead, ["x"]);
  assert.deepStrictEqual(S.appsSkillsPicked("a,b"), []);
  assert.deepStrictEqual(S.appsSkillsPicked(["a", 3, "", "b"]), ["a", "b"]);
});

// --- the dialog ---------------------------------------------------------------------------------------------------------------------------

const SCRIPTS = ["appsmodel.js", "appsskills.js", "appsenable.js", "appsgithub.js", "pfv-appsenable.js"];
const param = (over) => Object.assign({ name: "watched", type: "skills", optional: false, label: "Skills to watch" }, over);
const reply = (over) => Object.assign({
  app: "skill-watch", needs_hash: "h1", summary: "Writes nothing", sources: [], picks: [], unmet: [], actions: [], params: [param()], sso_connections: [], enabled: false,
}, over);

function page() {
  const dom = { activeElement: null, hidden: false };
  const mk = (tag) => new EvNode(tag, dom);
  const dlg = mk("dialog");
  dlg.open = false;
  dlg.showModal = () => { dlg.open = true; };
  dlg.close = () => { if (!dlg.open) return; dlg.open = false; dlg.dispatchEvent({ type: "close" }); };
  const els = { "app-enable-modal": dlg, "appen-title": mk("span"), "appen-body": mk("div"), "appen-go": mk("button"), "appen-x": mk("button"), "appen-cancel": mk("button") };
  dom.getElementById = (id) => els[id] || null;
  dom.createElement = mk;
  dom.createTextNode = (t) => new Text(String(t));
  const box = {
    document: dom, Promise, JSON, Date, Math, Array, Object, Set, Map, String, Number, isFinite, console,
    hooks: {}, previews: [], lists: [], posts: [], profiles: [], awscEntries: [], pfappCatalog: null,
    api: (p, opt) => {
      if (/\/preview$/.test(p)) return new Promise((res, rej) => box.previews.push({ res, rej }));
      if (/\/skills$/.test(p)) return new Promise((res, rej) => box.lists.push({ path: p, opt, res, rej }));
      if (/\/(enable|reconfirm)$/.test(p)) { box.posts.push({ path: p, body: JSON.parse(opt.body) }); return Promise.resolve({ app: {} }); }
      return Promise.reject(new Error("unexpected " + p));
    },
    pfappRegisterHook: (name, fn) => { box.hooks[name] = fn; },
    pfappAgain: () => {}, pfappLate: () => {},
  };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of SCRIPTS) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { box, els, dlg, dom };
}

const body = (t) => t.els["appen-body"];
const go = (t) => t.els["appen-go"];
const texts = (t, cls) => body(t).all("." + cls, []).map((n) => n.textContent);
const inputs = (t) => body(t).all("input", []);
const boxOf = (t, name) => inputs(t).find((n) => n.dataset.k === "skill:" + name);
const flip = async (t, name, on) => { const c = boxOf(t, name); c.checked = on; c.onchange(); await tick(); };
const turnOn = async (t, r) => { t.box.hooks.enable("proj", "skill-watch"); await tick(); t.box.previews[t.box.previews.length - 1].res(r || reply()); await tick(); };
const answer = async (t, i, r) => { t.box.lists[i].res(r); await tick(); };
const press = async (t) => { await go(t).onclick(); await tick(); };
const THREE = { skills: [skill("tidy", 3, "person"), skill("ship", 33, "project"), skill("kit:review", 12, "plugin")], not_read: [] };

test("the dialog asks for the list once it knows the app picks skills, and says that it reads", async () => {
  const t = page();
  await turnOn(t);
  assert.strictEqual(t.box.lists.length, 1);
  assert.strictEqual(t.box.lists[0].path, "/api/projects/proj/apps/skill-watch/skills");
  assert.strictEqual(t.box.lists[0].opt.credentials, "same-origin");
  assert.deepStrictEqual(texts(t, "appsk-reading"), ["Reading your past runs…"]);
  assert.strictEqual(inputs(t).filter((n) => n.type === "text").length, 0, "no text box for a list");
  assert.strictEqual(go(t).disabled, true, "nothing is picked");
  const none = page();
  await turnOn(none, reply({ params: [] }));
  assert.strictEqual(none.box.lists.length, 0, "an app without the setting asks for no list");
});

test("the list: a real checkbox in a label for each skill, nothing picked, and the confirm off with why", async () => {
  const t = page();
  await turnOn(t);
  await answer(t, 0, THREE);
  assert.deepStrictEqual(texts(t, "appsk-name"), ["ship", "kit:review", "tidy"]);
  assert.deepStrictEqual(texts(t, "appsk-runs"), ["33 runs", "12 runs", "3 runs"]);
  assert.deepStrictEqual(texts(t, "appsk-whose"), ["yours, this project", "plugin: suggestions become rules for this project", "yours, all projects"]);
  const rows = body(t).all("label.appsk-row", []);
  assert.strictEqual(rows.length, 3);
  for (const row of rows) assert.strictEqual(row.all("input", [])[0].type, "checkbox");
  assert.ok(inputs(t).every((n) => n.checked === false));
  assert.deepStrictEqual(texts(t, "appsk-line"), ["Pick at least one skill"]);
  assert.strictEqual(go(t).disabled, true);
  assert.strictEqual(go(t).getAttribute("title"), "Pick at least one skill");
  assert.deepStrictEqual(texts(t, "appen-why"), [], "said once, under the list");
  await press(t);
  assert.deepStrictEqual(t.box.posts, []);
});

test("ticking: the looks, the confirm, and the posted list; unticking all turns it off again, so no empty list is sent", async () => {
  const t = page();
  await turnOn(t);
  await answer(t, 0, THREE);
  await flip(t, "ship", true);
  assert.deepStrictEqual(texts(t, "appsk-line"), ["About 4 looks a month; one skill a day"]);
  assert.strictEqual(go(t).disabled, false);
  await flip(t, "tidy", true);
  await flip(t, "ship", false);
  await flip(t, "tidy", false);
  assert.strictEqual(go(t).disabled, true);
  await flip(t, "tidy", true);
  await flip(t, "ship", true);
  assert.strictEqual(t.box.previews.length, 1, "a setting is not part of the preview: ticking asks nothing");
  await press(t);
  assert.deepStrictEqual(t.box.posts[0].body.params, { watched: ["ship", "tidy"] });
});

test("an app that is on already, or was: what is picked now is ticked, also a skill that no longer runs", async () => {
  const t = page();
  t.box.hooks.confirm({ project: "proj", app: "skill-watch" }, null);
  await tick();
  t.box.previews[0].res(reply({ existing: true, params: [param({ value: ["old-one", "tidy"] })] }));
  await tick();
  assert.strictEqual(boxOf(t, "old-one").checked, true, "shown while the list loads");
  await answer(t, 0, THREE);
  assert.deepStrictEqual(texts(t, "appsk-name"), ["ship", "kit:review", "tidy", "old-one"]);
  assert.deepStrictEqual(texts(t, "appsk-runs"), ["33 runs", "12 runs", "3 runs", "0 runs"]);
  assert.strictEqual(boxOf(t, "old-one").checked, true);
  assert.strictEqual(boxOf(t, "tidy").checked, true);
  assert.strictEqual(boxOf(t, "ship").checked, false);
  await press(t);
  assert.deepStrictEqual(t.box.posts[0].body.params, { watched: ["old-one", "tidy"] });
});

test("a list that failed keeps the picks: they are shown, can be saved, and Try again reads it", async () => {
  const t = page();
  await turnOn(t, reply({ params: [param({ value: ["old-one"] })] }));
  t.box.lists[0].rej(Object.assign(new Error("Your past runs could not be read."), { status: 500 }));
  await tick();
  assert.deepStrictEqual(texts(t, "appsk-err"), ["Your past runs could not be read."]);
  assert.strictEqual(boxOf(t, "old-one").checked, true);
  assert.strictEqual(go(t).disabled, false);
  const again = body(t).all("button", []).find((n) => n.dataset.k === "skills-retry");
  assert.strictEqual(again.textContent, "Try again");
  again.onclick();
  await tick();
  assert.strictEqual(t.box.lists.length, 2);
  assert.deepStrictEqual(texts(t, "appsk-reading"), ["Reading your past runs…"]);
  await answer(t, 1, THREE);
  assert.strictEqual(boxOf(t, "old-one").checked, true);
  assert.deepStrictEqual(texts(t, "appsk-err"), []);
});

test("a failure with no answer says what could not be done; a list that comes after the dialog closed draws nothing", async () => {
  const t = page();
  await turnOn(t);
  t.box.lists[0].rej(new Error("Failed to fetch"));
  await tick();
  assert.deepStrictEqual(texts(t, "appsk-err"), ["Your past runs could not be read: Failed to fetch"]);
  const gone = page();
  await turnOn(gone);
  gone.dlg.close();
  const before = body(gone).textContent;
  await answer(gone, 0, THREE);
  assert.strictEqual(body(gone).textContent, before);
});

test("the preview asked again does not read the list again, nor lose the ticks, the filter or the place in the list", async () => {
  const t = page();
  const source = { name: "aws", on: true, aws: true, connection: "prod-admin", kind: "sso_direct", ack_required: true, acked: false, ack_fp: "fp1" };
  await turnOn(t, reply({ sources: [source] }));
  await answer(t, 0, { skills: many(20), not_read: [] });
  const filter = inputs(t).find((n) => n.dataset.k === "skills-filter");
  filter.value = "skill-1";
  filter.oninput();
  const hidden = () => body(t).all("li.appsk-item", []).filter((li) => li.hidden).length;
  assert.strictEqual(hidden(), 10, "skill-10 to skill-19 are left");
  assert.strictEqual(inputs(t).find((n) => n.dataset.k === "skills-filter"), filter, "typing does not draw the field again");
  await flip(t, "skill-15", true);
  body(t).querySelector(".appsk-list").scrollTop = 120;
  const ack = inputs(t).find((n) => n.dataset.k === "ack:prod-admin");
  ack.checked = true;
  ack.onchange();
  await tick();
  t.box.previews[1].res(reply({ needs_hash: "h2", sources: [Object.assign({}, source, { acked: true })] }));
  await tick();
  assert.strictEqual(t.box.lists.length, 1);
  assert.strictEqual(boxOf(t, "skill-15").checked, true);
  assert.strictEqual(inputs(t).find((n) => n.dataset.k === "skills-filter").value, "skill-1");
  assert.strictEqual(hidden(), 10);
  assert.strictEqual(body(t).querySelector(".appsk-list").scrollTop, 120);
});

test("names, places and what was not read are drawn as text", async () => {
  const t = page();
  await turnOn(t);
  await answer(t, 0, { skills: [skill("<b>x</b>", 1, "linked", "<img src=x>")], not_read: ["<script>y</script>"] });
  assert.deepStrictEqual(texts(t, "appsk-name"), ["<b>x</b>"]);
  assert.deepStrictEqual(texts(t, "appsk-whose"), ["linked from <img src=x>"]);
  assert.deepStrictEqual(texts(t, "appsk-unread"), ["<script>y</script>"]);
  assert.strictEqual(body(t).all("b", []).length + body(t).all("img", []).length + body(t).all("script", []).length, 0);
  assert.ok(!/innerHTML|insertAdjacentHTML/.test(read("appsskills.js")));
});

test("the picks are in the list's order, not the order of the clicks; a name the list lacks keeps its stored place", () => {
  const l = listOf([skill("a", 1), skill("b", 9)], [], ["gone-2", "gone-1"]);
  const after = (picked, ...ticks) => ticks.reduce((p, [n, on]) => S.appsSkillsTick(l, p, n, on), picked);
  assert.deepStrictEqual(after([], ["a", true], ["b", true]), ["b", "a"]);
  assert.deepStrictEqual(after([], ["b", true], ["a", true]), ["b", "a"]);
  assert.deepStrictEqual(after(["gone-2", "gone-1"], ["a", true]), ["a", "gone-2", "gone-1"]);
  assert.deepStrictEqual(after(["gone-2", "gone-1"], ["gone-2", false], ["a", true], ["gone-2", true]), ["a", "gone-2", "gone-1"]);
  assert.deepStrictEqual(after(["b", "a"], ["a", false]), ["b"]);
});

test("an optional setting left empty: the confirm is on, no line asks for a pick, and the empty list is sent so that the old one goes", async () => {
  const t = page();
  await turnOn(t, reply({ params: [param({ optional: true, value: ["tidy"] })] }));
  await answer(t, 0, THREE);
  await flip(t, "tidy", false);
  assert.strictEqual(go(t).disabled, false);
  assert.deepStrictEqual(texts(t, "appsk-line"), []);
  await press(t);
  assert.deepStrictEqual(t.box.posts[0].body.params, { watched: [] });
});

test("a long not-read line and a long place are cut in the middle, whole in the title", async () => {
  const t = page();
  await turnOn(t);
  const [head, tail] = ["a".repeat(99) + "\u{1f600}", "\u{1f600}" + "z".repeat(99)];
  const line = head + "m".repeat(50) + tail;
  const cause = "its SKILL.md is left out: it holds a credential or a character that cannot be seen";
  const named = "Skill " + "n".repeat(128) + ": " + cause;
  const place = "~/" + "p".repeat(200) + "/kit/far";
  await answer(t, 0, { skills: [skill("far", 1, "linked", place), skill("near", 1, "linked", "p".repeat(60))], not_read: [line, "z".repeat(200), named] });
  const nodes = (cls) => body(t).all("." + cls, []);
  const [cut, whole, last] = texts(t, "appsk-unread");
  assert.strictEqual(cut, head + "\u2026" + tail, "cut by characters, never inside one");
  assert.strictEqual(whole, "z".repeat(200));
  // A phone has no title to hover: the cause, at the line's end, stays on the screen.
  assert.ok(last.startsWith("Skill nnn") && last.endsWith(cause), last);
  assert.deepStrictEqual(nodes("appsk-unread").map((n) => n.title || ""), [line, "", named]);
  // The same for a place: its last folders say which skill it is.
  assert.deepStrictEqual(texts(t, "appsk-whose"),
    ["linked from ~/" + "p".repeat(28) + "\u2026" + "p".repeat(22) + "/kit/far", "linked from " + "p".repeat(60)]);
  assert.deepStrictEqual(nodes("appsk-whose").map((n) => n.title || ""), ["linked from " + place, ""]);
});

test("index.html loads appsskills.js before the scripts that use it", () => {
  const html = read("index.html");
  const at = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.ok(at("appsskills.js") > 0 && at("appsskills.js") < at("appsenable.js"));
});
