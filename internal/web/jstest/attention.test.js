"use strict";
// Replies are ON for the assertions below; the kill-switch group at the end turns them off.
globalThis.repliesEnabled = true;
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { notifyBodyFor } = require("../static/notifymodel.js");
const { needsYou, attentionClass, sessionDot, tabNeedWhy, needLabel, cardContent, needsTransitions, NEEDS_REARM_MS, notifyAvailability, notifyRowCopy, isSafariUA, notifyChecked, notifyPoll, sha256Hex, answerState, answerErrorText, refusalText, staleExpanded, maskHint, ssoDoneKeep, ASK_RUNES_MAX, askCut, ASK_REPLIES_OFF_REASON, ASK_STRIP_REPLIES_OFF_REASON, ASK_STRIP_CUT_REPLIES_OFF_REASON, askStripReason } = require("../static/attention.js");

test("needLabel names the two needs, and nothing that is not waiting", () => {
  assert.strictEqual(needLabel({ activity: "waiting", need: "ask" }), "asks");
  assert.strictEqual(needLabel({ activity: "waiting", need: "turn" }), "your turn");
  assert.strictEqual(needLabel({ activity: "waiting" }), "");
  assert.strictEqual(needLabel({ activity: "working", need: "ask" }), "");
  assert.strictEqual(needLabel(null), "");
});

test("ask card shows what the agent wants to run, and no reply path", () => {
  const c = cardContent({ activity: "waiting", need: "ask", ask: "Bash(rm -rf build)", claude: true, replyable: true, summary: "x" });
  assert.deepEqual(c, { text: "Bash(rm -rf build)", ask: true, reply: false, enableReplies: false });
});

test("ask card without ask text falls back to the summary", () => {
  assert.strictEqual(cardContent({ activity: "waiting", need: "ask", claude: true, summary: "may I?" }).text, "may I?");
});

test("turn card offers a reply field only when replies are enabled", () => {
  assert.deepEqual(cardContent({ activity: "waiting", need: "turn", claude: true, replyable: true, summary: "done" }),
    { text: "done", ask: false, reply: true, enableReplies: false });
  assert.deepEqual(cardContent({ activity: "waiting", need: "turn", claude: true, replyable: false, summary: "done" }),
    { text: "done", ask: false, reply: false, enableReplies: true });
});

test("claude waiting with no need (transcript unreadable) is Open only, like non-claude", () => {
  const c = cardContent({ activity: "waiting", claude: true, replyable: true });
  assert.deepEqual(c, { text: "Waiting for input.", ask: false, reply: false, enableReplies: false });
});

test("non-claude waiting card offers Open only", () => {
  assert.deepEqual(cardContent({ activity: "waiting", claude: false, replyable: true, summary: "" }),
    { text: "Waiting for input.", ask: false, reply: false, enableReplies: false });
});

// The title and favicon are functions of a state now (notifymodel.js titleState/faviconSvg, #177);
// the full table is in notifymodel.test.js. These pin the two numbers the old (N) helper got
// wrong: a finished turn is not "(N)", and a sign-in source is one cause.
const nm = require("../static/notifymodel.js");
test("the title counts blocked causes with (N) and a finished turn with a check mark", () => {
  const sys = { lastOkAt: 1, failSince: null, signedOut: false };
  const ask = { id: "a", activity: "waiting", need: "ask", ask: "Bash(x)" };
  const turn = { id: "t", activity: "waiting", need: "turn" };
  assert.strictEqual(nm.titleState([], sys, "DEV", 2).title, "[DEV] CuliBox");
  assert.strictEqual(nm.titleState([ask, turn], sys, "DEV", 2).title, "(1) [DEV] CuliBox");
  assert.strictEqual(nm.titleState([turn], sys, "", 2).title, "\u27131 CuliBox");
});

const W = (id) => ({ id, activity: "waiting" });
const B = (id) => ({ id, activity: "working" });
// seeded: the state after a first poll that saw nothing waiting.
const seeded = (now = 0) => needsTransitions(null, [], now).next;

test("the first poll after load only seeds — no notification for already-waiting sessions", () => {
  const r = needsTransitions(null, [W("a"), B("b")], 0);
  assert.deepEqual(r.fired, []);
  assert.deepEqual([...r.next.ids], ["a"]);
});

test("a session that becomes waiting fires exactly once", () => {
  let r = needsTransitions(seeded(), [W("a")], 3000);
  assert.deepEqual(r.fired.map((s) => s.id), ["a"]);
  r = needsTransitions(r.next, [W("a")], 6000);
  assert.deepEqual(r.fired, []);
});

test("waiting -> sustained working -> waiting fires again", () => {
  let r = needsTransitions(null, [W("a")], 0);
  r = needsTransitions(r.next, [B("a")], 3000);
  assert.deepEqual(r.fired, []);
  for (let t = 6000; t < 3000 + NEEDS_REARM_MS; t += 3000) r = needsTransitions(r.next, [B("a")], t);
  r = needsTransitions(r.next, [W("a")], 3000 + NEEDS_REARM_MS);
  assert.deepEqual(r.fired.map((s) => s.id), ["a"]);
});

// Activity decided by the PTY-silence fallback, or by the agent's own status.
const Wp = (id) => ({ id, activity: "waiting", activity_source: "pty" });
const Bp = (id) => ({ id, activity: "working", activity_source: "pty" });
const Wa = (id) => ({ id, activity: "waiting", activity_source: "agent" });
const Ba = (id) => ({ id, activity: "working", activity_source: "agent" });

