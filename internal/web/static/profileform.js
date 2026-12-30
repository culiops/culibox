"use strict";

// What the profile editor may do with the profile it is showing, and what its
// destructive confirms say. Pure — no DOM — so the rules are readable and
// testable on their own.
//
// "Built-in" is not a name or a flag this file invents: the server computes it,
// and a profile is read-only precisely because it exists only as a code-level
// seed and has never been written to the runtime store. Duplicate is what makes
// a read-only profile useful — a copy you own, seeded with what it does.

// nameLocked: a saved profile's name is fixed, because the API has no rename and
// Save on a changed name would create a second profile. Only a draft (New or
// Duplicate) names itself; to change a saved name, Duplicate it and delete the old.
function editorState(view) {
  if (!view) return { locked: false, nameLocked: false, save: "on", delete: "off", duplicate: "off" };
  if (view.editable) return { locked: false, nameLocked: true, save: "on", delete: "on", duplicate: "on" };
  return { locked: true, nameLocked: true, save: "off", delete: "off", duplicate: "on" };
}

// What Save does with the form. selected is the saved profile the editor is on,
// "" for a draft. A saved profile is always updated under its own name; a draft
// is always created, and refused here when a stored profile already has its name
// (the server refuses it too, 409 profile_exists, but the list on screen may be
// stale, so the editor says so before sending).
function saveTarget(selected, formName, existing) {
  if (selected) return { method: "PUT", name: selected };
  if ((existing || []).includes(formName)) return { error: 'A project named "' + formName + '" already exists. Pick another name.' };
  return { method: "POST" };
}

// The draft Duplicate opens: the editor's form (read as Save would, so unsaved
// edits come along) under a free "<source> copy" name. Nothing is written until Save.
function duplicateDraft(form, sourceName, existing) {
  return Object.assign({}, form, { name: duplicateName(sourceName, existing) });
}

// A trigger that is going to ask a question says so with a trailing ellipsis;
// the confirm button itself never carries one.
function saveLabel(tier) { return tier === "host" ? "Save…" : "Save"; }

function duplicateName(name, existing) {
  const taken = new Set(existing || []);
  const base = name + " copy";
  if (!taken.has(base)) return base;
  for (let n = 2; ; n++) {
    const c = base + " " + n;
    if (!taken.has(c)) return c;
  }
}

// The confirm answers the question the reader actually has — what do I give up
// — rather than asking them to retype the name. There is no type-to-confirm
// anywhere in this dialog: it reads as ceremony and buys nothing that stating
// the consequence does not. creds is pfCredsPhrase's words for what a Host project brings with it ("" with none).
function containmentConfirm(tier, name, creds) {
  if (tier !== "host") return null;
  const along = creds ? "Its credentials (" + creds + ") come along as the default, not a limit: any program running as you can get them. " : "";
  return {
    title: "Save as host",
    body: 'Sessions from "' + name + '" will run with no container, as your user, ' +
          "with everything you can reach: your whole home directory, your SSH keys, " +
          "your Docker socket. " + along + "Save it that way?",
    confirmLabel: "Save as host",
    danger: true,
  };
}

// deleteProfileAsk: the one "Delete profile" question, for the profile page (pfvDelete) and the
// Settings form (deleteProfile) alike. Resolves true only when Delete is chosen. saved: how many saved prompts and commands go with the
// project (savedlist.js svGoesWith), null when the list could not be read.
function deleteProfileAsk(name, saved) {
  const goes = saved === null ? "Its saved prompts and commands go with it. "
    : saved === 1 ? "Its 1 saved prompt or command goes with it. "
      : saved > 1 ? "Its " + saved + " saved prompts and commands go with it. " : "";
  return askConfirm({
    title: "Delete project",
    body: 'Delete the project "' + name + '"? Running sessions are unaffected. The project\'s saved folder and environment allowlist will be lost. ' + goes + "This cannot be undone.",
    confirmLabel: "Delete",
    danger: true,
  });
}

// A segmented control is buttons, not a form control, so its value lives on the
// container. Reading it through one helper is what keeps the four places that
// used to read a <select> in step with each other.
function segValue(el) { return (el && el.dataset && el.dataset.value) || ""; }

function setSegValue(el, value) {
  if (!el || !el.dataset) return;
  el.dataset.value = value || "";
  for (const b of el.querySelectorAll ? el.querySelectorAll("button") : []) {
    b.classList.toggle("on", b.dataset.segvalue === (value || ""));
    b.setAttribute("aria-pressed", b.dataset.segvalue === (value || "") ? "true" : "false");
  }
}

