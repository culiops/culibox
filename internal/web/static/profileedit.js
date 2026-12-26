"use strict";

// The profile page's edit model (spec 5.5, 5.6): what one block's Save writes
// into the loaded profile, which block a refused save belongs to, when a second
// edit or a leave needs a question, what the switch to host removes, and what a
// failed save means. Pure: no DOM, no fetch, no page state, so the page script
// (profilepage.js) only has to draw it and every rule here is tested on its own.
// Every top-level name is pfv/PFE_/pfe prefixed: the page scripts share one
// scope. Classic script: the form helpers (runtimeToSend, wmFieldsToSend, ...)
// are browser globals; under node they are required.
//
// pfvMergeBlock(doc, blockId, values) is the one place a block's controls become
// stored keys. `values` is what the block's controls hold. A key the values do
// not name keeps its stored value, which is also how a control the user cannot
// see or use is left alone (spec 9: a hidden value is preserved); a key they name
// with an empty value (undefined, null, "", false, [] or {}) is removed. Per block:
//
//   runs       { tier: "box"|"host", boxAvailable, boxOnly }
//                runtime, through runtimeToSend (always explicit). It reads the whole profile, so
//                it is merged after every other block's keys are in. box_only is written only when
//                the values name boxOnly (false removes the key); without it box_only stays as stored.
//   workspace  { mode: "folder"|"copy", folder, copyDir, shareText, autoReturn, mergeHome, mergeAck }
//                default_cwd, clone_of, clone_share, clone_no_auto_return, clone_merge_home
//                (and, for one save only, ack_merge_home), through wmFieldsToSend; they are
//                replaced as a unit, and no mode writes nothing.
//                In copy mode a shareText, autoReturn or mergeHome that is omitted (or undefined)
//                keeps the stored share list, auto-return opt-out and merge switch; folder mode
//                drops them all
//   agent      { bin, account, options: { model, effort, effortLevel }, dropOptions: [key] }
//                dropOptions: options removed whatever their value, the ones the new command does not take
//                (the caller knows the option definitions; the server refuses such an option)
//   cloud      { aws_connections: [name], tokens: [name], github: binding|null, aws: null }
//                github is ghBindingFromForm's answer; its egress_allow is carried when
//                not stated; the legacy aws is never edited, only removed (aws: null).
//                The merge sends the binding as given: the caller refuses a bad permission
//                set first (pfvGithubError), because repairing it here would turn "none
//                ticked" into the six read defaults
//   reachable  { context_paths: [path], egress_allow: [domain] }
//   network    { egress_open: bool }
//   advanced   { base, args: [string], envRows: [row], options: { <other keys> },
//                replies: { usable, checked }, imports: { usable, checked } }
//                replies and imports keep the stored value while the row is not usable
//
// runtime belongs to runs alone, but the page (pfvSaveBlock) also merges runs, with the tier it
// shows, into every save that does not carry the Folder block (its tier): the server wants an explicit box
// for credentials, egress and readable folders, and a profile with no runtime reads as the
// instance default (spec 9 rule 1).
//
// An option is written only when the values name it, and only by the block that
// owns it: the Agent block owns model and effort, Advanced owns every other key,
// so an option the config no longer defines survives an Agent save untouched.

function pfeDep(name, file) {
  return typeof globalThis[name] === "function" ? globalThis[name] : require(file)[name];
}

// GH_WRITABLE is a top-level const of profileform.js: a classic script's const is in
// the page's shared scope but not on globalThis, so it is read by name when the page
// has it and required under node.
const pfeGhWritable = () => (typeof GH_WRITABLE !== "undefined" ? GH_WRITABLE : require("./profileform.js").GH_WRITABLE);

// The options the Agent block owns, by key: the read view leaves them out of
// Advanced (PFV_AGENT_OPTIONS). The server offers model and effort unset (config.unsetOfferKeys); Permission mode is offered
// when the profile sets it or holds the older bypass bool the enum owns, and the critical-rm option when the profile sets it.
const PFE_AGENT_OPTIONS = ["model", "effort", "effortLevel", "permission_mode", "skip_critical_rm_prompt"];

// The keys the Workspace block replaces as a unit.
const PFE_WORKSPACE_KEYS = ["default_cwd", "clone_of", "clone_share", "clone_no_auto_return", "clone_merge_home", "ack_merge_home"];

// What a box gives that the host tier cannot hold: the server refuses each of
// these on host (config/aws.go, awsconn.go, clone.go, the egress checks). `library` is not one (#485): the list never changes with
// the tier, skills load on Host and the other kinds wait for a box session.
const PFE_BOX_ONLY = ["aws_connections", "aws", "github", "tokens", "context_paths", "egress_allow", "egress_open"];

