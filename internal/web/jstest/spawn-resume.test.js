"use strict";
// New session, filled in for a past conversation and partly locked (static/spawnresume.js): the whole dialog as the page runs it
// (spawnpage.js), with a stand-in for the server.
const test = require("node:test");
const assert = require("node:assert");
const { spawnPage, settle } = require("./spawnpage.js");
const { err } = require("./pspage.js");

const enumOpt = (key, label, choices, value, more) => Object.assign({ key, label, type: "enum", choices, value }, more);
const OPTS = () => [enumOpt("model", "Model", ["opus", "sonnet"], "opus", { allow_custom: true }), enumOpt("effort", "Effort", ["low", "high"], "low"),
  enumOpt("permission_mode", "Permission mode", ["manual", "plan", "bypassPermissions"], "manual"), { key: "verbose", label: "Verbose", type: "bool", value: false }];
const P = (name, more) => Object.assign({ name, editable: true, bin: "claude", claude: true, accepts_prompt: true, runtime: "box", default_cwd: "/home/user/" + name, options: OPTS() }, more);
const PROFILES = () => [P("web"), P("ops", { runtime: "host" }), P("boxonly", { host_block: "This project is set to run in a box only" }), P("shell", { bin: "bash", claude: false })];
const ACCOUNTS = [{ name: "default", default: true, login_state: "logged_in" }, { name: "work", login_state: "token" }, { name: "other", login_state: "token" }];
const FORM = (more) => Object.assign({ agent: "web", agent_locked: true, cwd: "/home/user/web/api", runtime: "box", clone: false, account: "work",
  options: { model: "sonnet", effort: "high", permission_mode: "plan", verbose: true }, name: "old name", reason: "Permission mode is now Bypass" }, more);
const HOST = (more) => FORM(Object.assign({ agent: "", agent_locked: false, runtime: "host", account: "", reason: "It ran on Host" }, more));
const page = (o) => spawnPage(Object.assign({ profiles: PROFILES(), accounts: ACCOUNTS }, o));
const resume = (t, form, more) => t.open(form.agent, { resume: Object.assign({ place: "box:web", id: "id-1", title: "Fix the login", reason: form.reason, form }, more) });
const TIED = "The conversation is tied to this.";
// What must not move, as the dialog shows it and as a start would read it.
const fixed = (t) => ({ project: t.el("agent").value, cwd: t.run("getCwd()"), folder: t.el("spawn-ws-input").value, where: JSON.stringify(t.run("spawnWhere()")),
  sends: t.run("spawnCwdFor(spawnWhere())"), account: t.el("spawn-account").value, cards: t.cards().length, card: t.el("tierpick").dataset.value });
const WEB = { project: "web", cwd: "/home/user/web/api", folder: "/home/user/web/api", where: '{"runtime":"box","clone":false}', sends: "/home/user/web/api", account: "work", cards: 1, card: "box" };
const off = (t) => t.go().disabled || t.go().getAttribute("aria-disabled") === "true";
const effort = async (t, v) => { t.ctrl("effort").querySelectorAll("button").find((b) => b.textContent === v || b.dataset.value === v).click(); await settle(); };
const sent = (t) => t.posts().map(([u, b]) => [u, b]);

test("the form says what it continues and why it asks, holds the server's values, and Start says Resume", async () => {
  const t = page();
  t.box.store["agent-box:spawnChoices"] = JSON.stringify({ v: 1, profiles: { web: { options: { model: "opus", effort: "low" }, account: "other", at: 1 } } });
  assert.notStrictEqual(await resume(t, FORM(), { title: "Fix <b>it</b>" }), false);
  assert.strictEqual(t.dlg.open, true);
  assert.strictEqual(t.dlg.querySelector(".dlg-title").textContent, "Resume session");
  assert.strictEqual(t.el("spawn-resume").hidden, false);
  assert.deepStrictEqual(t.el("spawn-resume").children.map((c) => c.textContent), ["Continues: Fix <b>it</b>", "Permission mode is now Bypass"]);
  assert.deepStrictEqual(fixed(t), WEB);
  assert.strictEqual(t.el("sess-name").value, "old name");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(t.run("getOptions()"))), { model: "sonnet", effort: "high", permission_mode: "plan", verbose: true });
  assert.strictEqual(t.go().textContent, "ResumeCtrl+↵");
  assert.strictEqual(off(t), false);
  assert.strictEqual(t.doc.activeElement.id, "spawn-resume", "a key still held from the page starts nothing unread");
  // Said once, where the lock is explained; the locked fields point at it.
  assert.strictEqual(t.dlg.textContent.split(TIED).length - 1, 1);
  assert.strictEqual(t.el("spawn-ws-note").textContent, TIED);
  assert.strictEqual(t.el("spawn-account").getAttribute("aria-describedby"), "spawn-ws-note");
  for (const id of ["spawn-prompt", "tp-start-line"]) assert.strictEqual(t.shown(t.el(id)), false, id);
  for (const id of ["spawn-ws-row", "runtime-row", "spawn-account-row", "sess-name", "spawn-opts", "spawn-reach"]) assert.strictEqual(t.shown(t.el(id)), true, id);
});

