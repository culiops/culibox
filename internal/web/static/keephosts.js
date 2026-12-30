"use strict";

// The first credential keeps the websites (#414, D9). A project with no binding reaches the whole internet; once it holds an AWS
// connection, a GitHub binding or a token its box reaches only the built-in list and egress_allow (a Host project has no such list).
// The websites its box sessions reached in the last 30 days (POST /api/profiles/{name}/keep-hosts, which has already left out
// port-other, not-allowable and already-listed hosts) are offered as a checklist, so the save does not cut a project off from what it
// used. This file is the model and the panel; the editors that show it (the project page's Access block, the Credentials "Use in
// project…" drawer, the phone editor) own when to ask and what to send.
//
// Classic script: its globals are read by profilepage.js and credentials.js. accSharedHost / accAllowText come from accessmodel.js and
// pfHostLock from profileform.js (read at call time), so the tests run the three scripts in one vm context.

const KEEP_TITLE = "Keep these websites reachable?";
const KEEP_BODY = "Once this project holds credentials, its box reaches only the built-in list and the websites you keep. Its box sessions reached these in the last 30 days:";
const KEEP_RISK = "These websites can also receive data from a box that now holds credentials.";
const KEEP_NONE = "This project has not run in a box yet, so there is nothing to keep. A website its box is refused later shows on the session's Access tab with Allow.";
const KEEP_WITHOUT = "Save without them";
// Drafts beyond the spec's copy (listed in the task report for the founder).
const KEEP_MORE = "This project reached more websites than fit here. The rest show on a session's Access tab with Allow.";
const KEEP_FAILED = "Could not check which websites this project's box reached, so this saves without keeping any.";
// The most egress_allow entries one profile may hold (internal/config MaxEgressAllow).
const KEEP_MAX = 32;

function keepNonEmpty(v) {
  return Array.isArray(v) ? v.length > 0 : !!v && typeof v === "object" ? Object.keys(v).length > 0 : !!v;
}

// pfBound: the document holds a credential binding, the server's rule (config.Bindings.Any: inline AWS, AWS connections, GitHub, tokens).
function pfBound(doc) {
  const d = doc && typeof doc === "object" ? doc : {};
  return !!d.aws || (Array.isArray(d.aws_connections) && d.aws_connections.length > 0) || !!d.github || (Array.isArray(d.tokens) && d.tokens.length > 0);
}

// keepTrigger: the save would take the project from no binding to a binding, and the network is cut by it: egress_open leaves it open,
// and a Host project has no list to be cut by. draft is the document as it will be sent, with its tier settled (pfAutoBox), so a
// project the save moves to Box is asked. view: the project's list row, where the caller has one: a project saved as Host that something
// else opens on Box anyway (profileform.js pfHostLock) gets the list there, so it is asked too.
function keepTrigger(saved, draft, view) {
  if (pfBound(saved) || !pfBound(draft) || draft.egress_open === true) return false;
  return draft.runtime !== "host" || pfHostLock(view).length > 0;
}

// keepFetch: what the project's box sessions reached, for the draft (8 s at most: Save waits for it). Rejects on any failure: the caller saves without a panel then.
async function keepFetch(name, draft) {
  const r = await api("/api/profiles/" + encodeURIComponent(name) + "/keep-hosts", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(draft), timeoutMs: 8000,
  });
  if (!r || typeof r !== "object" || !Array.isArray(r.hosts)) throw new Error("no answer");
  return r;
}

// keepModel: the reply as the panel shows it. state: "list" (hosts to keep), "none" (no box history: say so, the normal Save stays),
// "skip" (it has run, but nothing is left to keep: no panel). Rows keep the most used first; a shared file host starts unchecked.
function keepModel(reply) {
  const r = reply && typeof reply === "object" ? reply : {};
  const rows = (Array.isArray(r.hosts) ? r.hosts : [])
    .filter((h) => h && typeof h.host === "string" && h.host !== "")
    .map((h) => ({ host: h.host, count: Number(h.count) || 0, shared: accSharedHost(h.host) }))
    .sort((a, b) => b.count - a.count)
    .map((h) => ({ host: h.host, count: h.count, checked: !h.shared, shared: h.shared }));
  const state = rows.length ? "list" : r.history === false ? "none" : "skip";
  return { state, rows, truncated: r.truncated === true };
}