// The credential blocks' state (AWS, GitHub, Tokens): off on a locked profile only. A Host project is offered them too: it may keep
// them (pfHostKeeps), and the save that may not sends runtime "box" with them (pfAutoBox), so the tier no longer closes them.
// syncEditorActions re-enables every field of an unlocked profile, and this is the one rule its credential pass applies after that.
function awsFieldsState(locked) {
  return { disabled: !!locked };
}

// The runtime seg has two buttons, "box" and "host", and one of them is always
// lit. A stored "box"/"host" lights its own button. A profile naming no tier
// runs on the instance default, which GET /api/profiles reports as `resolved`;
// show that, or a host-default instance would light "box" for a profile that
// really runs on the host. A new profile has no resolved tier: box.
function segFromRuntime(stored, resolved) {
  if (stored === "box" || stored === "host") return stored;
  return resolved === "host" ? "host" : "box";
}

// profileNeedsBox: whether the profile holds anything that needs a box: an AWS
// binding or connection, a token, a GitHub binding, a network allowlist or open
// egress, a readable host folder, a private copy. p is the profile as it will be
// sent. An empty list holds nothing; an object counts as held whether or not it has
// anything in it ("aws": {} and "github": {}), because the server checks only that it
// is set. The server refuses the credentials without an explicit runtime (box or host) and
// the egress without runtime: box; a readable folder or a private copy is only honoured in a box, though
// the server saves it with a blank tier when the instance default resolves to box.
function profileNeedsBox(p) {
  const x = p && typeof p === "object" ? p : {};
  const listed = (k) => Array.isArray(x[k]) && x[k].length > 0;
  const held = (k) => x[k] !== null && typeof x[k] === "object";
  return held("aws") || held("github") || x.egress_open === true ||
    listed("aws_connections") || listed("tokens") || listed("egress_allow") || listed("context_paths") ||
    (typeof x.clone_of === "string" && x.clone_of.trim() !== "");
}

// What to send as runtime: the tier the seg shows, always. Sending it
// explicitly is what keeps a profile on the tier the editor lit when the
// instance default is host — a blank would hand the tier back to that default.
// The stored value is a defensive fallback only; the seg always has a value.
// One exception: with no box layer, a profile naming no tier is lit "box" only
// because a blank resolves to box there. What that costs depends on what the
// profile holds (profile is the whole profile as it will be sent):
//  - nothing that needs a box: it stays blank. An explicit box would leave a
//    profile that could still run on this machine unable to start, and a blank
//    goes back to box once containment exists.
//  - something that needs a box (profileNeedsBox): "box" is sent. The server
//    refuses a token, a connection or a GitHub binding with no tier named, and
//    egress without box, and a readable folder or a private copy only works in a box, so naming box makes
//    the profile wait for one instead of starting on this machine without them.
// The seg still offers host.
function runtimeToSend(seg, stored, boxAvailable, profile) {
  if (!boxAvailable && !stored && seg === "box") return profileNeedsBox(profile) ? "box" : "";
  if (seg === "box" || seg === "host") return seg;
  return stored === "box" || stored === "host" ? stored : "";
}

// --- #414: a box-only item moves a Host or unset project to Box in the same save ---------------------------------
// The words for what keeps a project off Host: pfBoxReasons gives them for a stored profile (the raw AgentConfig as
// it will be sent), pfHostLock for the profile's list row (ProfileView). Both give the same words in the same fixed order; only
// pfBoxReasons says credentials, for a save that may not leave them on Host.
// Library picks have no word (#485): they never move a project to Box. Skills load on Host, the other kinds wait for a box session.
const PF_REASON_CREDENTIALS = "credentials";
const PF_REASON_FOLDERS = "folders it can read";
const PF_REASON_WEBSITES = "websites";
const PF_REASON_COPY = "a private copy";
const PF_REASON_OPTIONS = "box-only options";

// pfHostKeeps: the credentials may stay on Host in this save: the project is stored as Host, or the user picked Host and answered
// the question in this save. tier is what is about to be sent and stored is what the project names now, "" for none: a page writes the
// instance's default into the draft, so on a host-default instance the draft alone would put credentials on Host with nobody asked.
function pfHostKeeps(tier, stored, asked) {
  return tier === "host" && (stored === "host" || asked === true);
}

// pfCredsPhrase: the credentials the profile holds, as the host question names them: tokens, GitHub, AWS. "" with none. Names only.
function pfCredsPhrase(doc) {
  const x = doc && typeof doc === "object" ? doc : {};
  const names = (l) => (Array.isArray(l) ? l.filter((n) => typeof n === "string" && n !== "") : []);
  const held = (v) => v !== null && typeof v === "object" && !Array.isArray(v);
  const out = [];
  const tokens = names(x.tokens);
  if (tokens.length) out.push((tokens.length === 1 ? "token " : "tokens ") + tokens.join(", "));
  if (held(x.github)) {
    const owners = names((Array.isArray(x.github.owners) ? x.github.owners : []).map((o) => o && o.owner));
    out.push(["GitHub", owners.join(", ")].filter(Boolean).join(" "));
  }
  const conns = names(x.aws_connections);
  if (conns.length || held(x.aws)) {
    const all = held(x.aws) ? conns.concat(names([x.aws.label])) : conns;
    out.push(["AWS", all.join(", ")].filter(Boolean).join(" "));
  }
  return out.join("; ");
}