test("the request: the options and the name as the form shows them, and never the folder, the tier, the account or a locked project", async () => {
  const t = page();
  await resume(t, FORM());
  t.type(t.el("sess-name"), "  new name ");
  await effort(t, "low");
  await t.submit();
  assert.deepStrictEqual(sent(t), [["/api/past-sessions/resume", { place: "box:web", id: "id-1",
    form: { name: "new name", options: { model: "sonnet", effort: "low", permission_mode: "plan", verbose: true } } }]]);
  assert.deepStrictEqual([t.dlg.open, t.box.opened], [false, ["new-1"]]);
  assert.deepStrictEqual(Object.keys(t.box.store), [], "no last used project, folder or choice");
});

test("replies: what was recorded is shown and sent, whatever the project's default is now; not known is the project's default", async () => {
  for (const was of [true, false, undefined]) for (const def of [true, false]) {
    const t = page({ meta: { replies_enabled: true }, profiles: [P("web", { replyable: def })] });
    t.run("repliesEnabled = true");
    await resume(t, FORM(was === undefined ? {} : { replyable: was }));
    const want = was === undefined ? def : was;
    assert.strictEqual(t.el("spawn-replyable").checked, want, `recorded ${was}, default ${def}`);
    assert.strictEqual(t.shown(t.el("spawn-replies-row")), true);
    await t.submit();
    assert.strictEqual(sent(t)[0][1].form.replyable, want);
  }
});

test("replies: what the person ticks here is kept by a refetch of the projects, and sent", async () => {
  const t = page({ meta: { replies_enabled: true }, profiles: [P("web", { replyable: true })] });
  t.run("repliesEnabled = true");
  await resume(t, FORM({ replyable: true }));
  t.el("spawn-replyable").checked = false;
  t.el("spawn-replyable").onchange();
  await t.run("loadProfiles(false)");
  t.run("syncSpawnExtras(true)");
  assert.strictEqual(t.el("spawn-replyable").checked, false);
  await t.submit();
  assert.strictEqual(sent(t)[0][1].form.replyable, false);
});

test("nothing moves the folder, the tier, the account or the project: clicks, keys, the project list, a change event", async () => {
  const t = page();
  await resume(t, FORM());
  const ws = t.el("spawn-ws-input"), acct = t.el("spawn-account");
  assert.deepStrictEqual([ws.readOnly, acct.disabled], [true, true]);
  // The folder: a click, a focus, every key, and text an extension or a paste writes.
  ws.focus();
  ws.dispatchEvent({ type: "focus" });
  ws.dispatchEvent({ type: "click" });
  for (const k of ["ArrowDown", "Enter", "Tab", "Escape", "a", "Backspace"]) t.key(ws, k);
  t.type(ws, "/home/user/other");
  await settle();
  assert.strictEqual(t.el("spawn-ws-list").hidden, true);
  assert.strictEqual(t.run("getCwd()"), WEB.cwd);
  ws.value = WEB.folder;
  // The tier: the card, its keys, and the phone's own control behind it.
  const card = t.cards()[0];
  assert.strictEqual(card.getAttribute("aria-disabled"), "true");
  card.click();
  for (const k of ["ArrowDown", "ArrowUp", " ", "Enter"]) t.key(card, k);
  t.run('tierPick("host"); tierSegChanged("host");');
  // The project: its one row, the select the list drives, and the list's own function.
  assert.deepStrictEqual(t.list().map((b) => b.querySelector(".sp-name") ? b.querySelector(".sp-name").textContent : b.textContent.replace(/~.*/, "")), ["web"]);
  t.list()[0].click();
  t.run('spawnPlistPick("ops")');
  await t.pick(t.el("agent"), "ops");
  // The account: the select has no other entry to give.
  assert.deepStrictEqual(acct.options.map((o) => o.value), ["work"]);
  await t.pick(acct, "other");
  t.run('paintSpawnAccount("other")');
  assert.deepStrictEqual(fixed(t), WEB);
  await t.submit();
  assert.deepStrictEqual(Object.keys(sent(t)[0][1]).concat(Object.keys(sent(t)[0][1].form)), ["place", "id", "form", "name", "options"]);
});

