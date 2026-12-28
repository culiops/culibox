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

const APPS_SKILLS_WHOSE = {
  project: "yours, this project", person: "yours, all projects", library: "Library copy",
  plugin: "plugin: suggestions become rules for this project", missing: "its file was not found",
};

const appsSkillsText = (v) => (typeof v === "string" ? v : "");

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

// appsSkillsTick: the picks after name is ticked or unticked: a new list, in the order they were picked.
function appsSkillsTick(list, picked, name, on) {
  if (!list.kept.includes(name)) list.kept.push(name);
  const rest = picked.filter((n) => n !== name);
  return on ? rest.concat(name) : rest;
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

// appsSkillsView: what the picker draws. A row's runs is "" while they are not known; `line` is "" then too, unless nothing is picked.
function appsSkillsView(list, picked) {
  const read = list.state === "read";
  const rows = list.rows.slice();
  const listed = new Set(rows.map((r) => r.name));
  for (const name of new Set(list.kept.concat(picked))) if (!listed.has(name)) rows.push({ name, whose: "", place: "", runs: 0 });
  const want = list.filter.trim().toLowerCase();
  const out = rows.map((r) => ({
    name: r.name, runs: read ? r.runs + (r.runs === 1 ? " run" : " runs") : "", whose: appsSkillsWhose(r.whose, r.place),
    checked: picked.includes(r.name), hidden: !r.name.toLowerCase().includes(want),
  }));
  const looks = appsSkillsLooks(rows, picked);
  let line = "";
  if (picked.length === 0) line = APPS_SKILLS_PICK;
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
  if (row.whose) text.append(appsSkillsMk("span", "appsk-whose muted t-sm", row.whose));
  label.append(cb, text);
  li.append(label);
  li.hidden = row.hidden;
  return li;
}

// appsSkillsNode: the picker under o.label, with o.picked ticked. o.onTick(name, on) takes a tick, o.onRetry() is Try again. Typing in the
// filter hides rows where they are: nothing is drawn again, so the field keeps the keyboard and its caret.
function appsSkillsNode(list, o) {
  const v = appsSkillsView(list, o.picked);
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
  for (const line of v.notRead) set.append(appsSkillsMk("p", "appsk-unread muted t-sm", line));
  return set;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    appsSkillsPicked, appsSkillsNew, appsSkillsAgain, appsSkillsTake, appsSkillsFail, appsSkillsTick, appsSkillsWhose, appsSkillsLooks,
    appsSkillsView, appsSkillsNode, APPS_SKILLS_PICK,
  };
}
