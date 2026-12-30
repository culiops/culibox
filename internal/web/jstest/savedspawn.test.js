"use strict";
// Saved prompts in New session (static/savedspawn.js): the Saved menu and Save as prompt beside First message, openSpawnDialog's {prompt},
// and Start. The whole dialog as the page runs it (spawnpage.js), with the page's own desk.js and oneclick.js: a start is what it posts.
const test = require("node:test");
const assert = require("node:assert");
const { spawnPage, settle } = require("./spawnpage.js");
const { err, IT } = require("./svpage.js");

const enumOpt = (key, label, choices, value, more) => Object.assign({ key, label, type: "enum", choices, value }, more);
const OPTS = () => [enumOpt("model", "Model", ["opus", "sonnet"], "opus"), enumOpt("permission_mode", "Permission mode", ["manual", "plan", "bypassPermissions"], "manual")];
const P = (name, more) => Object.assign({ name, editable: true, bin: "claude", claude: true, accepts_prompt: true, runtime: "box", default_cwd: "/home/user/" + name, options: OPTS() }, more);
const PROFILES = () => [P("web"), P("notes"), P("ops", { runtime: "host" }), P("opstoken", { runtime: "host", tokens: ["grafana-prod"] }), P("copy", { clone_of: "/home/user/repo" }), P("cloud", { aws_connections: ["prod"] }),
  P("free", { options: [OPTS()[0], enumOpt("permission_mode", "Permission mode", ["manual", "bypassPermissions"], "bypassPermissions")] }),
  P("nofolder", { default_cwd: "" }), P("desk", { desk: true, default_cwd: "/home/user/culibox" }), P("shell", { bin: "bash", claude: false, accepts_prompt: false })];
const REVIEW = IT("a1", { name: "Review", text: "Review the changes.\nWorst first." });
const PLAN = IT("a2", { name: "Plan", project: "web", text: "Run a plan." });
const NOTE = IT("a3", { name: "Note", project: "notes", text: "Write it down." });
const WORD = IT("a4", { name: "Go on", text: "continue", starts: false });
const CMD = IT("a5", { name: "Status", kind: "command", text: "git status -s", starts: false });
const LEFT = IT("a6", { name: "Old", project: "web", gone: true, text: "old text" });
const ITEMS = [REVIEW, PLAN, NOTE, WORD, CMD, LEFT];
const DESK = { path: "/home/user/culibox", state: "ours", reason: "", profile: "desk", one_click_profile: "desk" };
const CHECK = { exists: true, is_dir: true, root: "/home/user", would_add: false, refused: "", git_repo: "", vm_shared: true, box: { ok: true } };
// o: {items, desk, check, post(url, body)}, and spawnPage's own.
function page(o) {
  const x = Object.assign({ items: ITEMS, desk: DESK, check: {} }, o);
  const t = spawnPage(Object.assign({ profiles: PROFILES(), api: (url, body, method) => {
    if (url === "/api/saved") { if (x.items instanceof Error) throw x.items; return method === "POST" ? Object.assign(IT("new1"), body) : { items: x.items }; }
    if (url === "/api/desk") { if (x.desk instanceof Error) throw x.desk; return x.desk; }
    if (url.startsWith("/api/workspace/check")) return Object.assign({ path: decodeURIComponent(/path=([^&]*)/.exec(url)[1]) }, CHECK, x.check);
    if (method === "POST" && x.post) return x.post(url, body);
    return undefined;
  } }, o));
  t.prompt = () => t.el("spawn-prompt").value;
  t.start = async (item, project, how) => { Object.assign(t.box, { arg: [item, project, how] }); const r = await t.run("svStart(arg[0], arg[1], arg[2])"); await settle(); return r; };
  t.said = () => t.box.toasts.filter(([m]) => m !== "Starting…"); // the wait's own
  t.close = async () => { t.run('closeDialog("spawn-modal")'); await settle(); };
  t.menu = () => t.el("spawn-saved-menu");
  t.items = () => t.menu().querySelectorAll(".menu-item");
  t.openMenu = async () => { t.el("spawn-saved-btn").click(); await settle(); };
  return t;
}
// enters(t): the window's listeners as a browser runs them, before the element with the keyboard. The answer is a held Enter's way: "in"
// when a press arrives at that element with its default (a line break, a button's click) still to come, else "dropped".
function enters(t) {
  const lis = [];
  t.box.addEventListener = (type, fn, capture) => { lis.push({ type, fn, capture }); };
  t.box.removeEventListener = (type, fn) => { const i = lis.findIndex((l) => l.type === type && l.fn === fn); if (i >= 0) lis.splice(i, 1); };
  return (type, more) => {
    let stopped = false;
    const e = Object.assign({ type, key: "Enter", repeat: false, timeStamp: performance.now(), target: t.doc.activeElement,
      preventDefault() { this.defaultPrevented = true; }, stopImmediatePropagation() { stopped = true; } }, more);
    for (const l of lis.slice()) if (l.type === type && l.capture === true && !stopped) l.fn(e);
    return stopped && e.defaultPrevented ? "dropped" : "in";
  };
}
const plain = (x) => JSON.parse(JSON.stringify(x));

