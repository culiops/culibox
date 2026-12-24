"use strict";

// The Access view's pure model (spec 5.7): what one session may touch (the
// containment card), which credentials it holds and can be given (the cloud
// credentials card), and the last credential events. Everything the view draws
// is a field some endpoint really returned; a field the server did not send is
// absent here, never a guess. DOM wiring lives in accesstab.js.
//
// Inputs, all optional so a half-loaded view still renders:
//   session  the list entry (Info): runtime, cwd, created, account, aws /
//            aws_connections, github, tokens, bundle_drops, clone, context_paths,
//            clone_of, library_skills (Host only)
//   aws      GET .../aws (null on 204: no binding), with `approvals` for a
//            browser session; ABSENT approvals mean unavailable, not none
//   egress   GET .../egress (an unbound box); the /aws reply carries its own
//   meta     /api/meta (box_runtime); meta.profile is the session's profile as the profile list has it (or null), which
//            decides whether a refused host can be offered for allowing (#388)
//   usage    the tab's usage (model, effort)
//
// Classic script: the helpers it leans on are browser globals from the files
// loaded before it; under node they are required.

// ACCESS_EVENTS: how many credential events the card shows.
const ACCESS_EVENTS = 20;

// ACC_REFUSED: how many recently refused hosts the Network cell lists.
const ACC_REFUSED = 5;
const ACC_NO_ALLOW = "Allowing a website needs a project with credentials.";
// Hosts that store files for anyone: allowing one lets the agent upload data to a place any account can read (#388).
const ACC_SHARED_HOSTS = ["*.blob.core.windows.net", "storage.googleapis.com", "*.storage.googleapis.com"];

// accSharedHost: host (as the proxy stores it, lower case) is one of ACC_SHARED_HOSTS.
function accSharedHost(host) {
  return ACC_SHARED_HOSTS.some((p) => (p.startsWith("*.") ? host.length > p.length - 1 && host.endsWith(p.slice(1)) : host === p));
}

// accAllowText: the words of the inline confirm for allowing `host` in `profile`. shared: the extra line for a shared file host.
// back: the sentence a left-out MCP server adds when `server` is given (#409): its session config does not change live.
function accAllowText(host, profile, server) {
  return {
    back: server ? server + " comes back in the next session." : "",
    question: "Allow " + host + " for every session of " + profile + "? From its next connection the agent can send and receive anything there. CuliBox does not see what it sends.",
    shared: accSharedHost(host) ? "This host stores files for anyone: allowing it lets the agent upload data there." : "",
    open: "Open " + profile + " with " + host + " filled in",
  };
}

// accQualifies: the profile (the list's entry for the session's agent) is one a domain can reach a session through: not Host
// and holding a credential binding (the editor marks the block "off" otherwise).
function accQualifies(p) {
  if (!p || typeof p !== "object" || p.runtime === "host") return false;
  return accHoldsCredentials(p);
}

// accHoldsCredentials: the project holds a credential binding, whatever runtime it is saved with (accQualifies without its
// runtime test). A Box start of a project saved as Host still binds these, so the left-out MCP preview and its Allow use this (#409).
function accHoldsCredentials(p) {
  if (!p || typeof p !== "object") return false;
  const n = (v) => Array.isArray(v) && v.length > 0;
  return n(p.aws_connections) || !!p.aws_inline || n(p.github_owners) || n(p.tokens);
}

// accListed: host is already covered by the profile's own egress_allow (Match's rule: an exact host, or *.suffix with a label
// in front). The list is history: a host allowed and saved since keeps showing until the session ends.
function accListed(p, host) {
  const list = p && Array.isArray(p.egress_allow) ? p.egress_allow : [];
  return list.some((e) => typeof e === "string" && (e.startsWith("*.") ? host.length > e.length - 1 && host.endsWith(e.slice(1)) : e === host));
}

// accRefused: the hosts the proxy refused as not allowlisted, newest first, as the Network cell lists them: host text, how
// many times, whether Allow is offered (the profile is one the editor can take a domain for, and it does not list the host
// already). A profile that qualifies but is set in config.json (read-only) gets a note saying where to add the host. null
// when there are no hosts.
function accRefused(eg, s, profile) {
  const raw = eg && Array.isArray(eg.denied_hosts) ? eg.denied_hosts : [];
  const qualifies = s.runtime === "box" && accQualifies(profile);
  const can = qualifies && profile.editable !== false;
  const items = raw.filter((d) => d && typeof d.host === "string" && d.host !== "").slice(0, ACC_REFUSED).map((d) => {
    const listed = accListed(profile, d.host);
    return {
      host: d.host, count: Number(d.count) || 1, allowable: d.allowable === true, listed,
      allow: can && !listed && d.allowable === true, shared: accSharedHost(d.host),
    };
  });
  if (!items.length) return null;
  const name = String(s.agent || "");
  let note = "";
  if (!can && items.some((i) => i.allowable && !i.listed)) {
    note = qualifies ? name + " is set in config.json: add the host to its egress_allow there." : ACC_NO_ALLOW;
  }
  return { items, profile: name, canAllow: can, noAllowNote: note };
}

// mcpLeftOutWord: the amber phrase for N remote MCP servers a box left out (#409).
function mcpLeftOutWord(n) {
  return n === 1 ? "1 MCP server left out" : n + " MCP servers left out";
}

// R14: the Library's skill drops. Words for the line after "<name> \u2014 " and the summary word, each in one place [R12].
const ACC_HOST_SKILL_LINE = "your own Claude setup has a skill with this name"; // R7: the host's copy wins
const ACC_NOT_IN_LIBRARY_LINE = "is not in the library"; // R8: a config.json project names an entry the library lacks
const ACC_TOOL_MISSING_LINE = "not installed yet"; // 3b: the project turns on a tool that is not installed
const ACC_STORE_LOCKED_LINE = "credential store locked"; // 1b: a Library server's token is in the store and the store is locked
const ACC_VM_NOT_SHARED_LINE = "needs a box VM restart first: press Apply in Settings \u203a VM folders"; // #438: a Mac VM set up before the Library folder was shared
const ACC_SKILL_LEFT_OUT_ONE = "1 skill left out";
const ACC_SKILL_LEFT_OUT_MANY = (n) => n + " skills left out";

// skillLeftOutWord: the amber phrase for N Library skills a box left out (R14), beside mcpLeftOutWord's.
function skillLeftOutWord(n) {
  return n === 1 ? ACC_SKILL_LEFT_OUT_ONE : ACC_SKILL_LEFT_OUT_MANY(n);
}