// pfBoxReasons: why the profile as it will be sent needs a box, one word per kind: credentials (an AWS binding or connection, GitHub,
// tokens), folders it can read, websites (egress_allow or egress_open), a private copy, box-only options (the lock).
// [] when it holds none. An empty list, a false switch and a blank string hold nothing; an object counts as held (profileNeedsBox).
// hostKeeps true (pfHostKeeps) takes credentials off the list: a Host project holds them.
function pfBoxReasons(doc, hostKeeps) {
  const x = doc && typeof doc === "object" ? doc : {};
  const listed = (k) => Array.isArray(x[k]) && x[k].length > 0;
  const held = (k) => x[k] !== null && typeof x[k] === "object" && !Array.isArray(x[k]);
  const out = [];
  if (hostKeeps !== true && (held("aws") || held("github") || listed("aws_connections") || listed("tokens"))) out.push(PF_REASON_CREDENTIALS);
  if (listed("context_paths")) out.push(PF_REASON_FOLDERS);
  if (listed("egress_allow") || x.egress_open === true) out.push(PF_REASON_WEBSITES);
  if (typeof x.clone_of === "string" && x.clone_of.trim() !== "") out.push(PF_REASON_COPY);
  if (x.box_only === true) out.push(PF_REASON_OPTIONS);
  return out;
}

// pfAutoBox: the draft a save is about to send, with runtime "box" when it holds something that needs one and does not name box
// already. A Host or tier-less project that is given folders, websites, a private copy or, unless hostKeeps (pfHostKeeps), credentials
// then saves in one step: the server refuses those as they are, and asking the user to switch first was a loop. moved is true only
// when the tier changes (non-box to box): a project already on box, or one that holds no such thing, gets no note. The draft is not
// mutated.
function pfAutoBox(draft, hostKeeps) {
  const doc = Object.assign({}, draft && typeof draft === "object" ? draft : {});
  if (doc.runtime === "box" || pfBoxReasons(doc, hostKeeps).length === 0) return { doc, moved: false };
  doc.runtime = "box";
  return { doc, moved: true };
}

// pfJoin: tier.js's prose join, a global in the page and its export under node.
const pfJoin = (words) => (typeof tierJoinWords === "function" ? tierJoinWords : require("./tier.js").tierJoinWords)(words);

// pfNoBoxes: this computer has no box layer (/api/meta has answered, with no box_runtime): New session then cannot start a Box
// project and has no Host card. Read from app.js's globals, so no caller has to pass it; before the answer boxes are assumed.
const pfNoBoxes = () => typeof metaLoaded !== "undefined" && metaLoaded === true && !boxRuntime;

// pfMovedLine: the one line after a save that moved the project to Box, naming the real reason ("holds credentials", else "has
// websites"), then the way back to Host. "" with no reason. Without boxes the way there is named: Host is switched off while the
// project holds anything but credentials.
function pfMovedLine(reasons) {
  const l = Array.isArray(reasons) ? reasons.filter((x) => typeof x === "string" && x !== "") : [];
  if (l.length === 0) return "";
  return "New session now opens on Box, because this project " + (l[0] === PF_REASON_CREDENTIALS ? "holds " : "has ") + pfJoin(l) + "." +
    (pfNoBoxes() ? " Boxes do not work on this computer, so it cannot start until you " +
      (l.some((x) => x !== PF_REASON_CREDENTIALS) ? "remove that and " : "") + "set it to Host." : " Host is still one click away.");
}

// pfHostLock: why New session opens on Box for the project (ProfileView), in pfBoxReasons' words and order: folders (context_paths,
// or a host drop of "context paths"), websites, a private copy, box-only options (the lock, or any other host drop: a box-only env or
// option). Never credentials: a Host project keeps them. [] when nothing keeps it off Host. It covers every case tierPreselect picks
// Box for on a profile saved as Host.
function pfHostLock(view) {
  const v = view && typeof view === "object" ? view : {};
  const listed = (k) => Array.isArray(v[k]) && v[k].length > 0;
  const drops = Array.isArray(v.host_drops) ? v.host_drops.filter((x) => typeof x === "string" && x !== "") : [];
  const out = [];
  if (listed("context_paths") || drops.includes("context paths")) out.push(PF_REASON_FOLDERS);
  if (listed("egress_allow") || v.egress_open === true) out.push(PF_REASON_WEBSITES);
  if (typeof v.clone_of === "string" && v.clone_of.trim() !== "") out.push(PF_REASON_COPY);
  if (v.box_only === true || drops.some((x) => x !== "context paths")) out.push(PF_REASON_OPTIONS);
  return out;
}