// --- the Saved menu --------------------------------------------------------------------------------------------

test("Saved lists the picked project's prompts, then the ones for all projects; a one-word one is off and says why", async () => {
  const t = page();
  await t.open("web");
  assert.strictEqual(t.shown(t.el("spawn-saved-btn")), true);
  assert.strictEqual(t.menu(), null);
  await t.openMenu();
  assert.deepStrictEqual(t.items().map((b) => b.querySelector(".sv-name").textContent), ["Plan", "Go on", "Review"]);
  const [plan, word, review] = t.items();
  assert.deepStrictEqual([plan, word, review].map((b) => b.querySelector(".sv-line").textContent), ["Run a plan.", "One word works in a running session only", "Review the changes."]);
  assert.deepStrictEqual([plan, word, review].map((b) => b.querySelectorAll(".sv-tag").map((n) => n.textContent).join()), ["", "all projects", "all projects"]);
  assert.strictEqual(review.title, REVIEW.text);
  assert.deepStrictEqual([plan, word, review].map((b) => b.getAttribute("aria-disabled")), [null, "true", null]);
  assert.strictEqual(t.el("spawn-saved-btn").getAttribute("aria-expanded"), "true");
  assert.ok(t.doc.activeElement === plan, "the keyboard is on the first one");
  word.click();
  await settle();
  assert.strictEqual(t.prompt(), "", "an off row does nothing");
  assert.ok(t.menu());
});

test("nothing saved, a list that cannot be read, and Try again", async () => {
  let t = page({ items: [CMD, LEFT, NOTE] });
  await t.open("web");
  await t.openMenu();
  assert.strictEqual(t.menu().textContent, "No saved prompt for this project yet.");
  const fail = err(500, "failed", "x");
  const o = { items: fail };
  t = page(o);
  await t.open("web");
  await t.openMenu();
  assert.strictEqual(t.menu().textContent, "The saved list could not be loaded.Try again");
  assert.strictEqual(t.dlg.open, true);
});

test("a hostile name and text are text nodes", async () => {
  const bad = '<img src=x onerror="alert(1)">';
  const t = page({ items: [IT("x", { name: bad, text: bad + " go" })] });
  await t.open("web");
  await t.openMenu();
  assert.strictEqual(t.items()[0].querySelector(".sv-name").textContent, bad);
  assert.strictEqual(t.menu().querySelectorAll("img").length, 0);
});

test("a pick into an empty field, into the middle of a text, and over a selection: nothing typed is lost, the cursor is after it", async () => {
  for (const [typed, a, b, want, at] of [
    ["", 0, 0, REVIEW.text, REVIEW.text.length],
    ["Before. After.", 8, 8, "Before. " + REVIEW.text + "After.", 8 + REVIEW.text.length],
    ["Before. After.", 0, 7, "Before." + REVIEW.text + " After.", 7 + REVIEW.text.length],
  ]) {
    const t = page();
    await t.open("web");
    const ta = t.el("spawn-prompt");
    t.type(ta, typed);
    ta.setSelectionRange(a, b);
    await t.openMenu();
    t.items()[2].click();
    await settle();
    assert.deepStrictEqual([ta.value, ta.selectionStart, ta.selectionEnd], [want, at, at]);
    assert.ok(t.doc.activeElement === ta);
    assert.strictEqual(t.menu(), null);
    assert.strictEqual(t.el("spawn-save-btn").disabled, false, "the form knows of the new text");
    assert.strictEqual(t.posts().length, 0, "a pick starts nothing");
  }
});

test("what is put in is what the menu showed, also when the list was read again meanwhile", async () => {
  const t = page();
  await t.open("web");
  await t.openMenu();
  const row = t.items()[0];
  t.run("svItems = svItems.map((x) => Object.assign({}, x, { text: 'something else' }))");
  row.click();
  assert.strictEqual(t.prompt(), PLAN.text);
});

