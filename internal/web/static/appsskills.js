"use strict";

// The picker of skills in the Turn on dialog, for a setting of type skills: what the list holds (the model), then its nodes. The list is
// GET …/apps/{app}/skills (internal/web/apps_skills.go); what is picked is the dialog's setting (appsenable.js), never this list's, so a
// list that is being read or has failed changes no pick. Names, places and the not-read lines come from files that a box may have written:
// every one goes in as text. pfv-appsenable.js asks for the list and places the nodes. Classic script.

const APPS_SKILLS_READING = "Reading your past runs…";
const APPS_SKILLS_PICK = "Pick at least one skill";
const APPS_SKILLS_EMPTY = "No skill ran in this project in the last 30 days";
const APPS_SKILLS_NO_MATCH = "No skill matches";
const APPS_SKILLS_WAIT = "more than there are days, so some wait longer";
// A filter field is drawn for more rows than this.
const APPS_SKILLS_FILTER_OVER = 12;
// A box has a hand in how long a place and a not-read line are: this many characters of each are drawn, the whole is in its title.
// The middle is what is left out, as a phone has no title to hover: a place's last folders say which skill it is, a line's end says why.
const APPS_SKILLS_PLACE_MAX = 60;
const APPS_SKILLS_LINE_MAX = 200;

const APPS_SKILLS_WHOSE = {
  project: "yours, this project", person: "yours, all projects", library: "Library copy",
  plugin: "plugin: suggestions become rules for this project", missing: "its file was not found",
};

const appsSkillsText = (v) => (typeof v === "string" ? v : "");

// appsSkillsCut: s as it is drawn: at most max characters of it (never half of one), with "…" for the middle that is left out.
function appsSkillsCut(s, max) {
  const chars = Array.from(s);
  const half = Math.floor(max / 2);
  return chars.length > max ? chars.slice(0, half).join("") + "…" + chars.slice(-half).join("") : s;
}

// appsSkillsPicked: the names a setting's value holds.
const appsSkillsPicked = (v) => (Array.isArray(v) ? v.filter((n) => typeof n === "string" && n !== "") : []);

// appsSkillsNew: the list of a dialog that opened with `value` picked. kept: every name that was picked while the dialog is open, so a row
// that did not run does not leave when it is unticked.
function appsSkillsNew(value) {
  return { state: "reading", rows: [], notRead: [], err: "", filter: "", kept: appsSkillsPicked(value) };
}

function appsSkillsAgain(list) {
  list.state = "reading";
  list.err = "";
}

function appsSkillsTake(list, reply) {
  const r = reply && typeof reply === "object" ? reply : {};
  const seen = new Set();
  list.rows = [];
  for (const s of Array.isArray(r.skills) ? r.skills : []) {
    const name = s ? appsSkillsText(s.name) : "";
    if (name === "" || seen.has(name)) continue;
    seen.add(name);
    list.rows.push({ name, whose: appsSkillsText(s.whose), place: appsSkillsText(s.place), runs: s.runs > 0 ? Math.floor(s.runs) : 0 });
  }
  list.rows.sort((a, b) => b.runs - a.runs || (a.name < b.name ? -1 : 1));
  list.notRead = appsSkillsPicked(r.not_read);
  list.state = "read";
  list.err = "";
}

function appsSkillsFail(list, msg) {
  list.state = "failed";
  list.err = msg;
}

// appsSkillsTick: the picks after name is ticked or unticked: a new list, in the list's order and not the clicks', so the same picks give
// the same setting. The rows come first, then the names the list lacks, as they were kept.
function appsSkillsTick(list, picked, name, on) {
  if (!list.kept.includes(name)) list.kept.push(name);
  const want = new Set(picked);
  if (on) want.add(name);
  else want.delete(name);
  return [...new Set(list.rows.map((r) => r.name).concat(list.kept, picked))].filter((n) => want.has(n));
}

function appsSkillsWhose(whose, place) {
  if (whose === "linked") return "linked from " + (place || "somewhere else");
  return Object.prototype.hasOwnProperty.call(APPS_SKILLS_WHOSE, whose) ? APPS_SKILLS_WHOSE[whose] : "";
}

// appsSkillsLooks: about how many looks a month the picks come to. The app looks at a skill at most once in 7 days (4 times a month) and
// after 5 new runs: a picked skill is good for its runs of 30 days over 5, at most 4, and the sum is rounded up once, so skills with few
// runs add up and none that ran counts as nothing.
function appsSkillsLooks(rows, picked) {
  let fifths = 0;
  for (const r of rows) if (picked.includes(r.name)) fifths += Math.min(20, r.runs);
  return Math.ceil(fifths / 5);
}