test("pty fallback: one waiting period fires once even if a working blip lands in between (#77)", () => {
  let r = needsTransitions(seeded(), [Wp("a")], 3000);
  assert.deepEqual(r.fired.map((s) => s.id), ["a"]);
  // A false "working" (a repaint read as work) is visible for 7-13 s.
  for (const t of [6000, 9000, 12000, 15000]) r = needsTransitions(r.next, [Bp("a")], t);
  r = needsTransitions(r.next, [Wp("a")], 18000);
  assert.deepEqual(r.fired, []);
  // ...and a second short blip right after is absorbed the same way.
  r = needsTransitions(r.next, [Bp("a")], 21000);
  r = needsTransitions(r.next, [Wp("a")], 24000);
  assert.deepEqual(r.fired, []);
});

test("pty fallback: the hysteresis is per session: another session's first wait still fires", () => {
  let r = needsTransitions(seeded(), [Wp("a"), Bp("b")], 3000);
  r = needsTransitions(r.next, [Bp("a"), Bp("b")], 6000);
  r = needsTransitions(r.next, [Wp("a"), Wp("b")], 9000);
  assert.deepEqual(r.fired.map((s) => s.id), ["b"]);
});

test("agent status: a second prompt 5 s after approving the first fires again", () => {
  // The agent's status flips exactly at turn boundaries: no blip to debounce.
  let r = needsTransitions(seeded(), [Wa("a")], 3000);
  assert.deepEqual(r.fired.map((s) => s.id), ["a"]);
  r = needsTransitions(r.next, [Ba("a")], 6000);
  r = needsTransitions(r.next, [Wa("a")], 9000);
  assert.deepEqual(r.fired.map((s) => s.id), ["a"]);
});

test("agent status: an 8 s turn ending in waiting fires again", () => {
  let r = needsTransitions(seeded(), [Wa("a")], 3000);
  for (const t of [6000, 9000]) r = needsTransitions(r.next, [Ba("a")], t);
  r = needsTransitions(r.next, [Wa("a")], 12000);
  assert.deepEqual(r.fired.map((s) => s.id), ["a"]);
});

test("a session that leaves the list forgets its waiting period", () => {
  let r = needsTransitions(seeded(), [W("a")], 3000);
  r = needsTransitions(r.next, [], 6000);
  r = needsTransitions(r.next, [W("a")], 9000);
  assert.deepEqual(r.fired.map((s) => s.id), ["a"]);
});

test("idle, done and unknown states never fire", () => {
  const r = needsTransitions(seeded(), [{ id: "a", activity: "idle" }, { id: "b", activity: "done" }, { id: "c" }], 3000);
  assert.deepEqual(r.fired, []);
});

test("notifyAvailability names the state: insecure, unsupported, denied or ready", () => {
  // UI plan 4 Task 8 (#174, F39): the row says WHY it is off, so the state is named, not only the switch.
  const at = (secure, perm) => { const a = notifyAvailability(secure, perm); return [a.enabled, a.state]; };
  assert.deepEqual(at(false, "default"), [false, "insecure"]);
  assert.deepEqual(at(true, "unsupported"), [false, "unsupported"]);
  assert.deepEqual(at(true, "denied"), [false, "denied"]);
  assert.deepEqual(at(true, "default"), [true, "ready"]);
  assert.deepEqual(at(true, "granted"), [true, "ready"]);
  // An http page is an http page whatever the browser says about Notification: HTTPS is the way out either way.
  assert.deepEqual(at(false, "unsupported"), [false, "insecure"]);
  assert.deepEqual(at(false, "denied"), [false, "insecure"]);
  // `reason` stays for a caller that reads it: the first sentence of the row's paragraph, and none when ready.
  assert.strictEqual(notifyAvailability(false, "default").reason, "Not available at this address.");
  assert.strictEqual(notifyAvailability(true, "denied").reason, "This browser has blocked notifications for this address.");
  assert.strictEqual(notifyAvailability(true, "unsupported").reason, "This browser does not support notifications.");
  assert.strictEqual(notifyAvailability(true, "default").reason, "");
});

test("notifyRowCopy, http origin: says it is not available here, names the page, and gives the two ways out (M8.1 a)", () => {
  const c = notifyRowCopy("insecure", false, "http://192.0.2.10:8899", undefined, true);
  assert.strictEqual(c.para, "Not available at this address. Browsers allow notifications only on https:// or localhost pages, and this page is http://192.0.2.10:8899.");
  assert.deepEqual(c.paraMono, ["https://", "http://192.0.2.10:8899"], "the parts of the paragraph that are machine text, in order");
  assert.strictEqual(c.heading, "How to enable");
  assert.strictEqual(c.helper, "");
  assert.strictEqual(c.checkAgain, false);
  assert.deepEqual(c.steps, [
    { text: "On the machine CuliBox runs on, open http://127.0.0.1:8899. Localhost counts as secure.", mono: ["http://127.0.0.1:8899"] },
    { text: "From another device, put HTTPS in front of CuliBox yourself, for example tailscale serve or your own reverse proxy, and open that https:// address.", mono: ["tailscale serve", "https://"] },
  ]);
  // The monospaced parts really are in the text, in the order the painter will meet them.
  for (const t of [{ text: c.para, mono: c.paraMono }, ...c.steps]) {
    let at = 0;
    for (const m of t.mono) { const i = t.text.indexOf(m, at); assert.ok(i >= 0, m + " is in: " + t.text); at = i + m.length; }
  }
  // Whether the user is opted in changes nothing on a page that cannot ask.
  assert.deepEqual(notifyRowCopy("insecure", true, "http://192.0.2.10:8899", undefined, true), c);
});