test("late answers and drafts move nothing either: a refetch, a recent folder, a shared folder's draft, the folder check, a project that changed", async () => {
  const t = page();
  t.box.store["agent-box:lastSpawn"] = JSON.stringify({ agent: "ops", cwd: "/home/user/ops" });
  t.run('sessionStorage.setItem(SPAWN_SHARE_DRAFT_KEY, JSON.stringify(spawnShareDraftBuild({ agent: "ops", cwd: "/home/user/ops", prompt: "hi", options: {}, tier: "host", name: "n" }, Date.now())))');
  const kept = JSON.stringify([t.box.store, t.box.session]);
  assert.strictEqual(Object.keys(t.box.session).length, 1);
  await resume(t, FORM());
  await effort(t, "low");
  t.type(t.el("sess-name"), "mine");
  t.box.offered = PROFILES().map((p) => (p.name === "web" ? Object.assign(p, { runtime: "host", default_cwd: "/home/user/moved", account: "other" }) : p));
  await t.run("loadProfiles(false)");
  await t.run("refreshProfilesQuiet()");
  t.run('setSpawnCwd("/home/user/ops", "last"); applyProfileCwd(); syncRuntimeField(); syncSpawnAccount("other"); syncSpawnExtras(true); spawnSyncValues(true);');
  await t.run('spawnShareApplyDone({ state: "running" }, { state: "done" })');
  t.run('setSpawnWsCheck({ path: "/home/user/other", would_add: true, refused: "", git_repo: "/home/user/other", suggested: "/home/user/copy", vm_visible: true })');
  await settle();
  assert.deepStrictEqual(fixed(t), WEB);
  assert.strictEqual(t.run("tierConvertNow()"), false, "never a private copy of a git folder");
  assert.strictEqual(t.el("sess-name").value, "mine");
  assert.strictEqual(t.run("getOptions()").effort, "low", "what the person changed here is kept by a refetch");
  assert.strictEqual(t.run("getOptions()").model, "sonnet");
  assert.strictEqual(JSON.stringify([t.box.store, t.box.session]), kept, "the draft waits for a plain New session");
  await t.submit();
  assert.strictEqual(sent(t)[0][0], "/api/past-sessions/resume");
  assert.strictEqual(sent(t)[0][1].form.options.effort, "low");
});

test("a value the project does not offer any more is shown and sent as it was; an option it has no more is said", async () => {
  const t = page();
  await resume(t, FORM({ options: { model: "claude-old-1", effort: "max", permission_mode: "auto", gone: "x" } }));
  assert.deepStrictEqual(["model", "effort", "permission_mode"].map((k) => t.run("getOptions()")[k]), ["claude-old-1", "max", "auto"]);
  assert.ok(t.el("spawn-opts-line").textContent.includes("old-1") && t.el("spawn-opts-line").textContent.includes("max"));
  assert.strictEqual(t.el("spawn-carry-note").textContent, "Left out, because web no longer has it: gone x.");
  await t.submit();
  assert.deepStrictEqual(sent(t)[0][1].form.options, { model: "claude-old-1", effort: "max", permission_mode: "auto", verbose: false });
});

test("a bypass recorded in its older form is shown as Permission mode: Bypass, not dropped", () => {
  const t = page();
  t.box.p = P("web", { legacy_bypass_key: "skip", options: OPTS().concat({ key: "skip", label: "Skip permissions", type: "bool", bypass: true, value: false }) });
  const at = (v) => t.run("spawnResumeProfile(p, " + JSON.stringify(v) + ").profile.options").find((o) => o.key === "permission_mode").value;
  assert.deepStrictEqual([at({ skip: true }), at({ skip: false }), at({ skip: true, permission_mode: "plan" })], ["bypassPermissions", "manual", "plan"]);
});