// pfHostLockLine: the line under the Host card's tier ("" with no reason).
function pfHostLockLine(reasons) {
  const l = Array.isArray(reasons) ? reasons.filter((x) => typeof x === "string" && x !== "") : [];
  if (l.length === 0) return "";
  return "Box, because this project has " + pfJoin(l) + "." + (pfNoBoxes() ? "" : " Host is one click away in New session.");
}

// The readable-host-paths field (context_paths): one absolute path per line.
// contextPathsFromText is what readForm sends: trimmed, blanks dropped, order
// kept. The server does the real validation, so nothing is judged here.
function contextPathsFromText(text) {
  return String(text || "").split("\n").map((s) => s.trim()).filter(Boolean);
}

// contextPathsToText fills the textarea; a profile with no paths gives "".
function contextPathsToText(list) {
  return Array.isArray(list) ? list.join("\n") : "";
}

// contextWarningsText: the save response's warnings as the lines shown under the
// field, minus the clone_share ones. A clean PUT is a 204, which api() returns as
// null, so a missing body or missing list gives "" rather than throwing.
function contextWarningsText(body) {
  if (!body || !Array.isArray(body.warnings)) return "";
  // clone_share lines belong to the private-copy block (workmode.js).
  return body.warnings.filter((line) => !/^clone_share /.test(line)).join("\n");
}

// replyableToSend: whether a save writes replyable:true. A visible row is the
// checkbox's word. A hidden row (replies off, or a non-claude bin) has no
// checkbox to read, so it keeps the stored value: otherwise a save made while
// the row is hidden silently drops a default the user set. Harmless for a
// non-claude bin, since the server ignores replyable there.
function replyableToSend(rowVisible, checked, stored) {
  return rowVisible ? !!checked : !!stored;
}

// The GH block (N1). The permission list and the defaults mirror
// config.githubPermissionKeys / DefaultGitHubPermissions. Every key may be read;
// only GH_WRITABLE (config.githubWritableKeys) may be write, and the server
// refuses any other value, so the form never sends write for the rest.
const GH_PERMS = ["actions", "checks", "contents", "pull_requests", "issues", "metadata", "statuses"];
const GH_DEFAULT_PERMS = ["actions", "checks", "contents", "pull_requests", "issues", "metadata"];
const GH_WRITABLE = ["contents", "pull_requests", "issues"];

// ghPermLevels: each permission's level for a stored binding, "off" | "read" |
// "write". No stored permissions means the six defaults, all read, exactly as
// the server reads it.
function ghPermLevels(binding) {
  const stored = binding && binding.permissions;
  if (stored && Object.keys(stored).length) {
    return Object.fromEntries(GH_PERMS.map((k) => [k, !(k in stored) ? "off" : stored[k] === "write" && GH_WRITABLE.includes(k) ? "write" : "read"]));
  }
  return Object.fromEntries(GH_PERMS.map((k) => [k, GH_DEFAULT_PERMS.includes(k) ? "read" : "off"]));
}

// ghBindingFromForm: the editor's GH block as the object the server stores, or
// undefined when no owner row has anything in it (an empty block means "no
// binding", not an invalid one). fields = { owners: [{owner, app | token, repos}],
// permissions: {key: "off"|"read"|"write"} } with repos the textarea's raw text.
// A row that is only half filled is kept, so the server's validation names what
// is missing. A permission set equal to the six reads is left out, so a default
// binding keeps the same stored shape (and the same box key) however the boxes
// were clicked. app_permissions, what only apps may read, are not in the form's
// boxes: they go through as they are, and an empty set (the server refuses one)
// is left out.
function ghBindingFromForm(fields) {
  const rows = ((fields && fields.owners) || []).map((r) => {
    const owner = String(r.owner || "").trim();
    const token = String(r.token || "").trim();
    const repos = String(r.repos || "").split(/[\s,]+/).filter(Boolean);
    // An owner uses an App or a personal access token entry, never both: a
    // token row carries no app key at all.
    return token ? { owner, token, repos } : { owner, app: String(r.app || "").trim(), repos };
  }).filter((r) => r.owner || r.repos.length);
  if (!rows.length) return undefined;
  const out = { owners: rows };
  const perms = (fields && fields.permissions) || {};
  const on = GH_PERMS.filter((k) => perms[k] === "read" || perms[k] === "write");
  // write survives only on a writable key; anywhere else it is sent as read.
  const level = (k) => (perms[k] === "write" && GH_WRITABLE.includes(k) ? "write" : "read");
  const isDefault = on.length === GH_DEFAULT_PERMS.length && GH_DEFAULT_PERMS.every((k) => on.includes(k) && level(k) === "read");
  if (!isDefault) out.permissions = Object.fromEntries(on.map((k) => [k, level(k)]));
  // The editor has no field for the binding's extra egress hosts; carry them.
  if (fields && Array.isArray(fields.egress_allow) && fields.egress_allow.length) out.egress_allow = fields.egress_allow.slice();
  const also = fields && fields.app_permissions;
  if (also && typeof also === "object" && Object.keys(also).length) out.app_permissions = Object.assign({}, also);
  return out;
}

