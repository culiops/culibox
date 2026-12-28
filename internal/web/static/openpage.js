"use strict";

// Open page (spec "Agent pages", section 4.2): the button in the "Your turn" strip of a boxed session that shows the .html file its agent
// ended the turn with. The server gives the name (row.page), which is the agent's own words. What the name is, if it is anything, is
// answered by the resolver the terminal's links use (POST /api/fs/resolve), with its limits; only a file below the session's own folders
// counts, not one of the repository's other checkouts. When the message names a file that is not there, the page the agent wrote in the
// turn (row.page_written) is asked for next. Nothing found: no button.

const OPEN_PAGE_KEEP = 200; // answers kept, the oldest go

const openPageKept = new Map(); // key -> {ask: Promise, page: what openPageFor answers, once it is known}

// openPageDirs: a session's own folders: where the agent works now, where it started, and that with its links followed.
function openPageDirs(row) {
  const term = typeof terminalTabFor === "function" ? terminalTabFor(row.id) : null;
  return [term && term.agentCwd, row.cwd, row.cwd_resolved]
    .filter((d) => typeof d === "string" && d.startsWith("/")).map((d) => normalizePath(d));
}

function openPageBelow(file, dir) {
  return file.startsWith(dir === "/" ? dir : dir + "/");
}

// openPagePlace: the folder and the name in it that the resolver is asked for, for the file `page`; null for a file that is not below a folder of the session.
function openPagePlace(row, page) {
  const dirs = openPageDirs(row);
  if (!dirs.length || !page || page.startsWith("~")) return null;
  const file = normalizePath(page.startsWith("/") ? page : dirs[0] + "/" + page);
  const base = dirs.find((d) => openPageBelow(file, d));
  return base ? { base, token: file.slice(base === "/" ? 1 : base.length + 1) } : null;
}

// openPageAsk is the one entry of a session's page in one turn: the first call asks, later ones find it. A question that got no answer is
// forgotten, so the next poll asks again.
function openPageAsk(row) {
  if (!row || !row.page) return null;
  const places = [openPagePlace(row, row.page), openPagePlace(row, row.page_written)].filter(Boolean);
  if (!places.length) return null;
  const key = JSON.stringify([row.id, row.state_since || "", places]);
  let e = openPageKept.get(key);
  if (e) return e;
  e = { page: null };
  e.ask = (async () => {
    try {
      for (const at of places) {
        const got = await fsResolve(at.base, [at.token], false);
        const res = got && Array.isArray(got.results) ? got.results[0] : null;
        const dirs = openPageDirs(row);
        const candidates = (res && Array.isArray(res.candidates) ? res.candidates : []).filter((c) => dirs.some((d) => openPageBelow(c.path, d)));
        if (!candidates.length) continue;
        e.page = Object.assign({}, res, at, { candidates, label: "Open page: " + at.token.slice(at.token.lastIndexOf("/") + 1) });
        break;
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
    const opts = Object.assign({}, plan.opts, { view: "page" });
    if (opensInDock()) dockOpenFile(row.id, plan.path, opts);
    else openFile(plan.path, Object.assign(opts, { sid: row.id }));
  };
  return b;
}

if (typeof module !== "undefined" && module.exports) module.exports = { openPageFor, openPageNow, openPageButton, openPagePlace };