test("a permission mode picked over that Bypass survives a refetch", async () => {
  const profiles = [P("web", { legacy_bypass_key: "skip", options: OPTS().concat({ key: "skip", label: "Skip permissions", type: "bool", bypass: true, value: false }) })];
  const t = page({ profiles });
  await resume(t, FORM({ options: { skip: true } }));
  const mode = t.ctrl("permission_mode");
  const shown = () => t.run("dialogOptions()").permission_mode;
  assert.strictEqual(shown(), "bypassPermissions");
  if (mode.classList.contains("seg")) mode.querySelectorAll("button").find((b) => b.dataset.value === "plan" || /plan/i.test(b.textContent)).click();
  else await t.pick(mode, "plan");
  await t.run("loadProfiles(false)");
  assert.strictEqual(shown(), "plan");
  await t.submit();
  assert.strictEqual(sent(t)[0][1].form.options.permission_mode, "plan");
  assert.notStrictEqual(sent(t)[0][1].form.options.skip, true);
});

test("a copy's folder is shown on its own card, whatever the project's copy is now", async () => {
  const t = page();
  await resume(t, FORM({ clone: true, cwd: "/home/user/box-clones/web" }));
  const f = fixed(t);
  assert.deepStrictEqual([f.cards, f.card, f.where, f.sends], [1, "clone", '{"runtime":"box","clone":true}', "/home/user/box-clones/web"]);
  assert.strictEqual(off(t), false);
});

test("a cancelled resume leaves nothing: the next New session is plain, editable, and posts to /api/sessions", async () => {
  const plain = async (t) => {
    await t.open();
    const seen = Object.assign(fixed(t), { title: t.dlg.querySelector(".dlg-title").textContent, name: t.el("sess-name").value, prompt: t.el("spawn-prompt").value, note: t.el("spawn-ws-note").textContent,
      head: t.el("spawn-resume").hidden + t.el("spawn-resume").textContent, ro: !!t.el("spawn-ws-input").readOnly, off: !!t.el("spawn-account").disabled, by: t.el("spawn-ws-input").getAttribute("aria-describedby"),
      promptShown: t.shown(t.el("spawn-prompt")), projects: t.el("agent").options.map((o) => o.value), list: t.list().length, accounts: t.el("spawn-account").options.map((o) => o.value),
      options: JSON.stringify(t.run("getOptions()")), line: t.el("spawn-opts-line").textContent, go: t.go().textContent, carry: t.el("spawn-carry-note").textContent, state: t.run("globalThis.spawnResume || null") });
    t.type(t.el("spawn-prompt"), "do it");
    await t.submit();
    return { seen, sent: sent(t) };
  };
  const setup = () => { const t = page(); t.run('spawnPromptDraft = "kept words"'); return t; };
  const want = await plain(setup());
  assert.strictEqual(want.sent[0][0], "/api/sessions");
  assert.strictEqual(want.seen.prompt, "kept words");
  for (const form of [FORM(), HOST(), FORM({ agent: "deleted" }), FORM({ clone: true, cwd: "/home/user/copy" })]) {
    const t = setup();
    await resume(t, form);
    if (t.ctrl("effort")) await effort(t, "low");
    t.type(t.el("sess-name"), "typed here");
    t.run('closeDialog("spawn-modal")');
    await settle();
    assert.strictEqual(t.run("globalThis.spawnResume"), null, "closing drops it");
    assert.deepStrictEqual(await plain(t), want);
  }
  // Another open over it, with no close in between, drops it as well.
  const t = setup();
  await resume(t, FORM());
  assert.deepStrictEqual(await plain(t), want);
});

