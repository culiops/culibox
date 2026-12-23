"use strict";

// Pure decisions behind the spawn dialog. DOM wiring lives in app.js; this
// file only DEFINES things (it loads before app.js) and is node-tested.

// BYPASS_OPTION_KEY is the launch option that maps to
// --dangerously-skip-permissions in this deployment's option definitions.
const BYPASS_OPTION_KEY = "skip_permissions";

// isClaudeBinName mirrors launcher.IsClaudeBin: the binary's basename is
// "claude". Used where only a typed bin exists (the profile editor).
function isClaudeBinName(bin) {
  const b = String(bin == null ? "" : bin).trim();
  return b !== "" && b.split("/").pop() === "claude";
}

// promptFieldVisible: the server says which agents take a first message
// (ProfileView.accepts_prompt) — a shell or other non-claude bin does not, so its
// profiles hide it.
function promptFieldVisible(profile) {
  return !!(profile && profile.accepts_prompt);
}

// repliesFieldVisible: replies are a claude-only feature on the server.
function repliesFieldVisible(profile) {
  // Kill-switch: a field the server would refuse is not shown.
  if (globalThis.repliesEnabled !== true) return false;
  return !!(profile && profile.claude);
}

// Permission mode (#342): the Claude rules the dialog and the profile page share. The words are founder-approved;
// the server's own strings (the box-only reason, "needs Permission mode: Bypass") live in Go.
const PERM_MODE_KEY = "permission_mode";
const BYPASS_MODE = "bypassPermissions";
const CRIT_RM_KEY = "skip_critical_rm_prompt";
const PERM_MODE_LABELS = { manual: "Manual", acceptEdits: "Accept edits", auto: "Auto", plan: "Plan", bypassPermissions: "Bypass" };
// "": unset. CuliBox then passes Manual itself (#472: Claude Code 2.1.354 would otherwise run in Auto), so the line says so. A
// config.json def with no manual choice cannot pass it; that unset leaves Claude Code's own default (PERM_MODE_UNSET_AGENT).
const PERM_MODE_LINES = {
  "": "Not set: CuliBox starts Claude Code in Manual, which asks before edits and commands.",
  manual: "Asks you before edits and commands.",
  acceptEdits: "Edits files without asking. Still asks before other commands.",
  auto: "A classifier reviews each action and blocks risky ones. Asks you less.",
  plan: "Reads and plans only. Changes nothing until you approve the plan.",
  bypassPermissions: "Runs every action without asking.",
};
const CRIT_RM_COPY = {
  detail: "In Bypass, Claude Code still stops before an rm of the working folder, ~ or /, waits 2 minutes, then refuses. This turns that stop off.",
  needsBypass: "Needs Permission mode: Bypass",
  clone: "The agent works on its own copy of the repo.",
  inPlace: "Your own folder is mounted live. With this on, the agent can delete it, and everything in it, without asking.",
  legacy: (label) => "Set by " + label + " (older form)",
  args: "This project's own arguments also turn Bypass on.",
};

// permModeLabel: the seg's button text. A choice a config.json def adds (not one of the five) shows as it is.
function permModeLabel(choice) {
  return Object.prototype.hasOwnProperty.call(PERM_MODE_LABELS, choice) ? PERM_MODE_LABELS[choice] : choice;
}

const PERM_MODE_UNSET_AGENT = "Claude Code's default. On current versions that is Auto.";

// permModeUnsetAsks: an unset mode starts in Manual (the server's config.UnsetModeAsksFirst) unless the def's choices are known and
// lack it. No choices given reads as the built-in def, which has it.
function permModeUnsetAsks(choices) {
  return !Array.isArray(choices) || choices.includes("manual");
}

const PERM_MODE_ARGS_LINE = "This project's own arguments set the mode.";

// argsPermSrc: what a profile's own args say about the mode, as the profile view's flags would: mode_args when any of them (before a
// "--") picks one (config.ArgsPickMode), bypass_args when that pick is Bypass (config.ArgsBypass's spellings). For a form whose args
// are not saved yet: a Duplicate draft, or args being typed.
function argsPermSrc(args) {
  const a = Array.isArray(args) ? args : [];
  const out = { bypass_args: false, mode_args: false };
  for (let i = 0; i < a.length; i++) {
    const s = a[i];
    if (s === "--") break;
    if (s === LEGACY_BYPASS_FLAG || s === "--permission-mode=" + BYPASS_MODE || (s === "--permission-mode" && a[i + 1] === BYPASS_MODE)) out.bypass_args = true;
    if (s === LEGACY_BYPASS_FLAG || s === "--permission-mode" || s.startsWith("--permission-mode=")) out.mode_args = true;
  }
  return out;
}

// permModeLineFor: the line for the mode a run is in. An unset mode is the unset Manual only when nothing else decides it: an older
// bypass bool the enum does not own (src.unowned) or the profile's own args turning Bypass on (src.bypass_args, the profile view's
// flag) run Bypass, and args that pick another mode (src.mode_args) run that, since CuliBox then adds no Manual (#472).
function permModeLineFor(mode, choices, src) {
  const s = src || {};
  if (mode === "" && (s.unowned || s.bypass_args === true)) return PERM_MODE_LINES[BYPASS_MODE];
  if (mode === "" && s.mode_args === true) return PERM_MODE_ARGS_LINE;
  return permModeLine(mode, choices);
}

// permModeLine: the consequence line under the control; "" for a choice with none. choices (optional): the def's, for the unset line.
function permModeLine(choice, choices) {
  if (choice === "" && !permModeUnsetAsks(choices)) return PERM_MODE_UNSET_AGENT;
  return Object.prototype.hasOwnProperty.call(PERM_MODE_LINES, choice) ? PERM_MODE_LINES[choice] : "";
}

const LEGACY_BYPASS_FLAG = "--dangerously-skip-permissions";

// optionDefApplies: config.OptionDef.AppliesTo for a def (no bins: every agent; else the bin or its basename). Pure twin of app.js
// optApplies, for the scripts that run under node.
function optionDefApplies(d, bin) {
  if (!d || !Array.isArray(d.bins) || d.bins.length === 0) return true;
  const base = String(bin || "").split("/").pop();
  return d.bins.includes(bin) || d.bins.includes(base);
}

const isLegacyBypassDef = (d) => !!d && d.type === "bool" && d.flag === LEGACY_BYPASS_FLAG;

// enumOwnsLegacyBypass: the Permission mode control owns the older bypass bool for this command only when the permission_mode def
// that applies to it can say Bypass (has bypassPermissions among its choices). Mirrors config.EnumOwnsLegacyBypass. A def whose
// choices omit it cannot stand in for the bool, so the bool stays a checkbox of its own, as before #342.
function enumOwnsLegacyBypass(defs, bin) {
  const list = Array.isArray(defs) ? defs : Object.values(defs || {});
  return list.some((d) => d && d.key === PERM_MODE_KEY && optionDefApplies(d, bin) && Array.isArray(d.choices) && d.choices.includes(BYPASS_MODE));
}

// legacyBypassKeyFromDefs: the key of the older bypass bool, found by its flag and never by its name (mirrors
// config.LegacyBypassKey: a key the profile has, whatever its value, while the enum owns it). The first sorted such key. For the
// profile page, which has the defs; New session reads profile.legacy_bypass_key.
function legacyBypassKeyFromDefs(defs, options, bin) {
  if (!enumOwnsLegacyBypass(defs, bin)) return "";
  const opts = options || {};
  const list = Array.isArray(defs) ? defs : Object.values(defs || {});
  const keys = list.filter((d) => isLegacyBypassDef(d) && optionDefApplies(d, bin)).map((d) => d.key).sort();
  for (const k of keys) if (Object.prototype.hasOwnProperty.call(opts, k)) return k;
  return "";
}