test("the menu's keys: arrows step over an off row, Esc closes only the menu, a held Enter picks nothing", async () => {
  const t = page();
  await t.open("web");
  await t.openMenu();
  const [plan, , review] = t.items();
  t.key(plan, "ArrowDown");
  assert.ok(t.doc.activeElement === review);
  assert.strictEqual(t.key(review, "Enter", { repeat: true }).defaultPrevented, true);
  const e = t.key(review, "Escape");
  assert.deepStrictEqual([e.defaultPrevented, e.propagationStopped, t.menu(), t.dlg.open], [true, true, null, true]);
  assert.ok(t.doc.activeElement === t.el("spawn-saved-btn"));
  assert.strictEqual(t.el("spawn-saved-btn").getAttribute("aria-expanded"), "false");
  await t.openMenu();
  t.el("spawn-saved-btn").click();
  assert.strictEqual(t.menu(), null, "a second press closes it");
  await t.openMenu();
  await t.close();
  assert.strictEqual(t.menu(), null, "it goes with the dialog");
});

test("a pick with Enter: what is left of that press breaks no line in the field, the next press does", async () => {
  const t = page();
  await t.open("web");
  await t.openMenu();
  const enter = enters(t);
  t.items()[0].click(); // the browser's click for the Enter that goes down
  assert.ok(t.doc.activeElement === t.el("spawn-prompt"));
  assert.deepStrictEqual([enter("keypress"), enter("keydown", { repeat: true }), enter("keydown", { repeat: true })], ["dropped", "dropped", "dropped"]);
  enter("keyup");
  assert.strictEqual(enter("keydown"), "in");
});

test("another project: the menu is painted again; one whose agent takes no message hides the links and the menu", async () => {
  const t = page();
  await t.open("web");
  await t.openMenu();
  await t.pick(t.el("agent"), "notes");
  assert.deepStrictEqual(t.items().map((b) => b.querySelector(".sv-name").textContent), ["Note", "Go on", "Review"]);
  await t.pick(t.el("agent"), "shell");
  assert.deepStrictEqual([t.menu(), t.shown(t.el("spawn-saved-btn")), t.shown(t.el("spawn-save-btn"))], [null, false, false]);
});

// --- Save as prompt --------------------------------------------------------------------------------------------

test("Save as prompt is off while the field is empty, and opens the form with the text for the picked project", async () => {
  const t = page();
  await t.open("web");
  const b = t.el("spawn-save-btn");
  assert.strictEqual(b.disabled, true);
  t.type(t.el("spawn-prompt"), "  \n");
  assert.strictEqual(b.disabled, true);
  t.type(t.el("spawn-prompt"), "Look at the logs");
  assert.strictEqual(b.disabled, false);
  await t.pick(t.el("agent"), "notes");
  assert.strictEqual(t.prompt(), "Look at the logs");
  b.click();
  await settle();
  assert.strictEqual(t.el("saved-modal").open, true);
  assert.deepStrictEqual([t.el("saved-title").textContent, t.el("saved-text").value], ["Save as prompt", "Look at the logs"]);
  t.type(t.el("saved-name"), "Logs");
  t.el("saved-go").onclick({ detail: 1 });
  await settle();
  assert.deepStrictEqual(plain(t.posts(/saved/)), [["/api/saved", { kind: "prompt", name: "Logs", project: "notes", text: "Look at the logs" }]]);
  assert.deepStrictEqual([t.el("saved-modal").open, t.dlg.open, t.prompt()], [false, true, "Look at the logs"]);
});

test("the phone's form is main's: no link, no menu, no request", async () => {
  const t = page({ width: 390 });
  await t.open("web");
  assert.strictEqual(t.shown(t.el("spawn-prompt")), true);
  assert.deepStrictEqual(t.el("spawn-prompt-row").children.map((n) => n.tag), ["label", "textarea", "div"]);
  assert.strictEqual(t.el("spawn-saved-acts"), null);
  assert.ok(!t.box.asked.includes("/api/saved"));
  assert.strictEqual(await t.start(REVIEW, "web"), false);
  assert.strictEqual(t.posts().length, 0);
  // A window made that narrow with the form open.
  const w = page();
  await w.open("web");
  assert.ok(w.el("spawn-saved-acts"));
  await w.openMenu();
  w.box.innerWidth = 390;
  w.media.forEach((fn) => fn());
  await settle();
  assert.deepStrictEqual([w.el("spawn-saved-acts"), w.menu()], [null, null]);
});