test("no saved prompt in it: neither link is shown, before and after a plain form that had them", async () => {
  const t = page();
  await t.open("web");
  assert.strictEqual(t.shown(t.el("spawn-saved-btn")), true);
  t.run('closeDialog("spawn-modal")');
  await resume(t, FORM());
  for (const id of ["spawn-saved-btn", "spawn-save-btn"]) assert.strictEqual(t.shown(t.el(id)), false, id);
  await t.submit();
  assert.ok(!JSON.stringify(sent(t)).includes("prompt"));
  // A saved prompt's form in between leaves nothing in it either.
  const u = page();
  await u.open("web", { prompt: "Do it all" });
  await resume(u, FORM());
  await u.submit();
  assert.ok(!JSON.stringify(sent(u)).includes("Do it all"));
});

test("the name typed in a plain form is back after a resume in between", async () => {
  const t = page();
  await t.open("ops");
  t.type(t.el("sess-name"), "half typed");
  t.run('closeDialog("spawn-modal")');
  await resume(t, FORM());
  t.run('closeDialog("spawn-modal")');
  assert.deepStrictEqual([t.el("sess-name").value, t.el("agent").value], ["half typed", "ops"]);
});

test("no project known: it starts empty, Resume waits for one, and only those that may run on Host are offered", async () => {
  const t = page();
  await resume(t, HOST());
  assert.strictEqual(t.el("agent").value, "", "never the first project silently");
  assert.ok(t.el("spawn-plist").textContent.includes("Pick the project it ran in"));
  const names = () => t.list().map((b) => (b.querySelector(".sp-name") || b).textContent.replace(/~.*/, ""));
  assert.deepStrictEqual(names().sort(), ["ops", "web"], "not the one kept in a box, nor one that cannot continue a conversation");
  assert.deepStrictEqual([off(t), t.el("spawn-foot-hint").textContent], [true, "Pick the project it ran in"]);
  await t.submit();
  t.el("spawn").dispatchEvent({ type: "submit" });
  await settle();
  assert.deepStrictEqual(sent(t), []);
  await t.pick(t.el("agent"), "boxonly");
  assert.strictEqual(t.el("agent").value, "", "a project that may not is put back");
  t.list()[names().indexOf("ops")].click();
  await settle();
  assert.deepStrictEqual([t.el("agent").value, off(t), t.el("spawn-foot-hint").textContent], ["ops", false, ""]);
  assert.deepStrictEqual([t.run("getCwd()"), t.run("spawnWhere().runtime"), t.el("tierpick").dataset.value], ["/home/user/web/api", "host", "host"], "the folder stays the conversation's");
  assert.strictEqual(t.run("getOptions()").effort, "high");
  await t.submit();
  assert.strictEqual(sent(t)[0][1].form.agent, "ops");
  const none = page({ profiles: [P("boxonly", { host_block: "Box only" })] });
  await resume(none, HOST());
  assert.ok(none.el("spawn-plist").textContent.includes("No project here can run it on Host"));
  assert.strictEqual(off(none), true);
});

test("Host: what the run drops is said and confirmed as in New session, and the login choice goes with it", async () => {
  const t = page({ profiles: [P("ops", { runtime: "host", host_drops: ["GitHub binding"] })] });
  await resume(t, FORM({ agent: "ops", runtime: "host" }));
  assert.ok(t.shown(t.el("tierpick-host")) && t.el("tierpick-host").textContent.includes("GitHub"));
  await t.submit();
  assert.strictEqual(sent(t)[0][1].form.host_drops_bindings, true);
});

test("the gate: a project that is gone or kept in a box, and no boxes on this machine, are said and stop Resume", async () => {
  const why = async (o, form) => {
    const t = page(o);
    await resume(t, form);
    await t.submit();
    assert.deepStrictEqual([off(t), sent(t).length], [true, 0]);
    return t.el("spawn-foot-hint").textContent;
  };
  assert.strictEqual(await why({}, FORM({ agent: "deleted" })), "The project deleted is gone");
  assert.strictEqual(await why({}, FORM({ agent: "boxonly", runtime: "host" })), "This project is set to run in a box only");
  assert.strictEqual(await why({ meta: { box_runtime: "" } }, FORM()), "Boxes are unavailable, and this ran in a box");
});

