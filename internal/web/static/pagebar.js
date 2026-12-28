"use strict";

// The answer to an agent's page (spec "Agent pages", section 4.1): the bar under the page, CuliBox's own and outside the frame, so a page
// cannot draw or press it. It lists the page's options as buttons, takes a note, and shows the message exactly as Paste types it
// (pagepick.js). Paste is the review bar's (pasteAtPrompt, reviewbar.js): the same gate, the same words, and the person presses Enter.
// A session that is over, or that takes no pasted message (its row has no `agent_prompt`), gets Copy.
//
// AgentPage puts the page (pageview.js) and the bar together, for the dock (editormd.js) and for the phone (viewer-tab.js).

const pageBars = new Set(); // the bars there are, for pageBarRender

// pageBarRender repaints every bar: the session list was read (app.js), and with it who may be given an answer.
function pageBarRender() {
  for (const b of pageBars) b.refresh();
}

class PageBar {
  // o = {sid: () => the id of the session the page is open in, file: the page's name, state: what an earlier bar held, onChange(state),
  // show(sid): puts that session's terminal on the screen, where the page covers it (the phone)}.
  constructor(o) {
    this.sid = o.sid;
    this.file = o.file;
    this.onChange = o.onChange || (() => {});
    this.show = o.show || null;
    this.state = o.state || pickNew([]);
    this.key = "";      // the options the buttons were made from
    this.shown = null;  // what the button says now: {how, sid, ok, why, label}
    const make = (tag, cls) => { const n = document.createElement(tag); n.className = cls; return n; };
    this.el = make("div", "pg-bar");
    this.el.setAttribute("role", "region");
    this.el.setAttribute("aria-label", "Answer the page");
    this.el.hidden = true;
    this.opts = make("div", "pg-opts");
    this.note = make("input", "input pg-note");
    this.note.type = "text";
    this.note.placeholder = "Add a note…";
    this.note.setAttribute("aria-label", "Add a note");
    this.note.setAttribute("autocomplete", "off");
    this.note.value = this.state.note;
    this.note.oninput = () => { this.state = pickNote(this.state, this.note.value); this.refresh(); };
    const said = make("div", "pg-said");
    this.gone = make("div", "pg-gone");
    this.gone.textContent = "Your pick is no longer on the page.";
    this.msg = make("div", "pg-msg");
    said.append(this.gone, this.msg);
    this.act = make("button", "btn btn-primary pg-act");
    this.act.type = "button";
    this.act.append(document.createElement("span"));
    this.act.onclick = () => this.answer();
    this.el.append(this.opts, this.note, said, this.act);
    pageBars.add(this);
  }

  // setOptions: the page was drawn. What was picked before stays when the page still has it.
  setOptions(options) {
    this.state = pickKeep(this.state, options);
    const key = JSON.stringify(options);
    if (key !== this.key) { this.key = key; this.buildOptions(); }
    this.el.hidden = !options.length;
    this.changed();
  }

  buildOptions() {
    this.el.classList.toggle("is-many", this.state.groups.length > 1);
    this.opts.replaceChildren(...this.state.groups.map((g, i) => {
      const row = document.createElement("div");
      row.className = "pg-q";
      row.setAttribute("role", "group");
      row.setAttribute("aria-label", g.q || "Pick");
      const name = document.createElement("span");
      name.className = "pg-qname" + (g.q ? "" : " is-pick");
      name.textContent = g.q || "Pick";
      row.append(name, ...g.names.map((n) => {
        const b = document.createElement("button");
        b.type = "button";
        b.className = "btn pg-opt";
        b.textContent = n;
        b.onclick = () => this.press(i, n);
        return b;
      }));
      return row;
    }));
  }

  press(group, name) {
    this.state = pickPress(this.state, group, name);
    this.changed();
  }

  changed() {
    this.refresh();
    this.onChange(this.state);
  }

