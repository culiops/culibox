"use strict";
// pfv-leftover.js: the lines under a Host project's tokens that say where else their variables are set. The words come from the pure
// loLines; when it asks and what it keeps run in a vm context against a small fake DOM. Where the lines stand on the project page is
// profilepage.test.js's.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const FILE = path.join(__dirname, "..", "static", "pfv-leftover.js");
const { loLines } = require(FILE);

const FAILED = "Could not check your shell files for copies of these keys.";
const CAPPED = "There is more in your shell files than CuliBox reads, so a copy can be in a place it did not look at.";
const hit = (over) => Object.assign({ name: "OPENAI_API_KEY", file: "~/.zshrc", path: "/home/u/.zshrc", line: 12 }, over);
const answer = (over) => Object.assign({ found: [], server: [], unread: [], capped: false }, over);
const foundText = (name, file, line) => name + " is also set in " + file + ":" + line + ". Delete that line to use only this one.";

test("loLines: a found line names the variable, the file and the line, and copies the full path", () => {
  assert.deepStrictEqual(loLines(answer({ found: [hit()] })), [{ text: foundText("OPENAI_API_KEY", "~/.zshrc", 12), copy: "/home/u/.zshrc:12" }]);
});

test("loLines: CuliBox's own environment, an unread file and more than is read have their own words and nothing to copy", () => {
  assert.deepStrictEqual(loLines(answer({ server: ["OPENAI_API_KEY"] })),
    [{ text: "OPENAI_API_KEY is also set in CuliBox's own environment. Remove it where CuliBox is started, then restart CuliBox.", copy: "" }]);
  assert.deepStrictEqual(loLines(answer({ unread: ["~/.zshrc"] })), [{ text: "~/.zshrc could not be read, so a copy there would not show here.", copy: "" }]);
  assert.deepStrictEqual(loLines(answer({ capped: true })), [{ text: CAPPED, copy: "" }]);
});

test("loLines: found, then server, then unread, then capped, each in the answer's order", () => {
  const lines = loLines(answer({
    capped: true, unread: ["~/.profile", "~/.envrc"], server: ["B_KEY"],
    found: [hit({ name: "A_KEY", line: 1 }), hit({ name: "B_KEY", file: "/srv/app/.env", path: "/srv/app/.env", line: 3 })],
  }));
  assert.deepStrictEqual(lines.map((l) => l.text), [
    foundText("A_KEY", "~/.zshrc", 1), foundText("B_KEY", "/srv/app/.env", 3),
    "B_KEY is also set in CuliBox's own environment. Remove it where CuliBox is started, then restart CuliBox.",
    "~/.profile could not be read, so a copy there would not show here.",
    "~/.envrc could not be read, so a copy there would not show here.",
    CAPPED,
  ]);
  assert.deepStrictEqual(lines.map((l) => l.copy), ["/home/u/.zshrc:1", "/srv/app/.env:3", "", "", "", ""]);
});

test("loLines: nothing found says nothing; no answer says it could not check", () => {
  assert.deepStrictEqual(loLines(answer()), []);
  assert.deepStrictEqual(loLines(null), [{ text: FAILED, copy: "" }]);
});

// --- when it asks, and what it keeps ------------------------------------------------------------------------------------------

class Node {
  constructor(tag) { this.tag = tag; this.children = []; this.own = ""; this.className = ""; this.attrs = {}; }
  get textContent() { return this.own + this.children.map((c) => c.textContent).join(""); }
  set textContent(v) { this.children = []; this.own = String(v); }
  set innerHTML(_) { throw new Error("innerHTML"); }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  append(...cs) { this.children.push(...cs.map((c) => (typeof c === "string" ? Object.assign(new Node("#text"), { own: c }) : c))); }
  replaceChildren(...cs) { this.children = []; this.own = ""; this.append(...cs); }
  focus() { Node.focused = this; }
  all(tag, out = []) { for (const c of this.children) { if (c.tag === tag) out.push(c); c.all(tag, out); } return out; }
}