// --- openSpawnDialog(project, {prompt}) ------------------------------------------------------------------------

test("{prompt} fills the field, keeps the remembered model, and leaves a kept message kept", async () => {
  const t = page();
  t.box.store["agent-box:spawnChoices"] = JSON.stringify({ v: 1, profiles: { web: { options: { model: "sonnet" }, account: "", t: 1 } } });
  t.run('spawnPromptDraft = "half written"');
  assert.notStrictEqual(await t.open("web", { prompt: REVIEW.text }), false);
  assert.deepStrictEqual([t.el("agent").value, t.prompt(), t.run("getOptions().model"), t.run("getCwd()")], ["web", REVIEW.text, "sonnet", "/home/user/web"]);
  await t.close();
  await t.open("web");
  assert.strictEqual(t.prompt(), "half written");
  await t.close();
  await t.open("web");
  assert.strictEqual(t.prompt(), "", "taken once");
});

test("{prompt} takes no share draft: that one comes back with the next plain open", async () => {
  const t = page();
  await t.open("notes");
  t.type(t.el("spawn-prompt"), "shared words");
  t.run("spawnShareDraftSave()");
  await t.close();
  await t.open("web", { prompt: REVIEW.text });
  assert.strictEqual(t.prompt(), REVIEW.text);
  await t.close();
  await t.open();
  assert.deepStrictEqual([t.el("agent").value, t.prompt()], ["notes", "shared words"]);
});

test("a share draft that comes back with its own message leaves the kept one kept", async () => {
  const t = page();
  t.run('spawnPromptDraft = "half written"');
  await t.open("web", { prompt: REVIEW.text });
  t.run("spawnShareDraftSave()");
  await t.close();
  await t.open();
  assert.strictEqual(t.prompt(), REVIEW.text);
  await t.close();
  await t.open("web");
  assert.strictEqual(t.prompt(), "half written");
});

test("{prompt} never goes over a form that is open, nor under a start that is out", async () => {
  const t = page();
  await t.open("notes");
  t.type(t.el("spawn-prompt"), "being typed");
  assert.strictEqual(await t.open("web", { prompt: REVIEW.text }), false);
  assert.deepStrictEqual([t.el("agent").value, t.prompt()], ["notes", "being typed"]);
  await t.close();
  t.run("spawnBusy = true");
  assert.strictEqual(await t.open("web", { prompt: REVIEW.text }), false);
  assert.strictEqual(t.dlg.open, false);
});

test("a failed start: an unchanged saved prompt is not put over an older kept message, a changed one is kept on top of it", async () => {
  const down = () => { throw err(0, "", "connection lost"); };
  const fail = async (edit) => {
    const t = page({ post: down });
    t.run('spawnPromptDraft = "half written"');
    await t.open("web", { prompt: REVIEW.text });
    if (edit) t.type(t.el("spawn-prompt"), edit);
    await t.submit();
    assert.strictEqual(t.dlg.open, false);
    const seen = [];
    for (let i = 0; i < 3; i++) { await t.open("web"); seen.push(t.prompt()); await t.close(); }
    return [seen, /first message is kept/.test(t.said().at(-1)[0])];
  };
  assert.deepStrictEqual(await fail(), [["half written", "", ""], false]);
  assert.deepStrictEqual(await fail("Review them, and the tests"), [["Review them, and the tests", "half written", ""], true]);
  // Nothing older: kept as any first message.
  const t = page({ post: down });
  await t.open("web", { prompt: REVIEW.text });
  await t.submit();
  await t.open("web");
  assert.strictEqual(t.prompt(), REVIEW.text);
});

// --- Start -----------------------------------------------------------------------------------------------------

test("the one direct case: the project, folder and tier one click would start, with the prompt, once", async () => {
  const t = page();
  assert.strictEqual(await t.start(REVIEW, "web"), true);
  assert.deepStrictEqual(plain(t.posts()), [["/api/sessions", { agent: "web", name: "", cwd: "/home/user/web", options: {}, runtime: "box", clone: false, prompt: REVIEW.text }]]);
  assert.deepStrictEqual([t.dlg.open, plain(t.box.opened)], [undefined, ["new-1"]]);
  // The same request as the Desk button's for that project, but for the prompt.
  const d = page({ desk: Object.assign({}, DESK, { one_click_profile: "web" }) });
  await d.run("deskClick()");
  const [url, body] = plain(t.posts())[0];
  delete body.prompt;
  assert.deepStrictEqual(plain(d.posts()), [[url, body]]);
});

