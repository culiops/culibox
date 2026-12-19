"use strict";

// The Delete dialog of an app (apps phase 1, task F5), index.html's #app-delete-modal. pfv-apps.js's card has a quiet "Delete…" button
// (its "delete" hook, drawn only when this file has registered it) far from the run buttons; it opens this dialog. The dialog says what
// goes (the server's counts of GET …/delete-facts, put in words by appsdelete.js), that it cannot be undone and what stays, then:
//   1. Export first: a plain download of GET …/export. An anchor is followed, so the zip goes to the browser's downloads and is never read
//      into the page's memory (a failed export shows as a failed download, which this page cannot see: that is why the second way exists);
//   2. Delete, which is off until Export has been pressed or "Delete without exporting" is ticked, and is guarded against a double press.
// Delete posts the facts' token from this page's signed-in session (browserOnly on the server). Done: the dialog closes and the Apps block
// is read again (pfappReload). A refusal (the app is running, the facts changed) shows the server's words in the dialog; there is no force
// option. The facts changing (facts_changed) reads them again and the export or tick given for the old ones no longer counts.
//
// A modal of its own, not askConfirm: the dialog holds a download button and a tick whose state decides the confirm.
// Every server string goes on the page as text (textContent). Classic script: every top-level name starts with pfappdel/PFAPPDEL_.
// appsdelete.js (appsDel*) and appsmodel.js are read bare; so are, at call time, pfv-apps.js's pfappRegisterHook and pfappReload and
// app.js's api.

const PFAPPDEL_ID = "app-delete-modal";

// pfappdelSt: the open dialog's state (appsDelNew), null while it is closed. An answer for a state that is no longer this one draws nothing.
let pfappdelSt = null;

const pfappdelPost = (body) => ({ method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });

function pfappdelMk(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
}

// pfappdelWire: once per page: closing the dialog (Esc, the x, Cancel, the backdrop, done) ends its state; Delete is the footer's button.
function pfappdelWire(d) {
  if (d.__pfappdelWired) return;
  d.__pfappdelWired = true;
  d.addEventListener("close", () => { pfappdelSt = null; });
  // Esc while the delete is out would hide its answer: it stays open until the server has answered.
  d.addEventListener("cancel", (e) => { if (pfappdelSt && pfappdelSt.posting) e.preventDefault(); });
  const go = document.getElementById("appdel-go");
  if (go) go.onclick = () => pfappdelGo();
}

// pfappdelOpen: the dialog for the app of a card ({app, project}). true when shown.
function pfappdelOpen(card) {
  if (typeof document === "undefined" || typeof api !== "function") return false;
  const d = document.getElementById(PFAPPDEL_ID);
  const c = card && typeof card === "object" ? card : {};
  if (!d || typeof c.project !== "string" || c.project === "" || typeof c.app !== "string" || c.app === "") return false;
  pfappdelWire(d);
  pfappdelSt = appsDelNew({ project: c.project, app: c.app });
  if (!d.open) d.showModal();
  pfappdelRead();
  return true;
}

// pfappdelRead: read the facts. Only the newest ask's answer is drawn (appsDelTake / appsDelFail).
async function pfappdelRead() {
  const st = pfappdelSt;
  if (!st) return;
  const a = appsDelAsk(st);
  pfappdelPaint();
  let reply = null;
  let err = null;
  try {
    reply = await api(a.path, { credentials: "same-origin" });
  } catch (e) {
    err = e && e.message ? (e.status ? String(e.message) : "What it holds could not be read: " + e.message) : "What it holds could not be read";
  }
  if (pfappdelSt !== st) return;
  if (err === null ? appsDelTake(st, a.seq, reply) : appsDelFail(st, a.seq, err)) pfappdelPaint();
}

// pfappdelExport: Export first. The browser follows an anchor to the export's path: a download, not a read into this page. The anchor is
// attached while it is clicked (Firefox needs that) and removed at once.
function pfappdelExport() {
  const st = pfappdelSt;
  if (!st || st.facts === null || st.posting) return;
  const d = document.getElementById(PFAPPDEL_ID);
  const a = pfappdelMk("a", "appdel-dl");
  a.href = appsDelExportPath(st.project, st.app);
  a.download = "culibox-app-" + st.app + ".zip";
  a.hidden = true;
  if (d) d.append(a);
  a.click();
  a.remove();
  appsDelExported(st);
  pfappdelPaint();
}