test("a project that goes away while the form is open: never another one in its place", async () => {
  const t = page();
  await resume(t, FORM());
  t.box.offered = PROFILES().filter((p) => p.name !== "web");
  await t.run("refreshProfilesQuiet()");
  await settle();
  assert.deepStrictEqual([off(t), t.el("spawn-foot-hint").textContent], [true, "The project web is gone"]);
  await t.run("loadProfiles(false)");
  assert.deepStrictEqual([t.el("agent").value, off(t)], ["web", true]);
  const u = page();
  await resume(u, HOST());
  await u.run("loadProfiles(false)");
  assert.strictEqual(u.el("agent").value, "", "a refetch picks none either");
  await u.pick(u.el("agent"), "web");
  u.box.offered = PROFILES().filter((p) => p.name !== "web");
  await u.run("loadProfiles(false)");
  assert.strictEqual(u.el("agent").value, "");
});

test("a conversation that ran on Host needs no boxes on this machine", async () => {
  const t = page({ meta: { box_runtime: "" }, profiles: [P("web", { runtime_asked: "box" })] });
  await resume(t, FORM({ runtime: "host" }));
  assert.deepStrictEqual([off(t), t.shown(t.el("runtime-row")), t.cards().length], [false, true, 1]);
  await t.submit();
  assert.strictEqual(sent(t).length, 1);
});

test("the projects could not be read again: what was typed in a plain form is still not this conversation's", async () => {
  let down = false;
  const t = page({ api: (u) => { if (u === "/api/profiles" && down) throw err(502, "", "down"); } });
  await t.open("web");
  await effort(t, "low");
  await t.pick(t.ctrl("model"), "opus");
  t.run('closeDialog("spawn-modal")');
  down = true;
  await resume(t, FORM());
  assert.deepStrictEqual([t.run("getOptions()").model, t.run("getOptions()").effort], ["sonnet", "high"]);
});

test("the box image step closes the form and keeps no first message from it", async () => {
  const t = page();
  t.run('spawnPromptDraft = "kept words"; imageBannerSetup = async () => {}; imageBannerJob = { state: "running" };');
  await resume(t, FORM());
  await t.run("spawnNextDeps({ inDialog: true }).setupImage()");
  await settle();
  assert.deepStrictEqual([t.dlg.open, t.run("spawnPromptDraft")], [false, "kept words"]);
});

test("closed while Docker is asked about again: nothing starts", async () => {
  let wait = null;
  const down = { box_runtime: "runc", box_daemon_reason: "Docker is not running" };
  const t = page({ meta: down, api: (u) => (u === "/api/meta" && wait ? new Promise((r) => { wait = () => r({ box_runtime: "runc" }); }) : undefined) });
  await resume(t, FORM());
  assert.strictEqual(off(t), true);
  wait = () => {};
  t.el("spawn").dispatchEvent({ type: "submit" });
  await settle();
  t.run('closeDialog("spawn-modal")');
  wait();
  await settle();
  assert.deepStrictEqual(t.posts(), []);
});

test("a window made narrow, or a start begun, while the projects are read: the form does not open", async () => {
  for (const change of [(t) => { t.box.innerWidth = 390; }, (t) => t.run("spawnBusy = true")]) {
    let go;
    const t = page({ api: (u) => (u === "/api/profiles" ? new Promise((r) => { go = () => r(PROFILES()); }) : undefined) });
    const opened = resume(t, FORM());
    await settle();
    change(t);
    go();
    assert.strictEqual(await opened, false);
    assert.deepStrictEqual([!!t.dlg.open, t.run("globalThis.spawnResume || null")], [false, null]);
  }
});

test("a folder that cannot be used is said without asking for another one", async () => {
  const t = page();
  await resume(t, FORM());
  for (const refused of ["home", "secrets", "system"]) {
    t.box.c = { path: WEB.cwd, would_add: true, refused, git_repo: "", vm_visible: true };
    t.run("setSpawnWsCheck(c)");
    assert.doesNotMatch(t.dlg.textContent, /[Pp]ick (another|a project) folder/, refused);
    assert.doesNotMatch(t.el("spawn-ws-check").textContent, /root/, "a resume adds no root");
  }
  t.box.c = { path: WEB.cwd, would_add: false, refused: "", git_repo: "", vm_visible: false, vm_reason: "not_shared", kind: "colima" };
  t.run("setSpawnWsCheck(c)");
  assert.doesNotMatch(t.dlg.textContent, /[Pp]ick (another|a project) folder|pick another/);
});