test("notifyRowCopy, http origin on a loopback listener: keeps the 127.0.0.1 step with the page's port", () => {
  const c = notifyRowCopy("insecure", false, "http://192.0.2.10:8899", undefined, true);
  assert.deepEqual(c.steps.map((s) => s.text), [
    "On the machine CuliBox runs on, open http://127.0.0.1:8899. Localhost counts as secure.",
    "From another device, put HTTPS in front of CuliBox yourself, for example tailscale serve or your own reverse proxy, and open that https:// address.",
  ]);
});
test("notifyRowCopy, http origin on a non-loopback listener, or one nobody has said yet: only the https step", () => {
  for (const lb of [false, undefined, null, "true"]) {
    const c = notifyRowCopy("insecure", false, "http://192.0.2.10:8899", undefined, lb);
    assert.equal(c.steps.length, 1, String(lb));
    assert.match(c.steps[0].text, /^From another device, put HTTPS in front of CuliBox yourself/);
    assert.ok(!JSON.stringify(c).includes("127.0.0.1"), "no loopback address anywhere: " + String(lb));
    assert.equal(c.heading, "How to enable");
  }
});

test("notifyRowCopy, http origin: the localhost address keeps the page's port, and has none when the page has none", () => {
  const step = (origin) => notifyRowCopy("insecure", false, origin, undefined, true).steps[0].text;
  assert.strictEqual(step("http://192.0.2.10:8899"), "On the machine CuliBox runs on, open http://127.0.0.1:8899. Localhost counts as secure.");
  // No port (the default 80): http://127.0.0.1, not http://127.0.0.1:
  assert.strictEqual(step("http://box.example"), "On the machine CuliBox runs on, open http://127.0.0.1. Localhost counts as secure.");
  assert.strictEqual(step("http://box.example:80"), "On the machine CuliBox runs on, open http://127.0.0.1. Localhost counts as secure.");
  // Any other port, a name that is not an address, an IPv6 host: the port is the page's own.
  assert.strictEqual(step("http://box.tailnet.ts.net:3000"), "On the machine CuliBox runs on, open http://127.0.0.1:3000. Localhost counts as secure.");
  assert.strictEqual(step("http://[fd7a:115c::1]:8899"), "On the machine CuliBox runs on, open http://127.0.0.1:8899. Localhost counts as secure.");
  // A page that does not say where it is (or text that is not an origin) makes no claim about the port or the address.
  for (const o of ["", undefined, null, "null", "not a url"]) {
    const c = notifyRowCopy("insecure", false, o, undefined, true);
    assert.strictEqual(c.steps[0].text, "On the machine CuliBox runs on, open http://127.0.0.1. Localhost counts as secure.", String(o));
    assert.strictEqual(c.para, "Not available at this address. Browsers allow notifications only on https:// or localhost pages.", String(o));
    assert.deepEqual(c.paraMono, ["https://"], String(o));
  }
});

test("notifyRowCopy, blocked in the browser: only the browser can undo it, per browser, and Check again (M8.1 d)", () => {
  const c = notifyRowCopy("denied", false, "http://127.0.0.1:8899");
  assert.strictEqual(c.para, "This browser has blocked notifications for this address. Only the browser can undo that:");
  assert.strictEqual(c.heading, "");
  assert.strictEqual(c.helper, "");
  assert.strictEqual(c.checkAgain, true);
  assert.deepEqual(c.steps, [
    { lead: "Chrome, Edge:", text: "click the icon left of the address, set Notifications to Allow, then reload." },
    { lead: "Firefox:", text: "click the icon left of the address and clear the Notifications block, then reload." },
    { lead: "Safari:", text: "Safari \u203a Settings \u203a Websites \u203a Notifications, set this address to Allow." },
  ]);
  assert.deepEqual(c.paraMono, []);
});

test("notifyRowCopy, available: one line that says what it does and that it is per browser (M8.1 b, c)", () => {
  const on = "When this tab is not focused: blocked on you, done, ended. This browser only.";
  const c = notifyRowCopy("ready", true, "https://box.example");
  assert.strictEqual(c.helper, on);
  assert.deepEqual([c.para, c.heading, c.steps, c.checkAgain, c.paraMono], ["", "", [], false, []]);
  // Off: the same line, then what turning it on does. All three classes are named: Ended fires now (UI plan 7, DD A3).
  assert.strictEqual(notifyRowCopy("ready", false, "https://box.example").helper, on + " Your browser asks for permission when you turn it on.");
  // Permission already granted and the switch off: turning it on asks nothing, so the line does not say it will.
  assert.strictEqual(notifyRowCopy("ready", false, "https://box.example", "granted").helper, on);
  assert.strictEqual(notifyRowCopy("ready", false, "https://box.example", "default").helper, on + " Your browser asks for permission when you turn it on.");
});

test("notifyRowCopy, no Notification in this browser: says so and nothing else", () => {
  const c = notifyRowCopy("unsupported", false, "https://box.example");
  assert.strictEqual(c.helper, "This browser does not support notifications.");
  assert.deepEqual([c.para, c.heading, c.steps, c.checkAgain], ["", "", [], false]);
});

test("notifyRowCopy is a pure function: the same input gives the same copy, and no call shares an object", () => {
  const a = notifyRowCopy("denied", false, "http://x:1");
  const b = notifyRowCopy("denied", false, "http://x:1");
  assert.deepEqual(a, b);
  a.steps.push({ text: "x" });
  assert.strictEqual(notifyRowCopy("denied", false, "http://x:1").steps.length, 3);
  assert.deepEqual(notifyRowCopy("nonsense", false, "http://x:1"), notifyRowCopy("unsupported", false, "http://x:1"), "an unknown state is the quiet one, not a thrown error");
});