// One page: pfv-leftover.js and stand-ins for what other scripts own. asked: the paths requested, each with the two ways to answer it.
function page(name) {
  const asked = [], copied = [];
  const box = {
    pfvState: { name: name || "app" },
    pfvMk: (tag, cls, text) => { const e = new Node(tag); if (cls) e.className = cls; if (text !== undefined) e.textContent = text; return e; },
    pfvDrawLink: (label, cls, aria) => { const b = new Node("button"); b.className = "pfv-link " + cls; b.textContent = label; if (aria) b.setAttribute("aria-label", aria); return b; },
    api: (p) => new Promise((resolve, reject) => { asked.push({ path: p, resolve, reject }); }),
    copyPath: (text, refocus) => { copied.push(text); refocus(); },
  };
  vm.createContext(box);
  new vm.Script(fs.readFileSync(FILE, "utf8"), { filename: "pfv-leftover.js" }).runInContext(box);
  return { box, asked, copied };
}
const doc = (over) => Object.assign({ runtime: "host", tokens: ["openai"], default_cwd: "/srv/app" }, over);
const settle = async () => { for (let i = 0; i < 8; i++) await Promise.resolve(); };
const paragraphs = (nodes) => (nodes.length ? nodes[0].all("p").map((p) => p.textContent) : []);
const FOUND = answer({ found: [hit()] });
const FOUND_TEXT = foundText("OPENAI_API_KEY", "~/.zshrc", 12) + "Copy";

test("a Box project, one with no tier and one with no tokens ask nothing and draw nothing", () => {
  const t = page();
  for (const d of [doc({ runtime: "box" }), doc({ runtime: undefined }), doc({ tokens: [] }), doc({ tokens: undefined }), null]) {
    assert.strictEqual(t.box.loNodes("app", d).length, 0, JSON.stringify(d));
  }
  t.box.loShown("app", doc({ runtime: "box" }));
  assert.strictEqual(t.asked.length, 0);
});

test("the first draw asks and shows nothing while it loads; the answer fills the drawn node, and a repaint does not ask again", async () => {
  const t = page("my app");
  const first = t.box.loNodes("my app", doc());
  assert.strictEqual(first.length, 1);
  assert.strictEqual(first[0].children.length, 0, "nothing while it loads");
  assert.deepStrictEqual(t.asked.map((a) => a.path), ["/api/profiles/my%20app/leftovers"]);
  assert.strictEqual(t.box.loNodes("my app", doc())[0].children.length, 0);
  t.asked[0].resolve(FOUND);
  await settle();
  const again = t.box.loNodes("my app", doc());
  assert.deepStrictEqual(paragraphs(again), [FOUND_TEXT]);
  assert.strictEqual(t.asked.length, 1);
});

test("the node on screen is the one filled; other tokens or another folder are asked about again", async () => {
  const t = page();
  t.box.loNodes("app", doc());
  const shown = t.box.loNodes("app", doc());
  t.asked[0].resolve(FOUND);
  await settle();
  assert.deepStrictEqual(paragraphs(shown), [FOUND_TEXT]);
  assert.deepStrictEqual(paragraphs(t.box.loNodes("app", doc({ tokens: ["openai", "telegram"] }))), []);
  t.box.loNodes("app", doc({ tokens: ["openai", "telegram"], default_cwd: "/srv/other" }));
  assert.strictEqual(t.asked.length, 3);
});

test("the page opened again asks again, the old lines standing until the answer; a key that is gone takes its line away", async () => {
  const t = page();
  const nodes = t.box.loNodes("app", doc());
  t.asked[0].resolve(FOUND);
  await settle();
  t.box.loShown("app", doc());
  assert.strictEqual(t.asked.length, 2);
  assert.deepStrictEqual(paragraphs(nodes), [FOUND_TEXT]);
  t.asked[1].resolve(answer());
  await settle();
  assert.strictEqual(nodes[0].children.length, 0);
});

test("a project that went to Box and back to Host is asked about anew, whether the page was opened again in between or only drawn", async () => {
  const boxed = doc({ runtime: "box" });
  const ways = {
    "opened again": (t) => t.box.loShown("app", boxed),
    "drawn again": (t) => assert.strictEqual(t.box.loNodes("app", boxed).length, 0),
  };
  for (const [what, toBox] of Object.entries(ways)) {
    const t = page();
    t.box.loNodes("app", doc());
    t.asked[0].resolve(FOUND);
    await settle();
    toBox(t);
    assert.strictEqual(t.asked.length, 1, what + ": a Box project is not asked about");
    const back = t.box.loNodes("app", doc());
    assert.deepStrictEqual(paragraphs(back), [], what + ": the old answer is gone");
    assert.strictEqual(t.asked.length, 2, what);
    t.asked[1].resolve(FOUND);
    await settle();
    assert.deepStrictEqual(paragraphs(back), [FOUND_TEXT], what);
  }
});