test("Start with Enter: what is left of that press presses nothing where the focus goes, from the first moment on; the next press does", async () => {
  const t = page();
  const enter = enters(t);
  const started = t.start(REVIEW, "web");
  assert.strictEqual(enter("keydown", { repeat: true }), "dropped", "while it is still reading");
  assert.strictEqual(await started, true);
  assert.deepStrictEqual([enter("keypress"), enter("keydown", { repeat: true })], ["dropped", "dropped"]);
  enter("keyup");
  assert.strictEqual(enter("keydown"), "in");
});

test("a server without Desk can still start one directly", async () => {
  const t = page({ desk: err(404, "", "not found") });
  assert.strictEqual(await t.start(REVIEW, "web"), true);
  assert.strictEqual(t.posts().length, 1);
});

test("everything one click asks about opens New session with the project and the prompt, and sends nothing", async () => {
  const cases = [
    ["a git folder", "web", { check: { git_repo: "/home/user/web" } }],
    ["a private copy", "copy", {}],
    ["credentials", "cloud", {}],
    ["Host", "ops", {}],
    ["Host with a token", "opstoken", {}],
    ["bypass", "free", {}],
    ["no folder", "nofolder", {}],
    ["a folder that would be added", "web", { check: { root: "", would_add: true, add_root_path: "/home/user/web" } }],
    ["Desk not made", "desk", { desk: Object.assign({}, DESK, { state: "absent" }) }],
    ["Desk damaged", "desk", { desk: Object.assign({}, DESK, { state: "invalid" }) }],
    ["Desk not CuliBox's", "desk", { desk: Object.assign({}, DESK, { state: "foreign", reason: "Not ours." }) }],
    ["Desk not readable", "web", { desk: err(502, "", "bad gateway") }],
    ["no box layer", "web", { meta: { box_runtime: "", box_unavailable_reason: "Docker is not installed" } }],
    ["a locked store", "web", { locked: true }],
  ];
  for (const [why, project, o] of cases) {
    const t = page(o);
    if (o.locked) t.run("spawnStoreLocked = () => true");
    t.run('spawnPromptDraft = "half written"');
    assert.strictEqual(await t.start(REVIEW, project), true, why);
    assert.deepStrictEqual([t.dlg.open, t.el("agent").value, t.prompt(), t.shown(t.el("spawn-prompt"))], [true, project, REVIEW.text, true], why);
    assert.strictEqual(t.box.posts.length, 0, why);
    assert.strictEqual(t.run("spawnPromptDraft"), "half written", why);
  }
});

test("projects that could not be read again: the form, never a start from an old copy", async () => {
  const t = page();
  await t.run("loadProfiles(false)");
  t.run("loadProfiles = async () => false");
  assert.strictEqual(await t.start(REVIEW, "web"), true);
  assert.deepStrictEqual([t.posts().length, t.dlg.open, t.prompt()], [0, true, REVIEW.text]);
});

test("which project: the item's own, else the page's, else that of the session in front, else New session's pick in its form", async () => {
  const agentOf = async (item, project, front) => {
    const t = page();
    await t.run("loadProfiles(false)");
    if (front) t.run("lastSessions = " + JSON.stringify([{ id: "s1", name: "s", agent: front, exited: false }, { id: "s2", name: "sh", agent: "shell", parent_id: "s1", exited: false }]) + '; focusedTerminal = () => ({ id: "s2" });');
    await t.start(item, project);
    return t.posts().length ? t.posts()[0][1].agent : "form " + t.el("agent").value;
  };
  assert.strictEqual(await agentOf(PLAN, "notes"), "web");
  assert.strictEqual(await agentOf(REVIEW, "notes", "web"), "notes");
  assert.strictEqual(await agentOf(REVIEW, "", "notes"), "notes");
  assert.strictEqual(await agentOf(REVIEW, "", "shell"), "form web", "a session that takes no prompt names no project");
  assert.strictEqual(await agentOf(REVIEW, ""), "form web", "a project nobody named is shown first");
});

test("New session's own pick for a prompt is one that takes a first message", async () => {
  const t = page();
  await t.run("loadProfiles(false)");
  t.box.store[t.run("LAST_SPAWN_KEY")] = JSON.stringify({ agent: "shell", cwd: "" });
  await t.start(REVIEW, "");
  assert.deepStrictEqual([t.el("agent").value, t.shown(t.el("spawn-prompt")), t.prompt()], ["web", true, REVIEW.text]);
});

