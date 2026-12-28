"use strict";
// The Page view in the dock's EditorTab: when an .html file opens on it, what the toggle says, who has the body, what is kept.
// editormd.js runs it with the markdown Preview's own rules (editor-markdown.test.js), so what is asked here is where the two differ.
const test = require("node:test");
const assert = require("node:assert");
const { page } = require("./editorpage.js");

async function open(path, o) {
  const p = page();
  p.setRead({ ok: true, status: 200, data: { kind: "text", content: "<h1>x</h1>", version: "v1" } });
  const tab = await p.open(path || "/p/options.html", o);
  await p.settle();
  return { p, tab, pages: () => p.st.pages || [] };
}
const labels = (tab) => [tab.seg.preview, tab.seg.code, tab.seg.changes].filter((b) => !b.hidden).map((b) => b.textContent);

test("the toggle reads Page | Source | Changes for .html and .htm, and as before for the others", async () => {
  for (const [path, want] of [["/p/a.html", ["Page", "Source", "Changes"]], ["/p/A.HTM", ["Page", "Source", "Changes"]], ["/p/a.md", ["Preview", "Source", "Changes"]], ["/p/a.go", ["Code", "Changes"]]]) {
    const { tab } = await open(path);
    assert.deepEqual(labels(tab), want, path);
    assert.equal(tab.seg.preview.title, want.length === 3 ? want[0] : "Preview", path);
  }
});

test("an .html file opens on its page, drawn from the text read, once; the editor is not made for it", async () => {
  const { p, tab, pages } = await open();
  assert.equal(pages().length, 1);
  assert.deepEqual(pages()[0].texts, ["<h1>x</h1>"]);
  assert.equal(pages()[0].o.path, "/p/options.html");
  assert.equal(pages()[0].o.box, "");
  assert.equal(pages()[0].o.sid(), "s1", "the answer goes to the session of the dock");
  assert.equal(tab.bodyEl.children[0], tab.md.pane);
  assert.equal(tab.md.pane.className, "dk-page");
  assert.equal(tab.previewing, true);
  assert.equal(p.st.renders.length, 0, "markdown has no part in it");
  assert.equal(p.st.editors.length, 0);
});

test("the page follows the buffer 300 ms after a change, in the same view", async () => {
  const { p, tab, pages } = await open();
  tab.model.type("<h1>y</h1>");
  p.st.timers.filter((t) => t.ms === 300 && !t.dead).forEach((t) => t.fn());
  assert.deepEqual(pages()[0].texts, ["<h1>x</h1>", "<h1>y</h1>"]);
  assert.equal(pages().length, 1);
});

test("Source takes the body; back on Page it is the same view at the same place, not drawn again by us", async () => {
  const { tab, pages } = await open();
  pages()[0].scroll = 240;
  tab.seg.code.click();
  assert.equal(tab.previewing, false);
  pages()[0].scroll = 0; // off the screen
  tab.seg.preview.click();
  assert.equal(tab.previewing, true);
  assert.equal(pages().length, 1);
  assert.equal(pages()[0].texts.length, 1);
  assert.equal(pages()[0].scroll, 240);
  assert.equal(tab.scroll, 240);
  assert.ok(pages()[0].focused > 0, "the keyboard goes to the page");
});

test("what was picked, the place and the view are kept when the session goes out of view and comes back", async () => {
  const { p, tab, pages } = await open();
  pages()[0].scroll = 77;
  const left = tab.leave();
  tab.dispose();
  assert.equal(pages()[0].disposed, true);
  const back = await p.open("/p/options.html", { left });
  await p.settle();
  assert.equal(pages().length, 2);
  assert.deepEqual(pages()[1].o.left, { kept: "/p/options.html" });
  assert.equal(pages()[1].scroll, 77);
  back.seg.code.click();
  const again = back.leave();
  assert.deepEqual(again.md.page, { kept: "/p/options.html" }, "also when it was left in Source");
});

test("a new empty page opens in Source; a file of a box has its Page", async () => {
  const { tab } = await open("/p/a.html", { view: "source" });
  assert.equal(tab.previewing, false);
  const b = await open("/work/a.html", { box: "s9" });
  assert.equal(b.tab.previewing, true);
  assert.equal(b.pages()[0].o.box, "s9");
});

test("the menu has no font size while a page is shown: it would change nothing there", async () => {
  const { tab } = await open();
  assert.equal(tab.fontRow(), null);
  tab.seg.code.click();
  assert.ok(tab.fontRow());
});

test("a line asked for opens Source, at the line: a page has none", async () => {
  const { p, tab, pages } = await open("/p/index.html", { line: 1, col: 3 });
  assert.equal(tab.previewing, false);
  assert.equal(pages().length, 0);
  assert.deepEqual(p.st.editors[0].centered, [1]);
});

test("a line asked for in a tab that shows its page brings Source up; in Changes it stays there", async () => {
  const { p, tab } = await open();
  assert.equal(tab.previewing, true);
  tab.revealLine(1, 1, true);
  assert.equal(tab.previewing, false);
  assert.deepEqual(p.st.editors[0].centered, [1]);
  const md = await open("/p/a.md");
  md.tab.revealLine(1, 1, true);
  assert.equal(md.tab.previewing, true, "a document keeps its Preview, as it did");
});

test("Follow agent's own line leaves the page up, for the pick is being made there", async () => {
  const { tab } = await open();
  tab.revealLine(1);
  assert.equal(tab.previewing, true);
});

test("the page asked for (Open page) is what shows, whatever the tab was left at, and what was picked is kept", async () => {
  const { p, tab, pages } = await open();
  tab.seg.code.click();
  tab.showPage();
  assert.equal(tab.previewing, true);
  tab.seg.code.click();
  const left = tab.leave();
  tab.dispose();
  const back = await p.open("/p/options.html", { left, view: "page" });
  await p.settle();
  assert.equal(back.previewing, true);
  assert.deepEqual(pages().at(-1).o.left, { kept: "/p/options.html" });
  const changed = await p.open("/p/options.html", { left: Object.assign({}, left, { changes: true }), view: "page" });
  await p.settle();
  assert.equal(changed.previewing, true);
});