// legacyKeysOwnedByEnum: the keys of the older bypass bools (any declared bool on the legacy flag) that the Permission mode control
// owns for this command: they are the legacy form of Bypass, so Advanced does not draw them, whether or not the profile stores one.
// Only while the enum owns the bool (enumOwnsLegacyBypass); otherwise the checkbox is the only way to set it and stays.
function legacyKeysOwnedByEnum(defs, bin) {
  if (!enumOwnsLegacyBypass(defs, bin)) return [];
  const list = Array.isArray(defs) ? defs : Object.values(defs || {});
  return list.filter((d) => isLegacyBypassDef(d) && optionDefApplies(d, bin)).map((d) => d.key);
}

// effectiveMode: permission_mode when it carries a value; else Bypass when the legacy bool is on; else "".
function effectiveMode(options, legacyKey) {
  const o = options || {};
  if (o.permission_mode) return o.permission_mode;
  return legacyKey && o[legacyKey] === true ? "bypassPermissions" : "";
}

// effectiveBypass: the run skips permission checks. From the profile's own args, from the mode (the enum, or the legacy bool
// by its flag), from a ticked bool the server marks as the older bypass form (profile.options[].bypass: the enum does not own it,
// so it is a checkbox; a mode that is set supersedes it, as on the server), or from the flagless fixture key BYPASS_OPTION_KEY.
function effectiveBypass(profile, options) {
  const p = profile || {};
  const o = options || {};
  const markedOn = !o[PERM_MODE_KEY] && (Array.isArray(p.options) ? p.options : []).some((x) => x && x.bypass === true && o[x.key] === true);
  return !!(p.bypass_args
    || effectiveMode(options, p.legacy_bypass_key) === "bypassPermissions"
    || markedOn
    || o[BYPASS_OPTION_KEY] === true);
}

// --- "Other..." on an option that allows a typed value ---------------------------------------------------------------------------------
// An enum option whose definition says allow_custom (GET /api/options sends the definition itself) or allowCustom (GET /api/profiles
// copies it into ProfileOption) is drawn as a select that ends in "Other...", with a text field for the value. Three places draw it (the
// New session form, the project page, the older profile editor), all through optSelectWithCustom. This file holds it, though it builds
// DOM, because it loads before app.js and profilepage.js and is already in every page harness. The pattern is the server's
// (config.ValidModelID): the page only says early what the server would refuse; the server decides.
const OPT_OTHER = "__other__"; // the select's value for "Other...": no valid id has an underscore
const OPT_CUSTOM_RE = /^[a-z0-9][a-z0-9.\[\]-]{0,63}$/;
const OPT_CUSTOM_LABEL = "Model id";
const OPT_CUSTOM_HINT = "An exact version needs a Claude Code new enough to know it.";
const OPT_CUSTOM_EMPTY = "Type a model id, or pick one from the list.";
const OPT_CUSTOM_BAD = "That is not a valid model id: use lowercase letters, digits, dots, dashes and square brackets.";

// The Model option's suggestion source (the option says suggest: "models"): GET /api/models, what the daemon last read. A listed
// exact version is offered beside the aliases; without a list the line under the control says why, in one sentence a class. Every
// non-ok class ends with the same promise, because a typed id and an alias never depend on the list. One table: a class not in it
// says nothing (a newer daemon's class is not met with a wrong sentence).
const OPT_SUGGEST_URL = "/api/models";
const OPT_SUGGEST_TAIL = "Aliases and a typed id still work.";
const OPT_SUGGEST_REASONS = {
  "": "No model list yet: CuliBox has not asked for one.",
  off: "No model list: the daily check is turned off in config.json.",
  no_account_token: "No model list: CuliBox holds no account token to ask with.",
  store_locked: "No model list: the account store is locked, so CuliBox cannot use a token to ask.",
  unreachable: "No model list: CuliBox could not reach the provider.",
  refused: "No model list: the provider refused the account token.",
  bad_answer: "No model list: the provider's answer could not be read.",
};
const OPT_GROUP_ALIASES = "Latest of each family";
const OPT_GROUP_EXACT = "Exact version";
// A native select collapses runs of spaces, so label and id are told apart by a dot; a label that is empty shows the id alone.
const OPT_EXACT_SEP = " \u00b7 ";

// optSuggestReason: the sentence for a state class, "" for ok and for a class this table does not know.
function optSuggestReason(state) {
  return Object.prototype.hasOwnProperty.call(OPT_SUGGEST_REASONS, state) ? OPT_SUGGEST_REASONS[state] + " " + OPT_SUGGEST_TAIL : "";
}

// The shared request, one for every draw of every control. The desktop shell never reloads, so an answer is kept only for a while: an
// answer with state "ok" for 10 minutes, any other answer or a failed request (value null: network, a status, a body that is not the
// list; the page failed, not the catalog, so no line is drawn) for 30 seconds. A draw after that window starts one new request, and
// every draw until it settles shares it (`busy`), so concurrent draws never make a second one. `done` once an answer is in (`value` is
// then the last one, {models, state, checkedAt} or null, still drawn while the next is asked for; a failed request keeps a last ok one,
// with `failed` set so it is asked for again after 30 s), `at` when it came, `now` the clock
// (a test replaces it).
const OPT_SUGGEST_OK_FOR = 10 * 60 * 1000;
const OPT_SUGGEST_MISS_FOR = 30 * 1000;
const OPT_SUGGEST = { promise: null, busy: false, done: false, failed: false, value: null, at: 0, now: () => Date.now() };
function optSuggestParse(body) {
  if (!body || typeof body !== "object" || !Array.isArray(body.models) || typeof body.state !== "string") return null;
  const models = body.models.filter((m) => m && typeof m === "object" && typeof m.id === "string");
  return { models, state: body.state, checkedAt: typeof body.checkedAt === "string" ? body.checkedAt : "" };
}
// optSuggestFresh: an answer is in and still inside its window; no draw needs a new request.
function optSuggestFresh() {
  if (!OPT_SUGGEST.done || OPT_SUGGEST.busy) return false;
  const keep = OPT_SUGGEST.value && OPT_SUGGEST.value.state === "ok" && !OPT_SUGGEST.failed ? OPT_SUGGEST_OK_FOR : OPT_SUGGEST_MISS_FOR;
  return OPT_SUGGEST.now() - OPT_SUGGEST.at < keep;
}
function optSuggestLoad() {
  if (OPT_SUGGEST.promise && (OPT_SUGGEST.busy || optSuggestFresh())) return OPT_SUGGEST.promise;
  OPT_SUGGEST.busy = true;
  // A failed request (null) after an ok answer keeps that list for drawing, so a network blip does not drop the Exact group, but it is
  // asked for again after 30 s (failed). A non-ok answer from the server replaces it: the server is the authority.
  const finish = (v) => {
    OPT_SUGGEST.busy = false;
    OPT_SUGGEST.done = true;
    OPT_SUGGEST.failed = v === null;
    if (v !== null || !OPT_SUGGEST.value || OPT_SUGGEST.value.state !== "ok") OPT_SUGGEST.value = v;
    OPT_SUGGEST.at = OPT_SUGGEST.now();
    return v;
  };
  if (typeof fetch !== "function") { OPT_SUGGEST.promise = Promise.resolve(finish(null)); return OPT_SUGGEST.promise; }
  let req;
  try { req = Promise.resolve(fetch(OPT_SUGGEST_URL)); } catch (e) { req = Promise.reject(e); }
  OPT_SUGGEST.promise = req
    .then((res) => (res && res.ok ? res.json() : null))
    .then((body) => finish(optSuggestParse(body)), () => finish(null));
  return OPT_SUGGEST.promise;
}
const optSuggests = (opt) => !!opt && opt.suggest === "models";