// Slice 2 (plugins). P30: the amber word counts the plugin lines a box left out (a plugin's server, or a whole plugin that is not in the
// box): the plugin itself still loads when only a server is left out, so it says "parts" (founder 2026-12-15).
const ACC_PLUGIN_LEFT_OUT_ONE = "1 plugin part left out";
const ACC_PLUGIN_LEFT_OUT_MANY = (n) => n + " plugin parts left out";
// P40: a plugin server whose composed name is over the cap. The line already names the server ("<plugin>/<server>"), so it only says what is
// wrong; a plugin server has no token to rename, so it never gets ACC_NAME_TOO_LONG_LINE. Go's own text for the session note
// (library.ReasonPluginNameTooLongFmt) is not used here: the preview sends the code, never the reason.
const ACC_PLUGIN_NAME_TOO_LONG_LINE = "name too long";
// P34's way on (founder 2026-12-15, final text: "Library" is the tab's name here).
const ACC_PLUGIN_WAY_ON = "; add it on its own in the Library";
// P34: a plugin url server that declares oauth. With the url's host the line says what to do (a url server added on its own in the Library
// can be given a token; a plugin's cannot); without one it is the plain "needs a token".
const ACC_PLUGIN_NEEDS_TOKEN_LINE = "needs a token";
const ACC_PLUGIN_NEEDS_TOKEN_FOR = (host) => "needs a token for " + host + ACC_PLUGIN_WAY_ON;
// A plugin server that uses ${VAR} substitution (bundle.ReasonUnresolvedVar); a url server's line also says the way on (the host marks it).
const ACC_UNRESOLVED_VAR_LINE = "uses ${VAR} substitution; a boxed session has a curated environment where that variable is absent";

// pluginLeftOutWord: the amber phrase for N plugin lines a box left out (P30), beside skillLeftOutWord's.
function pluginLeftOutWord(n) {
  return n === 1 ? ACC_PLUGIN_LEFT_OUT_ONE : ACC_PLUGIN_LEFT_OUT_MANY(n);
}

// Library slice 2 Part B (Q6, N3): the user's own skills, MCP servers and plugins a box of this account no longer gets now that the
// inherit tick brings CLAUDE.md, settings, agents and commands only (the preview's not_carried counts, B5a). One plain line per kind
// with a count, in the Library's order; the phone's second sentence says to add them on a computer (the Library tab is desktop only).
// Each [key, singular, plural]: key is the preview's member.
const ACC_NOT_CARRIED_KINDS = [["skills", "skill", "skills"], ["mcp", "MCP server", "MCP servers"], ["plugins", "plugin", "plugins"]];
const ACC_NOT_CARRIED_ONE = (kind) => "1 of your own " + kind + " no longer comes along.";
const ACC_NOT_CARRIED_MANY = (n, kinds) => n + " of your own " + kinds + " no longer come along.";
const ACC_NOT_CARRIED_ADD_ONE = "Add it in Settings, Library, Add from this machine.";
const ACC_NOT_CARRIED_ADD_MANY = "Add them in Settings, Library, Add from this machine.";
const ACC_NOT_CARRIED_ADD_ONE_PHONE = "Add it on a computer in Settings, Library, Add from this machine.";
const ACC_NOT_CARRIED_ADD_MANY_PHONE = "Add them on a computer in Settings, Library, Add from this machine.";
// Host review rework (RW1, RW2, RW4, RW7): the recorded items "Add from this machine" lists with a reason they cannot be added (a server
// that starts a program, a skill linked into a refused place, ...), or does not list because their whole folder is refused (the skills
// folder, RW7), get ONE line for every kind together, after the Q6 lines (the preview's
// skills_blocked, mcp_blocked and plugins_blocked). "more" while a Q6 line is above it. DRAFT words for the founder, one sentence each.
const ACC_NOT_CARRIED_BLOCKED_KEYS = ["skills_blocked", "mcp_blocked", "plugins_blocked"];
const ACC_NOT_CARRIED_BLOCKED_ONE = "1 of your own items no longer comes along and cannot be added yet.";
const ACC_NOT_CARRIED_BLOCKED_MANY = (n) => n + " of your own items no longer come along and cannot be added yet.";
const ACC_NOT_CARRIED_BLOCKED_MORE_ONE = "1 more of your own items no longer comes along and cannot be added yet.";
const ACC_NOT_CARRIED_BLOCKED_MORE_MANY = (n) => n + " more of your own items no longer come along and cannot be added yet.";
const ACC_NOT_CARRIED_WHY = "Settings, Library, Add from this machine says why.";
const ACC_NOT_CARRIED_WHY_PHONE = "On a computer, Settings, Library, Add from this machine says why.";
// N3: the amber part at the end of New session's closed "What it gets" line (the lines themselves are one click away there). Its count is
// every recorded item still to see to, those that can be added and those that cannot (RW3).
const ACC_NOT_CARRIED_SUM = (n) => n + " of your own no longer come along";

// notCarriedCount: one count of the preview's not_carried, a whole number above 0, else 0 (missing, null, not a number).
const notCarriedCount = (counts, key) => {
  const v = counts && typeof counts === "object" ? counts[key] : 0;
  return Number.isFinite(v) && v > 0 ? Math.floor(v) : 0;
};

// notCarriedBlocked: the sum of the preview's three counts of items that cannot be added (RW2), 0 when there are none.
const notCarriedBlocked = (counts) => ACC_NOT_CARRIED_BLOCKED_KEYS.reduce((t, key) => t + notCarriedCount(counts, key), 0);

// notCarriedLines: the Q6 lines of the preview's not_carried ({skills, mcp, plugins, skills_blocked, mcp_blocked, plugins_blocked}), as
// accMCPLines draws them ({name, text, code}), skills, MCP servers, plugins, then the one line of the items that cannot be added; [] when
// every count is 0. desktop false: the phone's second sentence.
function notCarriedLines(counts, desktop) {
  const out = [];
  for (const [key, one, many] of ACC_NOT_CARRIED_KINDS) {
    const n = notCarriedCount(counts, key);
    if (!n) continue;
    const add = n === 1 ? (desktop ? ACC_NOT_CARRIED_ADD_ONE : ACC_NOT_CARRIED_ADD_ONE_PHONE) : (desktop ? ACC_NOT_CARRIED_ADD_MANY : ACC_NOT_CARRIED_ADD_MANY_PHONE);
    out.push({ name: key, code: "not_carried", text: (n === 1 ? ACC_NOT_CARRIED_ONE(one) : ACC_NOT_CARRIED_MANY(n, many)) + " " + add });
  }
  const b = notCarriedBlocked(counts);
  if (b) {
    const first = out.length ? (b === 1 ? ACC_NOT_CARRIED_BLOCKED_MORE_ONE : ACC_NOT_CARRIED_BLOCKED_MORE_MANY(b)) : (b === 1 ? ACC_NOT_CARRIED_BLOCKED_ONE : ACC_NOT_CARRIED_BLOCKED_MANY(b));
    out.push({ name: "blocked", code: "not_carried", text: first + " " + (desktop ? ACC_NOT_CARRIED_WHY : ACC_NOT_CARRIED_WHY_PHONE) });
  }
  return out;
}

