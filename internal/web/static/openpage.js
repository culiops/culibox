"use strict";

// Open page (spec "Agent pages", section 4.2): the button in the "Your turn" strip of a boxed session that shows the .html file its agent
// ended the turn with. The server gives the name (row.page), which is the agent's own words. What the name is, if it is anything, is
// answered by the resolver the terminal's links use (POST /api/fs/resolve): the same folders, the same limits. Nothing found: no button.

const OPEN_PAGE_KEEP = 200; // answers kept, the oldest go

const openPageKept = new Map(); // key -> {ask: Promise, page: what openPageFor answers, once it is known}

// openPagePlace: the folder and the name in it that the resolver is asked for; null for a file that is not below a folder of the session.
// A session's own words for the folders: where the agent works now, where it started, and that with its links followed.
function openPagePlace(row) {
  const term = typeof terminalTabFor === "function" ? terminalTabFor(row.id) : null;
  const dirs = [term && term.agentCwd, row.cwd, row.cwd_resolved]
    .filter((d) => typeof d === "string" && d.startsWith("/")).map((d) => normalizePath(d));
  if (!dirs.length || row.page.startsWith("~")) return null;
  const file = normalizePath(row.page.startsWith("/") ? row.page : dirs[0] + "/" + row.page);
  const base = dirs.find((d) => file.startsWith(d === "/" ? d : d + "/"));
  return base ? { base, token: file.slice(base === "/" ? 1 : base.length + 1) } : null;
}

// openPageAsk is the one entry of a session's page in one turn: the first call asks, later ones find it. A question that got no answer is
// forgotten, so the next poll asks again.
function openPageAsk(row) {
  if (!row || !row.page) return null;
  const at = openPagePlace(row);
  if (!at) return null;
  const key = JSON.stringify([row.id, row.page, row.state_since || "", at.base]);
  let e = openPageKept.get(key);
  if (e) return e;
  e = { page: null };
  e.ask = (async () => {
    try {
      const got = await fsResolve(at.base, [at.token], false);
      const res = got && Array.isArray(got.results) ? got.results[0] : null;
      if (res && Array.isArray(res.candidates) && res.candidates.length) {
        e.page = Object.assign({}, res, at, { label: "Open page: " + at.token.slice(at.token.lastIndexOf("/") + 1) });
      }
    } catch (_) {
      if (openPageKept.get(key) === e) openPageKept.delete(key);
    }
    return e.page;
  })();
  openPageKept.set(key, e);
  if (openPageKept.size > OPEN_PAGE_KEEP) openPageKept.delete(openPageKept.keys().next().value);
  return e;
}

// openPageFor: the page of this row's turn, {label, candidates, base, token}, or null when there is none.
async function openPageFor(row) {
  const e = openPageAsk(row);
  return e ? e.ask : null;
}

// openPageNow: the same, as far as it is known now. The first call asks, and then() runs once if the answer is a page.
function openPageNow(row, then) {
  const e = openPageAsk(row);
  if (!e) return null;
  if (!e.told) {
    e.told = true;
    e.ask.then((page) => { if (page) then(); });
  }
  return e.page;
}

// openPageButton: `page` is openPageNow's. It opens in the dock of the row's own session, whichever pane is the focused one.
function openPageButton(row, page) {
  const b = document.createElement("button");
  b.type = "button";
  b.className = "btn btn-sm ns-page";
  b.textContent = page.label;
  b.title = page.candidates.length === 1 ? page.candidates[0].path : page.token;
  b.onclick = (e) => {
    e.stopPropagation();
    const plan = termResolvedOpen(page, page.base, page.token, {});
    if (!plan) return;
    if (opensInDock()) dockOpenFile(row.id, plan.path, plan.opts);
    else openFile(plan.path, plan.opts);
  };
  return b;
}

if (typeof module !== "undefined" && module.exports) module.exports = { openPageFor, openPageNow, openPageButton, openPagePlace };