// optSuggestEntries: the listed models to offer, newest first: only with state ok, and only an id that fits the pattern (the control
// would refuse the rest as a typed id; a label is never trusted, an id must be shaped). The sort is stable, so equal dates keep the
// daemon's order.
function optSuggestEntries(sug) {
  if (!sug || sug.state !== "ok" || !Array.isArray(sug.models)) return [];
  const t = (m) => { const n = Date.parse(m.created); return isNaN(n) ? 0 : n; };
  return sug.models.filter((m) => m && optCustomOK(m.id)).map((m, i) => ({ id: m.id, label: typeof m.label === "string" ? m.label.trim() : "", at: t(m), i }))
    .sort((a, b) => b.at - a.at || a.i - b.i);
}
// optSuggestDate: the UTC day the list was read, "" when there is no real date (a never-checked section carries the zero date).
function optSuggestDate(checkedAt) {
  const d = new Date(checkedAt);
  return isNaN(d.getTime()) || d.getUTCFullYear() < 2000 ? "" : d.toISOString().slice(0, 10);
}
// optSelectChoices: every <option> of a select, those inside an <optgroup> too (a select's children are then the groups).
function optSelectChoices(select) {
  const out = [];
  for (const c of Array.from(select.children)) {
    const tag = String(c.tagName || c.tag || "").toLowerCase();
    if (tag === "optgroup") out.push(...Array.from(c.children)); else out.push(c);
  }
  return out;
}

// optAllowsCustom: the option takes a typed value, whichever of the two shapes it arrived in.
const optAllowsCustom = (opt) => !!opt && (opt.allowCustom === true || opt.allow_custom === true);
const optCustomOK = (v) => typeof v === "string" && OPT_CUSTOM_RE.test(v);

// optCustomText: what the control holds, as typed: the field's text (trimmed) while Other... is picked, else the select's value.
function optCustomText(select) {
  if (select.value === OPT_OTHER && select.customField) return String(select.customField.value || "").trim();
  return select.value;
}
// optCustomValue: what a spawn sends: a typed id only when it fits the pattern, "" when it does not.
function optCustomValue(select) {
  const t = optCustomText(select);
  return select.value === OPT_OTHER && !optCustomOK(t) ? "" : t;
}
// optCustomReason: why the control cannot be used as it stands, in a sentence, "" when it can: Other... is picked and its field is empty or
// holds text that is not an id. A listed choice and (not set) are never held.
function optCustomReason(select) {
  if (select.value !== OPT_OTHER) return "";
  const t = optCustomText(select);
  if (t === "") return OPT_CUSTOM_EMPTY;
  return optCustomOK(t) ? "" : OPT_CUSTOM_BAD;
}
// optCustomOpenState: the controls under `root` that have Other... picked, as {key: the field's text (trimmed)}: empty and invalid text
// included, which a value read (optCtrlValue, readForm) cannot say. A re-render of the options from live form state passes it back in
// (optSelectWithCustom's `other`, optCustomSet's `open`), so an open, empty Other... is not redrawn as the first choice or as (not set).
function optCustomOpenState(root) {
  const out = {};
  if (!root) return out;
  for (const ctrl of Array.from(root.querySelectorAll('[data-custom="1"]'))) {
    if (ctrl.value === OPT_OTHER) out[ctrl.dataset.optkey || ctrl.dataset.key] = optCustomText(ctrl);
  }
  return out;
}
// optCustomSet: puts a value on the control (a remembered choice, a duplicated session, a kept touch): a listed value on its entry, any
// other in the field under Other.... open: Other... whatever the value, even a listed one or "" (a re-render keeping what was on screen).
function optCustomSet(select, value, open) {
  const v = String(value);
  if (!select.customField) { select.value = v; return; }
  const listed = optSelectChoices(select).some((o) => o.value === v && o.value !== OPT_OTHER);
  if (open !== true && (v === "" || listed)) {
    select.value = v;
    select.customWrap.hidden = true;
    select.customPaint();
    return;
  }
  select.value = OPT_OTHER;
  select.customField.value = v;
  select.customWrap.hidden = false;
  select.customPaint();
}

// optSelectWithCustom: the select (the control: its value is a choice, "" or OPT_OTHER) and, on select.customWrap, the labelled text
// field and its hint, hidden unless Other... is picked, and on select.suggestLine the line about the model list: the caller puts them in
// its layout, in that order (the select, the line, the field). `value` is the stored value; one that is not a choice opens on Other...
// with the field filled, an invalid one too (the field is marked). cfg: none (the text of the entry for "no value", or none for no such
// entry), other (open on Other... whatever the value), selectClass, fieldClass, badClass (also set on the field while its text is
// invalid), fieldId, suggestions ({models, state, checkedAt} from GET /api/models, or null for none) and onChange(text, how) with how
// "pick" (the select), "type" (each key) or "commit" (the field's change). Every text is set through textContent.
// Suggestions: with state ok the select is none, the "Latest of each family" group (opt.choices), the "Exact version (listed <day>)"
// group (the listed models, newest first, `label · id`), then Other... as a plain option. Without ok it is the flat list it always was
// and suggestLine says why there is no list. When cfg has no `suggestions` key and the option says suggest: "models", the control uses
// the page's shared request (optSuggestLoad): the answer if it is in, else it draws at once without the groups and fills the same
// select in when the answer arrives, keeping the pick (select.suggestApply); an answer past its window (10 minutes for ok, 30 seconds
// otherwise) is drawn as it is and asked for again. A cfg `suggestions` of null is no list, no request.
function optSelectWithCustom(opt, value, cfg) {
  const c = cfg || {};
  const v = typeof value === "string" ? value : "";
  const choices = Array.isArray(opt && opt.choices) ? opt.choices : [];
  const hasCfgList = c.suggestions !== undefined;
  const wantsShared = !hasCfgList && optSuggests(opt);
  let sug = hasCfgList ? c.suggestions : wantsShared && OPT_SUGGEST.done ? OPT_SUGGEST.value : null;
  let entries = optSuggestEntries(sug);
  let exact = new Set(entries.map((e) => e.id));
  const other = c.other === true || (v !== "" && !choices.includes(v) && !exact.has(v));
  let userOther = c.other === true; // Other... was opened on purpose (by the caller or the user), not just because the stored value was not listed yet
  const select = document.createElement("select");
  if (c.selectClass) select.className = c.selectClass;
  const add = (parent, val, text) => {
    const o = document.createElement("option");
    o.value = val;
    o.textContent = text;
    parent.appendChild(o);
  };
  const group = (title, items) => {
    const g = document.createElement("optgroup");
    g.label = title;
    g.setAttribute("label", title);
    for (const [val, text] of items) add(g, val, text);
    select.appendChild(g);
  };
  const fill = () => {
    if (typeof select.replaceChildren === "function") select.replaceChildren();
    if (typeof c.none === "string") add(select, "", c.none);
    if (entries.length > 0) {
      if (choices.length > 0) group(OPT_GROUP_ALIASES, choices.map((ch) => [ch, ch]));
      const day = optSuggestDate(sug.checkedAt);
      group(OPT_GROUP_EXACT + (day ? " (listed " + day + ")" : ""), entries.map((e) => [e.id, e.label === "" ? e.id : e.label + OPT_EXACT_SEP + e.id]));
    } else {
      for (const ch of choices) add(select, ch, ch);
    }
    add(select, OPT_OTHER, "Other...");
  };
  fill();
  select.value = other ? OPT_OTHER : v;
  const wrap = document.createElement("div");
  wrap.className = "opt-custom";
  wrap.hidden = !other;
  const lab = document.createElement("label");
  lab.textContent = OPT_CUSTOM_LABEL;
  const field = document.createElement("input");
  field.type = "text";
  if (c.fieldClass) field.className = c.fieldClass;
  field.setAttribute("autocomplete", "off");
  field.setAttribute("spellcheck", "false");
  field.value = other ? v : "";
  if (c.fieldId) { field.id = c.fieldId; lab.setAttribute("for", c.fieldId); }
  const hint = document.createElement("div");
  hint.className = "opt-custom-hint";
  hint.textContent = OPT_CUSTOM_HINT;
  if (c.fieldId) { hint.id = c.fieldId + "-hint"; field.setAttribute("aria-describedby", hint.id); }
  wrap.append(lab, field, hint);
  // The line about the list, under the select whether or not Other... is open: why there is no list, else (with a listed exact version
  // picked) the hint that Claude Code must know the id. An alias or (not set) needs neither; Other... has the hint in its own wrap.
  const line = document.createElement("div");
  line.className = "opt-suggest-line";
  select.dataset.custom = "1";
  select.customField = field;
  select.customWrap = wrap;
  select.suggestLine = line;
  const paintLine = () => {
    let text = sug ? optSuggestReason(sug.state) : "";
    if (text === "" && select.value !== OPT_OTHER && exact.has(select.value)) text = OPT_CUSTOM_HINT;
    line.textContent = text;
    line.hidden = text === "";
  };
  // Marked only for text that is there and does not fit; an empty field is not an error to look at, Start just waits (optCustomBlock).
  // The line under the field is the reason while there is one, the hint otherwise: the reason is never left to a title or a server round trip.
  select.customPaint = () => {
    const t = String(field.value || "").trim();
    const bad = t !== "" && !optCustomOK(t);
    field.classList.toggle("is-bad", bad);
    if (c.badClass) field.classList.toggle(c.badClass, bad);
    if (bad) field.setAttribute("aria-invalid", "true"); else field.removeAttribute("aria-invalid");
    const why = optCustomReason(select);
    hint.textContent = why || OPT_CUSTOM_HINT;
    hint.classList.toggle("is-bad", why !== "");
    paintLine();
  };
  select.customPaint();
  // suggestApply: the list arrived after the draw. The select is filled again and the pick kept; an Other... that only held a stored id
  // is moved onto that id's entry when it is listed, unless the field is being typed in or was opened on purpose.
  select.suggestApply = (next) => {
    const was = select.value;
    const text = String(field.value || "").trim();
    sug = next;
    entries = optSuggestEntries(sug);
    exact = new Set(entries.map((e) => e.id));
    fill();
    const typing = typeof document !== "undefined" && document.activeElement === field;
    if (was === OPT_OTHER && !userOther && !typing && exact.has(text)) {
      select.value = text;
      wrap.hidden = true;
    } else if (was !== "" && was !== OPT_OTHER && !optSelectChoices(select).some((o) => o.value === was)) {
      // The pick was an exact id this answer no longer lists (a refresh that says no list, or a list without it): the select cannot hold
      // it, so Other... opens with the id in the field and the value sent stays the same.
      select.value = OPT_OTHER;
      field.value = was;
      wrap.hidden = false;
    } else {
      select.value = was;
    }
    select.customPaint();
  };
  const say = (how) => { if (c.onChange) c.onChange(optCustomText(select), how); };
  select.onchange = () => {
    const open = select.value === OPT_OTHER;
    if (open) userOther = true;
    wrap.hidden = !open;
    select.customPaint();
    say("pick");
    if (open && typeof field.focus === "function") field.focus();
  };
  field.oninput = () => { userOther = true; select.customPaint(); say("type"); };
  field.onchange = () => say("commit");
  if (wantsShared && !optSuggestFresh()) optSuggestLoad().then((got) => { if (got) select.suggestApply(got); });
  return select;
}