// notCarriedSum: N3 for the preview's not_carried, "" when the counts add up to 0 (RW3: both groups).
function notCarriedSum(counts) {
  const n = ACC_NOT_CARRIED_KINDS.reduce((t, [key]) => t + notCarriedCount(counts, key), 0) + notCarriedBlocked(counts);
  return n ? ACC_NOT_CARRIED_SUM(n) : "";
}

// pluginLeftOutItems: the plugin lines of a library preview's left_out, as items mcpLeftOutLines can turn into lines (P27: "<plugin>/<server>
// \u2014 <words for the code>"). Two shapes arrive: kind "plugin" (a whole plugin that is not in the box, name "<plugin>"; or one of its
// servers, name "<plugin>/<server>", with the closed code of its reason and the host and port a line names) and kind "mcp" with plugin: true (a
// server the compose rules left out, named as the session's MCP config names it, "plugin_<plugin>_<server>"). Both are drawn as
// "<plugin>/<server>". The preview sends no reason text (a reason can hold a secret): a line is worded by its code, as every left-out line is.
function pluginLeftOutItems(items) {
  const out = [];
  for (const d of Array.isArray(items) ? items : []) {
    if (!d || typeof d !== "object") continue;
    if (!(d.kind === "plugin" || (d.kind === "mcp" && d.plugin === true))) continue;
    const name = typeof d.name === "string" ? d.name : "";
    const entry = typeof d.entry === "string" ? d.entry : "";
    const prefix = "plugin_" + entry + "_";
    const server = d.kind === "mcp" && entry !== "" && name.startsWith(prefix) ? name.slice(prefix.length) : "";
    out.push(Object.assign({}, d, { kind: undefined, plugin: true, name: server !== "" ? entry + "/" + server : name }));
  }
  return out;
}

// 1b: a Library server that needs a token is not reached by the box: CuliBox reaches it, so its line says so ("<host> through CuliBox").
// The same words end the project page's Websites item (librarymodel.js libThrough).
const ACC_THROUGH_CULIBOX = "through CuliBox";
const accThrough = (host) => host + " " + ACC_THROUGH_CULIBOX;

// accLoadedLine: the line of a loaded Library server that CuliBox reaches for the box, in the left-out lines' model with `loaded: true`.
// Only the page makes one (spawnpreview.js reachVia); a left-out item the server sends never carries the flag, whatever its code.
function accLoadedLine(name, host) {
  return { name, host, port: 443, code: "", provider: "", text: name + " \u2014 " + accThrough(host), listed: false, allow: false, shared: false, loaded: true };
}

// Q3: the left-out line when more than one token of the provider is bound and none is chosen (one place for the words). A bearer entry has no
// provider: its line names the host when the row carries one (draft words, #448: the Go reason's plural, "choose which %s tokens it uses").
const ACC_TOKEN_CHOICE_LINE = (provider, host) => "choose which " + (provider ? provider + " tokens" : host ? "tokens for " + host : "tokens") + " it uses";
// #448: a saved token is no longer in the project. The preview carries no token name (the row is named by its server name), so the line says
// "a chosen token"; the project page, where the pick is, shows which one.
const ACC_TOKEN_STALE_LINE = "a chosen token is no longer in this project";
// #460: the token is of a kind the entry cannot use. The words are the entry's own (the row's `reason`, a shipped entry's fixed text); this
// line stands in for a server that sends none.
const ACC_TOKEN_KIND_LINE = "its token is of a kind this server cannot use";
// #448: the two reasons Go gives a server whose name cannot be used (library.ReasonNameClash, ReasonNameTooLongFmt without the name).
const ACC_NAME_CLASH_LINE = "another library server has this name";
const ACC_NAME_TOO_LONG_LINE = "name too long, rename the token";
// #448: the remote servers one session keeps open through the broker (broker.MCPStreamsPerSession; internal/web/caps_test.go keeps the two
// equal). A server past it is left out (library.ReasonPipeCapFmt), with this line (draft words).
const ACC_PIPE_CAP = 16;
const ACC_PIPE_CAP_LINE = "more than " + ACC_PIPE_CAP + " remote servers in one session";

// accChooseTokens: librarymodel.js' LIB_CHOOSE_TOKENS, a bare name behind typeof (it is a global in the browser, where both files load; only under node,
// where each is a module, is it required). "" when neither is there.
function accChooseTokens() {
  if (typeof LIB_CHOOSE_TOKENS === "string") return LIB_CHOOSE_TOKENS;
  return typeof module !== "undefined" && module.exports ? require("./librarymodel.js").LIB_CHOOSE_TOKENS : "";
}

// A program folder of the Library a box left out (W30a, b, c, e). W30d, a folder CuliBox cannot use, names what is wrong with it, so the
// server sends those words (the drop's reason).
const ACC_FOLDER_GONE_LINE = "its folder is not on this machine";
const ACC_FOLDER_WRITABLE_LINE = "a box can change its folder";
const ACC_FOLDER_NOT_SHARED_LINE = "its folder is not shared with the box VM";
const ACC_FOLDER_OVERLAP_LINE = "this project can already read its folder";

// A tool of the Library (3b). A shadowed program's words name it, so the server sends them (the drop's reason). ACC_TOOL_SHADOW_LINE
// stands in where there are none: the tool loads, so it must never read as left out.
const ACC_TOOL_FAILED_LINE = "install failed";
const ACC_TOOL_ARCH_LINE = "not available for this computer's processor";
const ACC_TOOL_CAP_LINE = "a box can take at most 32 tool folders";
const ACC_TOOL_SHADOW_LINE = "a program of the same name is used";

// #485: why a Library entry is left out. `reason` is the server's: what lets a skill act alone, or where the skills are turned off.
const ACC_COPY_CHANGED_LINE = "its stored copy changed. Remove it and add it again";
const ACC_ACTS_ALONE_LINE = (why) => "it can run commands without the agent deciding to" + (why ? " (" + why + ")" : "") + ". Start in a box to use it";
const ACC_NEEDS_BOX_LINE = "works in box sessions only";
const ACC_AGENT_NO_SKILLS_LINE = "this agent cannot take Library skills";
const ACC_TURNED_OFF_LINE = (where) => "turned off in " + (where || "the agent's settings");
const ACC_COPY_FAILED_LINE = "CuliBox could not make its copy. Try again; the log has the cause";
// Two or more entries that only a box takes are one line, not one each.
const ACC_BOX_ONLY_LINE = (names) => "Box sessions only: " + names.join(", ");

// accArticle: "a" or "an" for the word that follows it ("a Sentry token", "an Atlassian token"): an before a vowel letter.
const accArticle = (word) => (/^[aeiou]/i.test(String(word || "")) ? "an" : "a");