// The first key of each path the server's save refusals name (config.FieldError),
// and the block of the project page that edits it (spec §8: Folder, Access, Claude login, More settings). `options.<key>` and
// `name` are handled apart. A private copy's own folder (default_cwd) is its copy location, which More settings edits: the page
// sends that refusal there (profilepage.js pfvShowError).
const PFE_FIELD_BLOCK = new Map([
  ["runtime", "folder"], ["default_cwd", "folder"], ["clone_of", "folder"],
  ["aws", "access"], ["aws_connections", "access"], ["github", "access"], ["tokens", "access"],
  ["context_paths", "access"], ["egress_allow", "access"], ["egress_open", "access"],
  ["library", "library"],
  ["account", "login"],
  ["box_only", "more"], ["bin", "more"], ["clone_share", "more"], ["clone_no_auto_return", "more"], ["clone_merge_home", "more"],
  ["base", "more"], ["args", "more"], ["env", "more"], ["secrets", "more"], ["replyable", "more"], ["imports_off", "more"],
]);

// What the host switch and its refusal call each box-only setting: the read view's
// words, keyed by the profile field the server names.
const PFE_HOST_KIND = new Map([
  ["aws", "Old-style AWS"], ["aws_connections", "AWS connections"], ["github", "GitHub"], ["tokens", "Tokens"],
  ["context_paths", "Folders it can read"], ["egress_allow", "Websites"], ["egress_open", "Websites"],
  ["box_only", "Never run on Host"],
]);

const PFE_STALE_TEXT = "This project changed elsewhere";
const PFE_GONE_TEXT = "This project was deleted elsewhere";
const PFE_SAVE_FAILED = "Could not save this project.";
// Draft (#414): the way out of a private copy is More settings' "How it works on the folder" now (it was the Workspace block).
const PFE_HOST_REFUSAL = "A private copy needs a box. In More settings, choose 'Work in this folder' first.";
// ghFormError's sentence for a binding with no permission ticked (profileform.js; a test pins them equal).
const PFE_NO_PERMISSION = "GitHub: tick at least one permission, or the agent gets none.";

// The refusals the server words in config keys, and what the page says instead.
// A class is recognised by the field the server names and by its sentence, both:
// the same words under another field are not the class. The server's sentences
// are in internal/config (aws.go, awsconn.go, github.go, statictoken.go, clone.go,
// contextpaths.go), internal/box/contextpaths.go and internal/web/profiles.go.
const PFE_FOLDER_GONE = "This folder no longer exists. Remove it or pick another."; // the approved mockup's (err2)
const PFE_CREDENTIAL_MISSING = "Not found in Credentials. Remove it or create it.";
const PFE_RELATIVE_PATH = "Use a full path that starts with /";
// A name the connection, token or GitHub App lists do not define (config.UndefinedRefError).
const PFE_CREDENTIAL_FIELD = /^(?:aws_connections\[\d+\]|tokens\[\d+\]|github\.owners\[\d+\]\.(?:app|token))$/;
const PFE_UNDEFINED = /\bis not defined in (?:aws_connections|static_tokens|github_apps)\s*$/;
// absClean (clone_of, default_cwd, context_paths) and the box's own check say it alike.
const PFE_PATH_FIELDS = new Set(["context_paths", "clone_of", "default_cwd"]);
const PFE_RELATIVE = /\bmust be an absolute path\b/;
// box.CheckContextPathID: some component of the path is not there.
const PFE_FOLDER_FIELD = /^context_paths\[\d+\]$/;
const PFE_NOT_THERE = /\bdoes not exist\s*$/;
// A website (egress_allow entry) the host check refuses (hostmatch.ValidPattern, run by validateEgressPolicy): an IP literal, an upper-case
// or dotted-off name, a wildcard that is not *.host.
const PFE_BAD_DOMAIN = "Not a valid website. Use a lowercase name like api.example.com or *.example.com; IP addresses are not accepted.";
const PFE_DOMAIN_FIELD = /^egress_allow\[\d+\]$/;
const PFE_NOT_A_HOST = /\bnormalised\b/;
// A box-only setting on the host tier: "requires/require/needs/need runtime: box",
// ErrContextNeedsBox's `needs runtime "box"`, and the clone refusal.
const PFE_NEEDS_BOX = /\b(?:requires?|needs?) runtime[:\s]+"?box\b|\bruns only in a box\b/;
// The lock beside runtime host (config.go: `box_only cannot be combined with runtime "host"; remove one`). The page's own
// sentence for it is profilepage.js's PFV_BOX_ONLY_HOST; profileedit.js loads first and the node tests load it alone, so the
// words are repeated here (profilepage.test.js pins them equal).
const PFE_BOX_ONLY_HOST = "Never run on Host is on, so this project cannot run on Host. Turn it off under More settings first.";
const PFE_BOX_ONLY_REFUSAL = /\bcannot be combined with runtime\b/;
// The `profile "<name>": ` some wrappers put in front (the name is %q-quoted, so a quote in it is escaped).
const PFE_PROFILE_PREFIX = /^profile "(?:[^"\\]|\\.)*": /;