// Per-profile memory of the last Start (U2). Pure: no DOM, no storage; app.js reads and writes the string. What a spawn carries
// forward is a widening decision, so the rules below never carry a choice that lets the agent do more than the profile's own.
const SPAWN_CHOICES_KEY = "agent-box:spawnChoices";
const SPAWN_CHOICES_MAX = 20;
const SPAWN_CARRY_KEYS = ["model", "effort", "effortLevel"];
// PERM_MODE_RANK: what the agent may do without asking, least to most (the founder-approved PERM_MODE_LINES).
const PERM_MODE_RANK = { plan: 0, manual: 1, acceptEdits: 2, auto: 3, bypassPermissions: 4 };

const carryHasOwn = (o, k) => Object.prototype.hasOwnProperty.call(o, k);
const carryIsObject = (v) => !!v && typeof v === "object" && !Array.isArray(v);
const carryKeepValues = (options) => {
  const out = {};
  if (!carryIsObject(options)) return out;
  for (const k of Object.keys(options)) if (typeof options[k] === "boolean" || typeof options[k] === "string") out[k] = options[k];
  return out;
};

// spawnChoicesRead: the stored string as a store. Anything but the v1 shape is an empty store; an entry that is not
// { t: number, options: object, account: string } is dropped, and so is an option value that is not a bool or a string.
function spawnChoicesRead(raw) {
  const empty = () => ({ v: 1, profiles: {} });
  let data;
  try { data = JSON.parse(raw); } catch (e) { return empty(); }
  if (!carryIsObject(data) || data.v !== 1 || !carryIsObject(data.profiles)) return empty();
  const store = empty();
  for (const name of Object.keys(data.profiles)) {
    const e = data.profiles[name];
    if (!carryIsObject(e) || typeof e.t !== "number" || !isFinite(e.t) || !carryIsObject(e.options) || typeof e.account !== "string") continue;
    store.profiles[name] = { t: e.t, options: carryKeepValues(e.options), account: e.account };
  }
  return store;
}

// spawnChoicesRecord: a new store with this Start as the profile's entry. Past SPAWN_CHOICES_MAX profiles the oldest goes.
function spawnChoicesRecord(store, agent, options, account, nowMs) {
  const profiles = Object.assign({}, store && carryIsObject(store.profiles) ? store.profiles : {});
  profiles[agent] = { t: nowMs, options: carryKeepValues(options), account: typeof account === "string" ? account : "" };
  const names = Object.keys(profiles);
  if (names.length > SPAWN_CHOICES_MAX) {
    names.sort((a, b) => profiles[a].t - profiles[b].t);
    for (const n of names.slice(0, names.length - SPAWN_CHOICES_MAX)) delete profiles[n];
  }
  return { v: 1, profiles };
}

// permModeWidens: would `last` let the agent do more than the profile default `def`? True unless last is a known mode ranked at or
// below def. An empty def is the agent's own default, at least Manual. A def the rank does not know ranks below everything,
// so only the same value gets through (the caller checks that first).
function permModeWidens(last, def) {
  if (!carryHasOwn(PERM_MODE_RANK, last)) return true;
  const rankDef = carryHasOwn(PERM_MODE_RANK, def) ? PERM_MODE_RANK[def] : def === "" ? PERM_MODE_RANK.manual : -1;
  return PERM_MODE_RANK[last] > rankDef;
}

// acctBringsPersonal: the account mounts the personal config bundle (CLAUDE.md, settings, agents, commands): one set inherit_personal,
// the default account included, which follows its own tick (Library slice 2 Part B, R19; session.go). An account the list does not carry
// (an empty or not yet loaded list) is assumed to bring it, as importsmodel.js' importsAccountInherits assumes: for the account a start
// would switch to, that is the fail-closed side of acctWidens.
function acctBringsPersonal(name, accounts) {
  const a = (Array.isArray(accounts) ? accounts : []).find((x) => !!x && x.name === name);
  return !a || a.inherit_personal === true;
}

// acctListedBringsPersonal: the strict reading, for the pin a start would leave: only an account the list carries with inherit_personal
// set brings the personal config, so an unknown pin never hides a widening.
function acctListedBringsPersonal(name, accounts) {
  return (Array.isArray(accounts) ? accounts : []).some((a) => !!a && a.name === name && a.inherit_personal === true);
}

// spawnCanonical: a stored name of a combined account reads as default (accounts.js acctCanonical).
function spawnCanonical(name, accounts) {
  const canon = typeof acctCanonical === "function" ? acctCanonical : require("./accounts.js").acctCanonical;
  return canon(name, accounts);
}