// ghFormError: the sentence that refuses a save, or "". An empty permission set
// is not "the defaults" to the server (it refuses it too), and sending nothing
// would read as the defaults, so a binding with no box ticked is stopped here.
function ghFormError(fields) {
  const b = ghBindingFromForm(fields);
  if (b && b.permissions && Object.keys(b.permissions).length === 0) {
    return "GitHub: tick at least one permission, or the agent gets none.";
  }
  return "";
}

// ghWriteWarning: the one line shown under the permissions while any writable
// key is set to write, or "". inPlace = the profile works in the user's own
// folder (not a private copy): the agent can still push branches and write
// through the API, but the profile has no private copy, so the wording differs.
function ghWriteWarning(levels, inPlace) {
  const l = levels || {};
  if (!GH_WRITABLE.some((k) => l[k] === "write")) return "";
  if (inPlace) {
    return "Write: this project works in your folder, but the agent can still push branches, change files and open PRs and issues on these repositories for the session's lifetime; tokens expire in 1 hour.";
  }
  return "Write: the agent can push and open PRs on these repositories for the session's lifetime; tokens expire in 1 hour.";
}

// ghRouteOf: the stored binding's route, mirroring Go's PushRoute / HasPAT.
// pat = some owner uses a personal access token. write = a PAT owner, or the
// effective permissions (stored, else the defaults) have contents: write.
function ghRouteOf(binding) {
  const owners = (binding && binding.owners) || [];
  const pat = owners.some((o) => o && typeof o.token === "string" && o.token !== "");
  return { write: pat || ghPermLevels(binding).contents === "write", pat };
}

// The Tokens block (N3). entries are /api/meta's static_tokens (names and
// shape only; the value and where it is read from never reach the browser).

// ghUsableTokens: the Tokens entries a GitHub owner row can use, in input order:
// provider "github", or a host of github.com / api.github.com for an entry that
// predates providers. A Sentry or Datadog token never reaches the owner picker.
function ghUsableTokens(entries) {
  return (entries || []).filter((e) => e && (e.provider === "github" || (e.hosts || []).some((h) => h && (h.host === "github.com" || h.host === "api.github.com"))));
}

// stGroups: the picker's groups, by provider. Providers sorted, an entry with
// none under "other" last, names sorted inside each.
function stGroups(entries) {
  const by = new Map();
  for (const e of entries || []) {
    const key = (e && e.provider) || "other";
    if (!by.has(key)) by.set(key, []);
    by.get(key).push(e);
  }
  const keys = [...by.keys()].filter((k) => k !== "other").sort();
  if (by.has("other")) keys.push("other");
  return keys.map((provider) => ({
    provider,
    entries: by.get(provider).slice().sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0)),
  }));
}

// stEntryLine: what an entry fills and where it may go, on one line:
// "env A, B · config K1 · hosts h1, h2:8443 (private)". The port is shown only
// when it is not 443. A part with nothing in it is left out.
function stEntryLine(e) {
  const x = e || {};
  const parts = [];
  if ((x.env || []).length) parts.push("env " + x.env.join(", "));
  if ((x.config_env_keys || []).length) parts.push("config " + x.config_env_keys.join(", "));
  if ((x.hosts || []).length) {
    parts.push("hosts " + x.hosts.map((h) => h.host + (h.port && h.port !== 443 ? ":" + h.port : "") + (h.private ? " (private)" : "")).join(", "));
  }
  return parts.join(" · ");
}

// stTokensToSend: the ticked entry names as the profile's tokens field, sorted
// and without repeats, or undefined when none is ticked (no tokens = no field).
function stTokensToSend(checked) {
  const names = [...new Set((checked || []).map((n) => String(n)).filter(Boolean))].sort();
  return names.length ? names : undefined;
}

// The AWS connections block (#155). meta is /api/meta's aws_connections (names,
// account and shape only; the source profile and the roles never reach the
// browser).