// --- small helpers -------------------------------------------------------------------

const pfeHas = (obj, key) => Object.prototype.hasOwnProperty.call(obj, key);
const pfeTrim = (s) => (typeof s === "string" ? s.trim() : "");
// A profile as the API sends it is plain JSON, so a JSON round trip is a deep copy.
const pfeClone = (doc) => JSON.parse(JSON.stringify(doc && typeof doc === "object" ? doc : {}));
const pfeNames = (v) => (Array.isArray(v) ? v.filter((x) => typeof x === "string" && x !== "") : []);
// One entry per item, trimmed, blanks dropped, order kept.
const pfeLines = (v) => (Array.isArray(v) ? v.map(pfeTrim).filter(Boolean) : []);

// pfeWords: permission keys as words, "contents, pull requests and issues".
function pfeWords(keys) {
  const w = keys.map((k) => k.replace(/_/g, " "));
  return w.length < 2 ? w.join("") : w.slice(0, -1).join(", ") + " and " + w[w.length - 1];
}

// pfeEmpty: a value that means "this key is not set". false counts, because every
// boolean profile key (replyable, imports_off, egress_open) is stored only when true.
function pfeEmpty(v) {
  if (v === undefined || v === null || v === "" || v === false) return true;
  if (Array.isArray(v)) return v.length === 0;
  return typeof v === "object" && Object.keys(v).length === 0;
}

// pfeSet: write v under key, or remove the key when v is empty.
function pfeSet(out, key, v) {
  if (pfeEmpty(v)) delete out[key];
  else out[key] = v;
}

// pfeOptions: write the options `owns` says belong to the calling block. An
// option that is named is set, or removed when it is empty; a bool keeps a
// false (the server offers a profile's stored bool at spawn, an absent one not,
// config.OfferedBy), so false is a value here, not "unset". A key the values do
// not name is left as it is, and so is every key the block does not own.
function pfeOptions(out, incoming, owns) {
  if (!incoming || typeof incoming !== "object") return;
  const next = out.options && typeof out.options === "object" && !Array.isArray(out.options) ? out.options : {};
  for (const key of Object.keys(incoming)) {
    if (!owns(key)) continue;
    const v = incoming[key];
    if (v === undefined || v === null || (typeof v === "string" && v.trim() === "")) delete next[key];
    else next[key] = typeof v === "string" ? v.trim() : v;
  }
  if (Object.keys(next).length) out.options = next;
  else delete out.options;
}

// --- the merge -----------------------------------------------------------------------