// spawnCarryPlan: what of the profile's last Start to put back in the form. `entry` is { options, account }; `dropped` is what
// would have widened the run, for spawnCarryNote. A value the profile no longer offers is dropped without a word.
function spawnCarryPlan(entry, profile, accounts) {
  const e = entry || {};
  const last = carryIsObject(e.options) ? e.options : {};
  const defs = Array.isArray(profile && profile.options) ? profile.options : [];
  const plan = { options: {}, account: undefined, dropped: [] };
  const defOf = (key) => defs.find((o) => o && o.key === key);
  const offers = (o, v) => !!o && o.type === "enum" && typeof v === "string" && v !== "" && Array.isArray(o.choices) && o.choices.includes(v);
  // An option that takes a typed value (the Model) also keeps a remembered id that is not a choice, when it fits the id pattern.
  const offersCarried = (o, v) => offers(o, v) || (!!o && o.type === "enum" && optAllowsCustom(o) && optCustomOK(v));

  for (const k of SPAWN_CARRY_KEYS) {
    if (offersCarried(defOf(k), last[k])) plan.options[k] = last[k];
  }

  const modeDef = defOf(PERM_MODE_KEY);
  const lastMode = last[PERM_MODE_KEY];
  if (offers(modeDef, lastMode)) {
    const def = carryModeDefault(profile);
    if (lastMode !== def) {
      if (!permModeWidens(lastMode, def)) plan.options[PERM_MODE_KEY] = lastMode;
      else plan.dropped.push({ label: "Permission mode", value: permModeLabel(lastMode) });
    }
  }

  for (const o of defs) {
    if (o && o.type === "bool" && last[o.key] === true && o.value !== true) plan.dropped.push({ label: o.label || o.key, value: "on" });
  }

  if (profile && profile.claude) {
    const own = spawnCanonical(profile.account || "default", accounts);
    const acct = spawnCanonical(e.account, accounts);
    const known = acct === "default" || (Array.isArray(accounts) ? accounts : []).some((a) => !!a && a.name === acct);
    if (typeof acct === "string" && acct !== "" && acct !== own && known) {
      if (acctWidens(acct, own, accounts)) plan.dropped.push({ label: "Agent account", value: acct });
      else plan.account = acct;
    }
  }
  return plan;
}

// carryModeDefault: the profile's own permission mode, the one a carried or touched mode is ranked against: its permission_mode
// default, else Bypass from its legacy bypass bool, else "" (the agent's own).
function carryModeDefault(profile) {
  const defs = Array.isArray(profile && profile.options) ? profile.options : [];
  const defOf = (key) => defs.find((o) => o && o.key === key);
  const modeDef = defOf(PERM_MODE_KEY);
  const legacyKey = profile && profile.legacy_bypass_key;
  const legacyDef = legacyKey ? defOf(legacyKey) : undefined;
  const cur = { [PERM_MODE_KEY]: modeDef ? modeDef.value : undefined };
  if (legacyKey) cur[legacyKey] = legacyDef ? legacyDef.value : undefined;
  return effectiveMode(cur, legacyKey);
}

// acctWidens: the account would bring the personal config (CLAUDE.md, settings, agents, commands) over a pin `own` that does not. Both
// unknowns lean to "widens": an account the list lacks is taken to bring it, a pin the list lacks is taken not to.
function acctWidens(acct, own, accounts) {
  return acctBringsPersonal(acct, accounts) && !acctListedBringsPersonal(own, accounts);
}

// spawnTouchedPlan (C4, #414): the values the user touched in New session (`touched`: option key -> value; `account`: the account
// picked, or undefined) when the project Start runs changes to `profile`. The same widening rule as the remembered choices
// (spawnCarryPlan): a permission mode less strict than the profile's own, a bool turned on that it has off, and an account that brings
// the personal config over a pin that does not are dropped (the form then shows the profile's own value), and named in `dropped`.
// Anything else touched, an equal or stricter value included, is kept. -> {options, account, dropped}
function spawnTouchedPlan(touched, account, profile, accounts) {
  const t = carryIsObject(touched) ? touched : {};
  const defs = Array.isArray(profile && profile.options) ? profile.options : [];
  const plan = { options: {}, account: undefined, dropped: [] };
  for (const k of Object.keys(t)) {
    const v = t[k];
    const o = defs.find((d) => d && d.key === k);
    if (k === PERM_MODE_KEY) {
      const def = carryModeDefault(profile);
      if (v !== def && permModeWidens(v, def)) { plan.dropped.push({ label: "Permission mode", value: permModeLabel(v) }); continue; }
    } else if (o && o.type === "bool" && v === true && o.value !== true) {
      plan.dropped.push({ label: o.label || o.key, value: "on" });
      continue;
    }
    plan.options[k] = v;
  }
  if (typeof account === "string" && account !== "") {
    const hasLogin = typeof profHasAgentLogin === "function" ? profHasAgentLogin : require("./spawnpreview.js").profHasAgentLogin;
    const own = spawnCanonical((profile && profile.account) || "default", accounts);
    const picked = spawnCanonical(account, accounts);
    if (hasLogin(profile) && picked !== own && acctWidens(picked, own, accounts)) plan.dropped.push({ label: "Agent account", value: picked });
    else plan.account = picked;
  }
  return plan;
}

// spawnTouchedNote: the one line for what spawnTouchedPlan dropped on `name`; "" for none.
function spawnTouchedNote(name, dropped) {
  if (!Array.isArray(dropped) || dropped.length === 0) return "";
  return "Not kept for " + name + ": " + dropped.map((d) => d.label + " " + d.value).join(", ") + ". Its own setting is stricter; choose again if this session needs it.";
}

// spawnCarryNote: the one line under the form for what spawnCarryPlan left out; "" for none.
function spawnCarryNote(dropped) {
  if (!Array.isArray(dropped) || dropped.length === 0) return "";
  return "Not carried over from your last start: " + dropped.map((d) => d.label + " " + d.value).join(", ") + ". Choose again if this session needs it.";
}

// critRmView: the critical-rm row for the card picked. Hidden off a box; dimmed unless the run is in bypass; otherwise the
// line for a clone (plain) or in place (strong). `where` is spawnWhere().
function critRmView(where, bypass) {
  const w = where || {};
  const show = w.runtime === "box";
  if (!bypass) return { show, disabled: true, line: CRIT_RM_COPY.needsBypass, strong: false };
  if (w.clone) return { show, disabled: false, line: CRIT_RM_COPY.clone, strong: false };
  return { show, disabled: false, line: CRIT_RM_COPY.inPlace, strong: true };
}

// bypassWarningShown: replies to a session that skips permission checks type
// straight into an agent that runs anything — say so while the toggle is on.
// Bypass comes from this run's mode or option, or from the profile's own args.
function bypassWarningShown(profile, options, replyable) {
  if (!replyable || !repliesFieldVisible(profile)) return false;
  return effectiveBypass(profile, options);
}

// runtimeSegChoices: the containment seg's buttons. Their values are the tier
// names spawnRuntimeDefault returns ("box"/"host"). The seg used "" for box,
// which matched no button, so the dialog opened with neither selected.
function runtimeSegChoices() {
  return [
    { value: "box", label: "box" },
    { value: "host", label: "host", danger: true },
  ];
}