// mcpLineText: one left-out server's line (spec 409 section 6). A host the project lists since the session started reads
// "allowed now": the session's own MCP config does not change live, so it is back in the next one.
function mcpLineText(it, listed) {
  const name = it.name;
  const host = it.host;
  switch (it.code) {
    case "not_allowed":
      return listed ? name + " \u2014 " + host + " is allowed now; back in the next session" : name + " \u2014 " + host + " is not allowed";
    case "http": return name + " \u2014 uses http; a box connects over https only";
    case "port": return name + " \u2014 " + host + " uses port " + it.port + "; a box connects on port 443 only";
    case "local": return name + " \u2014 " + host + " is a local or IP address; a box cannot reach it";
    case "bad_url": return name + " \u2014 its url is not valid";
    // A Library server that needs a token: no provider, the host its token must be able to reach (1b). A provider entry names its provider.
    case "credential": return name + " \u2014 needs " + (it.provider ? accArticle(it.provider) + " " + it.provider + " token" : host ? "a token for " + host : "a token");
    case "store_locked": return name + " \u2014 " + ACC_STORE_LOCKED_LINE;
    case "token_choice": return name + " \u2014 " + ACC_TOKEN_CHOICE_LINE(it.provider, host);
    case "token_stale": return name + " \u2014 " + ACC_TOKEN_STALE_LINE;
    case "token_kind": return name + " \u2014 " + (it.reason || ACC_TOKEN_KIND_LINE);
    case "name_clash": return name + " \u2014 " + ACC_NAME_CLASH_LINE;
    case "name_too_long": return name + " \u2014 " + (it.plugin ? ACC_PLUGIN_NAME_TOO_LONG_LINE : ACC_NAME_TOO_LONG_LINE);
    case "plugin_token": return name + " \u2014 " + (host ? ACC_PLUGIN_NEEDS_TOKEN_FOR(host) : ACC_PLUGIN_NEEDS_TOKEN_LINE);
    case "unresolved_var": return name + " \u2014 " + ACC_UNRESOLVED_VAR_LINE + (host ? ACC_PLUGIN_WAY_ON : "");
    case "pipe_cap": return name + " \u2014 " + ACC_PIPE_CAP_LINE;
    case "host_skill": return name + " \u2014 " + ACC_HOST_SKILL_LINE;
    case "not_in_library": return name + " \u2014 " + ACC_NOT_IN_LIBRARY_LINE;
    case "copy_changed": return name + " \u2014 " + ACC_COPY_CHANGED_LINE;
    case "acts_alone": return name + " \u2014 " + ACC_ACTS_ALONE_LINE(it.reason);
    case "needs_box": return name + " \u2014 " + ACC_NEEDS_BOX_LINE;
    case "agent_no_skills": return name + " \u2014 " + ACC_AGENT_NO_SKILLS_LINE;
    case "turned_off": return name + " \u2014 " + ACC_TURNED_OFF_LINE(it.reason);
    case "copy_failed": return name + " \u2014 " + ACC_COPY_FAILED_LINE;
    case "tool_missing": return name + " \u2014 " + ACC_TOOL_MISSING_LINE;
    case "tool_failed": return name + " \u2014 " + ACC_TOOL_FAILED_LINE;
    case "tool_arch": return name + " \u2014 " + ACC_TOOL_ARCH_LINE;
    case "tool_cap": return name + " \u2014 " + ACC_TOOL_CAP_LINE;
    case "tool_shadow": return name + " \u2014 " + (it.reason || ACC_TOOL_SHADOW_LINE);
    case "plugin_server": // the fallback of a plugin's server: its own reason is not for this line
    case "image": return name + " \u2014 not available in this box";
    case "vm_not_shared": return name + " \u2014 " + ACC_VM_NOT_SHARED_LINE;
    case "folder_gone": return name + " \u2014 " + ACC_FOLDER_GONE_LINE;
    case "folder_writable": return name + " \u2014 " + ACC_FOLDER_WRITABLE_LINE;
    case "folder_not_shared": return name + " \u2014 " + ACC_FOLDER_NOT_SHARED_LINE;
    case "folder_overlap": return name + " \u2014 " + ACC_FOLDER_OVERLAP_LINE;
    case "folder_unsafe": return name + " \u2014 " + (it.reason || "not available in this box");
    default: return name + " \u2014 " + (it.reason || "not available in this box"); // a code this page does not know (a newer server): its words
  }
}

// accPluginServer: M4. A running session's drop names a plugin's server as the session's MCP config does ("plugin_<plugin>_<server>", the
// drop's entry the plugin); it is drawn as New session draws it, "<plugin>/<server>". "" for any other drop. The coupling is the name rule:
// a Library MCP server is named <entry> or <entry>-<token> and never starts "plugin_<entry>_" (library.PluginServerName is the only
// maker of that shape). One helper for the Access tab, the phone sheet and the rail (steerrail.js dropsRow reads it as a bare global).
function accPluginServer(d) {
  if (!d || typeof d !== "object" || typeof d.name !== "string" || typeof d.entry !== "string" || d.entry === "") return "";
  const prefix = "plugin_" + d.entry + "_";
  return d.name.length > prefix.length && d.name.startsWith(prefix) ? d.entry + "/" + d.name.slice(prefix.length) : "";
}

// mcpLeftOutLines: the remote MCP servers a box left out, as the lines the New session row, the Access tab and the phone
// sheet draw (#409). items: a session's bundle_drops (kind "mcp" and a reason code) or the preview's rows (no kind); p: the
// project's list entry (null when unknown); project: its name. Allow is offered as for a refused host (#388): the project holds
// a credential, the editor can take the host, it does not list it yet, and the server said the host can be allowed. A project
// the editor cannot take a host for gets the #388 note instead; an unknown one (the session's project was deleted) gets neither
// Allow nor a note, as there is no project to fix. null when no item carries a code.
//   -> null | { lines: [{ name, host, port, code, provider, entry, text, allow, listed, shared, chooseTokens }], note }
//   provider: the drop's provider label ("Sentry"), "" when it names none; the credential and token_choice lines use it.
//   entry: the Library entry the server comes from (a name differs from it when an entry has one server per token), "" for a drop with none.
//   chooseTokens: the label of the line's action (librarymodel.js LIB_CHOOSE_TOKENS), which opens the project's Library block; "" for none.
function mcpLeftOutLines(items, p, project) {
  const raw = Array.isArray(items) ? items : [];
  const qualifies = accHoldsCredentials(p);
  const can = qualifies && p.editable !== false;
  const lines = raw.filter((d) => d && (d.kind === undefined || d.kind === "mcp") && typeof d.name === "string" && d.name !== "" && typeof d.code === "string" && d.code !== "").map((d) => {
    const host = typeof d.host === "string" ? d.host : "";
    const listed = d.code === "not_allowed" && host !== "" && accListed(p, host);
    const entry = typeof d.entry === "string" ? d.entry : "";
    const shown = accPluginServer(d);
    const it = { name: shown !== "" ? shown : d.name, host, port: Number(d.port) || 0, code: d.code, provider: typeof d.provider === "string" ? d.provider : "", plugin: d.plugin === true || shown !== "",
      reason: typeof d.reason === "string" ? d.reason : "" }; // mcpLineText reads it for the codes whose words are the server's
    return {
      name: it.name, host, port: it.port, code: it.code, provider: it.provider, entry, text: mcpLineText(it, listed), listed,
      // #448: a saved token that is no longer in the project, or a choice still to make, has one fix, the ticks of the project's Library
      // block: the action's label.
      chooseTokens: d.code === "token_stale" || d.code === "token_choice" ? accChooseTokens() : "",
      allow: can && !listed && d.code === "not_allowed" && d.allowable === true && host !== "", shared: host !== "" && accSharedHost(host),
    };
  });
  if (!lines.length) return null;
  const wanted = raw.some((d) => d && d.code === "not_allowed" && d.allowable === true && typeof d.host === "string" && !accListed(p, d.host));
  let note = "";
  if (!can && wanted && p !== null && p !== undefined) {
    note = qualifies ? String(project || "") + " is set in config.json: add the host to its egress_allow there." : ACC_NO_ALLOW;
  }
  return { lines, note };
}