// appsSkillsView: what the picker draws. A row's runs is "" while they are not known; `line` is "" then too, unless nothing is picked and
// the setting is one that needs a pick (not optional). wholeWhose is "" unless `whose` was cut.
function appsSkillsView(list, picked, optional) {
  const read = list.state === "read";
  const rows = list.rows.slice();
  const listed = new Set(rows.map((r) => r.name));
  for (const name of new Set(list.kept.concat(picked))) if (!listed.has(name)) rows.push({ name, whose: "", place: "", runs: 0 });
  const want = list.filter.trim().toLowerCase();
  const out = rows.map((r) => {
    const whole = appsSkillsWhose(r.whose, r.place);
    const whose = appsSkillsWhose(r.whose, appsSkillsCut(r.place, APPS_SKILLS_PLACE_MAX));
    return {
      name: r.name, runs: read ? r.runs + (r.runs === 1 ? " run" : " runs") : "", whose, wholeWhose: whose === whole ? "" : whole,
      checked: picked.includes(r.name), hidden: !r.name.toLowerCase().includes(want),
    };
  });
  const looks = appsSkillsLooks(rows, picked);
  let line = "";
  if (picked.length === 0) line = optional ? "" : APPS_SKILLS_PICK;
  else if (read) line = "About " + looks + (looks === 1 ? " look" : " looks") + " a month; one skill a day" + (looks > 30 ? " (" + APPS_SKILLS_WAIT + ")" : "");
  return {
    reading: list.state === "reading" ? APPS_SKILLS_READING : "", err: list.err, rows: out, none: picked.length === 0, line,
    filterable: out.length > APPS_SKILLS_FILTER_OVER, filter: list.filter,
    noMatch: out.length > 0 && out.every((r) => r.hidden) ? APPS_SKILLS_NO_MATCH : "",
    empty: read && out.length === 0 ? APPS_SKILLS_EMPTY : "", notRead: list.notRead.slice(),
  };
}

// --- the nodes ----------------------------------------------------------------------------------------------------------------------------

function appsSkillsMk(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
}

function appsSkillsRow(row, onTick) {
  const li = appsSkillsMk("li", "appsk-item");
  const label = appsSkillsMk("label", "check appsk-row");
  const cb = appsSkillsMk("input", "check-box");
  cb.type = "checkbox";
  cb.dataset.k = "skill:" + row.name;
  cb.checked = row.checked;
  cb.onchange = () => onTick(row.name, cb.checked === true);
  const top = appsSkillsMk("span", "appsk-top");
  top.append(appsSkillsMk("span", "appsk-name mono t-sm", row.name), appsSkillsMk("span", "appsk-runs muted t-sm", row.runs));
  const text = appsSkillsMk("span", "appsk-text");
  text.append(top);
  if (row.whose) {
    const whose = appsSkillsMk("span", "appsk-whose muted t-sm", row.whose);
    if (row.wholeWhose) whose.title = row.wholeWhose;
    text.append(whose);
  }
  label.append(cb, text);
  li.append(label);
  li.hidden = row.hidden;
  return li;
}

// appsSkillsNode: the picker under o.label, with o.picked ticked; o.optional: it may be left empty. o.onTick(name, on) takes a tick,
// o.onRetry() is Try again. Typing in the filter hides rows where they are: nothing is drawn again, so the field keeps the keyboard and
// its caret.
function appsSkillsNode(list, o) {
  const v = appsSkillsView(list, o.picked, o.optional);
  const set = appsSkillsMk("fieldset", "appsk");
  set.append(appsSkillsMk("legend", "field-label", o.label));
  if (v.reading) {
    const p = appsSkillsMk("p", "appsk-reading muted t-sm", v.reading);
    p.setAttribute("role", "status");
    set.append(p);
  }
  if (v.err) {
    const p = appsSkillsMk("p", "appsk-err dlg-err", v.err);
    p.setAttribute("role", "alert");
    const again = appsSkillsMk("button", "btn btn-sm", "Try again");
    again.type = "button";
    again.dataset.k = "skills-retry";
    again.onclick = () => o.onRetry();
    set.append(p, again);
  }
  const items = v.rows.map((row) => appsSkillsRow(row, o.onTick));
  const noMatch = appsSkillsMk("p", "appsk-nomatch muted t-sm", v.noMatch);
  noMatch.hidden = !v.noMatch;
  if (v.filterable) {
    const input = appsSkillsMk("input", "input appsk-filter");
    input.type = "text";
    input.dataset.k = "skills-filter";
    input.setAttribute("placeholder", "Filter skills");
    input.setAttribute("aria-label", "Filter skills");
    input.setAttribute("autocomplete", "off");
    input.setAttribute("spellcheck", "false");
    input.value = v.filter;
    input.oninput = () => {
      list.filter = input.value;
      const now = appsSkillsView(list, o.picked);
      now.rows.forEach((row, i) => { items[i].hidden = row.hidden; });
      noMatch.textContent = now.noMatch;
      noMatch.hidden = !now.noMatch;
    };
    set.append(input);
  }
  if (items.length) {
    if (!v.reading && !v.err) set.append(appsSkillsMk("p", "appsk-head muted t-sm", "runs, 30 days"));
    const ul = appsSkillsMk("ul", "appsk-list");
    ul.append(...items);
    set.append(ul, noMatch);
  }
  if (v.empty) set.append(appsSkillsMk("p", "appsk-empty muted t-sm", v.empty));
  if (v.line) {
    const p = appsSkillsMk("p", "appsk-line t-sm " + (v.none ? "c-amber" : "muted"), v.line);
    p.setAttribute("role", "status");
    set.append(p);
  }
  for (const line of v.notRead) {
    const p = appsSkillsMk("p", "appsk-unread muted t-sm", appsSkillsCut(line, APPS_SKILLS_LINE_MAX));
    if (p.textContent !== line) p.title = line;
    set.append(p);
  }
  return set;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    appsSkillsPicked, appsSkillsNew, appsSkillsAgain, appsSkillsTake, appsSkillsFail, appsSkillsTick, appsSkillsWhose, appsSkillsLooks,
    appsSkillsView, appsSkillsNode, APPS_SKILLS_PICK,
  };
}
