"use strict";
// #425: the New session dialog's refusal line and its one next-step control. The real app.js block (spawnNextRow .. spawnShowRefusal) runs
// in a vm against the shared fake DOM, with the real spawnform.js and configbanner.js, so a new global it calls that the page lacks shows
// up here. The page's helpers that open dialogs, end sessions or reach the network are stubs that record the call.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const app = read("app.js");
const from = app.indexOf("// ---- the next step a refused start carries (#425)");
const to = app.indexOf("// spawnWsCaption: the steady-state line under the field");
assert.ok(from > 0 && to > from, "the block is in app.js");
const BLOCK = app.slice(from, to);

const same = (a, b, m) => assert.deepStrictEqual(JSON.parse(JSON.stringify(a)), b, m); // the vm's arrays are another realm's
const tick = () => new Promise((r) => setImmediate(r));

function page(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const err = doc.createElement("div");
  const form = doc.createElement("form");
  const log = [];
  form.requestSubmit = () => { log.push(["submit"]); box.spawnBusy = true; }; // the real handler holds spawnBusy from its first line
  const box = Object.assign({
    console, document: doc, Promise, Array, Object, JSON, Error, String, Event: class {},
    log, err, form, spawnBusy: false, spawnPromptDraft: "", lastSessions: [],
    $: (id) => (id === "spawn-err" ? err : id === "spawn" ? form : id === "spawn-prompt" ? { value: "hello" } : null),
    setDialogError: (id, msg) => { for (const c of err.children) c.isConnected = false; err.textContent = msg || ""; },
    spawnPromptKeep: (t) => { box.spawnPromptDraft = t; return true; },
    askChoice: async (o) => { log.push(["ask", o]); return box.answer; }, answer: "confirm",
    killSessions: async (ids, o) => { log.push(["kill", ids.slice(), o]); },
    imageBannerSetup: async () => { log.push(["setup"]); }, openBugReport: async () => { log.push(["report"]); },
    openSafetyHome: async (s, c) => { log.push(["home", s, c]); return true; }, spawnShareDraftSave: () => log.push(["draft"]),
    closeDialog: (id) => log.push(["close", id]), copyText: (t, done) => { log.push(["copy", t]); done(true); },
    showToast: (m, o) => log.push(["toast", m, o]), api: async () => ({ restart: "culibox service restart" }),
  }, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["spawnform.js", "configbanner.js", "resline.js"]) new vm.Script(read(f).replace(/if \(typeof module[\s\S]*$/, ""), { filename: f }).runInContext(ctx);
  vm.runInContext(BLOCK + "\nthis.show = spawnShowRefusal; this.clear = spawnNextClear; this.enable = spawnNextEnable; this.deps = spawnNextDeps; this.endBox = endBoxSessions;", ctx);
  return box;
}
const BOXN = "ab-box-0123456789ab";
test("End this box's sessions…: one confirm (danger, focusCancel, End sessions) naming exactly that box's live sessions, then they end; no start", async () => {
  const b = page({ lastSessions: [
    { id: "s1", name: "<img src=x onerror=alert(1)>", box: BOXN }, { id: "s2", name: "docs", box: BOXN },
    { id: "s3", name: "other box", box: "ab-box-ffffffffffff" }, { id: "s4", name: "host" }, { id: "s5", name: "done", box: BOXN, exited: true },
  ] });
  assert.strictEqual(await b.endBox(BOXN), true);
  const ask = b.log.find((l) => l[0] === "ask")[1];
  assert.strictEqual(ask.title, "End 2 sessions?");
  assert.strictEqual(ask.body, "Their agents stop now; files in their workspaces are not touched.");
  assert.strictEqual(ask.confirmLabel, "End sessions");
  assert.strictEqual(ask.danger, true);
  assert.strictEqual(ask.focusCancel, true);
  assert.deepStrictEqual(ask.extra.children.map((li) => li.textContent), ["<img src=x onerror=alert(1)>", "docs"]);
  assert.ok(ask.extra.children.every((li) => li.children.length === 0), "names are text");
  same(b.log.filter((l) => l[0] === "kill"), [["kill", ["s1", "s2"], { skipGone: true }]]);
  assert.strictEqual(b.log.filter((l) => l[0] === "submit").length, 0, "nothing is started: the next start gets a fresh box");
});

test("End this box's sessions…: Cancel ends nothing; a box with no live session, or no name, asks nothing", async () => {
  const b = page({ answer: "cancel", lastSessions: [{ id: "s1", name: "one", box: BOXN }] });
  assert.strictEqual(await b.endBox(BOXN), false);
  assert.deepStrictEqual(b.log.map((l) => l[0]), ["ask"]);
  const c = page({ lastSessions: [{ id: "s1", name: "one", box: BOXN }] });
  assert.strictEqual(await c.endBox("ab-box-ffffffffffff"), false);
  assert.strictEqual(await c.endBox(""), false);
  assert.strictEqual(await c.endBox(undefined), false);
  assert.deepStrictEqual(c.log, []);
});

test("End this box's sessions…: a second press while the first runs does nothing", async () => {
  const b = page({ lastSessions: [{ id: "s1", name: "one", box: BOXN }] });
  const first = b.endBox(BOXN);
  const second = b.endBox(BOXN);
  assert.strictEqual(await second, false);
  assert.strictEqual(await first, true);
  assert.strictEqual(b.log.filter((l) => l[0] === "ask").length, 1);
  assert.strictEqual(await b.endBox(BOXN), true, "free again afterwards");
});

const body = (next) => ({ error: "x", code: "box_unavailable", next });
const btns = (b) => b.err.querySelectorAll("button");

test("a refusal with no next step draws only its line", () => {
  const b = page();
  b.show("The box is not available.", { error: "x", code: "box_unavailable" });
  assert.strictEqual(b.err.textContent, "The box is not available.");
  assert.strictEqual(btns(b).length, 0);
  b.show("A line.", undefined);
  assert.strictEqual(btns(b).length, 0);
});

test("Try again draws one kit button after the line; pressed, the start is sent once, however fast", async () => {
  const b = page();
  b.show("The box changed in between.", body({ kind: "retry" }));
  assert.strictEqual(btns(b).length, 1);
  const btn = btns(b)[0];
  assert.strictEqual(btn.textContent, "Try again");
  assert.match(btn.className, /\bbtn\b/);
  assert.strictEqual(btn.parent.className, "spawn-next");
  assert.strictEqual(b.err.own, "The box changed in between.");
  b.spawnBusy = true; // a start in flight: the press is ignored
  btn.click();
  await tick();
  assert.strictEqual(b.log.filter((l) => l[0] === "submit").length, 0);
  assert.strictEqual(btn.disabled, true, "off while the start is in flight");
  b.spawnBusy = false;
  b.enable(); // the start ended
  assert.strictEqual(btn.disabled, false);
  btn.click();
  btn.click();
  await tick();
  assert.strictEqual(b.log.filter((l) => l[0] === "submit").length, 1, "one start for two quick presses");
});

test("End N sessions…: one confirm with the names as text (danger, focusCancel), the ids end, the start runs once", async () => {
  const b = page();
  b.show("Box b still runs 2 sessions.", body({ kind: "end_sessions", sessions: [{ id: "s1", name: "<img src=x onerror=alert(1)>" }, { id: "s2", name: "docs" }] }));
  const btn = btns(b)[0];
  assert.strictEqual(btn.textContent, "End 2 sessions…");
  btn.click();
  await tick();
  await tick();
  const ask = b.log.find((l) => l[0] === "ask")[1];
  assert.strictEqual(ask.title, "End 2 sessions?");
  assert.strictEqual(ask.body, "Their agents stop now; files in their workspaces are not touched.");
  assert.strictEqual(ask.confirmLabel, "End and start");
  assert.strictEqual(ask.danger, true);
  assert.strictEqual(ask.focusCancel, true);
  const items = ask.extra.children;
  assert.deepStrictEqual(items.map((li) => li.textContent), ["<img src=x onerror=alert(1)>", "docs"]);
  assert.ok(items.every((li) => li.tag === "li" && li.children.length === 0), "plain text nodes: no element made from a name");
  same(b.log.filter((l) => l[0] === "kill"), [["kill", ["s1", "s2"], { skipGone: true }]]); // an id that ended meanwhile is not an error
  assert.strictEqual(b.log.filter((l) => l[0] === "submit").length, 1);
  assert.ok(b.log.findIndex((l) => l[0] === "kill") < b.log.findIndex((l) => l[0] === "submit"), "end first, then start");
});

test("End sessions: Cancel ends nothing and sends nothing", async () => {
  const b = page({ answer: "cancel" });
  b.show("Box b still runs 1 session.", body({ kind: "end_sessions", sessions: [{ id: "s1", name: "one" }] }));
  btns(b)[0].click();
  await tick();
  assert.deepStrictEqual(b.log.map((l) => l[0]), ["ask"]);
});

test("Set up box…, Report it… and Copy call the page's own helper; a link is an anchor that opens a new tab safely", async () => {
  const b = page();
  b.show("The box image is missing.", body({ kind: "setup_image" }));
  assert.strictEqual(btns(b)[0].textContent, "Set up box…");
  btns(b)[0].click();
  await tick();
  assert.deepStrictEqual(b.log.filter((l) => l[0] === "setup"), [["setup"]]);
  b.show("Could not start the session: boom", { error: "x", code: "spawn_failed", next: { kind: "report" } });
  assert.strictEqual(btns(b)[0].textContent, "Report it…");
  btns(b)[0].click();
  await tick();
  assert.deepStrictEqual(b.log.filter((l) => l[0] === "report"), [["report"]]);
  b.show("Boxes need a recreate.", body({ kind: "copy", command: "culibox box setup -recreate" }));
  btns(b)[0].click();
  await tick();
  assert.deepStrictEqual(b.log.filter((l) => l[0] === "copy"), [["copy", "culibox box setup -recreate"]]);
  b.show("Docker's default seccomp profile is off.", body({ kind: "seccomp_doc" }));
  const a = b.err.querySelectorAll("a")[0];
  assert.strictEqual(a.textContent, "How to turn it back on");
  assert.strictEqual(a.href, "https://github.com/culiops/culibox/blob/main/docs/STORE.md#dockers-seccomp-profile");
  assert.strictEqual(a.target, "_blank");
  assert.strictEqual(a.rel, "noopener noreferrer");
  assert.strictEqual(btns(b).length, 0);
});

test("Open VM folders keeps the draft and opens the home; the dialog gives way only once it opened", async () => {
  const b = page();
  b.show("The VM's folder list does not match.", body({ kind: "vm_folders" }));
  btns(b)[0].click();
  await tick();
  assert.deepStrictEqual(b.log.map((l) => l[0] + (l[1] ? ":" + l[1] : "")), ["draft", "home:vmfolder", "close:spawn-modal"]);
  same(b.log.find((l) => l[0] === "home")[2], {});
  const off = page({ openSafetyHome: async () => false });
  off.show("x", body({ kind: "vm_folders" }));
  btns(off)[0].click();
  await tick();
  assert.ok(!off.log.some((l) => l[0] === "close"), "no home opened: the dialog stays");
});

test("Set up box… closes the dialog only when a job is running, and keeps the first message", async () => {
  const b = page({ imageBannerJob: { state: "running" } });
  b.show("The box image is missing.", body({ kind: "setup_image" }));
  btns(b)[0].click();
  await tick();
  assert.deepStrictEqual(b.log.map((l) => l[0]), ["setup", "close"]);
  assert.strictEqual(b.spawnPromptDraft, "hello");
  const none = page({ imageBannerJob: null });
  none.show("x", body({ kind: "setup_image" }));
  btns(none)[0].click();
  await tick();
  assert.deepStrictEqual(none.log.map((l) => l[0]), ["setup"], "declined at the confirm: the dialog stays");
});

test("restart_serve: no restart button; the line ends with the config banner's restart words and a Copy for the command", async () => {
  const b = page();
  b.show("Egress control is not running.", body({ kind: "restart_serve" }));
  await tick();
  assert.strictEqual(b.err.own, "Egress control is not running. Restart: culibox service restart");
  assert.deepStrictEqual(btns(b).map((x) => x.textContent), ["Copy"], "Copy only copies; nothing restarts");
  btns(b)[0].click();
  await tick();
  assert.deepStrictEqual(b.log.filter((l) => l[0] === "copy"), [["copy", "culibox service restart"]]);
  const hand = page({ api: async () => ({ restart: "" }) });
  hand.show("Egress control is not running.", body({ kind: "restart_serve" }));
  await tick();
  assert.strictEqual(hand.err.textContent, "Egress control is not running. Stop the running culibox serve and start it again.");
  assert.strictEqual(btns(hand).length, 0);
  const down = page({ api: async () => { throw new Error("offline"); } });
  down.show("Egress control is not running.", body({ kind: "restart_serve" }));
  await tick();
  assert.strictEqual(down.err.textContent, "Egress control is not running. Stop the running culibox serve and start it again.");
});

test("restart_serve: a newer line on the screen is not overwritten by the late answer", async () => {
  let release;
  const b = page({ api: () => new Promise((r) => { release = r; }) });
  b.show("Egress control is not running.", body({ kind: "restart_serve" }));
  b.show("Another refusal.", body({ kind: "retry" }));
  release({ restart: "culibox service restart" });
  await tick();
  assert.strictEqual(b.err.own, "Another refusal.");
  assert.deepStrictEqual(btns(b).map((x) => x.textContent), ["Try again"]);
});

test("the next Start clears the line and its control, and nothing else; a stale control is not left behind", () => {
  const b = page();
  b.show("The box changed.", body({ kind: "retry" }));
  b.clear();
  assert.strictEqual(b.err.textContent, "");
  assert.strictEqual(btns(b).length, 0);
  // a note someone else put there is not ours to clear
  b.err.textContent = "Profiles could not be refreshed.";
  b.clear();
  assert.strictEqual(b.err.textContent, "Profiles could not be refreshed.");
});

test("restart_serve: the next Start clears the longer line, with or without a command, and its Copy", async () => {
  for (const cmd of ["culibox service restart", ""]) {
    const b = page({ api: async () => ({ restart: cmd }) });
    b.show("Egress control is not running.", body({ kind: "restart_serve" }));
    await tick();
    assert.ok(b.err.own.length > "Egress control is not running.".length, "the screen shows the sentence and the restart words");
    b.clear();
    assert.strictEqual(b.err.textContent, "", "cleared for cmd=" + JSON.stringify(cmd));
    assert.strictEqual(btns(b).length, 0);
  }
  // a start that begins before the restart words arrive: the late answer does not write a line back
  let release;
  const late = page({ api: () => new Promise((r) => { release = r; }) });
  late.show("Egress control is not running.", body({ kind: "restart_serve" }));
  late.clear();
  release({ restart: "culibox service restart" });
  await tick();
  assert.strictEqual(late.err.textContent, "");
});

test("the block never writes markup: every server string goes through textContent", () => {
  assert.ok(!/innerHTML|insertAdjacentHTML|outerHTML/.test(BLOCK));
});