test("sharing the folder from the form keeps no draft: it would come back as a new session", async () => {
  const t = page({ api: (u) => { if (u === "/api/past-sessions/resume") throw err(400, "not_shared", "the box VM cannot see this folder", { path: WEB.cwd }); } });
  await resume(t, FORM());
  await t.submit();
  assert.deepStrictEqual([t.dlg.open, t.el("spawn-notshared").hidden], [true, false]);
  t.el("spawn-notshared").querySelector("button").click();
  await settle();
  assert.deepStrictEqual([t.dlg.open, t.box.opened, Object.keys(t.box.store).concat(Object.keys(t.box.session)), t.run("globalThis.spawnResume")], [false, ["settings vmfolders"], [], null]);
});

test("an account with no token: the token goes on that account, and no other one is offered", async () => {
  const t = page({ accounts: [ACCOUNTS[0], { name: "work", login_state: "logged_out" }, ACCOUNTS[2]], profiles: [P("web", { box_claude_credential: "no" })] });
  t.run("boxLoginMount = (el, o) => { globalThis.mounted = [o.account, o.forAccount]; };");
  await resume(t, FORM());
  const hint = t.el("spawn-acct-hint");
  assert.ok(hint.textContent.startsWith("work has no Claude token"), hint.textContent);
  assert.deepStrictEqual(hint.querySelectorAll("button").map((b) => b.textContent), ["Paste a setup-token"]);
  hint.querySelector("button").click();
  assert.deepStrictEqual([...t.box.mounted], ["work", undefined]);
});

test("a locked store is unlocked in the form, and Retry resumes", async () => {
  let locked = true;
  const t = page({ api: (u) => { if (u === "/api/past-sessions/resume" && locked) throw err(423, "store_locked", "the credential store is locked"); } });
  t.run("renderUnlockForm = (slot, done) => { globalThis.unlocked = done; };");
  await resume(t, FORM());
  await effort(t, "low");
  await t.submit();
  assert.deepStrictEqual([t.dlg.open, t.el("spawn-unlock").hidden, off(t), t.go().textContent], [true, false, false, "ResumeCtrl+↵"]);
  locked = false;
  t.box.unlocked();
  t.el("spawn-unlock").querySelectorAll("button").find((b) => b.textContent === "Retry").click();
  await settle();
  assert.deepStrictEqual(sent(t).map(([u, b]) => [u, b.form.options.effort]), [["/api/past-sessions/resume", "low"], ["/api/past-sessions/resume", "low"]]);
  assert.strictEqual(t.dlg.open, false);
});

test("a refusal keeps the form open with its sentence; needs_copy opens no copy dialog and nothing is sent twice", async () => {
  const cases = [[400, "needs_copy", "a box needs its own copy of this git folder", { repo: "/home/user/web" }], [409, "conversation_busy", "this conversation is being resumed"], [410, "resume_gone", "the folder this ran in is gone"],
    [409, "needs_form", "this Host run would now drop GitHub"], [400, "account_no_token", "the account work has no token"], [404, "", "this conversation is not listed any more"], [500, "", "boom"], [503, "vm_restarting", "the box VM is restarting"],
    [400, "box_unavailable", "Docker is not running"]];
  for (const [status, code, msg, more] of cases) {
    const t = page({ api: (u) => { if (u === "/api/past-sessions/resume") throw err(status, code, msg, more); } });
    t.run('spawnPromptDraft = "kept words"');
    await resume(t, FORM());
    t.type(t.el("sess-name"), "mine");
    await t.submit();
    assert.strictEqual(t.dlg.open, true, code || String(status));
    assert.notStrictEqual(t.err(), "", code || String(status));
    if (status !== 500 && code !== "box_unavailable") assert.ok(t.err().toLowerCase().includes(msg.toLowerCase().slice(0, 20)), code + ": " + t.err());
    assert.deepStrictEqual([sent(t).length, off(t), t.go().textContent, t.el("sess-name").value, t.box.toasts], [1, false, "ResumeCtrl+↵", "mine", []], code || String(status));
    assert.deepStrictEqual(fixed(t), WEB, code);
    assert.strictEqual(t.run("spawnPromptDraft"), "kept words");
  }
});