// accHostLibraryLeft: what a Host session does not get of the project's Library (#485), for New session and the Access tab alike.
// items: the preview's left_out, or a session's Library drops. -> { lines, skills, entries }: lines as accMCPLines draws them, one per
// item, except that two or more box-only entries share one; skills and entries count what the lines say, for the summary.
function accHostLibraryLeft(items) {
  const coded = (Array.isArray(items) ? items : []).filter((d) => d && typeof d.name === "string" && d.name !== "" && typeof d.code === "string" && d.code !== "");
  const boxOnly = [...new Set(coded.filter((d) => d.code === "needs_box").map((d) => d.name))];
  const rest = coded.filter((d) => d.code !== "needs_box");
  const said = mcpLeftOutLines(rest.map((d) => Object.assign({}, d, { kind: undefined })), null, "");
  const lines = said ? said.lines : [];
  if (boxOnly.length) {
    const text = boxOnly.length === 1 ? mcpLineText({ name: boxOnly[0], code: "needs_box" }, false) : ACC_BOX_ONLY_LINE(boxOnly);
    lines.push({ name: "needs_box", code: "needs_box", text, allow: false });
  }
  const skills = rest.filter((d) => d.kind === "skill").length;
  return { lines, skills, entries: rest.length - skills + boxOnly.length };
}

// entryLeftOutWord: the amber phrase for the N other Library entries a Host session left out, beside skillLeftOutWord's.
function entryLeftOutWord(n) {
  return n === 1 ? "1 library entry left out" : n + " library entries left out";
}

// accDep: a function defined by another page script (a global in the browser),
// or its export when run under node.
function accDep(name, file) {
  return typeof globalThis[name] === "function" ? globalThis[name] : require(file)[name];
}
function accFullText() {
  return typeof AWS_FULL_ACCESS_TEXT === "string" ? AWS_FULL_ACCESS_TEXT : require("./sessionrow.js").AWS_FULL_ACCESS_TEXT;
}
function accNewCredMin() {
  return typeof NEW_CRED_MIN === "number" ? NEW_CRED_MIN : require("./sessionrow.js").NEW_CRED_MIN;
}

const accValidTime = (iso) => {
  const t = Date.parse(iso);
  return Number.isFinite(t) && t > Date.UTC(2000, 0, 1) ? t : null; // the zero time is "never"
};

// accConns: the session's AWS bindings as one list. A session with named
// connections lists them as they are (conn = the name a request must carry); a
// legacy inline binding becomes one entry named after its label and carries no
// name in a request (conn "").
function accConns(s) {
  if (Array.isArray(s.aws_connections) && s.aws_connections.length) {
    return s.aws_connections.filter(Boolean).map((c) => Object.assign({}, c, { conn: c.name }));
  }
  if (s.aws) return [Object.assign({}, s.aws, { name: s.aws.label || "aws", conn: "" })];
  return [];
}

// accTone: the colour role of an outcome word. Green only for a success, red
// only for a real error; a denial or refusal is containment working, so it is
// neutral like anything else. store_unavailable (the macOS Keychain store key
// could not be read) is an error, as Activity's "failed" already draws it; the
// Audit page takes its tone from here too (auditmodel.js audTone).
const ACC_OK = new Set(["minted", "probe_minted", "fetched"]);
function accTone(outcome) {
  const o = String(outcome || "");
  if (ACC_OK.has(o)) return "ok";
  if (o === "revoked" || o === "") return "";
  if (/_error$|_failed$|^sso_expired$|^rate_limited$|^sts_error$|^store_locked$|^store_unavailable$|^unresolved$|^not_installed$/.test(o)) return "bad";
  return "";
}

function accOutcomeText(o) {
  return String(o || "").replace(/_/g, " ");
}

// accEventRows: the status's audit rows (AWS and GitHub together, told apart by
// provider), the static-token rows and the approval rows, newest first.
function accEventRows(aws) {
  const roleName = accDep("roleName", "./sessionrow.js");
  const out = [];
  const push = (e) => { if (Number.isFinite(e.ts)) out.push(e); };
  for (const r of aws && Array.isArray(aws.recent) ? aws.recent : []) {
    if (!r) continue;
    const github = r.provider === "github";
    push({ ts: Date.parse(r.time), provider: github ? "github" : "aws",
      subject: String(github ? r.subject || "" : r.entry || roleName(r.role_arn) || ""),
      outcome: accOutcomeText(r.outcome), tone: accTone(r.outcome), elevated: !!r.elevated, detail: "",
      fullAccess: typeof r.full_access === "string" ? r.full_access : "",
      tint: !!r.elevated, elevatedText: r.elevated ? "yes" : "no" });
  }
  for (const r of aws && Array.isArray(aws.static_recent) ? aws.static_recent : []) {
    if (!r) continue;
    push({ ts: Date.parse(r.time), provider: "token", subject: String(r.subject || r.entry || ""),
      outcome: accOutcomeText(r.outcome), tone: accTone(r.outcome), elevated: false, detail: "",
      fullAccess: "", tint: false, elevatedText: "no" });
  }
  for (const a of aws && Array.isArray(aws.approvals) ? aws.approvals : []) {
    if (!a) continue;
    const act = String(a.action || "");
    const label = act === "sso_login_ok" ? "sign-in ok" : act === "sso_login_failed" ? "sign-in failed" : act;
    const mins = (act === "granted" || act === "extended") && Number(a.minutes) > 0 ? " " + Number(a.minutes) + " min" : "";
    const human = act === "granted" || act === "extended" || act === "dropped";
    // Only a granted or extended window is write access (red); the Elevated column
    // is for credentials, so an approval row leaves it blank.
    push({ ts: Number(a.ts), provider: "approval", subject: label + mins + (a.name ? " on " + a.name : ""),
      outcome: human ? "you (browser)" : "", tone: "", elevated: false, detail: String(a.reason || ""), fullAccess: "",
      tint: act === "granted" || act === "extended", elevatedText: "" });
  }
  out.sort((a, b) => b.ts - a.ts);
  return out.slice(0, ACCESS_EVENTS);
}