// What each block writes (see the table at the top). out is the fresh copy being
// built, v the block's values, doc the profile as loaded (the stored values the
// preserving rules read).
const PFE_MERGE = {
  runs(out, v, doc) {
    // out is the profile as it will be sent: with no box layer the tier depends on what it holds, so this merge has to run
    // after every other block's (pfvSaveBlock does).
    pfeSet(out, "runtime", pfeDep("runtimeToSend", "./profileform.js")(v.tier, doc.runtime, v.boxAvailable !== false, out));
    if (pfeHas(v, "boxOnly")) pfeSet(out, "box_only", v.boxOnly === true);
  },

  workspace(out, v, doc) {
    // Never guess between a folder and a copy: a wrong guess drops clone_of or invents it.
    if (v.mode !== "copy" && v.mode !== "folder") return;
    // wmFieldsToSend reads a missing autoReturn as "on" and a missing shareText as "none",
    // which would drop a stored opt-out or share list the values never mentioned.
    const given = Object.assign({}, v);
    if (v.mode === "copy") {
      if (given.shareText === undefined) given.shareText = pfeLines(doc.clone_share).join("\n");
      if (given.autoReturn === undefined) given.autoReturn = doc.clone_no_auto_return !== true;
      if (given.mergeHome === undefined) given.mergeHome = doc.clone_merge_home === true;
    }
    for (const k of PFE_WORKSPACE_KEYS) delete out[k];
    Object.assign(out, pfeDep("wmFieldsToSend", "./workmode.js")(v.mode, given));
  },

  agent(out, v) {
    if (pfeHas(v, "bin")) pfeSet(out, "bin", pfeTrim(v.bin));
    // The default login is stored as no account at all (accounts.js ACCT_DEFAULT).
    if (pfeHas(v, "account")) {
      const a = pfeTrim(v.account);
      pfeSet(out, "account", a === "default" ? "" : a);
    }
    // legacyKey: the older bypass bool the Permission mode control now owns (pfvAgentMerge names it only while that control is
    // offered): picking a mode writes it false, so the key stays set and the enum stays on offer.
    const legacy = typeof v.legacyKey === "string" ? v.legacyKey : "";
    pfeOptions(out, v.options, (k) => PFE_AGENT_OPTIONS.includes(k) || (legacy !== "" && k === legacy));
    if (Array.isArray(v.dropOptions) && out.options && typeof out.options === "object" && !Array.isArray(out.options)) {
      for (const k of v.dropOptions) delete out.options[k];
      if (!Object.keys(out.options).length) delete out.options;
    }
  },

  cloud(out, v, doc) {
    if (pfeHas(v, "aws_connections")) pfeSet(out, "aws_connections", pfeDep("awscToSend", "./profileform.js")(pfeNames(v.aws_connections)));
    if (pfeHas(v, "tokens")) pfeSet(out, "tokens", pfeDep("stTokensToSend", "./profileform.js")(pfeNames(v.tokens)));
    if (pfeHas(v, "github")) {
      if (!v.github || typeof v.github !== "object") {
        delete out.github;
      } else {
        const binding = pfeClone(v.github);
        // The editor has no field for the binding's extra hosts; they go back as loaded.
        const carried = doc.github && doc.github.egress_allow;
        if (binding.egress_allow === undefined && Array.isArray(carried) && carried.length) binding.egress_allow = carried.slice();
        // What apps may also read goes back as loaded too, unless the form takes it away (null).
        const also = doc.github && doc.github.app_permissions;
        if (binding.app_permissions === undefined && also && typeof also === "object") binding.app_permissions = pfeClone(also);
        if (binding.app_permissions === null) delete binding.app_permissions;
        out.github = binding;
      }
    }
    // The inline binding is not edited here, only taken away (or converted by the server).
    if (pfeHas(v, "aws") && !v.aws) delete out.aws;
  },

  reachable(out, v) {
    if (pfeHas(v, "context_paths")) pfeSet(out, "context_paths", pfeLines(v.context_paths));
    // The Network rules: split on newlines and commas, trim, drop blanks and repeats.
    if (pfeHas(v, "egress_allow")) pfeSet(out, "egress_allow", pfeDep("egressAllowFromText", "./profileform.js")(pfeLines(v.egress_allow).join("\n")));
  },

  network(out, v) {
    if (pfeHas(v, "egress_open")) pfeSet(out, "egress_open", v.egress_open === true);
  },

  // The project page's four blocks (spec §8) are made of the sections above.
  // folder: the project's folder (a private copy's is the folder it copies, clone_of; any other's is default_cwd) and the tier New
  // session opens on (the runs merge, so it goes after every other block's: pfvDraftDoc). v: {folder, tier, boxAvailable}.
  folder(out, v, doc) {
    if (pfeHas(v, "folder")) {
      const f = pfeTrim(v.folder);
      if (typeof out.clone_of === "string" && out.clone_of !== "") {
        // An ack (#370) is for the repo its dialog named: one More settings wrote for the folder this changes is not this one's.
        if (f && f !== out.clone_of) {
          out.clone_of = f;
          delete out.ack_merge_home;
        }
      } else pfeSet(out, "default_cwd", f);
    }
    if (pfeHas(v, "tier")) PFE_MERGE.runs(out, { tier: v.tier, boxAvailable: v.boxAvailable }, doc);
  },

  // access: Cloud and tokens, Also reachable and Network in one. v: {cloud, reachable, network}, each that section's values.
  access(out, v, doc) {
    if (v.cloud && typeof v.cloud === "object") PFE_MERGE.cloud(out, v.cloud, doc);
    if (v.reachable && typeof v.reachable === "object") PFE_MERGE.reachable(out, v.reachable, doc);
    if (v.network && typeof v.network === "object") PFE_MERGE.network(out, v.network, doc);
  },

  // library: the Library picks (pfv-library.js), [{kind, name, tokens?}]; an empty list takes the key away. Tokens go only on an MCP pick.
  library(out, v) {
    if (pfeHas(v, "library")) pfeSet(out, "library", pfeDep("pfvSortPicks", "./profileview.js")(pfeDep("pfvLibPicks", "./profileview.js")(v.library)));
  },

  // login: the Claude login (the agent merge's account; nothing else of the agent is the block's).
  login(out, v, doc) {
    if (pfeHas(v, "account")) PFE_MERGE.agent(out, { account: v.account }, doc);
  },

  // more: the Agent without its login, a private copy's knobs (workspace), Advanced and Never run on Host.
  // v: {agent, workspace, advanced, boxOnly}, each that section's values (agent's with no account).
  more(out, v, doc) {
    if (v.agent && typeof v.agent === "object") {
      const agent = Object.assign({}, v.agent);
      delete agent.account;
      PFE_MERGE.agent(out, agent, doc);
    }
    if (v.workspace && typeof v.workspace === "object") PFE_MERGE.workspace(out, v.workspace, doc);
    if (v.advanced && typeof v.advanced === "object") PFE_MERGE.advanced(out, v.advanced, doc);
    if (pfeHas(v, "boxOnly")) pfeSet(out, "box_only", v.boxOnly === true);
  },

  advanced(out, v, doc) {
    if (pfeHas(v, "base")) pfeSet(out, "base", pfeTrim(v.base));
    if (pfeHas(v, "args")) pfeSet(out, "args", pfeLines(v.args));
    if (pfeHas(v, "envRows")) {
      const cfg = pfeDep("rowsToConfig", "./envrows.js")(v.envRows);
      pfeSet(out, "env", cfg.env);
      pfeSet(out, "secrets", cfg.secrets);
    }
    if (v.replies && typeof v.replies === "object") {
      pfeSet(out, "replyable", pfeDep("replyableToSend", "./profileform.js")(!!v.replies.usable, !!v.replies.checked, doc.replyable));
    }
    if (v.imports && typeof v.imports === "object") {
      pfeSet(out, "imports_off", pfeDep("importsOffToSend", "./importsmodel.js")(!!v.imports.usable, !!v.imports.checked, doc.imports_off));
    }
    pfeOptions(out, v.options, (k) => !PFE_AGENT_OPTIONS.includes(k));
  },
};