test("an answer with the lines already on screen leaves them alone, so Copy keeps the focus; one that differs is drawn", async () => {
  const t = page();
  const [node] = t.box.loNodes("app", doc());
  t.asked[0].resolve(FOUND);
  await settle();
  const line = node.children[0], copy = node.all("button")[0];
  t.box.loShown("app", doc());
  t.asked[1].resolve(answer({ found: [hit()] }));
  await settle();
  assert.strictEqual(node.children[0], line);
  assert.strictEqual(node.all("button")[0], copy, "the very button");
  // The same words, but another path to copy: "~" is not the whole path.
  t.box.loShown("app", doc());
  t.asked[2].resolve(answer({ found: [hit({ path: "/home/v/.zshrc" })] }));
  await settle();
  node.all("button")[0].onclick();
  assert.deepStrictEqual(t.copied, ["/home/v/.zshrc:12"]);
  // A page drawn anew has a new node: the held lines go into it.
  assert.deepStrictEqual(paragraphs(t.box.loNodes("app", doc())), [FOUND_TEXT]);
});

test("an answer that arrives after the user moved to another project is dropped, and never lands on that project's lines", async () => {
  const t = page("a");
  const a = t.box.loNodes("a", doc());
  t.box.pfvState.name = "b";
  t.box.loShown("b", doc());
  const b = t.box.loNodes("b", doc());
  t.asked[1].resolve(answer({ server: ["B_KEY"] }));
  t.asked[0].resolve(FOUND);
  await settle();
  assert.strictEqual(a[0].children.length, 0, "the page that was left is not written to");
  assert.match(b[0].textContent, /^B_KEY is also set/);
  assert.doesNotMatch(b[0].textContent, /OPENAI/);
  // Back on the first: asked anew, not filled from the answer that was dropped.
  t.box.pfvState.name = "a";
  t.box.loShown("a", doc());
  assert.strictEqual(t.box.loNodes("a", doc())[0].children.length, 0);
  assert.strictEqual(t.asked.length, 3);
});

test("an answer for a project that left the screen without another being drawn is dropped too", async () => {
  const t = page("a");
  const a = t.box.loNodes("a", doc());
  t.box.pfvState.name = "";
  t.asked[0].resolve(FOUND);
  await settle();
  assert.strictEqual(a[0].children.length, 0);
});

test("an older answer of the same project never lands over a newer one", async () => {
  const t = page();
  const nodes = t.box.loNodes("app", doc());
  t.box.loShown("app", doc());
  t.asked[1].resolve(answer());
  t.asked[0].resolve(FOUND);
  await settle();
  assert.strictEqual(nodes[0].children.length, 0);
});

test("a request that fails says the shell files could not be checked", async () => {
  const t = page();
  const nodes = t.box.loNodes("app", doc());
  t.asked[0].reject(new Error("403"));
  await settle();
  assert.deepStrictEqual(paragraphs(nodes), [FAILED]);
});

test("a file name with markup in it is drawn as text; Copy copies the path and keeps the focus, and only a found line has one", async () => {
  const t = page();
  const nodes = t.box.loNodes("app", doc());
  const evil = "/srv/<img src=x onerror=alert(1)>/.env";
  t.asked[0].resolve(answer({ found: [hit({ file: evil, path: evil, line: 2 })], unread: ["<img>"], capped: true }));
  await settle();
  assert.strictEqual(nodes[0].all("img").length, 0);
  assert.ok(paragraphs(nodes)[0].startsWith(foundText("OPENAI_API_KEY", evil, 2)));
  assert.strictEqual(paragraphs(nodes)[1], "<img> could not be read, so a copy there would not show here.");
  const buttons = nodes[0].all("button");
  assert.deepStrictEqual(buttons.map((b) => [b.textContent, b.attrs["aria-label"]]), [["Copy", "Copy " + evil + ":2"]]);
  buttons[0].onclick();
  assert.deepStrictEqual(t.copied, [evil + ":2"]);
  assert.strictEqual(Node.focused, buttons[0]);
});