// spawnPayload builds the POST /api/sessions body from what the form holds.
// A first message and the replies flag are sent only for a profile that shows
// them, so a value left in a hidden field never reaches the server.
function spawnPayload(f) {
  const v = f || {};
  const req = { agent: v.agent, name: String(v.name || "").trim(), cwd: v.cwd || "", options: v.options || {} };
  if (v.runtime) req.runtime = v.runtime;
  // clone: the desktop card's pick (Box · clone / in place). Unset keeps the profile deciding, as the phone does.
  if (typeof v.clone === "boolean") req.clone = v.clone;
  // Any chosen account is sent, "default" included: an explicit default pick
  // must override a profile pinned to another account. Unset = omit.
  if (v.account) req.account = v.account;
  // login: the Settings "Log in" session; the server drops the profile's own
  // auth and accepts it only for a named claude account on the host tier.
  if (v.login) req.login = true;
  // host_drops_bindings: the ack for a Host run of a profile with bindings (its default credentials there, #360) or box settings Host
  // drops. New session sends it whenever Host is the picked card, after the Host card said what Host is (no confirm, #414 D5). Without
  // it the server refuses.
  if (v.hostDropsBindings === true) req.host_drops_bindings = true;
  // host_own_login (#375, #414 D8): the kinds a Host start takes from this machine's login, as Change picked them. An array is sent as
  // it is, [] included ("the project's binding" for every kind); null or undefined leaves it out, which the server reads as its
  // default (GitHub's own login when this machine has one). spawnPrefill never carries it, so Duplicate starts from the default.
  if (Array.isArray(v.hostOwnLogin)) req.host_own_login = [...v.hostOwnLogin];
  const prompt = String(v.prompt || "").trim();
  if (prompt && promptFieldVisible(v.profile)) req.prompt = prompt;
  if (repliesFieldVisible(v.profile)) req.replyable = !!v.replyable;
  return req;
}

// spawnPrefill: what Duplicate carries into the dialog. Not the name (two
// rows with one name cannot be told apart) and never a first message (that
// was the old run's task). clone: only a clone session carries clone_of, so a duplicate of an in-place session on a
// clone profile stays in place.
function spawnPrefill(s) {
  const v = s || {};
  return { agent: v.agent || "", cwd: v.cwd || "", runtime: v.runtime || "", account: v.account || "", clone: !!v.clone_of, options: Object.assign({}, v.options || {}) };
}

// The share draft (#387). On a Mac a start in a folder the box VM does not share offers "Share this folder…"; the form is saved
// here when that button is pressed and comes back when the VM Apply the user started is done. sessionStorage (this tab, this
// session), at most two hours old, one draft: reading it takes it, so it reopens the dialog at most once. Every field is a string
// and is only ever written back as an input's value, never as markup.
const SPAWN_SHARE_DRAFT_KEY = "culibox.spawnShareDraft";
const SPAWN_SHARE_DRAFT_TTL_MS = 2 * 60 * 60 * 1000;
// Not "Folder shared": the Apply may have carried another change, or the add card may have been cancelled; the list is not read here.
const SPAWN_SHARE_DONE_NOTE = "VM folders applied. Check and start the session.";
const SPAWN_SHARE_TIERS = ["box", "clone", "host"];

// spawnShareDraftBuild(f, nowMs): the stored record from what the form holds ({agent, cwd, name, prompt, tier}); tier is the card
// the user picked ("" when none, or anything that is not a card).
function spawnShareDraftBuild(f, nowMs) {
  const v = f || {};
  const str = (x) => (typeof x === "string" ? x : "");
  return {
    v: 1, at: Number(nowMs) || 0, agent: str(v.agent), cwd: str(v.cwd), name: str(v.name), prompt: str(v.prompt),
    tier: SPAWN_SHARE_TIERS.includes(v.tier) ? v.tier : "",
  };
}

// spawnShareDraftParse(raw, nowMs): the draft the stored text holds, or null: not JSON, another version, a field of the wrong type,
// older than two hours (or stamped more than a minute ahead of this clock).
function spawnShareDraftParse(raw, nowMs) {
  let d = null;
  try { d = JSON.parse(String(raw)); } catch (_) { return null; }
  if (!d || typeof d !== "object" || Array.isArray(d) || d.v !== 1) return null;
  for (const k of ["agent", "cwd", "name", "prompt", "tier"]) if (typeof d[k] !== "string") return null;
  if (typeof d.at !== "number" || !Number.isFinite(d.at)) return null;
  const age = Number(nowMs) - d.at;
  if (!(age <= SPAWN_SHARE_DRAFT_TTL_MS) || age < -60000) return null;
  if (d.tier !== "" && !SPAWN_SHARE_TIERS.includes(d.tier)) return null;
  return { v: 1, at: d.at, agent: d.agent, cwd: d.cwd, name: d.name, prompt: d.prompt, tier: d.tier };
}

// spawnShareDraftPrefill(d, shared, where): what openSpawnDialog's prefill path takes for a draft. `where` is the draft's card as a
// request ({runtime, clone}, tierWhere's answer; {} for none). It is not spawnPrefill: that one never copies a name or a first
// message (Duplicate), this one is the user's own form back. `shared`: the dialog says the folder was shared (after Apply).
function spawnShareDraftPrefill(d, shared, where) {
  const w = where || {};
  return {
    agent: d.agent, cwd: d.cwd, runtime: w.runtime || "", clone: typeof w.clone === "boolean" ? w.clone : undefined, account: "", options: {},
    draft: true, shared: shared === true, name: d.name, prompt: d.prompt,
  };
}

// spawnShareNote(existing): the one line a dialog restored after Apply says, in front of the note it already shows (what the last
// start carried over), so neither is lost.
function spawnShareNote(existing) {
  const e = String(existing == null ? "" : existing);
  return e === "" ? SPAWN_SHARE_DONE_NOTE : SPAWN_SHARE_DONE_NOTE + " " + e;
}

// isSubmitHotkey: spawn.submit in the shortcut registry (Ctrl+Enter, ⌘+Enter on
// mac) in any field of the spawn form spawns; plain Enter stays a newline.
// AltGr and an IME committing a candidate are excluded by the registry match.
function isSubmitHotkey(e, mac) {
  const matches = typeof shortcutMatches === "function" ? shortcutMatches : require("./shortcuts.js").shortcutMatches;
  return !!e && matches("spawn.submit", e, mac);
}

// spawnSubmitLabel: the New session submit's caption. One verb on the desktop (F16, frame M4.1); the phone sheet
// keeps "Spawn ⏎". `desktop` is the layout (drawerDesktop()), not the platform.
function spawnSubmitLabel(desktop) {
  return desktop ? "Start session" : "Spawn ⏎";
}

// spawnFootHint: the desktop footer's hint, the spawn.submit chord as one key per chip and then the words
// ({ keys: ["Ctrl", "↵"], text: "to start" }; on the Mac ["⌘", "↵"]). The keys come from the shortcut registry,
// so the hint cannot drift from the binding isSubmitHotkey tests.
function spawnFootHint(mac) {
  const sc = typeof chordKeys === "function" ? { chordKeys, activeChords, SHORTCUTS } : require("./shortcuts.js");
  const entry = sc.SHORTCUTS.find((s) => s.id === "spawn.submit");
  const chord = entry && sc.activeChords(entry, mac)[0];
  return { keys: chord ? sc.chordKeys(chord, mac) : [], text: "to start" };
}

// PLIST_SEARCH_MIN: the New session profile list gets a search box from this many
// rendered rows up (desktop only; the list does not exist on mobile).
const PLIST_SEARCH_MIN = 8;

// profileMatches: the list filter. Case-insensitive substring on the profile name
// or its "touches" line; no fuzzy matching. A blank query matches everything.
function profileMatches(name, touch, q) {
  const needle = String(q == null ? "" : q).trim().toLowerCase();
  if (needle === "") return true;
  return String(name == null ? "" : name).toLowerCase().includes(needle)
    || String(touch == null ? "" : touch).toLowerCase().includes(needle);
}

// spawnRefusedLocked: the server refused a spawn or restart because the secret
// store is locked (HTTP 423 with code "store_locked"). The dialog answers by
// showing the unlock form inline, not by closing with a toast.
function spawnRefusedLocked(status, code) {
  return status === 423 && code === "store_locked";
}