// pfvMergeBlock: the loaded profile with one block's values written into it. A
// fresh object: neither doc nor values is touched, and nothing is shared with
// them. Only the keys the block owns can change. An unknown block id is a bug in
// the caller, and saving nothing under a success banner would hide it.
function pfvMergeBlock(doc, blockId, values) {
  if (typeof blockId !== "string" || !pfeHas(PFE_MERGE, blockId)) throw new Error("unknown profile block: " + blockId);
  const out = pfeClone(doc);
  // The merge reads doc only (the stored values its preserving rules need) and copies what it takes.
  PFE_MERGE[blockId](out, values && typeof values === "object" ? values : {}, doc && typeof doc === "object" ? doc : {});
  return out;
}

// --- which block a refusal belongs to --------------------------------------------------

// pfvBlockForField: the block that edits the profile field a refused save names
// (the server's field paths: "context_paths[1]", "github.owners[0].app",
// "options.model"). The first key decides, with any index or sub-key ignored;
// `options.<key>` goes to the Agent block for model and effort and to Advanced for
// every other option. "" for a path no block owns (the name, a key the server
// invented later): the caller shows that error at the top of the open block.
// Every option is More settings' (model, effort and the permission mode are its Agent part, the rest its Advanced part).
function pfvBlockForField(path) {
  if (typeof path !== "string") return "";
  const head = /^[^.[\]]+/.exec(path);
  if (!head) return "";
  if (head[0] === "options") return /^options\.([^.[\]]+)/.test(path) ? "more" : "";
  return PFE_FIELD_BLOCK.get(head[0]) || "";
}

// --- the unsaved-changes guard -----------------------------------------------------------

// pfvGuard: what to do with a request while a block may hold changes.
//   action "edit"   open another block: refused while the open one is dirty
//                   (the same block again is a no-op, so it goes)
//   action "leave"  go away from the profile: switch profile, nav, Esc, close the
//                   page, New profile, Duplicate. Dirty asks Discard / Keep editing.
// Nothing dirty always goes. A word it does not know is treated as leaving: a
// change is never dropped silently.
function pfvGuard(o) {
  const x = o || {};
  if (!x.dirty) return "go";
  if (x.action === "edit") return x.target === x.openBlock ? "go" : "refuse";
  return "confirm";
}

// --- the host switch -----------------------------------------------------------------------