  // live: what may be done with the answer now, for session `sid`.
  live(sid) {
    const row = sid ? reviewBarRow(sid) : null;
    const m = pickMessage(this.state, this.file);
    if (!row || row.exited || row.activity === "done" || row.activity === "crashed" || row.agent_prompt !== true) return { how: "copy", sid, label: "Copy", ok: m.ok, why: m.why, text: m.text };
    const gate = pasteAgentGate(sid);
    const why = m.why || gate.why;
    return { how: "paste", sid, label: gate.label, ok: !why, why, text: m.text };
  }

  // refresh writes what the bar shows; nothing is written that it already says.
  refresh() {
    const s = this.shown = this.live(this.sid());
    const set = (n, t) => { if (n.textContent !== t) n.textContent = t; };
    this.opts.querySelectorAll(".pg-q").forEach((row, i) => {
      const g = this.state.groups[i];
      row.querySelectorAll(".pg-opt").forEach((b, n) => b.setAttribute("aria-pressed", g.on.includes(g.names[n]) ? "true" : "false"));
    });
    this.gone.hidden = !this.state.gone;
    set(this.msg, s.text || pickMessage(this.state, this.file).why);
    this.msg.classList.toggle("is-none", !s.text);
    set(this.act.firstChild, s.label);
    this.act.setAttribute("aria-disabled", s.ok ? "false" : "true"); // not disabled: it says why, and says it again when pressed
    this.act.title = !s.ok ? s.why : s.how === "copy" ? "Copies the message" : "Types the message at the prompt of " + s.label.slice(9) + ". You press Enter to send.";
  }

  // answer: the press. For the session the button names, whatever the dock shows by now.
  answer() {
    const { how, sid } = this.shown;
    const now = this.live(sid);
    if (how === "copy") {
      if (!now.text) { showToast(now.why, { error: true }); return; }
      copyText(now.text, (ok) => showToast(ok ? "Copied the message" : "Could not copy the message — select it and copy by hand", { error: !ok }));
      return;
    }
    pasteAtPrompt(sid, {
      gate: () => { const s = this.live(sid); return s.how === "paste" ? s : Object.assign(s, { ok: false, why: "Not connected" }); },
      text: () => pickMessage(this.state, this.file),
      show: this.show ? () => this.show(sid) : null,
      after: () => this.used(),
    });
  }

  // used: the answer is at the prompt. The bar starts again, or a second press would type it twice.
  used() {
    // In place: leaving a forced Full mode kept this state for when the dock comes back, before the paste.
    Object.assign(this.state, pickNew(this.state.groups));
    this.note.value = "";
    this.changed();
  }

  dispose() {
    pageBars.delete(this);
    this.el.remove();
  }
}

class AgentPage {
  // o = {path, box, sid, left, show, onScroll}: `left` is what left() gave for the same file; show is PageBar's, onScroll PageView's.
  constructor(o) {
    const file = o.path.slice(o.path.lastIndexOf("/") + 1);
    this.view = new PageView({
      path: o.path, box: o.box,
      onPick: (group, name) => this.bar.press(group, name),
      onLink: (url) => { openAgentLink(url, { source: "page", where: file, sid: o.sid(), show: o.show ? () => o.show(o.sid()) : null }); },
      onScroll: o.onScroll,
    });
    this.bar = new PageBar({ sid: o.sid, file, state: o.left || null, show: o.show, onChange: (state) => this.view.showPicks(state) });
    this.el = document.createElement("div");
    this.el.className = "pg";
    this.el.append(this.view.el, this.bar.el);
  }

  setText(text) {
    this.view.setText(text);
    this.bar.setOptions(this.view.options);
  }

  get scroll() { return this.view.scroll; }
  set scroll(y) { this.view.scroll = y; }
  focus() { this.view.focus(); }
  left() { return this.bar.state; }

  dispose() {
    this.view.dispose();
    this.bar.dispose();
    this.el.remove();
  }
}