// accSSO: what is KNOWN about a connection's SSO sign-in, never a guess. "expired"
// when the daemon flagged it; "valid" only when a non-expired source in the
// status names it (the connections that sign in through each source); "" when
// nothing says it uses SSO (static keys, or the status not loaded yet).
function accSSO(c, aws) {
  if (c.sso_expired) return "expired";
  const srcs = aws && aws.sso && Array.isArray(aws.sso.sources) ? aws.sso.sources : [];
  return srcs.some((src) => src && src.expired === false && Array.isArray(src.names) && src.names.includes(c.name)) ? "valid" : "";
}

// accNewest: the entry of `list` that satisfies `keep` with the greatest ts (the
// first of equals, which is the newer in the broker's newest-first order), or
// null. A row without a usable ts still counts, as the oldest.
function accNewest(list, keep) {
  let best = null;
  let bestTs = -Infinity;
  for (const a of Array.isArray(list) ? list : []) {
    if (!a || !keep(a)) continue;
    const ts = Number.isFinite(Number(a.ts)) ? Number(a.ts) : -Infinity;
    if (best === null || ts > bestTs) { best = a; bestTs = ts; }
  }
  return best;
}

// elevBanner: the session's one open write window as the red banner every pane
// draws, or null (no window, or `until` is not in the future: a lapsed window
// never reads "0 min left"). Whether a window is open, on which connection and
// until when come from the session LIST alone (the entry is fresh each poll, and
// a legacy inline binding's window rides on it too: accConns carries
// `s.aws.elevated_until`): the same predicate the header chip, row ring, rail ring
// and footer use, so no cue can say "write" after another says "none". The cached
// /aws status is never asked about that (it is older than the list after a window
// ends elsewhere, and a failed read keeps it); it supplies the REASON only, from a
// loaded approval of that same connection: before the status loads, after a failed
// read, or with a blank reason there is no reason segment at all. `detail` is the
// span text the banner draws after the connection name; `key` changes exactly when
// something drawn does. `nowMs` is the real clock when a caller leaves it out, so a
// new caller cannot get a banner that never shows.
function elevBanner(s, aws, nowMs = Date.now()) {
  const hhmm = accDep("hhmm", "./sessionrow.js");
  const minutesLeft = accDep("minutesLeft", "./sessionrow.js");
  const conns = accConns(s || {});
  const w = accDep("liveWindowConn", "./sessionrow.js")(conns, null, nowMs);
  if (!w) return null;
  const mins = minutesLeft(w.until, nowMs);
  const wc = conns.find((c) => c.name === w.name);
  const want = wc ? wc.conn : w.name;
  const ap = accNewest(aws && aws.approvals, (a) => (a.action === "granted" || a.action === "extended") && (a.name || "") === want);
  const reason = ap ? String(ap.reason || "").trim() : "";
  const untilText = hhmm(w.until);
  const leftText = mins < 1 ? "<1 min left" : mins + " min left";
  const newCreds = mins < accNewCredMin();
  const detail = "until " + untilText + " · " + leftText + (reason ? " · “" + reason + "”" : "") +
    (newCreds ? " · new credentials from the base role" : "");
  return { conn: w.name, untilText, minsLeft: mins, leftText, reason, newCreds, detail,
    key: JSON.stringify({ conn: w.name, untilText, leftText, reason, newCreds }) };
}

// The approval actions that open, extend or close a write window. The newest of
// them on a connection says whether its window is over (ACC_WINDOW_ENDS).
const ACC_WINDOW_ENDS = new Set(["expired", "ended", "dropped"]);
const ACC_WINDOW_ACTIONS = new Set(["granted", "extended", ...ACC_WINDOW_ENDS]);

// accWindowNote: the two lines a connection's row keeps once a window is over, or
// null when there is nothing to say (and always null while a window is open on it).
//   ended     "Write access ended HH:MM" (a date first when not today): no window is
//             open on this connection and its newest window approval is an
//             expired / ended / dropped row (a later grant or extend hides it).
//   leftover  "Credentials already issued stay valid until HH:MM": the status's
//             elevation view is inactive, names this connection (a nameless one is
//             the legacy inline binding's, conn "") and its last_valid is ahead.
// Both come from the loaded /aws status, so before it loads (or when it carries no
// approvals) they are empty, never a guess.
function accWindowNote(c, aws, nowMs) {
  const hhmm = accDep("hhmm", "./sessionrow.js");
  // A window open on this connection is the whole story (the banner and the row's "write (elevated)"): the
  // cached status can still say the dropped window's credentials are valid after a quick re-Elevate, and a
  // red leftover line beside a live banner would contradict it.
  if (accDep("isElevated", "./sessionrow.js")(c, nowMs)) return null;
  let ended = "";
  const last = accNewest(aws && aws.approvals, (a) =>
    ACC_WINDOW_ACTIONS.has(a.action) && (a.name || "") === c.conn);
  if (last && ACC_WINDOW_ENDS.has(last.action) && Number.isFinite(Number(last.ts))) {
    ended = "Write access ended " + accEventTime(Number(last.ts), nowMs);
  }
  // Per connection, unlike connWindowLine's session-wide rule: credentials issued on connection A stay valid
  // while a window is open on B, so A's row still says so (and B's row, with its own window, says nothing).
  let leftover = "";
  const e = aws && aws.elevation;
  const valid = e ? accValidTime(e.last_valid) : null;
  if (e && e.active === false && (e.name || "") === c.conn && valid !== null && valid > nowMs) {
    leftover = "Credentials already issued stay valid until " + hhmm(e.last_valid);
  }
  return ended || leftover ? { ended, leftover } : null;
}