// pfvHostRemovals: what the server refuses on the host tier and the switch
// therefore removes, as the confirm lists it: kind words in the read view's own
// terms, in this order, only the kinds the profile has. names are credential and
// folder names and hosts, never values.
function pfvHostRemovals(doc) {
  const d = doc && typeof doc === "object" ? doc : {};
  const out = [];
  const conns = pfeNames(d.aws_connections);
  if (conns.length) out.push({ kind: PFE_HOST_KIND.get("aws_connections"), names: conns });
  if (d.aws && typeof d.aws === "object") out.push({ kind: PFE_HOST_KIND.get("aws"), names: pfeNames([d.aws.label]) });
  if (d.github && typeof d.github === "object") {
    const owners = Array.isArray(d.github.owners) ? d.github.owners : [];
    out.push({ kind: PFE_HOST_KIND.get("github"), names: pfeNames(owners.map((o) => o && o.owner)) });
  }
  const tokens = pfeNames(d.tokens);
  if (tokens.length) out.push({ kind: PFE_HOST_KIND.get("tokens"), names: tokens });
  const folders = pfeNames(d.context_paths);
  if (folders.length) out.push({ kind: PFE_HOST_KIND.get("context_paths"), names: folders });
  const domains = pfeNames(d.egress_allow);
  if (domains.length) out.push({ kind: PFE_HOST_KIND.get("egress_allow"), names: domains });
  if (d.egress_open === true) out.push({ kind: PFE_HOST_KIND.get("egress_open"), names: [] });
  if (d.box_only === true) out.push({ kind: PFE_HOST_KIND.get("box_only"), names: [] });
  return out;
}

// pfvToHost: the profile as a host profile: everything pfvHostRemovals lists is
// gone and the tier is named explicitly. A fresh object.
function pfvToHost(doc) {
  const out = pfeClone(doc);
  for (const k of PFE_BOX_ONLY) delete out[k];
  // The lock is not a box-only grant but the server refuses it beside runtime host, so it goes too.
  delete out.box_only;
  out.runtime = "host";
  return out;
}

// pfvHostRefusal: why the profile cannot be switched to host, or "". A private
// copy runs only in a box (config/clone.go refuses clone_of on host), and the
// switch never guesses which folder an uncontained agent should write to.
function pfvHostRefusal(doc) {
  return doc && typeof doc.clone_of === "string" && doc.clone_of !== "" ? PFE_HOST_REFUSAL : "";
}

// --- New profile and Duplicate (spec 5.2, 5.8) -------------------------------------------------

// pfvNewDoc: the profile New profile creates from its three inputs: a Claude Code profile on the inherited environment
// (today's blank form: bin "claude", base "inherit"), where it runs and, when one is given, the folder it works in.
// The tier is always named (runtimeToSend): a blank would hand it to the instance default, which on a host-default
// instance is not the box the page lit. v: {name, tier: "box"|"host", cwd, boxAvailable}.
function pfvNewDoc(v) {
  const x = v && typeof v === "object" ? v : {};
  const out = { name: pfeTrim(x.name), bin: "claude", base: "inherit" };
  const rt = pfeDep("runtimeToSend", "./profileform.js")(x.tier === "host" ? "host" : "box", "", x.boxAvailable !== false, out);
  if (rt) out.runtime = rt;
  Object.assign(out, pfeDep("wmFieldsToSend", "./workmode.js")("folder", { folder: x.cwd }));
  return out;
}

// pfvDuplicateDoc: the profile Duplicate creates: every key of `src` (the stored profile) under a new name, so every
// binding, folder, domain, option and Advanced value comes along, and neither the revision nor the schema (a new profile
// has none; the caller sends the page's schema). o holds what the page's inputs say: tier and folder (where it runs and
// the Workspace field) win over the source's; home and taken (the other profiles' copy folders) are for a private copy,
// whose own folder is never the source's: two profiles on one clone would share a .git (app.js duplicateProfile's rule).
// The Workspace field of a private copy is the folder it copies. Stripping what host cannot hold is pfvToHost's, after
// the question. A fresh object.
function pfvDuplicateDoc(src, name, o) {
  const x = o && typeof o === "object" ? o : {};
  const out = pfeClone(src);
  const wasCopy = typeof out.clone_of === "string" && out.clone_of !== "";
  delete out.rev;
  delete out.schema;
  out.name = pfeTrim(name);
  if (typeof x.tier === "string") pfeSet(out, "runtime", pfeDep("runtimeToSend", "./profileform.js")(x.tier, out.runtime, x.boxAvailable !== false, out));
  if (typeof x.folder === "string") pfeSet(out, wasCopy ? "clone_of" : "default_cwd", x.folder.trim());
  if (typeof out.clone_of === "string" && out.clone_of !== "") {
    const fresh = pfeDep("wmCopyDirSuggestion", "./workmode.js")(out.clone_of, x.home, x.taken);
    pfeSet(out, "default_cwd", fresh);
  } else if (wasCopy) {
    // The folder to copy was emptied: nothing of the copy is left to keep (the page refuses this before it gets here).
    for (const k of ["default_cwd", "clone_share", "clone_no_auto_return", "clone_merge_home"]) delete out[k];
  }
  return out;
}

