"use strict";
// libraryupdates.js: the Library page's update model (1c Task 11): the Name-cell lines of a skill row, the dates and words, the
// "What is new" and confirmation texts, the check-off line, the nav count, the Health row and the step-2 Updates row.
// The words are the 1c plan's Words table W1-W39 (docs/handover/box/2026-12-11-library-1c-plan.md "## Screens"); mockup revision 2
// (same file, "Mockup revision 2") puts every state of a row in the Name cell and the Version cell shows only the current version.
//
// Dates are built with the local-time constructors and read back as local dates, so no test here depends on the machine's time zone.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const U = require("../static/libraryupdates.js");
const { libRowVersion, libRowsFor } = require("../static/librarymodel.js");

// loc: an ISO string of the local date y-m-d at h:00 (so the local date read back is y-m-d in any zone).
const loc = (y, m, d, h = 12) => new Date(y, m - 1, d, h).toISOString();
const NOW = new Date(2026, 11, 10, 12).getTime(); // 10 Dec 2026, local noon

const ver = (o) => Object.assign({ commit: "a1b2c3d4e5f6a7b8" }, o);
const skill = (name, o) => Object.assign({
  name, kind: "skill", origin: "added", source: { type: "git", repo: "https://github.com/example-org/agent-skills", path: "skills/" + name },
  version: ver({ tag: "v1.3.2", seen: loc(2026, 11, 12) }), scripts: 0, extra: [], on_in: [],
}, o);

test("libuDateLabel: fixed English month names, the local date", () => {
  assert.strictEqual(U.libuDateLabel(loc(2026, 11, 12)), "12 Nov 2026");
  assert.strictEqual(U.libuDateLabel(loc(2027, 1, 3)), "3 Jan 2027");
  const names = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
  names.forEach((n, i) => assert.strictEqual(U.libuDateLabel(loc(2026, i + 1, 5)), "5 " + n + " 2026"));
  assert.strictEqual(U.libuDateLabel(""), "");
  assert.strictEqual(U.libuDateLabel("not a date"), "");
  assert.strictEqual(U.libuDateLabel(undefined), "");
});

test("libuOfferDate: this year without the year, another year with it, a past date is soon (W11)", () => {
  assert.strictEqual(U.libuOfferDate(loc(2026, 12, 24), NOW), "24 Dec");
  assert.strictEqual(U.libuOfferDate(loc(2027, 1, 3), NOW), "3 Jan 2027");
  assert.strictEqual(U.libuOfferDate(loc(2026, 12, 9), NOW), "soon");
  assert.strictEqual(U.libuOfferDate(loc(2026, 12, 10, 11), NOW), "soon", "earlier today is past");
  assert.strictEqual(U.libuOfferDate(loc(2026, 12, 10, 13), NOW), "10 Dec", "later today is still ahead");
  assert.strictEqual(U.libuOfferDate("", NOW), "");
});

test("libuVersionLabel (W8): the tag as is; without one the date CuliBox first saw it", () => {
  assert.strictEqual(U.libuVersionLabel({ commit: "abc", tag: "v1.3.2", seen: loc(2026, 11, 12) }), "v1.3.2");
  assert.strictEqual(U.libuVersionLabel({ commit: "abc", seen: loc(2026, 11, 12) }), "12 Nov 2026");
  assert.strictEqual(U.libuVersionLabel({ commit: "abc" }), "");
  assert.strictEqual(U.libuVersionLabel(null), "");
});

test("libRowVersion: the W8 label when the entry has version.tag or version.seen, else the 1a behaviour", () => {
  assert.deepStrictEqual(libRowVersion(skill("a")), { version: "v1.3.2", versionMono: false, versionMuted: false });
  assert.deepStrictEqual(libRowVersion(skill("a", { version: ver({ seen: loc(2026, 11, 12) }) })), { version: "12 Nov 2026", versionMono: false, versionMuted: false });
  // 1a: no tag, no seen -> the 7 characters of the commit, mono.
  assert.deepStrictEqual(libRowVersion(skill("a", { version: { commit: "a1b2c3d4e5f6" } })), { version: "a1b2c3d", versionMono: true, versionMuted: false });
  // A shipped label and a live service keep their words.
  assert.deepStrictEqual(libRowVersion({ kind: "mcp", origin: "shipped", source: { type: "image" }, version: { label: "2.3.0" } }), { version: "2.3.0", versionMono: false, versionMuted: false });
  assert.deepStrictEqual(libRowVersion({ kind: "mcp", source: { type: "url" }, version: {} }), { version: "live service", versionMono: false, versionMuted: true });
  // The rows of the table carry it.
  assert.strictEqual(libRowsFor([skill("a")], "skill")[0].version, "v1.3.2");
});