// awscPickerRows: one row per defined connection, production first and then by
// name, followed by one `missing` row for each ticked name the instance no
// longer defines (so a save never drops a stored name silently; the server
// refuses it by name instead).
function awscPickerRows(meta, ticked) {
  const byName = (a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0);
  const defined = (meta || []).map((e) => ({
    name: e.name, label: e.label || "", prod: !!e.prod, write: !!e.write_capable, account: e.account_id || "", missing: false,
  })).sort((a, b) => (a.prod === b.prod ? byName(a, b) : a.prod ? -1 : 1));
  const have = new Set(defined.map((r) => r.name));
  const gone = [...new Set((ticked || []).filter((n) => !have.has(n)))].sort().map((name) => (
    { name, label: "", prod: false, write: false, account: "", missing: true }));
  return defined.concat(gone);
}

// awscExclusiveState: a profile binds AWS inline or by connections, never both.
// Ticked connections close the inline block; a filled inline role closes the
// picker; the note names whichever one is closed. If both are somehow set (a
// stored profile the server would refuse), the connections win the display and
// the picker stays open, so unticking is the way out.
function awscExclusiveState(tickedCount, inlineRole) {
  if ((tickedCount || 0) > 0) {
    return { pickerDisabled: false, inlineDisabled: true, note: "Using AWS connections — the inline binding is off" };
  }
  if (String(inlineRole || "").trim()) {
    return { pickerDisabled: true, inlineDisabled: false, note: "Convert or remove the inline binding to use connections" };
  }
  return { pickerDisabled: false, inlineDisabled: false, note: "" };
}

// awscToSend: the ticked connection names as the profile's aws_connections
// field, sorted and without repeats, or undefined when none is ticked (the key
// is then left out, so a legacy profile's JSON is unchanged).
function awscToSend(checked) {
  const names = [...new Set((checked || []).map((n) => String(n)).filter(Boolean))].sort();
  return names.length ? names : undefined;
}

// --- The inline AWS binding (legacy) -------------------------------------
// The form no longer edits it: a profile that still carries one shows a summary
// with "Convert to a connection" and "Remove", and runs unchanged until then.

// inlineAWSSummary: "<source profile> → <role name> (<region>)", for the
// read-only line. A part the binding lacks is left out rather than printed.
function inlineAWSSummary(aws) {
  const a = aws || {};
  const arn = String(a.role_arn || "");
  const role = arn.slice(arn.lastIndexOf("/") + 1);
  const src = String(a.source_profile || "");
  const region = String(a.region || "");
  const head = src && role ? src + " → " + role : src || role;
  return region ? (head ? head + " (" + region + ")" : region) : head;
}

// awsInlineToSend: what a save sends as the profile's `aws`. The binding as it
// was loaded (a copy), unchanged; null once Remove was pressed, or when there
// never was one (the caller then leaves the key out).
function awsInlineToSend(loaded, removed) {
  if (removed || !loaded || typeof loaded !== "object") return null;
  return JSON.parse(JSON.stringify(loaded));
}

// convertConnName: the name the server will give the new connection, which is
// the profile's name as a slug (internal/web/profiles_api.go convertSlug). The
// server falls back to "<slug>-aws" when that is taken; the confirm names the
// first choice and the result line names the real one.
function convertConnName(profile) {
  let out = String(profile || "").toLowerCase().replace(/[^a-z0-9-]/g, "-").replace(/^-+/, "");
  if (out.length > 63) out = out.slice(0, 63);
  return out || "aws";
}

// convertAWSConfirm: the sentence the confirm shows before converting.
function convertAWSConfirm(profile) {
  const n = convertConnName(profile);
  return "This creates a connection named " + n + " and points the project at it. The next session gets a new box, and AWS_PROFILE becomes " + n + ".";
}

// convertAWSErrText: the wording for the two refusals that are specific to a
// convert. "" means the generic AWS-screen wording applies (awsErrText).
function convertAWSErrText(e) {
  if (!e) return "";
  if (e.code === "profile_changed") return "This project changed while converting; reload and try again";
  if (e.code === "no_broker") return "AWS connections need the boxed runtime";
  return "";
}

// ticksAfterRefresh: the checkbox ticks that survive a live refresh of a picker
// (the lists changed in Credentials while the form is open). A tick goes only
// when its entry WAS defined in oldNames and is not in newNames. A tick on a
// name that was never defined (a stored profile pointing at a removed entry)
// stays, so its "(not defined)" row survives and the server names it on save.
function ticksAfterRefresh(ticked, oldNames, newNames) {
  const was = new Set(oldNames || []);
  const now = new Set(newNames || []);
  return (ticked || []).filter((n) => !(was.has(n) && !now.has(n)));
}

// autoReturnToSend: the auto-return switch's part of a save. The field is the
// off switch (omitted means on), so a ticked box sends nothing. Only a private
// copy may carry it (the server refuses it without clone_of): wmFieldsToSend
// calls this for copy mode alone.
function autoReturnToSend(checked) {
  return checked ? {} : { clone_no_auto_return: true };
}