// What a copy lists, in the sections' order (the mockup's dup state): where it runs and the folder are the page's own inputs.
const PFE_COPY_BLOCKS = ["cloud", "reachable", "agent", "network", "advanced"];
// The sections that describe what a box gets: a copy that runs on this machine gets none of them.
const PFE_BOX_BLOCKS = ["cloud", "reachable", "network"];

// pfvCopyList: the "This copy will also get" list from the sections (profileview.js pfvDetailView) of the profile as it will be created:
// one item {id, label, lines, rows, note, count} per block that has something to say, in the read view's own words
// (the rows of reachModel, the agent line, the network sentence); what only apps may read on GitHub follows its owners. A cloud
// or folder block with no row is left out: nothing is copied. Advanced is a count ("None set", "3 set") with its rows when there
// are any. A host copy lists its agent and Advanced only: the sections describe the box ones on every profile, and a copy that
// runs on this machine gets none of them.
function pfvCopyList(model) {
  const blocks = model && Array.isArray(model.blocks) ? model.blocks : [];
  const out = [];
  for (const id of PFE_COPY_BLOCKS) {
    const b = blocks.find((x) => x && x.id === id);
    if (!b || (PFE_BOX_BLOCKS.includes(id) && model.header && model.header.tier === "host")) continue;
    const lines = Array.isArray(b.lines) ? b.lines.filter((l) => l !== "") : [];
    const rows = Array.isArray(b.rows) ? b.rows.slice() : [];
    if (b.also) rows.splice(rows.map((r) => r.kind).lastIndexOf("GitHub") + 1, 0, { kind: "GitHub", kindId: "github", name: b.also, sub: "", scope: "", tag: "", missing: false });
    if ((id === "cloud" || id === "reachable") && rows.length === 0) continue;
    if (id === "network" && lines.length === 0) continue;
    if (id === "advanced") {
      out.push({ id, label: b.label, lines: [b.count > 0 ? b.count + " set" : "None set"], rows, note: "", count: b.count || 0 });
      continue;
    }
    out.push({ id, label: b.label, lines, rows, note: b.note || "", count: rows.length });
  }
  return out;
}

// --- the GitHub permission preset ------------------------------------------------------------

// pfvGhPresetLevels: the "Read only" preset as permission levels: the server's
// default set (DefaultGitHubPermissions, mirrored as GH_DEFAULT_PERMS) all read,
// every other permission off. ghPermLevels reads "no stored permissions" as
// exactly that set, so the preset has one definition. A fresh object each call.
function pfvGhPresetLevels() {
  return pfeDep("ghPermLevels", "./profileform.js")(null);
}

// pfvGhPreset: "read-only" when the levels are the preset's, else "custom". A
// permission the levels leave out is off.
function pfvGhPreset(levels) {
  const have = levels && typeof levels === "object" ? levels : {};
  const preset = pfvGhPresetLevels();
  for (const k of new Set([...Object.keys(preset), ...Object.keys(have)])) {
    if ((have[k] || "off") !== (preset[k] || "off")) return "custom";
  }
  return "read-only";
}

// pfvGithubError: the sentence that stops a GitHub binding from being saved, or "".
// The caller runs it on the binding it is about to merge (pfvMergeBlock sends a
// binding as given, so a bad set reaches the server only if this was skipped). The
// rules are today's (ghFormError, config GitHubBinding.Validate): a permission set
// that is stated must not be empty, because an empty one is "none ticked" and the
// server would read an absent one as the six read defaults; and only the keys in
// GH_WRITABLE may be write. A binding that states no permissions is the defaults and
// passes. A personal access token owner is not narrowed by the set (its row says
// so) but the set is checked all the same, as the old form did.
function pfvGithubError(binding) {
  if (!binding || typeof binding !== "object") return "";
  const perms = binding.permissions;
  if (perms === undefined || perms === null) return "";
  if (typeof perms !== "object" || Array.isArray(perms) || Object.keys(perms).length === 0) return PFE_NO_PERMISSION;
  const writable = pfeGhWritable();
  const bad = Object.keys(perms).filter((k) => perms[k] === "write" && !writable.includes(k));
  if (bad.length === 0) return "";
  return "GitHub: " + pfeWords(bad) + " can't be write; only " + pfeWords(writable) + " can.";
}