test("the notification copy is the approved wording: no 'when an agent needs you', no 'Requires HTTPS'", () => {
  // F39/F47: both strings were wrong (the first promised more than fires today, the second gave no way out).
  const fs = require("node:fs");
  const path = require("node:path");
  for (const f of ["app.js", "attention.js"]) {
    const src = fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
    assert.ok(!/when an agent needs you/i.test(src), f + " still says 'when an agent needs you'");
    assert.ok(!/Requires HTTPS/i.test(src), f + " still says 'Requires HTTPS'");
  }
});

test("notifyChecked is false unless permission is granted", () => {
  assert.strictEqual(notifyChecked(true, "granted"), true);
  assert.strictEqual(notifyChecked(true, "denied"), false);   // revoked in the browser after opting in
  assert.strictEqual(notifyChecked(true, "default"), false);
  assert.strictEqual(notifyChecked(false, "granted"), false);
});

// notifyBody is retired (R3): notifymodel.js notifyBodyFor/askTool own the body, and
// notifymodel.test.js pins it (an ask never leaks the summary or a whole ask; Done shows no summary
// unless the message pref is on).

test("notifyPoll: a call before the first successful list does not seed prevIds", () => {
  // Simulates initEnv's title refresh firing before /api/sessions has ever
  // resolved: loaded=false must hand prevIds back untouched (no seeding off
  // the empty lastSessions placeholder) and must never report a transition.
  let r = notifyPoll(false, null, [], 0);
  assert.deepEqual(r, { next: null, fired: [] });
  r = notifyPoll(false, null, [W("a")], 0); // even if a stray list were passed
  assert.deepEqual(r, { next: null, fired: [] });
  // Once the real list lands (loaded flips true), the real first poll still
  // seeds normally — nothing was consumed by the not-loaded calls above.
  r = notifyPoll(true, r.next, [W("a"), B("b")], 3000);
  assert.deepEqual(r.fired, []);
  assert.deepEqual([...r.next.ids], ["a"]);
});

test("notifyPoll: once loaded, behaves exactly like needsTransitions", () => {
  const r = notifyPoll(true, seeded(), [W("a")], 3000);
  assert.deepEqual(r.fired.map((s) => s.id), ["a"]);
});