// mergeHomeToSend: the merge switch's part of a save (#370). autoReturn is the auto-return box as the form holds it: the
// server refuses clone_merge_home beside clone_no_auto_return, so with auto-return off nothing is sent. acked: the user
// confirmed the warning for this save (ack_merge_home rides with it); an unticked switch sends neither key. Only a
// private copy may carry it: wmFieldsToSend calls this for copy mode alone.
function mergeHomeToSend(autoReturn, checked, acked) {
  if (!autoReturn || !checked) return {};
  return acked ? { clone_merge_home: true, ack_merge_home: true } : { clone_merge_home: true };
}

// egressAllowFromText: the Network textarea as a host list. Split on newlines
// and commas, trim, drop blanks and repeats (first order kept). Anything else is
// sent as typed: the server's validator refuses a bad host with its own message.
function egressAllowFromText(text) {
  const out = [];
  for (const s of String(text || "").split(/[\r\n,]+/)) {
    const h = s.trim();
    if (h && !out.includes(h)) out.push(h);
  }
  return out;
}
function egressAllowToText(list) { return (list || []).join("\n"); }
// egressToSend: the egress keys of a save body. Only a visible Network block
// sends them; it is shown on either tier, and a save that holds one is sent as
// Box (pfAutoBox, #414 D2), since the server refuses both on the host tier.
// Each key only when set, so a profile without them stays as it was.
function egressToSend(visible, text, open) {
  const out = {};
  if (!visible) return out;
  const allow = egressAllowFromText(text);
  if (allow.length) out.egress_allow = allow;
  if (open) out.egress_open = true;
  return out;
}

// withRev: the body of a save of a stored profile. The revision is the one the
// form was opened at (the server adds it to every profile it returns), and the
// server refuses the save when the profile is no longer at it. Without a loaded
// revision (a draft, or nothing loaded) the body carries no rev key at all, so
// the server's own answer to a missing one stands. Never mutates p.
function withRev(p, loaded) {
  const out = Object.assign({}, p);
  if (loaded && typeof loaded.rev === "string" && loaded.rev) out.rev = loaded.rev;
  return out;
}

// withSavedRev: p with the revision a save answered with (PUT and POST return the
// revision of what they stored). The page then holds the right one even when
// its re-read of the profile fails; without it the old revision stays and the
// next Save would be refused for the user's own save. An answer with no usable
// revision leaves p as it is. Never mutates p.
function withSavedRev(p, saved) {
  const out = Object.assign({}, p);
  if (saved && typeof saved.rev === "string" && saved.rev) out.rev = saved.rev;
  return out;
}

// deletePath: the URL of a profile's delete. The revision the page opened the profile
// at rides in the query (a DELETE has no body to rely on) and only when `loaded` is
// that profile; the server refuses the delete when the profile is no longer at it,
// and answers a delete with none (a page from before this existed).
function deletePath(name, loaded) {
  const base = "/api/profiles/" + encodeURIComponent(name);
  if (loaded && loaded.name === name && typeof loaded.rev === "string" && loaded.rev) return base + "?rev=" + encodeURIComponent(loaded.rev);
  return base;
}

// schemaPin holds the profile schema a page loaded with: the server's fingerprint
// of the profile fields it knows, which it appends to this very script as
// PROFILE_SCHEMA_BAKED (app.js pins it), so the form's code and the schema come
// out of one response of one build. The first usable value pinned wins and nothing
// moves it afterwards, so a page loaded before an update keeps the old value for
// as long as it is open, and the server, which now holds the new one, refuses its
// saves (a form that predates a field would otherwise drop that field). One pin
// per page.
function schemaPin() {
  let pinned = "";
  return {
    pin(v) {
      if (!pinned && typeof v === "string" && v) pinned = v;
      return pinned;
    },
    get() { return pinned; },
  };
}

// withSchema: a save body plus the schema the page pinned, for POST and PUT
// alike. With nothing pinned the body carries no schema key at all, so the
// server's own answer to a missing one stands. Never mutates body.
function withSchema(body, schema) {
  const out = Object.assign({}, body);
  if (typeof schema === "string" && schema) out.schema = schema;
  return out;
}