// spawnRefusedUnavailable: the server refused a spawn or restart because the
// macOS Keychain did not give the store key (HTTP 503 with code
// "store_unavailable"). Unlike a locked store there is nothing to type, so the
// dialog shows the server's sentence (what failed, how to fix it) in its error
// line and offers no unlock form.
function spawnRefusedUnavailable(status, code) {
  return status === 503 && code === "store_unavailable";
}

// spawnRefusedNotShared: a boxed spawn was refused because its folder is not shared with the macOS box VM (HTTP 400, code
// "not_shared"). The dialog stays open: the error sits under the Workspace field with a "Share this folder…" button (M9.9).
function spawnRefusedNotShared(status, code) {
  return status === 400 && code === "not_shared";
}

// spawnRefusedNeedsCopy: a boxed in-place start of a git folder was refused (HTTP 400, code "needs_copy", #371): a git repo boxes only
// as a private copy. The page opens the conversion dialog from the body ({repo, suggested, worktree, inside, lfs}).
function spawnRefusedNeedsCopy(status, code) {
  return status === 400 && code === "needs_copy";
}

// spawnRefusedRestarting: refused because the box VM is restarting (HTTP 503, code "vm_restarting"). The dialog shows the
// server's sentence in its error line and starts following the apply.
function spawnRefusedRestarting(status, code) {
  return status === 503 && code === "vm_restarting";
}

// spawnRefusedBoxUnavailable: the containment layer refused a boxed spawn (HTTP 400, code "box_unavailable": no box layer, the daemon
// is down, egress control is not running, ...). On the desktop the dialog stays open and shows the sentence on its error line (#142).
function spawnRefusedBoxUnavailable(status, code) {
  return status === 400 && code === "box_unavailable";
}

// SPAWN_KEPT_CODES: the refusals that name something the user chose (their folder, account or program). The desktop dialog stays
// open on them with the form as it was, so the choice can be changed (Task 1 of batch C put these codes on the server's 400s;
// "unboxable_workspace" covers every refusal that wraps ErrUnboxableWorkspace, the profile settings ones included; "desk_guides_workspace"
// is a folder inside Desk's guides, which CuliBox replaces, #397).
// "spawn_failed" (#425) is the generic start failure: its scrubbed reason stays on the dialog's line, with Report it as the step.
const SPAWN_KEPT_CODES = ["box_owned", "unboxable_workspace", "account_no_token", "bin_not_found", "desk_guides_workspace", "spawn_failed"];

// spawnRefusedNamesInput: a 400 carrying one of SPAWN_KEPT_CODES.
function spawnRefusedNamesInput(status, code) {
  return status === 400 && SPAWN_KEPT_CODES.includes(code);
}

// spawnRefusedFailed: the generic start failure (HTTP 400, code "spawn_failed", #425). The server's error is "could not start the
// session: <reason>", the reason already scrubbed and bounded. The dialog stays open with that line, on the phone too.
function spawnRefusedFailed(status, code) {
  return status === 400 && code === "spawn_failed";
}

// spawnFailedLine(message): the sentence for a spawn_failed refusal, first letter up. Text only, whatever it holds.
function spawnFailedLine(message) {
  const m = String(message == null ? "" : message).trim();
  return m === "" ? "Could not start the session." : m.charAt(0).toUpperCase() + m.slice(1);
}

// The next step a refused start carries (#425): body.next = {kind, sessions?, command?}. spawnNextControl(body) is the one control the page
// draws after the refusal's line: {label, act, ...what act needs}, or null when there is nothing to press. No kind restarts CuliBox or the
// box VM or runs a destructive box setup (founder rule, #389): those stay a line with a Copy button (kind "copy") or the restart words
// (kind "restart_serve", which has no control: the line itself is the step, spawnRestartRefusalLine).
// The seccomp section of docs/STORE.md, on the same repo and branch as the other doc links (credentials.js AWS_AGENT_ROLE_DOC).
const SPAWN_SECCOMP_DOC = "https://github.com/culiops/culibox/blob/main/docs/STORE.md#dockers-seccomp-profile";
const SPAWN_NEXT_MAX_SESSIONS = 20;

function spawnNextSessions(next) {
  const list = Array.isArray(next.sessions) ? next.sessions : [];
  const out = [];
  for (const s of list) {
    if (!s || typeof s !== "object" || typeof s.id !== "string" || s.id === "") continue;
    out.push({ id: s.id, name: typeof s.name === "string" && s.name !== "" ? s.name : s.id });
    if (out.length >= SPAWN_NEXT_MAX_SESSIONS) break;
  }
  return out;
}

function spawnNextControl(body) {
  const next = body && typeof body === "object" && body.next && typeof body.next === "object" ? body.next : null;
  if (!next) return null;
  switch (next.kind) {
    case "end_sessions": {
      const sessions = spawnNextSessions(next);
      // No live session to list (they ended since the refusal): the sentence and Try again, never an empty End.
      if (!sessions.length) return { label: "Try again", act: "retry" };
      return { label: "End " + sessions.length + (sessions.length === 1 ? " session…" : " sessions…"), act: "end_sessions", sessions };
    }
    case "retry": return { label: "Try again", act: "retry" };
    case "setup_image": return { label: "Set up box…", act: "setup_image" };
    case "vm_folders": return { label: "Open VM folders", act: "vm_folders" };
    case "seccomp_doc": return { label: "How to turn it back on", act: "link", href: SPAWN_SECCOMP_DOC };
    case "copy": return typeof next.command === "string" && next.command.trim() !== "" ? { label: "Copy", act: "copy", command: next.command } : null;
    case "report": return { label: "Report it…", act: "report" };
    default: return null; // restart_serve (a line, not a button) and any kind this page does not know
  }
}

// spawnNextKind(body): the kind the refusal carries, "" for none.
function spawnNextKind(body) {
  return body && typeof body === "object" && body.next && typeof body.next === "object" && typeof body.next.kind === "string" ? body.next.kind : "";
}

// spawnRestartRefusalLine(message, restart): the refusal's sentence, then the config banner's own restart words (configbanner.js, the one
// source: "Restart: <command>" or the hand-run sentence). configbanner.js loads after this file, so it is read at call time.
function spawnRestartRefusalLine(message, restart) {
  let words = "Stop the running culibox serve and start it again.";
  if (typeof configBannerRestartText === "function") words = configBannerRestartText(restart);
  else if (typeof require === "function") words = require("./configbanner.js").configBannerRestartText(restart);
  const m = String(message == null ? "" : message).trim();
  return m === "" ? words : m + " " + words;
}

// spawnEndConfirm(sessions): the End sessions confirm (askChoice options). The names are for the page to draw as text; danger and
// focusCancel make Enter cancel (#425: ending an agent is not undoable, the Cancel button has focus). confirmLabel is the confirm button's
// word: "End and start" when a start follows, "End sessions" for the dropped-guard button, which only ends them.
function spawnEndConfirm(sessions, confirmLabel) {
  const list = Array.isArray(sessions) ? sessions : [];
  const n = list.length;
  return {
    title: "End " + n + (n === 1 ? " session?" : " sessions?"),
    body: "Their agents stop now; files in their workspaces are not touched.",
    names: list.map((s) => String((s && (s.name || s.id)) || "")),
    confirmLabel: confirmLabel || "End and start",
    danger: true,
    focusCancel: true,
  };
}

// spawnNextRun(ctl, deps): what pressing the control does. One at a time: a press while one runs, or while a start is in flight
// (deps.inFlight), does nothing, so Try again never sends two starts. deps: ask(opts) -> outcome, kill(ids), resubmit(), setupImage(),
// openFolders(), report(), copy(text). End sessions confirms once, ends the list (an id that is gone already, a 404, costs nothing:
// the rest still end), then starts again once: the server checks everything again and says so if it still refuses.
let spawnNextBusy = false;
async function spawnNextRun(ctl, deps) {
  if (!ctl || spawnNextBusy || (deps.inFlight && deps.inFlight())) return false;
  spawnNextBusy = true;
  try {
    switch (ctl.act) {
      case "retry": deps.resubmit(); return true;
      case "end_sessions": {
        const opts = spawnEndConfirm(ctl.sessions);
        if ((await deps.ask(opts)) !== "confirm") return false;
        try { await deps.kill(ctl.sessions.map((s) => s.id)); } catch (_) { /* the start below asks the server again */ }
        deps.resubmit();
        return true;
      }
      case "setup_image": await deps.setupImage(); return true;
      case "vm_folders": await deps.openFolders(); return true;
      case "report": await deps.report(); return true;
      case "copy": deps.copy(ctl.command); return true;
      default: return false;
    }
  } finally { spawnNextBusy = false; }
}