// Known vectors (FIPS 180-2 + the padding boundaries 55/56/64 bytes) and the
// cross-language vector Go's TestAnswerHashMatchesTheWebClientVector pins.
test("sha256Hex matches known vectors", () => {
  const v = [
    ["", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"],
    ["abc", "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"],
    ["abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq", "248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1"],
    ["a".repeat(55), "9f4390f8d30c2dd92ec9f095b65e2b9ae9b0a925a5258e241c9f1e910f734318"],
    ["a".repeat(56), "b35439a4ac6f0948b6d6f9e3c6af0f5f590ce20f1bde7090ef7970686ec6738a"],
    ["a".repeat(64), "ffe054fe7ae0cb6dc65c3af9b61d5209f439851db43d0ba5997337df154668eb"],
    ["x".repeat(4096), "a2e659dacb4691e887ac0139f8893d04764ee197d70fb73d3190d56113d18e3e"],
    ["Bash(rm -rf build) — é ü 漢 😀", "b8c0c145bfbc2ff37428ec2d15dc9ac3c6bf196fa6e8340756f91ec23d84166a"],
    ["Bash(echo 'it'\"s\" $(date) `id`)", "680035fbd7b3950cf3c89f1d80a39c5ecc5f8ed78cd8bfdd105ad8eece43046f"],
  ];
  for (const [input, want] of v) assert.strictEqual(sha256Hex(input), want, input.slice(0, 20));
});

test("answerState: Yes/No unlock only once the full command on screen was expanded", () => {
  const ask = { need: "ask", replyable: true, claude: true, activity: "waiting", ask_full: "Bash(touch a)" };
  // F51: the reason Yes/No are disabled is a visible line, and the tooltip keeps it too.
  assert.deepStrictEqual(answerState(ask, false, undefined),
    { show: true, enabled: false, title: "Expand to see the full command first", note: "", reason: "Expand to see the full command first" });
  assert.deepStrictEqual(answerState(ask, true, "Bash(touch a)"), { show: true, enabled: true, title: "", note: "", reason: "" });
  // Changed underneath (the next prompt arrived while expanded): read it again.
  const changed = answerState(ask, true, "Bash(touch b)");
  assert.strictEqual(changed.enabled, false);
  assert.match(changed.title, /changed/);
  assert.strictEqual(changed.reason, changed.title, "a disabled Yes/No always says why on screen");
  assert.strictEqual(answerState({ ...ask, replyable: false }, true, "Bash(touch a)").show, false);
  const tooLong = answerState({ ...ask, ask_full: undefined }, true, "");
  assert.strictEqual(tooLong.show, false);
  assert.match(tooLong.note, /terminal/);
  assert.strictEqual(tooLong.reason, "", "the note is that case's visible line");
  assert.deepStrictEqual(answerState({ ...ask, need: "turn" }, true, "Bash(touch a)"), { show: false, enabled: false, title: "", note: "", reason: "" });
  assert.strictEqual(answerState(null, true, "").show, false);
});

test("askCut: exactly 80 runes ending in the ellipsis is cut; anything else is not (#145)", () => {
  assert.equal(askCut("Bash(" + "x".repeat(74) + "…"), true);        // exactly 80 runes
  assert.equal(askCut("Bash(" + "x".repeat(73) + "…"), false);       // 79 runes: not what the server cuts to
  assert.equal(askCut("Bash(" + "x".repeat(75)), false);             // 80 runes, no ellipsis
  assert.equal(askCut("Bash(" + "x".repeat(79)), false);             // longer, no ellipsis: not a server cut
  assert.equal(askCut(""), false); assert.equal(askCut(undefined), false);
  assert.equal(askCut("Bash(" + "é".repeat(74) + "…"), true);        // counted in runes, not bytes
});
test("ASK_RUNES_MAX mirrors askMax in peek.go (#145)", () => {
  const go = fs.readFileSync(path.join(__dirname, "../../session/peek.go"), "utf8");
  assert.equal(Number(/const askMax = (\d+)/.exec(go)[1]), ASK_RUNES_MAX);
});
test("askStripReason: only the replies-off reason changes, and a cut ask says it is cut (#145)", () => {
  const cut = { ask: "Bash(" + "x".repeat(74) + "…" };
  assert.equal(askStripReason(cut, ASK_REPLIES_OFF_REASON), ASK_STRIP_CUT_REPLIES_OFF_REASON);
  assert.equal(askStripReason({ ask: "Bash(ls)" }, ASK_REPLIES_OFF_REASON), ASK_STRIP_REPLIES_OFF_REASON);
  assert.equal(askStripReason(null, ASK_REPLIES_OFF_REASON), ASK_STRIP_REPLIES_OFF_REASON);
  assert.equal(askStripReason(cut, "Expand to see the full command first"), "Expand to see the full command first");
  assert.equal(askStripReason(cut, ""), "");
  assert.match(ASK_STRIP_REPLIES_OFF_REASON, /"replies_enabled": true in config\.json and restart CuliBox/);
  assert.match(ASK_STRIP_CUT_REPLIES_OFF_REASON, /^Command is cut · the terminal shows all of it · /);
});

test("answerState: with remote replies off an ask says why it has no Yes/No (F50)", () => {
  const ask = { need: "ask", replyable: true, claude: true, activity: "waiting", ask_full: "Bash(touch a)" };
  const prev = globalThis.repliesEnabled;
  try {
    globalThis.repliesEnabled = false;
    const want = { show: false, enabled: false, title: "", note: "", reason: "Answer in the terminal · remote replies are off" };
    assert.strictEqual(ASK_REPLIES_OFF_REASON, want.reason, "the phone's line is today's text, named");
    assert.deepStrictEqual(answerState(ask, false, undefined), want);
    assert.deepStrictEqual(answerState(ask, true, "Bash(touch a)"), want, "expanded or not");
    // The kill switch closes the path whatever the session's own opt-in says.
    assert.deepStrictEqual(answerState({ ...ask, replyable: false }, false, undefined), want);
    assert.deepStrictEqual(answerState({ ...ask, ask_full: undefined }, false, undefined), want);
    // Only an ask has a Yes/No to explain: a turn or no session says nothing.
    assert.strictEqual(answerState({ ...ask, need: "turn" }, false, undefined).reason, "");
    assert.strictEqual(answerState(null, false, undefined).reason, "");
    // The page has not heard from /api/meta yet (undefined): the paths are closed, but nobody
    // knows the switch is off, so the strip must not claim it.
    delete globalThis.repliesEnabled;
    assert.deepStrictEqual(answerState(ask, false, undefined), { show: false, enabled: false, title: "", note: "", reason: "" });
  } finally {
    globalThis.repliesEnabled = prev;
  }
});

test("ssoDoneKeep: the sign-in line stays until the session goes from not working to working (F63)", () => {
  // An agent that was working at sign-in keeps the line while it keeps working.
  assert.strictEqual(ssoDoneKeep("working", "working", false), true);
  // Stopped (any not-working state) keeps it; the agent has not started again.
  assert.strictEqual(ssoDoneKeep("working", "waiting", false), true);
  assert.strictEqual(ssoDoneKeep("working", "idle", false), true);
  assert.strictEqual(ssoDoneKeep("waiting", "waiting", false), true);
  assert.strictEqual(ssoDoneKeep("idle", "idle", false), true);
  // Not working -> working: the agent took it from here.
  assert.strictEqual(ssoDoneKeep("idle", "working", false), false);
  assert.strictEqual(ssoDoneKeep("waiting", "working", false), false);
  assert.strictEqual(ssoDoneKeep("", "working", false), false);
  assert.strictEqual(ssoDoneKeep(undefined, "working", false), false);
  // The session ended: nothing left to retry.
  assert.strictEqual(ssoDoneKeep("working", "working", true), false);
  assert.strictEqual(ssoDoneKeep("waiting", "waiting", true), false);
  assert.strictEqual(ssoDoneKeep("waiting", "done", false), false, "activity done is an exited session too");
  assert.strictEqual(ssoDoneKeep("waiting", "crashed", false), false);
});

test("answerErrorText words each refusal", () => {
  assert.strictEqual(answerErrorText(409, "the prompt changed"), "The prompt changed — review it again");
  assert.match(answerErrorText(409, "session is not waiting on a prompt"), /no longer waiting/);
  for (const said of ["Another answer is being sent to this session. Try again in a moment.", "Open the terminal to allow this: the prompt of a boxed session can be changed by another session of the project."]) {
    assert.strictEqual(answerErrorText(409, said), said);
    assert.strictEqual(refusalText(said), said);
  }
  assert.strictEqual(refusalText("session is not waiting"), "");
  assert.strictEqual(refusalText(undefined), "");
  assert.match(answerErrorText(429, ""), /too soon/i);
  assert.match(answerErrorText(403, ""), /not enabled/);
  assert.match(answerErrorText(410, ""), /gone/);
  assert.match(answerErrorText(0, ""), /no connection/);
  assert.match(answerErrorText(500, ""), /500/);
});

test("an ask card offers Enable replies when the claude session has not opted in", () => {
  const c = cardContent({ activity: "waiting", need: "ask", ask: "Bash(x)", claude: true, replyable: false });
  assert.strictEqual(c.enableReplies, true);
  assert.strictEqual(c.reply, false);
  assert.strictEqual(cardContent({ activity: "waiting", need: "ask", ask: "Bash(x)", claude: true, replyable: true }).enableReplies, false);
});

test("staleExpanded: gone or no-longer-waiting is always stale", () => {
  assert.strictEqual(staleExpanded(undefined, "Bash(x)"), true);
  assert.strictEqual(staleExpanded(null, undefined), true);
  assert.strictEqual(staleExpanded({ activity: "working", need: "ask", ask_full: "Bash(x)" }, "Bash(x)"), true);
});

test("staleExpanded: ask_full changed since expand is stale; unchanged is not", () => {
  const s = { activity: "waiting", need: "ask", ask_full: "Bash(touch a)" };
  assert.strictEqual(staleExpanded(s, "Bash(touch a)"), false);
  assert.strictEqual(staleExpanded(s, "Bash(touch b)"), true);
});

test("staleExpanded: a turn card that gains an ask since expand is stale", () => {
  // Expanded as a turn card (no ask_full to track, so cardAskSeen recorded
  // ""); the very next poll shows the same session now needing an ask — the
  // new prompt has not been read, so it must collapse.
  const nowAsk = { activity: "waiting", need: "ask", ask_full: "Bash(rm -rf x)" };
  assert.strictEqual(staleExpanded(nowAsk, ""), true);
});

test("staleExpanded: no seenAskFull recorded never stales on ask_full alone", () => {
  const s = { activity: "waiting", need: "turn", summary: "done" };
  assert.strictEqual(staleExpanded(s, undefined), false);
});

test("maskHint names a display mask only when something was masked", () => {
  assert.strictEqual(maskHint("plain"), "");
  assert.strictEqual(maskHint(undefined), "");
  assert.strictEqual(maskHint(null), "");
  assert.strictEqual(maskHint("a [masked-ish] thing"), "");
  assert.strictEqual(maskHint("key [masked:aws-key-id] here"), "Display mask: the agent and its transcript still hold the original.");
});

test("a masked ask reaches the notification as the tool name only", () => {
  assert.strictEqual(notifyBodyFor({ kind: "ask", sessions: [{ ask: "Bash(echo [masked:aws-key-id])" }] }, {}), "Wants to run Bash");
  assert.strictEqual(cardContent({ need: "ask", ask: "Bash(echo [masked:aws-key-id])" }).text, "Bash(echo [masked:aws-key-id])");
});

test("the hint follows the shown text, not ask_full: the real command is never the masked one", () => {
  const s = { need: "ask", ask: "Bash(echo [masked:aws-key-id])", ask_full: "echo AKIAABCDEFGHIJKLMNOP" };
  assert.notStrictEqual(maskHint(cardContent(s).text), "");
  assert.strictEqual(maskHint(s.ask_full), "");
});

test("an SSO need: needs you, labelled, its own card, its own notification text", () => {
  const s = { id: "aws-1", activity: "working", need: "sso", aws: { sso_expired: "example-sso" } };
  assert.ok(needsYou(s));
  assert.ok(!needsYou({ activity: "working" }));
  assert.ok(needsYou({ activity: "waiting" }));
  assert.ok(!needsYou(null));
  assert.strictEqual(needLabel(s), "AWS sign-in");
  assert.deepStrictEqual(cardContent(s), { text: "AWS sign-in expired (example-sso). This session's AWS calls fail until you sign in.",
    sso: true, ask: false, reply: false, enableReplies: false });
  assert.doesNotMatch(notifyBodyFor({ kind: "sso", sessions: [s] }, {}), /example-sso/, "the profile is never in the body");
  const first = needsTransitions(null, [s], 0);
  assert.deepStrictEqual([...first.next.ids], ["aws-1"]);
  const t = needsTransitions(seeded(), [s], 3000);
  assert.deepStrictEqual(t.fired.map((x) => x.id), ["aws-1"]);
  assert.strictEqual(staleExpanded(s, undefined), false);
  assert.strictEqual(staleExpanded({ ...s, need: undefined }, undefined), true); // sign-in done and agent running: stale
});

test("an SSO card keeps the reply box of a replyable session (spec 8.2)", () => {
  const s = { id: "aws-1", activity: "waiting", need: "sso", claude: true, replyable: true, summary: "Done with the plan", aws: { sso_expired: "example-sso" } };
  const c = cardContent(s);
  assert.strictEqual(c.sso, true);
  assert.strictEqual(c.reply, true);
  assert.strictEqual(c.enableReplies, false);
  assert.strictEqual(cardContent({ ...s, replyable: false }).reply, false);
  assert.ok(!cardContent(s).text.includes("Done with the plan")); // the SSO sentence, not the turn summary
});

test("tabNeedWhy is sso only while the agent itself is not waiting", () => {
  assert.strictEqual(tabNeedWhy({ activity: "working", need: "sso" }), "sso");
  assert.strictEqual(tabNeedWhy({ activity: "idle", need: "sso" }), "sso");
  assert.strictEqual(tabNeedWhy({ activity: "waiting", need: "sso" }), "");
  assert.strictEqual(tabNeedWhy({ activity: "waiting", need: "ask" }), "");
  assert.strictEqual(tabNeedWhy({ activity: "working" }), "");
  assert.ok(needsYou({ activity: "working", need: "sso" }), "still needs-you everywhere");
  assert.strictEqual(tabNeedWhy(null), "");
});

test("sessionDot: an SSO session reads as waiting, with its reason, on every dot", () => {
  assert.deepStrictEqual(sessionDot({ activity: "idle", need: "sso" }), { cls: "dot waiting", title: "AWS sign-in needed" });
  assert.deepStrictEqual(sessionDot({ activity: "working", need: "sso" }), { cls: "dot waiting", title: "AWS sign-in needed" });
  assert.deepStrictEqual(sessionDot({ activity: "waiting", need: "turn" }), { cls: "dot waiting", title: "waiting for input" });
  assert.deepStrictEqual(sessionDot({ activity: "idle" }), { cls: "dot idle", title: "idle" });
});

// Kill-switch: the reply gates close unless globalThis.repliesEnabled is the boolean true.
for (const off of [undefined, "true"]) {
  test("reply gates in attention.js are closed when repliesEnabled is " + String(off), () => {
    const turn = { activity: "waiting", need: "turn", claude: true, replyable: true, summary: "done" };
    const turnNo = { activity: "waiting", need: "turn", claude: true, replyable: false, summary: "done" };
    const ask = { activity: "waiting", need: "ask", ask: "Bash(x)", claude: true, replyable: false };
    const askYes = { activity: "waiting", need: "ask", ask: "Bash(x)", claude: true, replyable: true };
    const sso = { activity: "waiting", need: "sso", claude: true, replyable: true, aws: { sso_expired: "dev" } };
    const onText = [turn, turnNo, ask, askYes, sso].map((s) => cardContent(s).text);
    if (off === undefined) delete globalThis.repliesEnabled; else globalThis.repliesEnabled = off;
    try {
      [turn, turnNo, ask, askYes, sso].forEach((s, i) => {
        const c = cardContent(s);
        assert.strictEqual(c.reply, false, "reply " + i);
        assert.strictEqual(c.enableReplies, false, "enableReplies " + i);
        assert.strictEqual(c.text, onText[i], "text " + i);
      });
      assert.strictEqual(cardContent(sso).sso, true);
      assert.strictEqual(cardContent(ask).ask, true);
      const a = answerState({ need: "ask", replyable: true, ask_full: "x" }, true, "x");
      assert.strictEqual(a.show, false);
      assert.strictEqual(a.enabled, false);
      assert.strictEqual(a.note, "");
    } finally {
      globalThis.repliesEnabled = true;
    }
  });
}

// --- #155 named AWS connections ---------------------------------------------
test("an expired sign-in on any connection needs you, whatever the agent is doing", () => {
  const ok = { name: "a", sso_expired: "" };
  const bad = { name: "b", sso_expired: "corp" };
  assert.ok(needsYou({ activity: "working", aws_connections: [ok, bad] }));
  assert.ok(!needsYou({ activity: "working", aws_connections: [ok] }));
  assert.ok(!needsYou({ activity: "working", aws_connections: [] }));
  assert.strictEqual(tabNeedWhy({ activity: "working", aws_connections: [ok, bad] }), "sso");
  assert.strictEqual(tabNeedWhy({ activity: "waiting", aws_connections: [ok, bad] }), "");
  assert.strictEqual(tabNeedWhy({ activity: "working", aws_connections: [ok] }), "");
});

test("the SSO card text names the expired sources of a connections session", () => {
  const s = { need: "sso", activity: "working", aws_connections: [{ name: "b", sso_expired: "corp" }, { name: "a", sso_expired: "corp" }, { name: "c", sso_expired: "dev" }, { name: "d" }] };
  assert.strictEqual(cardContent(s).text, "AWS sign-in expired (corp, dev). This session's AWS calls fail until you sign in.");
  assert.strictEqual(cardContent({ need: "sso", activity: "working", aws_connections: [{ name: "a", sso_expired: "corp" }] }).sso, true);
  // the legacy sentence is unchanged
  assert.strictEqual(cardContent({ need: "sso", activity: "working", aws: { sso_expired: "example-sso" } }).text,
    "AWS sign-in expired (example-sso). This session's AWS calls fail until you sign in.");
});

test("store_locked needs you, even while the agent is working", () => {
  assert.strictEqual(needsYou({ activity: "working", need: "store_locked" }), true);
  assert.strictEqual(needsYou({ activity: "working" }), false);
});

test("store_locked card: the Store locked title and an unlock marker, no reply path", () => {
  const c = cardContent({ activity: "working", need: "store_locked", claude: true, replyable: true });
  assert.strictEqual(c.title, "Store locked");
  assert.strictEqual(c.unlock, true);
  assert.strictEqual(c.ask, false);
  assert.strictEqual(c.reply, false);
  assert.strictEqual(c.enableReplies, false);
  assert.match(c.text, /unlock/i);
});

test("sso outranks store_locked for which card shows; label and tab dot name the store", () => {
  assert.strictEqual(cardContent({ activity: "working", need: "sso" }).sso, true);
  assert.strictEqual(needLabel({ activity: "working", need: "store_locked" }), "store locked");
  assert.strictEqual(tabNeedWhy({ activity: "working", need: "store_locked" }), "store");
  assert.strictEqual(tabNeedWhy({ activity: "waiting", need: "store_locked" }), "");
  assert.strictEqual(sessionDot({ activity: "working", need: "store_locked" }).title, "Store locked");
});

// attentionClass: how a session asks for the operator on the desktop sidebar.
// The Go side (internal/session/attention.go) and this function read ONE fixture,
// so the two cannot drift: the server's field, and the client's own derivation
// for a payload without it.
const attentionCases = JSON.parse(fs.readFileSync(path.join(__dirname, "../../session/testdata/attention-cases.json"), "utf8"));

test("attentionClass: the shared fixture has rows to check", () => {
  assert.ok(attentionCases.length >= 10);
});

// The phone has no status groups: a waiting session sits in its workspace group, and the nav pip (waitingCount ->
// needsYou) is the signal that something waits. The group's "N waiting" chip counts attentionClass "block", so the pip
// must count at least every one of those: a session the chip counts that the pip does not is a waiting session the
// phone user cannot see.
test("every session a group's waiting chip counts (attentionClass block) is counted by the nav pip (needsYou)", () => {
  let blocks = 0;
  for (const c of attentionCases) {
    const info = { ...c.info };
    if (attentionClass(info) !== "block") continue;
    blocks++;
    assert.strictEqual(needsYou(info), true, c.name);
    const withField = { ...c.info, attention: "block" };
    assert.strictEqual(needsYou(withField), true, c.name + " (server field sent)");
  }
  assert.ok(blocks >= 4, "the fixture has block rows to check");
});

for (const c of attentionCases) {
  test("attentionClass derives '" + c.want + "' without the server field: " + c.name, () => {
    const info = { ...c.info };
    delete info.attention;
    assert.strictEqual(attentionClass(info), c.want);
  });
  test("attentionClass reads the server field when it is sent: " + c.name, () => {
    // The server omits the field when it is "", so a row that wants "" sends none.
    const info = { ...c.info };
    if (c.want) info.attention = c.want;
    assert.strictEqual(attentionClass(info), c.want);
  });
}

test("attentionClass: the server's word wins over the client's reading, only for block and done", () => {
  assert.strictEqual(attentionClass({ activity: "working", attention: "block" }), "block");
  assert.strictEqual(attentionClass({ activity: "waiting", need: "ask", attention: "done" }), "done");
  assert.strictEqual(attentionClass({ activity: "waiting", need: "ask", attention: "nonsense" }), "block", "an unknown word falls back to deriving");
});

test("attentionClass: a finished turn with a background task is its own word, from the server or derived", () => {
  assert.strictEqual(attentionClass({ activity: "waiting", need: "turn", background: true, attention: "background" }), "background");
  assert.strictEqual(attentionClass({ activity: "waiting", need: "turn", background: true }), "background", "an older payload without attention");
  assert.strictEqual(attentionClass({ activity: "waiting", need: "turn" }), "done", "no flag, a plain finished turn");
  assert.strictEqual(attentionClass({ activity: "waiting", need: "ask", background: true }), "block", "an ask outranks the flag");
  assert.strictEqual(attentionClass({ exited: true, activity: "done", need: "turn", background: true }), "", "an exited session never asks");
  assert.strictEqual(attentionClass({ activity: "working", background: true }), "");
});

test("attentionClass: an expired connection sign-in blocks even with no need on the record (older payload)", () => {
  assert.strictEqual(attentionClass({ activity: "working", aws_connections: [{ name: "a", sso_expired: "acme" }] }), "block");
  assert.strictEqual(attentionClass({ activity: "waiting", need: "turn", aws_connections: [{ name: "a", sso_expired: "acme" }] }), "block", "sign-in outranks a finished turn");
});

test("attentionClass: nothing, or a session that is not there, is ''", () => {
  assert.strictEqual(attentionClass(null), "");
  assert.strictEqual(attentionClass(undefined), "");
  assert.strictEqual(attentionClass({}), "");
});

test("isSafariUA: Safari on macOS, iPadOS and iOS, and no other browser (the tab icon note is Safari's alone)", () => {
  const WK = "AppleWebKit/605.1.15 (KHTML, like Gecko)";
  const BL = "AppleWebKit/537.36 (KHTML, like Gecko)";
  const mac = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) ";
  const phone = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_2 like Mac OS X) ";
  for (const ua of [mac + WK + " Version/18.2 Safari/605.1.15", phone + WK + " Version/18.2 Mobile/15E148 Safari/604.1"]) assert.strictEqual(isSafariUA(ua), true, ua);
  for (const ua of [
    mac + BL + " Chrome/131.0.0.0 Safari/537.36",
    mac + BL + " Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0",
    "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0",
    "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:133.0) Gecko/20100101 Firefox/133.0",
    phone + WK + " CriOS/131.0 Mobile/15E148 Safari/604.1",
    phone + WK + " FxiOS/133.0 Mobile/15E148 Safari/605.1.15",
    phone + WK + " Version/18.0 EdgiOS/131.0 Mobile/15E148 Safari/604.1",
    "Mozilla/5.0 (Linux; Android 14) " + BL + " Version/4.0 Chrome/131.0 Mobile Safari/537.36",
    "", undefined,
  ]) assert.strictEqual(isSafariUA(ua), false, String(ua));
});

test("notifyRowCopy: a state that cannot be turned on also has one sentence, with the detail behind How to enable", () => {
  const h = notifyRowCopy("insecure", false, "http://192.0.2.10:8899", undefined, true);
  assert.strictEqual(h.short, "Not available: this page is not on https or localhost.");
  assert.strictEqual(h.detail, h.para, "nothing of the longer text is lost");
  const d = notifyRowCopy("denied", false, "http://x:1");
  assert.strictEqual(d.short, "This browser has blocked notifications for this address.");
  assert.strictEqual(d.short + " " + d.detail, d.para);
  for (const s of ["ready", "unsupported"]) assert.strictEqual(notifyRowCopy(s, false, "https://x").short, "");
});