// staleSave: what to show when a save is refused because the profile changed
// after the form was opened (409 profile_changed), or null for any other
// failure. Only that one refusal gets a banner with Load latest: the others
// (a taken name, a hand-edited profiles file, a missing revision, a page from
// before an update) are not cured by reloading the profile, so they keep the
// ordinary failure line.
function staleSave(err) {
  if (!err || err.status !== 409 || err.code !== "profile_changed") return null;
  // A profile deleted meanwhile has no saved version to load: Load latest opens
  // a blank draft. The server marks that case (body.gone), so the text names
  // what each button really does.
  const gone = !!err.body && err.body.gone === true;
  const what = gone
    ? "Duplicate saves them as a new project, Load latest clears the form."
    : "Load latest replaces them with the saved version.";
  // The server's messages are Go error strings, which start lowercase; on the
  // banner the message opens a sentence.
  const msg = String(err.message);
  return {
    message: msg.charAt(0).toUpperCase() + msg.slice(1) + ". Your edits are still here; " + what,
    button: "Load latest",
  };
}

// profileSourceLabel: where a read-only profile came from, in the words the list
// shows: a code seed ("built-in") or an agents entry of config.json. A profile
// saved from the UI ("runtime", the one you can edit) needs no label, and a source
// this build does not know is not guessed at.
function profileSourceLabel(source) {
  if (source === "builtin") return "built-in";
  if (source === "config") return "config.json";
  return "";
}

// profileListLabels: what the Profiles list prints for a profile (#121): the
// badge, for read-only profiles only.
function profileListLabels(p) {
  return { badge: p.editable ? "" : profileSourceLabel(p.source) };
}

// --- GitHub App repository picker (profile page, "Choose from GitHub") --------------------------------------------------

// ghTypedRepos: the names typed in the Repos field, split as pfcRepos and ghBindingFromForm split them.
const ghTypedRepos = (typed) => String(typed || "").split(/[\s,]+/).filter(Boolean);

// ghRepoChoices: the App's repositories as rows (on: the field already names it, whatever the case), and the typed names the App
// does not list (extra, typed order): they stay in the field, the picker never takes a typed name away.
function ghRepoChoices(typed, listed) {
  const names = ghTypedRepos(typed);
  const have = new Set(names.map((n) => n.toLowerCase()));
  const lower = new Set((listed || []).map((n) => String(n).toLowerCase()));
  return {
    rows: (listed || []).map((name) => ({ name, on: have.has(String(name).toLowerCase()) })),
    extra: names.filter((n) => !lower.has(n.toLowerCase())),
  };
}

// ghReposToggle: the Repos field after `name` is ticked (added once, at the end) or unticked (taken out whatever its case), the
// other names in their typed order, joined as the field is written.
function ghReposToggle(typed, name, on) {
  const names = ghTypedRepos(typed);
  const at = names.findIndex((n) => n.toLowerCase() === String(name).toLowerCase());
  if (on) {
    if (at < 0) names.push(name);
  } else {
    return names.filter((n) => n.toLowerCase() !== String(name).toLowerCase()).join(", ");
  }
  return names.join(", ");
}

// ghReposShown: the names that contain the filter (any case), the first `limit` of them, and how many matched in all.
function ghReposShown(names, filter, limit) {
  const f = String(filter || "").trim().toLowerCase();
  const hit = (names || []).filter((n) => f === "" || String(n).toLowerCase().includes(f));
  return { list: hit.slice(0, limit), matched: hit.length };
}

// ghInstallURLOK: an install link is drawn as a link only in the one shape GitHub's App install page has (the server checks
// the same, ghapp.ValidInstallURL): https, github.com, /apps/<slug>/installations/new, nothing after.
const GH_INSTALL_URL = /^https:\/\/github\.com\/apps\/[a-z0-9][a-z0-9-]{0,99}\/installations\/new$/;
function ghInstallURLOK(u) {
  return typeof u === "string" && GH_INSTALL_URL.test(u);
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { autoReturnToSend, mergeHomeToSend, saveTarget, duplicateDraft, ticksAfterRefresh, awscPickerRows, awscExclusiveState, awscToSend, stGroups, stEntryLine, stTokensToSend, editorState, saveLabel, duplicateName, containmentConfirm, deleteProfileAsk, pfHostKeeps, pfCredsPhrase, segValue, setSegValue, awsFieldsState, segFromRuntime, profileNeedsBox, runtimeToSend, pfBoxReasons, pfAutoBox, pfMovedLine, pfHostLock, pfHostLockLine, contextPathsFromText, contextPathsToText, contextWarningsText, replyableToSend, GH_PERMS, GH_DEFAULT_PERMS, GH_WRITABLE, ghRepoChoices, ghReposToggle, ghReposShown, ghInstallURLOK, ghPermLevels, ghBindingFromForm, ghFormError, ghWriteWarning, ghRouteOf, ghUsableTokens, inlineAWSSummary, awsInlineToSend, convertConnName, convertAWSConfirm, convertAWSErrText, egressAllowFromText, egressAllowToText, egressToSend, withRev, withSavedRev, deletePath, withSchema, schemaPin, staleSave, profileSourceLabel, profileListLabels };
}