test("what cannot start says why and asks nothing of the server: one word, a command, a shell's project, what a deleted project left", async () => {
  for (const [item, project, why] of [[WORD, "web", "One word works in a running session only"], [CMD, "web", "Only a prompt can start a session"],
    [REVIEW, "shell", "shell takes no first message"], [LEFT, "", "Its project no longer exists"]]) {
    const t = page();
    await t.run("loadProfiles(false)");
    t.box.asked.length = 0;
    assert.strictEqual(await t.start(item, project), false, why);
    assert.deepStrictEqual([t.said().map((x) => x[0]), t.box.asked.length, t.posts().length, t.dlg.open], [[why], 0, 0, undefined]);
  }
});

test("the project changed since the list was drawn: to a shell it is refused, gone it is said in the form", async () => {
  let t = page();
  await t.run("loadProfiles(false)");
  t.box.offered = PROFILES().map((p) => (p.name === "web" ? Object.assign(p, { accepts_prompt: false }) : p));
  assert.strictEqual(await t.start(REVIEW, "web"), false);
  assert.deepStrictEqual([t.said().at(-1)[0], t.posts().length], ["web takes no first message", 0]);
  t = page();
  await t.run("loadProfiles(false)");
  t.box.offered = PROFILES().filter((p) => p.name !== "web");
  await t.start(REVIEW, "web");
  assert.deepStrictEqual([t.posts().length, t.dlg.open, t.el("agent").value, t.prompt()], [0, true, "notes", REVIEW.text]);
  assert.match(t.said().at(-1)[0], /^"web" no longer exists/);
});

test("two presses start one session; while another start is out it waits its turn", async () => {
  const t = page();
  const both = [t.start(REVIEW, "web"), t.start(REVIEW, "web")];
  assert.deepStrictEqual(await Promise.all(both), [true, false]);
  assert.strictEqual(t.posts().length, 1);
  const said = [];
  t.run("spawnBusy = true");
  assert.strictEqual(await t.start(REVIEW, "web", { say: (w) => said.push(w) }), false);
  assert.deepStrictEqual(said, ["Another session is starting. Try again when it is open."]);
  assert.strictEqual(t.posts().length, 1);
});

test("go() is asked once, before anything opens or starts; false starts nothing", async () => {
  for (const project of ["web", "ops"]) {
    const t = page();
    let asked = 0;
    assert.strictEqual(await t.start(REVIEW, project, { go: () => { asked++; assert.strictEqual(t.dlg.open, undefined); return false; } }), false);
    assert.deepStrictEqual([asked, t.posts().length, t.dlg.open], [1, 0, undefined]);
  }
});

test("a message being written when the plan is ready is not replaced", async () => {
  const t = page();
  let typed = false;
  await t.start(REVIEW, "ops", { go: () => { typed = true; t.dlg.open = true; t.type(t.el("spawn-prompt"), "being typed"); return true; } });
  assert.deepStrictEqual([typed, t.prompt(), t.posts().length], [true, "being typed", 0]);
});

test("a direct start the server refuses opens the form with the text and the reason; an answer that never came does not", async () => {
  for (const [e, says] of [[err(423, "store_locked", "The store is locked."), null], [err(400, "needs_copy", "A git folder.", { repo: "/home/user/web" }), null],
    [err(409, "desk_not_ready", "Desk is not ready."), "Desk is not ready."], [err(500, "failed", "tmux did not start"), "Tmux did not start"], [err(400, "", "bad prompt"), "Bad prompt"]]) {
    const t = page({ post: () => { throw e; } });
    t.run('spawnPromptDraft = "half written"');
    await t.start(REVIEW, "web");
    assert.deepStrictEqual([t.posts().length, t.dlg.open, t.el("agent").value, t.prompt(), t.run("spawnPromptDraft")], [1, true, "web", REVIEW.text, "half written"], e.message);
    if (says) assert.strictEqual(t.err(), says);
  }
  const t = page({ post: () => { throw Object.assign(new Error("connection lost"), { timedOut: true }); } });
  assert.strictEqual(await t.start(REVIEW, "web"), false);
  assert.deepStrictEqual([t.dlg.open, t.said().at(-1)], [undefined, ["Start failed: connection lost", true]], "it may be running: no form that would start it twice");
});