// pfappdelGo: Delete. Only when it is on (appsDelReady); posting is set before anything is awaited, so a second press while the first is
// out does nothing.
async function pfappdelGo() {
  const st = pfappdelSt;
  if (!st || st.posting || !appsDelReady(st).ok) return;
  st.posting = true;
  st.err = "";
  pfappdelPaint();
  try {
    await api("/api/projects/" + encodeURIComponent(st.project) + "/apps/" + encodeURIComponent(st.app) + "/delete", pfappdelPost(appsDelConfirmBody(st)));
  } catch (e) {
    if (pfappdelSt !== st) {
      // The dialog was closed by a way that cannot be held back (the backdrop): the refusal is not dropped, it shows on the card.
      pfappdelLate(st, e);
      return;
    }
    if (appsDelRefused(st, e) === "reread") pfappdelRead();
    else pfappdelPaint();
    return;
  }
  st.posting = false;
  // Deleted: the block is read again whether or not the dialog is still open, so the card goes.
  if (typeof pfappReload === "function") pfappReload(st.project);
  if (pfappdelSt === st) {
    const d = document.getElementById(PFAPPDEL_ID);
    if (d && d.open) d.close();
  }
}

// pfappdelLate: the delete failed after its dialog was closed. The words go on the app's card (as every refusal of a card does), when that
// project is still the one on screen, and the block is read again.
function pfappdelLate(st, e) {
  appsDelRefused(st, e);
  if (typeof pfappState !== "undefined" && pfappState.name === st.project && typeof pfappUI !== "undefined") {
    pfappUI.errs[st.app] = st.err;
    if (typeof pfappRepaint === "function") pfappRepaint();
  }
  if (typeof pfappReload === "function") pfappReload(st.project);
}

// --- drawing -----------------------------------------------------------------------------------------------------------------------------

function pfappdelFind(root, key) {
  for (const c of Array.from(root.children || [])) {
    if (c.dataset && c.dataset.k === key) return c;
    const deeper = pfappdelFind(c, key);
    if (deeper) return deeper;
  }
  return null;
}

// pfappdelPaint: draw the dialog from its state. The control that had the keyboard has it again after the draw (the same data-k).
function pfappdelPaint() {
  const st = pfappdelSt;
  if (!st || typeof document === "undefined") return;
  const v = appsDelView(st);
  const title = document.getElementById("appdel-title");
  if (title) title.textContent = v.title;
  const go = document.getElementById("appdel-go");
  if (go) {
    go.textContent = v.deleteLabel;
    go.disabled = !v.ready.ok;
    if (v.ready.ok) go.removeAttribute("title");
    else go.setAttribute("title", v.ready.why);
  }
  // Closing is held back while the delete is out: its answer is shown here.
  for (const id of ["appdel-x", "appdel-cancel"]) {
    const b = document.getElementById(id);
    if (b) b.disabled = st.posting;
  }
  const host = document.getElementById("appdel-body");
  if (!host) return;
  const at = document.activeElement;
  const key = at && at.dataset && typeof host.contains === "function" && host.contains(at) ? at.dataset.k || "" : "";
  const kids = [pfappdelMk("p", "appdel-lead", v.lead)];
  if (v.wait) kids.push(pfappdelMk("p", "appdel-wait muted t-sm", v.wait));
  if (v.facts.length) {
    const ul = pfappdelMk("ul", "appdel-facts t-sm");
    for (const line of v.facts) ul.append(pfappdelMk("li", null, line));
    kids.push(ul);
  }
  kids.push(pfappdelMk("p", "appdel-stays muted t-sm", v.stays));
  const ex = pfappdelMk("div", "appdel-export");
  const exBtn = pfappdelMk("button", "btn btn-sm" + (v.exported ? "" : " btn-primary"), v.exportLabel);
  exBtn.type = "button";
  exBtn.dataset.k = "export";
  exBtn.disabled = st.facts === null || st.posting;
  exBtn.onclick = () => pfappdelExport();
  ex.append(exBtn, pfappdelMk("p", "appdel-exnote muted t-sm", v.exportNote));
  kids.push(ex);
  const row = pfappdelMk("label", "check appdel-tick");
  const cb = pfappdelMk("input", "check-box");
  cb.type = "checkbox";
  cb.dataset.k = "skip";
  cb.checked = v.tick.checked;
  cb.disabled = st.posting;
  cb.onchange = () => {
    appsDelSkip(st, cb.checked === true);
    pfappdelPaint();
  };
  row.append(cb, pfappdelMk("span", "t-sm", v.tick.label));
  kids.push(row);
  if (v.err) {
    const err = pfappdelMk("p", "dlg-err", v.err);
    err.setAttribute("role", "alert");
    kids.push(err);
  }
  if (v.retry) {
    const again = pfappdelMk("button", "btn btn-sm", "Try again");
    again.type = "button";
    again.dataset.k = "retry";
    again.onclick = () => pfappdelRead();
    kids.push(again);
  }
  host.replaceChildren(...kids);
  if (key) {
    const back = pfappdelFind(host, key);
    if (back && typeof back.focus === "function") back.focus();
  }
}

if (typeof pfappRegisterHook === "function") {
  pfappRegisterHook("delete", (card) => pfappdelOpen(card));
}