// --- a failed save --------------------------------------------------------------------------------

// pfeSentence: the server's sentence for the user: without the leading
// `profile "<name>": ` some wrappers add, trimmed, or the fallback when nothing is left.
function pfeSentence(raw) {
  return pfeTrim(pfeTrim(raw).replace(PFE_PROFILE_PREFIX, "")) || PFE_SAVE_FAILED;
}

// pfeFieldText: what a refusal that names a field says. The classes the server words in
// config keys (see the constants) get plain sentences; any other keeps the server's own.
function pfeFieldText(field, sentence) {
  const head = (/^[^.[\]]+/.exec(field) || [""])[0];
  if (head === "box_only" && PFE_BOX_ONLY_REFUSAL.test(sentence)) return PFE_BOX_ONLY_HOST;
  if (PFE_PATH_FIELDS.has(head) && PFE_RELATIVE.test(sentence)) return PFE_RELATIVE_PATH;
  if (PFE_FOLDER_FIELD.test(field) && PFE_NOT_THERE.test(sentence)) return PFE_FOLDER_GONE;
  if (PFE_CREDENTIAL_FIELD.test(field) && PFE_UNDEFINED.test(sentence)) return PFE_CREDENTIAL_MISSING;
  if (PFE_DOMAIN_FIELD.test(field) && PFE_NOT_A_HOST.test(sentence)) return PFE_BAD_DOMAIN;
  if (PFE_NEEDS_BOX.test(sentence)) {
    if (head === "clone_of") return PFE_HOST_REFUSAL;
    const kind = PFE_HOST_KIND.get(head);
    // A fallback only: the editor sends runtime: box with the item (pfAutoBox), so this is what a race with another tab leaves.
    if (kind) return kind + " needs New session to open on Box. Set New session opens on to Box, or remove it.";
  }
  return sentence;
}

// pfvSaveError: what a refused save means for the page. status and body are the
// response's (body the parsed JSON, {error, code?, field?, gone?}).
//   kind "stale"  409 profile_changed: the block says "This project changed elsewhere"
//                 with Reload
//   kind "gone"   409 profile_changed with gone (the profile was deleted meanwhile):
//                 there is nothing to reload, so the page offers something else
//   kind "field"  a 400 that names a field: `field` is its path and `block` the block
//                 that owns it ("" when none does, e.g. the name); a field refusal
//                 that has a link to give (github_not_installed) also carries `href`, "" when the
//                 link is not the App install page's
//   kind "block"  anything else: shown at the top of the open block (block and field "")
// text is in words. The server's refusals about a vanished folder, an undefined
// credential, a relative path and a box-only setting on host are worded here (spec 5.6:
// plain words, never config keys); every other sentence is the server's own with the
// leading `profile "<name>": ` taken off.
function pfvSaveError(status, body) {
  const b = body && typeof body === "object" ? body : {};
  if (status === 409 && b.code === "profile_changed") {
    return b.gone === true
      ? { kind: "gone", block: "", field: "", text: PFE_GONE_TEXT }
      : { kind: "stale", block: "", field: "", text: PFE_STALE_TEXT };
  }
  if (status === 400 && b.code === "github_not_installed" && typeof b.field === "string" && b.field !== "") {
    // The App is not installed on the owner: the page says so in its own words and links the install page when the server's link is that page's.
    const owner = typeof b.owner === "string" ? b.owner : "";
    return {
      kind: "field", block: pfvBlockForField(b.field), field: b.field,
      text: "The GitHub App is not installed on " + owner + "; install it, then save again.",
      href: pfeDep("ghInstallURLOK", "./profileform.js")(b.install_url) ? b.install_url : "",
    };
  }
  const sentence = pfeSentence(b.error);
  if (status === 400 && typeof b.field === "string" && b.field !== "") {
    return { kind: "field", block: pfvBlockForField(b.field), field: b.field, text: pfeFieldText(b.field, sentence) };
  }
  return { kind: "block", block: "", field: "", text: sentence };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { pfvMergeBlock, pfvBlockForField, pfvGuard, pfvHostRemovals, pfvToHost, pfvHostRefusal, pfvNewDoc, pfvDuplicateDoc, pfvCopyList, pfvGhPreset, pfvGhPresetLevels, pfvGithubError, pfvSaveError };
}
