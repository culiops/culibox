"use strict";

// The exact words a finding of an app's report would change (apps contract: a finding's "edit"), drawn in its row on the run page: each
// change as what goes and what comes, the report's lines about it, and Copy. CuliBox writes nothing to the target: the person pastes the
// words where they belong, or (apprunuse.js) has CuliBox write them.
//
// The words may have been written by an agent in a box. Each is a text node (apprunMk), never markup. The warn is the one safety line: it
// stands directly above the button, whichever it is, and leads what Copy puts on the clipboard.
//
// Classic script: every top-level name starts with apprunEdit. Read bare at call time: apprun.js's apprunMk and apprunBtn, and
// app.js's copyText.
// use (apprunuse.js apprunUseParts), when the finding has one: what stands before the warn, the button under it (undefined: Copy; null:
// none) and what stands after the button.
function apprunEditBlock(edit, key, use = {}) {
  const box = apprunMk("div", "apprun-edit");
  const adds = edit.changes.every((c) => !c.old);
  box.append(apprunMk("p", "apprun-edit-target t-sm muted", (adds ? "Add to " : "In ") + edit.target));
  const half = (cls, label, text) => {
    const part = apprunMk("div", cls);
    part.append(apprunMk("span", "apprun-edit-label", label), apprunMk("pre", "apprun-edit-text", text));
    return part;
  };
  for (const c of edit.changes) {
    const change = apprunMk("div", "apprun-edit-change");
    if (c.old) change.append(half("apprun-edit-del", "Remove", c.old));
    if (c.new) change.append(half("apprun-edit-add", "Add", c.new));
    box.append(change);
  }
  if (edit.lines && edit.lines.length > 0) {
    const lines = apprunMk("div", "apprun-edit-lines");
    for (const l of edit.lines) lines.append(apprunMk("p", "apprun-edit-line t-sm", l));
    box.append(lines);
  }
  box.append(...(use.before || []));
  if (edit.warn) box.append(apprunMk("p", "apprun-edit-warn apprun-warn t-sm", edit.warn));
  let button = use.button;
  if (button === undefined) {
    button = apprunBtn("Copy", "btn btn-sm apprun-edit-copy", () => apprunEditCopy(button, apprunEditText(edit)), key);
  }
  if (button) box.append(button);
  box.append(...(use.after || []));
  return box;
}

// apprunEditText: what Copy gives, plain enough to paste to an agent as it is.
function apprunEditText(edit) {
  const parts = edit.changes.map((c) => {
    if (!c.old) return "Add to " + edit.target + ":\n" + c.new;
    if (!c.new) return "In " + edit.target + ", remove:\n" + c.old;
    return "In " + edit.target + ", replace:\n" + c.old + "\n\nwith:\n" + c.new;
  });
  if (edit.warn) parts.unshift(edit.warn);
  return parts.join("\n\n");
}

// apprunEditCopy: the button says what happened. Over plain HTTP copyText takes the focus for a moment; it goes back to the button.
function apprunEditCopy(btn, text) {
  copyText(text, (ok) => {
    btn.textContent = ok ? "Copied" : "Could not copy";
    btn.focus();
    setTimeout(() => { btn.textContent = "Copy"; }, 1500);
  });
}