// accRow: one AWS connection's row.
function accRow(c, o) {
  const { aws, conns, nowMs, stats, hostWarning, legacy, signin } = o;
  const roleName = accDep("roleName", "./sessionrow.js");
  const roleText = accDep("roleText", "./sessionrow.js");
  const hhmm = accDep("hhmm", "./sessionrow.js");
  const isElevated = accDep("isElevated", "./sessionrow.js");
  const elevActions = accDep("elevActions", "./sessionrow.js");
  const baseScope = accDep("baseScope", "./sessionrow.js");
  const grantPanel = accDep("grantPanel", "./elevation.js");
  const live = isElevated(c, nowMs);
  const acts = elevActions(c, nowMs);
  const list = [];
  if (acts.elevate) list.push("elevate");
  if (acts.extend) list.push("extend");
  // No row Drop: the pane's one Drop is the banner's.
  const gp = acts.elevate || acts.extend
    ? (legacy ? grantPanel(c.elevate ? c : null, aws) : grantPanel(null, aws, conns, c.name, nowMs))
    : null;
  const b = live ? null : baseScope(c, o.desktop);
  const t = stats ? accValidTime(stats.last_mint) : null;
  // An sso_direct binding without a role name shows the mode label instead of an
  // empty "role ".
  const roleArn = live && c.elevate ? c.elevate.role_arn : c.role_arn;
  const sub = [c.label && c.label !== c.name ? c.label : "", "account " + c.account_id,
    roleName(roleArn) ? "role " + roleName(roleArn) : roleText(c, roleArn), c.region].filter(Boolean).join(" · ");
  return {
    kind: "aws", name: c.name, conn: c.conn, prod: !!c.prod, sub,
    scope: live ? "write (elevated)" : b && b.full ? "full access" : "read",
    mode: c.mode === "sso_direct" ? "sso_direct" : "",
    sso: accSSO(c, aws),
    // U3: what the connection's recorded sign-in says (its `signin`, the browser's reply only), as the New session
    // reach box words it: null when there is nothing to say (a legacy binding, static keys, a reply for a token holder).
    ssoWhen: accDep("ssoSignInWhen", "./elevation.js")(signin, nowMs),
    last: stats ? (t ? hhmm(stats.last_mint) : "never") : "",
    actions: list,
    window: accWindowNote(c, aws, nowMs),
    grant: gp ? {
      windows: gp.windows, needLabel: gp.needLabel, label: gp.label, role: gp.role, allowIAM: gp.allowIAM,
      boxPrefix: gp.boxPrefix, passRolePrefix: gp.passRolePrefix,
      blocked: gp.blocked, blockedText: gp.blockedText || "", guardrailMissing: gp.guardrailMissing === true, guardrailAttached: gp.guardrailAttached === true,
      guardrailOutdated: gp.guardrailOutdated === true, guardrailDeletesAllowed: gp.guardrailDeletesAllowed === true,
      guardrailUnverified: gp.guardrailUnverified === true, guardrailReason: typeof gp.guardrailReason === "string" ? gp.guardrailReason : "", extend: !!acts.extend && !acts.elevate,
    } : null,
    hostWarning: gp ? hostWarning : [],
    base: b ? (b.full ? b.lead + " \u00b7 " + accFullText() : b.text) : "", baseWarn: !!b && b.state === "writes", baseTitle: b ? b.title : "",
    stat: stats && stats.last_error ? String(stats.last_error) : "", status: "",
  };
}

// accessModel: see the header. Never throws on a missing or odd input.
function accessModel(o) {
  const x = o || {};
  const s = x.session || {};
  const aws = x.aws || null;
  const now = typeof x.nowMs === "number" ? x.nowMs : Date.now();
  const u = x.usage || {};
  const meta = x.meta || {};
  const hhmm = accDep("hhmm", "./sessionrow.js");

  // Fail loud: only an explicit box tier reads as contained.
  const tier = s.runtime === "box" ? "box" : "host";
  const eg = (x.egress && x.egress.egress) || (aws && aws.egress) || (x.egress && x.egress.mode ? x.egress : null);
  // The mode is the polled session's own (Info.egress) when it has one: a profile edit can change it while the session
  // runs (#95), and the egress reply is only as fresh as its last fetch. The counts come from that reply.
  const network = eg
    ? { mode: (s.egress || eg.mode) === "open" ? "open" : "allowlist", allowed: Number(eg.allowed) || 0, denied: Number(eg.denied) || 0 }
    : { mode: "", allowed: 0, denied: 0 };
  // A box session's coded MCP drops are lines of their own (#409); dropsRow keeps the rest as its text.
  const mcp = tier === "box" ? mcpLeftOutLines(s.bundle_drops, meta.profile, s.agent) : null;
  // #485: on Host, the Library's skills by their call names, and its drops (the ones that name their entry) as lines of their own,
  // out of the box's left-out row.
  const fromLibrary = (d) => tier === "host" && !!d && typeof d.entry === "string" && d.entry !== "" && typeof d.code === "string" && d.code !== "";
  const allDrops = Array.isArray(s.bundle_drops) ? s.bundle_drops : [];
  const calls = (tier === "host" && Array.isArray(s.library_skills) ? s.library_skills : [])
    .map((k) => (k && (k.call || k.name) ? String(k.call || k.name) : "")).filter(Boolean);
  const libLeft = accHostLibraryLeft(allDrops.filter(fromLibrary)).lines;
  const library = calls.length || libLeft.length ? { skills: calls, lines: libLeft } : null;
  const unsaid = libLeft.length ? Object.assign({}, s, { bundle_drops: allDrops.filter((d) => !fromLibrary(d)) }) : s;
  const drops = accDep("dropsRow", "./steerrail.js")(unsaid, { skipCoded: mcp !== null });
  const shadowed = accDep("shadowRow", "./steerrail.js")(s);
  const locked = accDep("lockedRow", "./steerrail.js")(s);
  const guard = accDep("guardRow", "./steerrail.js")(s);
  const policy = accDep("policyRow", "./steerrail.js")(s);
  const hostDropped = accDep("hostDroppedRow", "./steerrail.js")(s);
  const hostOwnLogin = accDep("hostOwnLoginRow", "./steerrail.js")(s);
  const cloneParts = accDep("cloneParts", "./steerrail.js");
  const cp = s.clone ? cloneParts(s.clone) : { warn: [], info: [] };
  const containment = {
    tier,
    workspace: s.cwd || "",
    network,
    refused: accRefused(eg, s, meta.profile),
    account: accDep("acctCanonical", "./accounts.js")(s.account || "default"),
    runtime: tier === "box" && meta.box_runtime !== undefined ? accDep("tierRuntimeLabel", "./tier.js")(meta.box_runtime) : "",
    started: accDep("startedText", "./steerrail.js")(s.created, now),
    model: u.model ? String(u.model) : "",
    effort: u.effort ? String(u.effort) : "",
    readable: Array.isArray(s.context_paths) ? s.context_paths.map(String) : [],
    // notHome is the row's own not-home line (the caller computes it); notSent is the clone's head_in_host === false (in
    // the model so the view's repaint key sees it); bringHome says the view may offer "Bring work home now" (the profile route, fast-forward only).
    clone: s.clone_of || s.clone ? { of: s.clone_of || "", warn: cp.warn, info: cp.info, notHome: x.notHome || "", notSent: !!(s.clone && s.clone.head_in_host === false), bringHome: !!(s.clone_of && s.runtime === "box") } : null,
    mcp,
    library,
    dropped: drops || null,
    shadowed: shadowed || null,
    hostDropped: hostDropped || null,
    hostOwnLogin: hostOwnLogin || null,
    locked: locked || null,
    guard: guard || null,
    policy: policy || null,
  };

  const conns = accConns(s);
  const legacy = !(Array.isArray(s.aws_connections) && s.aws_connections.length) && !!s.aws;
  const byName = new Map((aws && Array.isArray(aws.connections) ? aws.connections : []).map((c) => [c.name, c]));
  const host = aws && aws.elevate && Array.isArray(aws.elevate.host_sessions)
    ? aws.elevate.host_sessions.map((h) => String((h && (h.name || h.id)) || "")).filter(Boolean) : [];

  const rows = conns.slice()
    .sort((a, b) => (b.prod ? 1 : 0) - (a.prod ? 1 : 0) || (a.name < b.name ? -1 : a.name > b.name ? 1 : 0))
    .map((c) => accRow(c, {
      aws, conns, nowMs: now, legacy, hostWarning: host, desktop: x.desktop === true,
      stats: legacy ? (aws && aws.stats) || null : (byName.get(c.name) || {}).stats || null,
      signin: legacy ? null : (byName.get(c.name) || {}).signin || null,
    }));

  // GitHub and static tokens: the broker's rows for them, as the rail showed.
  const recent = aws && Array.isArray(aws.recent) ? aws.recent : [];
  const gh = s.github || (aws && aws.github);
  if (gh) {
    const last = recent.find((r) => r && r.provider === "github");
    const owners = Array.isArray(gh.owners) ? gh.owners : [];
    rows.push({ kind: "github", name: "github", conn: "", prod: false, sub: owners.length ? "owners: " + owners.join(", ") : "",
      scope: "", sso: "", last: last && accValidTime(last.time) ? hhmm(last.time) : "",
      status: last ? (last.outcome === "minted" ? "ok" : accOutcomeText(last.outcome)) : "",
      actions: [], window: null, grant: null, hostWarning: [], base: "", baseWarn: false, baseTitle: "", stat: "" });
  }
  const sr = aws && Array.isArray(aws.static_recent) ? aws.static_recent : [];
  for (const t of Array.isArray(s.tokens) ? s.tokens : []) {
    if (!t) continue;
    const last = sr.find((r) => r && (r.subject === t.name || r.entry === t.name));
    rows.push({ kind: "token", name: String(t.name || ""), conn: "", prod: !!t.prod, sub: String(t.label || t.provider || "static token"),
      scope: "", sso: "", last: last && accValidTime(last.time) ? hhmm(last.time) : "",
      status: last ? (last.outcome === "fetched" ? "ok" : accOutcomeText(last.outcome)) : "",
      actions: [], window: null, grant: null, hostWarning: [], base: "", baseWarn: false, baseTitle: "", stat: "" });
  }

  // The SSO card hangs under the connection a Sign in press would target, while
  // a connection's sign-in is expired or a flow is running.
  let ssoFor = "";
  const target = accDep("ssoSignInName", "./elevation.js")(s);
  const expired = rows.filter((r) => r.sso === "expired");
  const loginOf = accDep("ssoLoginOf", "./elevation.js");
  const flow = aws && aws.sso ? loginOf(aws.sso, target || undefined) : null;
  if (legacy) {
    if (expired.length || (flow && flow.state === "waiting")) ssoFor = rows[0] ? rows[0].name : "";
  } else if (expired.length || (flow && flow.state === "waiting")) {
    ssoFor = rows.some((r) => r.name === target) ? target : (expired[0] ? expired[0].name : "");
  }

  const st = aws && aws.stats;
  const mints = st ? Number(st.mints) || 0 : null;
  const lastMint = st && accValidTime(st.last_mint) ? hhmm(st.last_mint) : "";
  return {
    containment,
    creds: {
      head: mints === null ? "" : mints + (mints === 1 ? " mint" : " mints") + (lastMint ? " · last " + lastMint : ""),
      rows,
      ssoFor,
    },
    events: accEventRows(aws),
    approvalsKnown: !!aws && Array.isArray(aws.approvals),
  };
}