// keepMerge: the draft with `hosts` added to egress_allow once each, after what it lists, within the most one profile may hold.
// Nothing to add leaves the document as it is.
function keepMerge(draft, hosts) {
  const out = Object.assign({}, draft);
  const have = Array.isArray(out.egress_allow) ? out.egress_allow.slice() : [];
  const add = [];
  for (const h of Array.isArray(hosts) ? hosts : []) {
    if (typeof h !== "string" || h === "" || have.includes(h) || add.includes(h)) continue;
    if (have.length + add.length >= KEEP_MAX) break;
    add.push(h);
  }
  if (!add.length) return out;
  out.egress_allow = have.concat(add);
  return out;
}

// keepTicked: the hosts ticked when the panel first opens (the editor keeps this Set and hands it back to keepPanel on a redraw).
function keepTicked(model) {
  return new Set(model.rows.filter((r) => r.checked).map((r) => r.host));
}

function keepSaveLabel(n) {
  return "Save with " + n + " website" + (n === 1 ? "" : "s");
}

function keepEl(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// keepPanel: the question. Hosts reach the DOM as text only. handlers: onSave(hosts) with the ticked hosts, onWithout() for the
// other button, and for "Save with" once nothing is ticked (unchecking all is "without"). The "none" state is a title and one line:
// the editor's own Save stays. `ticked` (optional Set, from keepTicked) is the editor's memory of the ticks, so a redraw keeps them.
function keepPanel(model, handlers, ticked) {
  const h = handlers || {};
  const box = keepEl("div", "keep-panel");
  box.setAttribute("role", "group");
  box.setAttribute("aria-label", KEEP_TITLE);
  box.append(keepEl("p", "keep-title", KEEP_TITLE));
  if (model.state === "none") {
    box.append(keepEl("p", "keep-body", KEEP_NONE));
    return box;
  }
  box.append(keepEl("p", "keep-body", KEEP_BODY));
  const on = new Set(model.rows.filter((r) => (ticked ? ticked.has(r.host) : r.checked)).map((r) => r.host));
  const list = keepEl("div", "keep-rows");
  const save = keepEl("button", "btn btn-primary keep-save");
  save.type = "button";
  const without = keepEl("button", "btn keep-without", KEEP_WITHOUT);
  without.type = "button";
  const sync = () => {
    save.textContent = keepSaveLabel(on.size);
    save.hidden = on.size === 0;
    if (ticked) { ticked.clear(); for (const x of on) ticked.add(x); }
  };
  for (const r of model.rows) {
    const row = keepEl("label", "check keep-row");
    const cb = keepEl("input", "check-box");
    cb.type = "checkbox";
    cb.checked = on.has(r.host);
    cb.setAttribute("aria-label", r.host);
    cb.onchange = () => {
      if (cb.checked) on.add(r.host); else on.delete(r.host);
      sync();
    };
    const text = keepEl("span", "keep-text");
    text.append(keepEl("span", "keep-host", r.host));
    if (r.shared) text.append(keepEl("span", "keep-shared", accAllowText(r.host, "").shared));
    row.append(cb, text, keepEl("span", "keep-count", String(r.count)));
    list.append(row);
  }
  box.append(list);
  if (model.truncated) box.append(keepEl("p", "keep-more", KEEP_MORE));
  box.append(keepEl("p", "keep-risk", KEEP_RISK));
  const btns = keepEl("div", "keep-btns");
  // The ticked hosts, in the list's order.
  const picked = () => model.rows.filter((r) => on.has(r.host)).map((r) => r.host);
  save.onclick = () => { if (typeof h.onSave === "function") h.onSave(picked()); };
  without.onclick = () => { if (typeof h.onWithout === "function") h.onWithout(); };
  btns.append(save, without);
  box.append(btns);
  sync();
  return box;
}