test("a conversation that is open already: the form closes and its session is shown", async () => {
  const t = page({ api: (u) => { if (u === "/api/past-sessions/resume") throw err(409, "conversation_open", "this conversation is open in another session", { session_id: "s-9" }); } });
  t.run('lastSessions = [{ id: "s-9", name: "live", status: "running" }]');
  await resume(t, FORM());
  await t.submit();
  assert.strictEqual(t.dlg.open, false);
  assert.deepStrictEqual(t.box.opened, ["s-9"]);
  assert.strictEqual(t.run("globalThis.spawnResume"), null);
});

test("an agent that may still run: the form stays with the sentence and a link to that session", async () => {
  const say = "the last session of this conversation has ended";
  const t = page({ api: (u) => { if (u === "/api/past-sessions/resume") throw err(409, "agent_left", say, { session_id: "s-9" }); } });
  t.run('lastSessions = [{ id: "s-9", name: "old", exited: true }]');
  await resume(t, FORM());
  await t.submit();
  assert.deepStrictEqual([t.dlg.open, t.box.opened, off(t)], [true, [], false]);
  assert.ok(t.err().startsWith("The last session of this conversation has ended"), t.err());
  t.el("spawn-err").querySelectorAll("button").find((b) => b.textContent === "Show that session").click();
  await settle();
  assert.deepStrictEqual([t.dlg.open, t.box.opened, t.run("globalThis.spawnResume")], [false, ["s-9"], null]);
});

test("closed while it starts: a plain form opened meanwhile is not touched by its answer", async () => {
  for (const ok of [true, false]) {
    let answer;
    const t = page({ api: (u) => (u === "/api/past-sessions/resume" ? new Promise((res, rej) => { answer = () => (ok ? res({ id: "new-1", name: "n" }) : rej(err(410, "resume_gone", "the folder is gone"))); }) : undefined) });
    await resume(t, FORM());
    await t.submit();
    assert.strictEqual(t.go().textContent, "Resuming…");
    t.run('closeDialog("spawn-modal")');
    await t.open("web");
    t.type(t.el("sess-name"), "plain one");
    answer();
    await settle();
    assert.deepStrictEqual([t.dlg.open, t.el("sess-name").value, t.err(), t.go().textContent], [true, "plain one", "", "Start sessionCtrl+↵"]);
    assert.strictEqual(t.box.toasts.filter(([, bad]) => bad).length, ok ? 0 : 1);
  }
});

test("from the Past sessions row to the resumed session; while another start is under way the row says so", async () => {
  const row = { place: "box:web", id: "id-1", title: "Fix the login", state: "form", reason: "Permission mode is now Bypass", project: "web", ended_at: 1 };
  const t = page({ api: (u) => (u.startsWith("/api/past-sessions/item") ? { form: FORM() } : u === "/api/past-sessions" ? { sessions: [row] } : undefined) });
  t.box.row = row;
  t.run("spawnBusy = true");
  await t.run("pastResume(row)");
  assert.deepStrictEqual([!!t.dlg.open, t.run("globalThis.spawnResume || null")], [false, null]);
  assert.deepStrictEqual(t.box.toasts.map(([m]) => m), ["Another session is starting. Try again when it is open."]);
  t.run("spawnBusy = false");
  await t.run("pastResume(row)");
  await settle();
  assert.deepStrictEqual([t.dlg.open, t.el("spawn-resume").textContent], [true, "Continues: Fix the loginPermission mode is now Bypass"]);
  await t.submit();
  assert.deepStrictEqual(sent(t).map(([u, b]) => [u, b.place, b.id]), [["/api/past-sessions/resume", "box:web", "id-1"]]);
});

test("the phone never has it: it does not open there, and a window made that narrow closes it", async () => {
  const t = page({ width: 390 });
  assert.strictEqual(await resume(t, FORM()), false);
  assert.strictEqual(!!t.dlg.open, false);
  assert.ok(!t.box.asked.includes("/api/profiles"), "it asks nothing");
  await t.open("web");
  assert.strictEqual(t.el("spawn-resume").hidden, true);
  await t.submit();
  assert.deepStrictEqual(sent(t).map(([u, b]) => [u, b.agent, b.cwd]), [["/api/sessions", "web", "/home/user/web"]]);
  const d = page();
  await resume(d, FORM());
  d.box.innerWidth = 390;
  for (const fn of d.media) fn({ matches: true });
  await settle();
  assert.deepStrictEqual([d.dlg.open, d.run("globalThis.spawnResume")], [false, null]);
});