// accReadReply: one status reply as data. 200 is its JSON, 204 is null (no
// binding); anything else, and a body that is not valid JSON, is undefined
// ("could not read": the caller keeps what it had). Never throws.
async function accReadReply(res) {
  try {
    if (res.status === 204) return null;
    if (res.status !== 200) return undefined;
    return await res.json();
  } catch (_) { return undefined; }
}

// accLoadDone: the load state after one read finished. `r` is {aws, egress, ok};
// a failed read (ok false) keeps the previous data and marks the load failed,
// and the read is over either way (inflight false), so a bad reply can never
// block the next one.
function accLoadDone(prev, r, nowMs) {
  const p = prev || {};
  const ok = !!(r && r.ok);
  return {
    aws: ok ? r.aws : p.aws === undefined ? null : p.aws,
    egress: ok ? r.egress : p.egress === undefined ? null : p.egress,
    at: nowMs, inflight: false,
    loaded: ok || !!p.loaded,
    failed: !ok,
  };
}

// accEventTime: an event's time cell. The clock alone for today, the date and
// clock for an earlier day (the list reaches back past midnight).
const ACC_MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
function accEventTime(ts, nowMs) {
  if (!Number.isFinite(ts)) return "";
  const d = new Date(ts);
  const n = new Date(typeof nowMs === "number" ? nowMs : Date.now());
  const clock = String(d.getHours()).padStart(2, "0") + ":" + String(d.getMinutes()).padStart(2, "0");
  const today = d.getFullYear() === n.getFullYear() && d.getMonth() === n.getMonth() && d.getDate() === n.getDate();
  return today ? clock : d.getDate() + " " + ACC_MONTHS[d.getMonth()] + " " + clock;
}

// grantFormState: is the grant form complete enough to send? `why` names the
// first thing missing, for the hint under the button. The server re-checks all
// of it; this only keeps a half-filled form from reaching it. A prod binding's
// label must match exactly: case-sensitive and untrimmed, like the server's.
function grantFormState(f) {
  const g = f || {};
  if (g.busy) return { valid: false, why: "busy" };
  if (!(Number(g.minutes) > 0)) return { valid: false, why: "minutes" };
  const reason = String(g.reason == null ? "" : g.reason).trim();
  if (!reason) return { valid: false, why: "reason" };
  if (reason.length > 200) return { valid: false, why: "reason-long" };
  if (g.prod && g.typed !== g.label) return { valid: false, why: "label" };
  return { valid: true, why: "" };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { accArticle, accThrough, accLoadedLine, accessModel, accAllowText, accSharedHost, accQualifies, accHoldsCredentials, accListed, mcpLineText, mcpLeftOutLines, accPluginServer, mcpLeftOutWord, skillLeftOutWord, pluginLeftOutWord, pluginLeftOutItems, accHostLibraryLeft, entryLeftOutWord, notCarriedLines, notCarriedSum, elevBanner, grantFormState, accEventTime, accReadReply, accLoadDone, accTone, ACCESS_EVENTS, ACC_PIPE_CAP, ACC_PIPE_CAP_LINE };
}