// The box_owned refusal's server text carries a path and talks about host tools; the page says it in plain words.
const SPAWN_BOX_OWNED_LINE = "This folder is the agent's private copy. Pick the original repo instead.";

// spawnInputRefusalLine(code, message): the dialog's line for a kept refusal. box_owned is the fixed sentence; any other code
// shows the server's own sentence as it is ("" when there is none).
function spawnInputRefusalLine(code, message) {
  if (code === "box_owned") return SPAWN_BOX_OWNED_LINE;
  return String(message == null ? "" : message);
}

// The M9.9 sentence, after the folder's path (the path itself is drawn as code).
// The words before it are the one source's (vmfolders.js vmNotSharedText, #424); vmfolders.js loads after this file, so it is read at call time.
const SPAWN_NOT_SHARED_TAIL = ", so a box can’t use it.";
const SPAWN_VM_SEES_HELP = "The list offers only folders the box VM can see.";

// spawnVMWords: vmfolders.js's vmNotSharedText (the one source, #424). It loads after this file, so it is read at call time; a page where
// it did not load (or a test without it, which has no require either) still gets the plain sentence instead of a throw.
function spawnVMWords(path, state) {
  if (typeof vmNotSharedText === "function") return vmNotSharedText(path, state);
  if (typeof exports === "object" && exports !== null) return require("./vmfolders.js").vmNotSharedText(path, state);
  return String(path == null ? "" : path) + " is not shared with the box VM";
}

// spawnNotSharedLine(body): the field error for a not_shared refusal body ({error, path, pending, read_only}). The plain case is
// the M9.9 sentence built from the path; a folder that is only pending, or shared read-only, gets the server's own sentence.
function spawnNotSharedLine(body) {
  const b = body || {};
  if ((b.pending === true || b.read_only === true) && b.error) return String(b.error);
  return spawnVMWords(String(b.path || ""), "not_shared") + SPAWN_NOT_SHARED_TAIL;
}

// vmShareFilter(view): the picker's folder filter on a Mac, from GET /api/vm-folders. Returns null (no filtering; the server still
// enforces) unless the VM's list is applied: a whole-home or not-set-up VM can see everything or nothing we can name. Otherwise a
// function(path) true when the path is inside an applied read-write share: rows with mode "rw" whose pending is not "added" (a
// row pending removal is still applied). Case-insensitive, whole path components.
function vmShareFilter(view) {
  if (!view || (view.state !== "applied" && view.state !== "pending") || !Array.isArray(view.rows)) return null;
  const norm = (p) => String(p || "").replace(/\/+$/, "").toLowerCase();
  const roots = view.rows.filter((r) => r && r.mode === "rw" && r.pending !== "added").map((r) => norm(r.path)).filter((r) => r !== "");
  return (path) => {
    const p = norm(path);
    return roots.some((r) => p === r || p.startsWith(r + "/"));
  };
}

// spawnShareMode(body): the mode "Share this folder…" prefills (spec I3). The refusal body says need_write; only an explicit false
// (a clone_of or context path the box only reads) prefills Read only. Anything else, including an older server's body, is Read & write.
function spawnShareMode(body) {
  return body && body.need_write === false ? "ro" : "rw";
}

// spawnVMFilterFor(runtime, filter): the folder filter the picker uses (spec I4). It applies only to a box session, since a host
// session needs no VM folder; on a host runtime every folder is offered.
function spawnVMFilterFor(runtime, filter) {
  return runtime === "box" && typeof filter === "function" ? filter : null;
}

// spawnLatest(): a request serial. next() starts a request and returns its number; current(n) is true only for the newest one, so a
// slow older answer never overwrites a newer one (T15).
function spawnLatest() {
  let n = 0;
  return { next: () => ++n, current: (k) => k === n };
}

// spawnProgressText is the dialog's status line while a spawn POST is in flight
// (#36). The server answers only once the session exists, and a boxed spawn may
// first start the box (on a Mac, its VM too) and a container, which takes tens of seconds after an
// idle spell. So: an elapsed count, and for a box past 3s, the reason.
function spawnProgressText(seconds, runtime) {
  const s = Math.max(0, Math.floor(seconds || 0));
  let line = "Starting session…";
  if (s > 0) line += " " + (s < 60 ? s + "s" : Math.floor(s / 60) + "m " + String(s % 60).padStart(2, "0") + "s");
  if (runtime === "box" && s >= 3) line += " · starting the box (this can take a minute after an idle spell)";
  return line;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    spawnRefusedLocked, spawnRefusedUnavailable, spawnRefusedBoxUnavailable, spawnRefusedNamesInput, spawnInputRefusalLine, SPAWN_KEPT_CODES, spawnRefusedFailed, spawnFailedLine, spawnNextControl, spawnNextKind, spawnRestartRefusalLine, spawnEndConfirm, spawnNextRun, SPAWN_SECCOMP_DOC, SPAWN_BOX_OWNED_LINE, spawnRefusedNotShared, spawnRefusedNeedsCopy, spawnRefusedRestarting, spawnNotSharedLine, spawnVMWords, vmShareFilter, spawnShareMode, spawnVMFilterFor, spawnLatest,
    SPAWN_NOT_SHARED_TAIL, SPAWN_VM_SEES_HELP, BYPASS_OPTION_KEY, isClaudeBinName, promptFieldVisible, repliesFieldVisible, bypassWarningShown,
    runtimeSegChoices, spawnPayload, spawnPrefill, isSubmitHotkey, spawnProgressText, spawnSubmitLabel, spawnFootHint,
    SPAWN_SHARE_DRAFT_KEY, SPAWN_SHARE_DRAFT_TTL_MS, SPAWN_SHARE_DONE_NOTE, spawnShareDraftBuild, spawnShareDraftParse, spawnShareDraftPrefill, spawnShareNote,
    PLIST_SEARCH_MIN, profileMatches,
    PERM_MODE_KEY, BYPASS_MODE, CRIT_RM_KEY, PERM_MODE_LABELS, PERM_MODE_LINES, PERM_MODE_UNSET_AGENT, PERM_MODE_ARGS_LINE, CRIT_RM_COPY, permModeLabel, permModeLine, permModeLineFor, permModeUnsetAsks, argsPermSrc, enumOwnsLegacyBypass, isLegacyBypassDef, legacyBypassKeyFromDefs, legacyKeysOwnedByEnum, optionDefApplies, effectiveMode, effectiveBypass, critRmView,
    OPT_OTHER, OPT_CUSTOM_HINT, OPT_CUSTOM_EMPTY, OPT_CUSTOM_BAD, optAllowsCustom, optCustomOK, optCustomText, optCustomReason, optCustomValue, optCustomOpenState, optCustomSet, optSelectWithCustom, optSuggestReason, optSuggestLoad, optSuggestFresh, optSuggestEntries, optSuggestDate, optSelectChoices,
    SPAWN_CHOICES_KEY, SPAWN_CHOICES_MAX, SPAWN_CARRY_KEYS, PERM_MODE_RANK, spawnChoicesRead, spawnChoicesRecord, permModeWidens, acctBringsPersonal, spawnCarryPlan, spawnCarryNote,
    carryModeDefault, acctWidens, spawnTouchedPlan, spawnTouchedNote,
  };
}