test("the 1c scripts run in one vm context with no require: libRowVersion reads libuVersionLabel by bare name", () => {
  const STATIC = path.join(__dirname, "..", "static");
  const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
  const order = [...html.matchAll(/<script src="\/([a-z-]+\.js)"/g)].map((m) => m[1]);
  assert.ok(order.includes("libraryupdates.js"), "index.html loads libraryupdates.js");
  assert.ok(order.indexOf("libraryupdates.js") === order.indexOf("librarypage.js") + 1, "right after librarypage.js");
  const ctx = vm.createContext({});
  for (const f of ["accessmodel.js", "libraryupdates.js", "librarymodel.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined");
  ctx.__e = { kind: "skill", origin: "added", source: { type: "git" }, version: { commit: "abc1234def", seen: loc(2026, 11, 12) } };
  assert.strictEqual(vm.runInContext("libRowVersion(__e).version", ctx), "12 Nov 2026");
  ctx.__now = NOW;
  ctx.__s = { name: "x", kind: "skill", origin: "added", source: { type: "git" }, version: { commit: "abc", tag: "v1.0.0", seen: loc(2026, 11, 12) }, update: { state: "source_changed" } };
  assert.strictEqual(vm.runInContext("libuCell(__s, __now).nameLines[0].text", ctx), U.LIBU_SOURCE_CHANGED);
});

// ---- libuCell: one entry per state (the API contract and pre-flight 2b)
const OFFER_FUTURE = loc(2026, 12, 24);
const cases = {
  reviewOffer: skill("terraform-review", { update: { state: "offer", review: true, to: ver({ tag: "v1.4.0", seen: loc(2026, 12, 1) }) } }),
  textOffer: skill("incident-notes", { version: ver({ seen: loc(2026, 11, 12) }), update: { state: "offer", to: ver({ seen: loc(2026, 12, 3) }) } }),
  waitingTag: skill("k8s-triage", { update: { state: "waiting", offer_at: OFFER_FUTURE, to: ver({ tag: "v0.9.1", seen: loc(2026, 12, 7) }) } }),
  waitingBranch: skill("branchy", { version: ver({ seen: loc(2026, 11, 12) }), update: { state: "waiting", offer_at: OFFER_FUTURE, to: ver({ seen: loc(2026, 12, 7) }) } }),
  updated: skill("cost-report", { version: ver({ tag: "v2.0.0", seen: loc(2026, 11, 1), since: loc(2026, 12, 8) }), previous: ver({ tag: "v1.9.0", seen: loc(2026, 10, 1) }), update: { state: "none" } }),
  changed: skill("runbook-style", { update: { state: "source_changed" } }),
  unreachable: skill("slo-review", { update: { state: "none", unreachable: true } }),
  blocked: skill("big", { update: { state: "blocked", reason: "it is too large", to: ver({ tag: "v1.5.0", seen: loc(2026, 12, 1) }) } }),
  none: skill("plain", { update: { state: "none" } }),
  off: skill("offrow", { update: { state: "off" } }),
};
const lines = (e) => U.libuCell(e, NOW).nameLines;
const EMPTY = { chip: "", chipVersion: "", nameLines: [], action: "" };

test("libuCell: an offer shows the chip (W1) with the offered version's label (W9) and a small button, no state line", () => {
  const r = U.libuCell(cases.reviewOffer, NOW);
  assert.deepStrictEqual(r, { chip: "Update available", chipVersion: "v1.4.0", nameLines: [], action: "review" });
  assert.strictEqual(U.LIBU_UPDATE_REVIEW, "Update…");
  const t = U.libuCell(cases.textOffer, NOW);
  assert.deepStrictEqual(t, { chip: "Update available", chipVersion: "3 Dec 2026", nameLines: [], action: "update" });
  assert.strictEqual(U.LIBU_UPDATE, "Update");
});

test("libuCell: waiting says what waits and when it is offered (W10, W12), and shows no chip or button", () => {
  const w = U.libuCell(cases.waitingTag, NOW);
  assert.deepStrictEqual(w.nameLines, [{ text: "v0.9.1 seen 3 days ago. Offered on 24 Dec.", muted: true }]);
  assert.strictEqual(w.chip, "");
  assert.strictEqual(w.action, "");
  assert.deepStrictEqual(lines(cases.waitingBranch), [{ text: "A newer version seen 3 days ago. Offered on 24 Dec.", muted: true }]);
});

test("libuCell: the W11 variants: today, 1 day ago, a past offer date, another year", () => {
  const w = (seen, offer) => lines(skill("w", { update: { state: "waiting", offer_at: offer, to: ver({ tag: "v0.9.1", seen }) } }))[0].text;
  assert.strictEqual(w(loc(2026, 12, 10, 8), OFFER_FUTURE), "v0.9.1 seen today. Offered on 24 Dec.");
  assert.strictEqual(w(loc(2026, 12, 9, 20), OFFER_FUTURE), "v0.9.1 seen 1 day ago. Offered on 24 Dec.");
  assert.strictEqual(w(loc(2026, 11, 26), loc(2026, 12, 9)), "v0.9.1 seen 14 days ago. Offered soon.");
  assert.strictEqual(w(loc(2026, 12, 7), loc(2027, 1, 3)), "v0.9.1 seen 3 days ago. Offered on 3 Jan 2027.");
});

test("libuCell: blocked composes W14 from the update.to label and the server's reason phrase", () => {
  assert.deepStrictEqual(lines(cases.blocked), [{ text: "v1.5.0 cannot be offered: it is too large.", muted: true }]);
  // A branch follower's label is a date.
  const b = skill("b", { update: { state: "blocked", reason: "its skill has another name now", to: ver({ seen: loc(2026, 12, 1) }) } });
  assert.deepStrictEqual(lines(b), [{ text: "1 Dec 2026 cannot be offered: its skill has another name now.", muted: true }]);
  // No candidate: the W12-style subject (a draft-plan variant).
  const n = skill("n", { update: { state: "blocked", reason: "it is too large" } });
  assert.deepStrictEqual(lines(n), [{ text: "A newer version cannot be offered: it is too large.", muted: true }]);
  // A reason that already ends with a period gains no second one; an empty reason says the bare sentence.
  assert.strictEqual(lines(skill("n", { update: { state: "blocked", reason: "it is too large.", to: ver({ tag: "v2.0.0", seen: loc(2026, 12, 1) }) } }))[0].text, "v2.0.0 cannot be offered: it is too large.");
  assert.strictEqual(lines(skill("n", { update: { state: "blocked", reason: "", to: ver({ tag: "v2.0.0", seen: loc(2026, 12, 1) }) } }))[0].text, "v2.0.0 cannot be offered.");
});

test("libuCell: source_changed is the amber W5; unreachable adds W6 muted", () => {
  assert.deepStrictEqual(lines(cases.changed), [{ text: "The source changed. The version you have still works; check before updating.", amber: true }]);
  assert.deepStrictEqual(lines(cases.unreachable), [{ text: "could not check for updates", muted: true }]);
  // Unreachable under an offer: the chip line plus W6.
  const o = skill("o", { update: { state: "offer", to: ver({ tag: "v1.4.0", seen: loc(2026, 12, 1) }), unreachable: true } });
  assert.deepStrictEqual(U.libuCell(o, NOW).nameLines, [{ text: "could not check for updates", muted: true }]);
  assert.strictEqual(U.libuCell(o, NOW).chip, "Update available");
});

test("libuCell: after an update W13 and the W4 link, also with the check off (J4); the days: today, 1 day, N days", () => {
  assert.deepStrictEqual(lines(cases.updated), [{ text: "Updated 2 days ago", muted: true, link: "Go back to the previous version" }]);
  const withSince = (since, state) => lines(skill("u", { version: ver({ tag: "v2", seen: loc(2026, 11, 1), since }), previous: ver({ tag: "v1", seen: loc(2026, 10, 1) }), update: { state } }));
  assert.strictEqual(withSince(loc(2026, 12, 10, 9), "off")[0].text, "Updated today");
  assert.strictEqual(withSince(loc(2026, 12, 9, 23), "off")[0].text, "Updated 1 day ago");
  assert.strictEqual(withSince(loc(2026, 12, 8), "off")[0].link, "Go back to the previous version");
  // Without the date of the update only the link is drawn (no word to say it with).
  const noSince = lines(skill("u", { previous: ver({ tag: "v1", seen: loc(2026, 10, 1) }), update: { state: "none" } }));
  assert.deepStrictEqual(noSince, [{ text: "", muted: true, link: "Go back to the previous version" }]);
});

test("libuCell: line order is the state line, W6, then W13; three lines in the rare case, never dropped", () => {
  const e = skill("all", {
    version: ver({ tag: "v2", seen: loc(2026, 11, 1), since: loc(2026, 12, 8) }), previous: ver({ tag: "v1", seen: loc(2026, 10, 1) }),
    update: { state: "waiting", offer_at: OFFER_FUTURE, unreachable: true, to: ver({ tag: "v3", seen: loc(2026, 12, 7) }) },
  });
  assert.deepStrictEqual(lines(e).map((l) => l.text), ["v3 seen 3 days ago. Offered on 24 Dec.", "could not check for updates", "Updated 2 days ago"]);
  assert.strictEqual(lines(e).length, 3);
});

test("libuCell: the Version cell has one source (libRowVersion): libuCell carries no version label", () => {
  for (const e of [cases.reviewOffer, cases.textOffer, cases.none]) assert.ok(!("versionLabel" in U.libuCell(e, NOW)), JSON.stringify(Object.keys(U.libuCell(e, NOW))));
});

test("libuCell: nothing in the cell for none, off, shipped, a url entry or an entry with no update member", () => {
  for (const e of [cases.none, cases.off]) assert.deepStrictEqual(U.libuCell(e, NOW), EMPTY);
  const shipped = { name: "pre-flight", kind: "skill", origin: "shipped", source: { type: "image" }, version: { commit: "3f9c2ab1d0e5" }, update: { state: "shipped" } };
  assert.deepStrictEqual(U.libuCell(shipped, NOW), EMPTY);
  const mcp = { name: "grafana", kind: "mcp", origin: "shipped", source: { type: "image" }, version: { label: "2.3.0" }, update: { state: "shipped" } };
  assert.deepStrictEqual(U.libuCell(mcp, NOW), EMPTY);
  const url = { name: "docs-kb", kind: "mcp", origin: "added", source: { type: "url" }, version: {} };
  assert.deepStrictEqual(U.libuCell(url, NOW), EMPTY);
  assert.deepStrictEqual(U.libuCell(null, NOW), EMPTY);
  // An offer is not drawn when the server did not say offer, and there is no "follows <tag>" anywhere (1c M5).
  const f = skill("f", { source: { type: "git", repo: "r", follows: { kind: "tag", name: "v1.0.0" } }, update: { state: "none" } });
  assert.ok(!JSON.stringify(U.libuCell(f, NOW)).includes("follows"));
});

test("libuMcpHeadLine: ONE line for the MCP servers head (W7), not per row", () => {
  assert.strictEqual(U.libuMcpHeadLine(), "Servers from CuliBox are updated with CuliBox.");
});

test("libuOffLine: W31 when the check is off, else empty", () => {
  assert.strictEqual(U.libuOffLine({ on: false, offers: 0 }), "Updates are not checked. It is turned off in config.json.");
  assert.strictEqual(U.libuOffLine({ on: true, offers: 2 }), "");
  assert.strictEqual(U.libuOffLine(undefined), "", "no update service: nothing to say");
  assert.strictEqual(U.libuOffLine(null), "");
});

test("libuCount: the offers, 0 when absent or not a count; libuCountLabel is W32's aria-label", () => {
  assert.strictEqual(U.libuCount({ on: true, offers: 2 }), 2);
  assert.strictEqual(U.libuCount({ on: false, offers: 0 }), 0);
  assert.strictEqual(U.libuCount(undefined), 0);
  assert.strictEqual(U.libuCount({ offers: "x" }), 0);
  assert.strictEqual(U.libuCount({ offers: -1 }), 0);
  assert.strictEqual(U.libuCountLabel(2), "2 updates available");
  assert.strictEqual(U.libuCountLabel(1), "1 update available");
});

test("libuHealthRow: W33-W35 for offers, off, look, up to date; none without a Library or without added skills", () => {
  assert.deepStrictEqual(U.libuHealthRow({ on: true, offers: 2, look: 0, entries: 5 }), { k: "Library", v: "2 updates available", link: "Open Library" });
  assert.strictEqual(U.libuHealthRow({ on: true, offers: 1, look: 0, entries: 5 }).v, "1 update available");
  assert.strictEqual(U.libuHealthRow({ on: false, offers: 0, look: 0, entries: 5 }).v, "Updates are not checked");
  assert.strictEqual(U.libuHealthRow({ on: true, offers: 0, look: 0, entries: 5 }).v, "Up to date");
  assert.strictEqual(U.libuHealthRow({ on: true, offers: 0, look: 1, entries: 5 }).v, "1 skill needs a look");
  assert.strictEqual(U.libuHealthRow({ on: true, offers: 0, look: 2, entries: 5 }).v, "2 skills need a look");
  assert.strictEqual(U.libuHealthRow({ on: true, offers: 1, look: 2, entries: 5 }).v, "1 update available", "an offer wins over a look");
  assert.strictEqual(U.libuHealthRow({ on: false, offers: 0, look: 2, entries: 5 }).v, "Updates are not checked", "off draws no W5 or W6 line");
  assert.strictEqual(U.libuHealthRow({ on: true, offers: 0, look: 0, entries: 0 }), null);
  assert.strictEqual(U.libuHealthRow({ on: true, offers: 0, look: 0 }), null);
  assert.strictEqual(U.libuHealthRow(undefined), null);
  assert.strictEqual(U.libuHealthRow(null), null);
});

// ---- What is new, the confirmations
const DOC = {
  from: ver({ tag: "v1.3.2", seen: loc(2026, 11, 12) }), to: ver({ tag: "v1.4.0", seen: loc(2026, 12, 1) }), review: true,
  items: [
    { kind: "new_script", path: "scripts/new.sh" },
    { kind: "changed_script", path: "scripts/run.sh" },
    { kind: "new_setting", key: "allowed-tools", value: "Bash(git:*), Read" },
    { kind: "changed_setting", key: "allowed-tools", value: "Read" },
    { kind: "new_setting", key: "model" },
    { kind: "changed_setting", key: "model" },
    { kind: "removed_setting", key: "model" },
  ],
  text: true, used_by: ["infra-prod", "culipulse"],
};

test("libuWhatsNew: title, from -> to, one item per change in the order sent (W15-W23), the text note, the used-by line", () => {
  const r = U.libuWhatsNew(DOC, "terraform-review");
  assert.strictEqual(r.title, "What is new in terraform-review");
  assert.strictEqual(r.line, "v1.3.2 → v1.4.0");
  assert.deepStrictEqual(r.items.map((i) => i.text), [
    "New script: scripts/new.sh",
    "Changed script: scripts/run.sh",
    "New setting: runs these tools without asking: Bash(git:*), Read",
    "Changed setting: runs these tools without asking: Read",
    "New setting: model",
    "Changed setting: model",
    "Removed setting: model",
  ]);
  assert.deepStrictEqual(r.items.map((i) => i.viewPath), ["scripts/new.sh", "scripts/run.sh", "SKILL.md", "SKILL.md", "SKILL.md", "SKILL.md", "SKILL.md"]);
  assert.deepStrictEqual(r.items.map((i) => i.viewVersion), ["to", "to", "to", "to", "to", "to", "from"]);
  assert.strictEqual(r.text, "Everything else that changed is text.");
  assert.strictEqual(r.usedBy, "Used by: infra-prod, culipulse. Sessions that are running keep the version they started with.");
});

test("libuWhatsNew: no text note when text did not change; no project; an unknown item kind is skipped", () => {
  const r = U.libuWhatsNew(Object.assign({}, DOC, { text: false, used_by: [], items: [{ kind: "adds_mcp_server" }, { kind: "new_script", path: "a.sh" }] }), "x");
  assert.strictEqual(r.text, "");
  assert.strictEqual(r.usedBy, "No project uses it.");
  assert.deepStrictEqual(r.items.map((i) => i.text), ["New script: a.sh"]);
  const e = U.libuWhatsNew(null, "x");
  assert.deepStrictEqual(e.items, []);
  assert.strictEqual(e.usedBy, "No project uses it.");
});

test("libuConfirmText (W29) and libuBackText (W30)", () => {
  assert.deepStrictEqual(U.libuConfirmText(cases.textOffer, { to: ver({ seen: loc(2026, 12, 3) }), used_by: ["infra-prod"] }), {
    title: "Update incident-notes to 3 Dec 2026?", body: "Only its text changed.",
    usedBy: "Used by: infra-prod. Sessions that are running keep the version they started with.",
  });
  // The offer on the row is the fallback when the reply carries no `to`.
  assert.strictEqual(U.libuConfirmText(cases.reviewOffer, { used_by: [] }).title, "Update terraform-review to v1.4.0?");
  assert.strictEqual(U.libuConfirmText(cases.reviewOffer, { used_by: [] }).usedBy, "No project uses it.");
  assert.deepStrictEqual(U.libuBackText(cases.updated, ["infra-prod", "culipulse"]), {
    title: "Go back to v1.9.0?", usedBy: "Used by: infra-prod, culipulse. Sessions that are running keep the version they started with.",
  });
  assert.strictEqual(U.libuBackText(cases.updated, []).usedBy, "No project uses it.");
  assert.strictEqual(U.libuBackText(cases.none, []), null, "no previous version: no confirmation");
  assert.strictEqual(U.LIBU_CANCEL, "Cancel");
  assert.strictEqual(U.LIBU_GO_BACK, "Go back");
});

// ---- Step 2 (W36, C12). The mode is not sent by the server: it is derived here from `follows` and the tag.
// The release-tag rule is internal/library/gitfetch.go:637 (releaseTagRE ^v?([0-9]+)\.([0-9]+)\.([0-9]+)$), the mode is
// FollowsOf, internal/library/updates.go:105-121. Keep the three in step.
test("libuStep2Row: the release-tag rule is gitfetch.go's releaseTagRE (a table)", () => {
  const table = [
    ["v1.2.3", true], ["1.2.3", true], ["v10.20.30", true], ["v01.2.3", true],
    ["v1.2", false], ["v1", false], ["v1.2.3.4", false], ["v1.2.3-rc1", false], ["v1.2.3+build", false],
    ["V1.2.3", false], [" v1.2.3", false], ["v1.2.3 ", false], ["v1.2.3\n", false], ["vv1.2.3", false],
    ["v1.2.x", false], ["release-1.2.3", false], ["latest", false], ["", false], ["v١.٢.٣", false],
  ];
  for (const [tag, ok] of table) assert.strictEqual(U.libuIsReleaseTag(tag), ok, JSON.stringify(tag));
});

test("libuStep2Row: the mode FollowsOf gives, in the words of W36", () => {
  const TAGS = "Newer versions, each after a 14-day wait";
  const FIXED = "None: this address names one fixed version";
  const row = (follows, tag) => U.libuStep2Row(follows, tag);
  assert.deepStrictEqual(row({ kind: "tag", name: "v1.2.3" }, "v1.2.3"), { k: "Updates", v: TAGS });
  assert.deepStrictEqual(row({ kind: "ref", name: "1.2.3" }, "1.2.3"), { k: "Updates", v: TAGS });
  assert.deepStrictEqual(row({ kind: "branch", name: "main" }, ""), { k: "Updates", v: "Changes to main, after a 14-day wait" });
  assert.deepStrictEqual(row({ kind: "branch", name: "release/2" }, undefined), { k: "Updates", v: "Changes to release/2, after a 14-day wait" });
  assert.deepStrictEqual(row({ kind: "ref", name: "main" }, ""), { k: "Updates", v: "Changes to main, after a 14-day wait" });
  // A tag that is not a release name, a tag the server names without a release rule, no follows, a branch with no name: fixed.
  assert.strictEqual(row({ kind: "tag", name: "stable" }, "stable").v, FIXED);
  assert.strictEqual(row({ kind: "tag", name: "v1.2.3-rc1" }, "v1.2.3-rc1").v, FIXED);
  assert.strictEqual(row({ kind: "ref", name: "x" }, "v2").v, FIXED);
  assert.strictEqual(row(undefined, "").v, FIXED);
  assert.strictEqual(row(null, "v1.2.3").v, FIXED);
  assert.strictEqual(row({ kind: "branch", name: "" }, "").v, FIXED);
  assert.strictEqual(row({ kind: "tag", name: "v1.2.3" }, "").v, FIXED, "a tag follower with no tag is never checked (FollowsOf)");
  assert.strictEqual(row({ kind: "branch", name: "main" }, "v1.2.3").v, FIXED, "a branch with a tag is not a branch follower (FollowsOf)");
  // The branch name is shown only as the branch; nothing says "follows".
  assert.ok(!Object.values(row({ kind: "branch", name: "main" }, "")).join(" ").includes("follows"));
});

// ---- Words: none of the plan's forbidden words, and every LIBU_ word is sentence case where it is a sentence.
test("the LIBU_ words never say profile, commit, tag, SHA or diff (W1-W36)", () => {
  const BAD = /\bprofiles?\b|\bcommit\b|\btag\b|\bSHA\b|\bdiff\b/i;
  const strings = [];
  for (const [k, v] of Object.entries(U)) {
    if (!k.startsWith("LIBU_")) continue;
    if (typeof v === "string") strings.push(v);
    else if (typeof v === "function") strings.push(v("x", "y"));
  }
  assert.ok(strings.length >= 25, "the words are exported as LIBU_ constants");
  assert.deepStrictEqual(strings.filter((s) => BAD.test(s)), []);
  const src = fs.readFileSync(path.join(__dirname, "..", "static", "libraryupdates.js"), "utf8");
  assert.ok(!/globalThis\[/.test(src), "bare names behind typeof, never globalThis[X]");
});

// ---- Library slice 2, Task 11: plugins in the update flow (all words draft) ----

const PLUGIN_DOC = {
  from: { commit: "a", tag: "v1.0.0" },
  to: { commit: "b", tag: "v1.1.0" },
  text: true,
  used_by: ["infra-prod"],
  items: [
    { kind: "new_script", path: "tools/run.sh" },
    { kind: "new_hook", key: "PreToolUse", value: "deny.sh", path: "hooks/hooks.json" },
    { kind: "changed_hook", key: "Stop", value: "x.sh", path: "hooks/hooks.json" },
    { kind: "removed_hook", key: "PreToolUse", value: "deny.sh", path: "hooks/hooks.json" },
    { kind: "new_mcp", name: "grafana", path: ".mcp.json" },
    { kind: "changed_mcp", name: "grafana", path: ".mcp.json" },
    { kind: "removed_mcp", name: "grafana", path: ".mcp.json" },
    { kind: "new_lsp", name: "go", path: ".lsp.json" },
    { kind: "changed_lsp", name: "go", path: ".lsp.json" },
    { kind: "removed_lsp", name: "go", path: ".lsp.json" },
    { kind: "new_program", name: "bin/tool", path: "bin/tool" },
    { kind: "changed_program", name: "watch.sh", path: "monitors/monitors.json" },
    { kind: "new_part", key: "command", name: "deploy/run", value: "allowed-tools, model", tools: "Bash(*)", path: "commands/deploy/run.md" },
    { kind: "new_setting", key: "allowed_tools", value: "Bash(*)", path: "commands/run.md" },
    { kind: "changed_setting", key: "settings.permissions", path: ".claude-plugin/plugin.json" },
    { kind: "removed_setting", key: "userConfig.token", path: ".claude-plugin/plugin.json" },
    { kind: "new_setting", key: "themes/" },
  ],
};

test("libuWhatsNew for a plugin: the item words (the brief's, and a line each for a removed server and language server)", () => {
  const r = U.libuWhatsNew(PLUGIN_DOC, "acme", "plugin");
  assert.deepStrictEqual(r.items.map((i) => i.text), [
    "New script: tools/run.sh",
    "Adds a hook: PreToolUse: deny.sh",
    "Changes a hook: Stop",
    "Removes a hook: PreToolUse",
    "Adds an MCP server: grafana",
    "Changes an MCP server: grafana",
    "Removes an MCP server: grafana",
    "Starts a new program: go",
    "Starts a new program: go",
    "Removes a language server: go",
    "Starts a new program: bin/tool",
    "Starts a new program: watch.sh",
    "Adds command deploy/run with settings: allowed-tools, model; runs these tools without asking: Bash(*)",
    "New setting: runs these tools without asking: Bash(*)",
    "Changed setting: settings.permissions",
    "Removed setting: userConfig.token",
    "New setting: themes/",
  ]);
  assert.strictEqual(r.title, "What is new in acme");
  assert.strictEqual(r.line, "v1.0.0 → v1.1.0");
  assert.strictEqual(r.text, "Everything else that changed is text.");
});

test("libuWhatsNew for a plugin: View opens the item's own file, the old version for a removed item, nothing with no file", () => {
  const r = U.libuWhatsNew(PLUGIN_DOC, "acme", "plugin");
  const view = r.items.map((i) => i.viewPath + "@" + i.viewVersion);
  assert.deepStrictEqual(view, [
    "tools/run.sh@to", "hooks/hooks.json@to", "hooks/hooks.json@to", "hooks/hooks.json@from", ".mcp.json@to", ".mcp.json@to", ".mcp.json@from",
    ".lsp.json@to", ".lsp.json@to", ".lsp.json@from", "bin/tool@to", "monitors/monitors.json@to", "commands/deploy/run.md@to",
    "commands/run.md@to", ".claude-plugin/plugin.json@to", ".claude-plugin/plugin.json@from", "@to",
  ]);
  // A skill's settings are in SKILL.md, whatever path the item carries.
  const s = U.libuWhatsNew({ items: [{ kind: "new_setting", key: "model" }, { kind: "removed_setting", key: "model" }] }, "x", "skill");
  assert.deepStrictEqual(s.items.map((i) => i.viewPath + "@" + i.viewVersion), ["SKILL.md@to", "SKILL.md@from"]);
  const none = U.libuWhatsNew({ items: [{ kind: "new_setting", key: "model" }] }, "x");
  assert.strictEqual(none.items[0].viewPath, "SKILL.md", "no kind is a skill");
});

test("libuWhatsNew for a plugin: a hook without a command says the event only; every plugin kind the server sends has a line", () => {
  const r = U.libuWhatsNew({ items: [{ kind: "new_hook", key: "Stop", path: "hooks/hooks.json" }] }, "x", "plugin");
  assert.strictEqual(r.items[0].text, "Adds a hook: Stop");
  const kinds = ["new_script", "changed_script", "new_setting", "changed_setting", "removed_setting", "new_hook", "changed_hook", "removed_hook",
    "new_mcp", "changed_mcp", "removed_mcp", "new_lsp", "changed_lsp", "removed_lsp", "new_program", "changed_program", "new_part"];
  for (const k of kinds) {
    assert.ok(U.libuWhatsNew({ items: [{ kind: k, key: "k", name: "n", path: "p" }] }, "x", "plugin").items.length === 1, k + " has a line");
  }
});

test("libuCell: a plugin row has the skill row's states (offer with review, blocked with the plugin reasons, go back)", () => {
  const plugin = (update, o) => Object.assign({ name: "acme", kind: "plugin", origin: "added", source: { type: "git" }, version: ver({ tag: "v1.0.0", seen: loc(2026, 11, 12) }), update }, o);
  const c = U.libuCell(plugin({ state: "offer", review: true, to: ver({ tag: "v1.1.0" }) }), NOW);
  assert.strictEqual(c.chip, "Update available");
  assert.strictEqual(c.chipVersion, "v1.1.0");
  assert.strictEqual(c.action, "review");
  const b = U.libuCell(plugin({ state: "blocked", reason: "its plugin is no longer in the same folder", to: ver({ tag: "v1.1.0" }) }), NOW);
  assert.deepStrictEqual(b.nameLines.map((l) => l.text), ["v1.1.0 cannot be offered: its plugin is no longer in the same folder."]);
  const back = U.libuCell(plugin({ state: "none" }, { previous: ver({ tag: "v0.9.0" }) }), NOW);
  assert.strictEqual(back.nameLines.at(-1).link, "Go back to the previous version");
});

test("the update routes are built from the entry's kind: skill, plugin, and a skill when no kind is given", () => {
  const src = fs.readFileSync(path.join(__dirname, "..", "static", "libraryupdates.js"), "utf8");
  const line = src.split("\n").find((l) => l.startsWith("const libuEntryUrl = "));
  assert.ok(line, "libuEntryUrl is found");
  const f = vm.runInNewContext("(" + line.replace(/^const libuEntryUrl = /, "").replace(/;$/, "") + ")");
  assert.strictEqual(f({ kind: "plugin", name: "acme" }), "/api/library/entries/plugin/acme");
  assert.strictEqual(f({ kind: "skill", name: "a b" }), "/api/library/entries/skill/a%20b");
  assert.strictEqual(f({ name: "x" }), "/api/library/entries/skill/x");
});
